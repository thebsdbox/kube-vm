#![forbid(unsafe_code)]

#[cfg(not(all(target_os = "linux", target_arch = "x86_64")))]
compile_error!("openshell-driver-kube-vm requires Linux/amd64");

mod driver;
mod launcher;

use clap::Parser;
use fs2::FileExt;
use openshell_core::proto::compute::v1::compute_driver_server::ComputeDriverServer;
use openshell_core::sandbox_env::SupervisorOtlpArgs;
use openshell_driver_vm::{VmDriver, VmDriverConfig};
use std::fs::{File, OpenOptions};
use std::os::unix::fs::{DirBuilderExt, MetadataExt, OpenOptionsExt, PermissionsExt};
use std::path::{Path, PathBuf};
use tokio::net::{UnixListener, UnixStream};
use tokio_stream::{StreamExt, wrappers::UnixListenerStream};

type Result<T> = std::result::Result<T, Box<dyn std::error::Error + Send + Sync>>;

#[derive(Parser)]
#[command(version, about = "OpenShell compute driver backed by kube-vm")]
struct Args {
    #[arg(long, env = "OPENSHELL_COMPUTE_DRIVER_SOCKET")]
    bind_socket: PathBuf,
    #[arg(long, env = "OPENSHELL_GRPC_ENDPOINT")]
    grpc_endpoint: String,
    #[arg(long, env = "OPENSHELL_KUBE_VM_STATE_DIR")]
    state_dir: PathBuf,
    #[arg(long, env = "OPENSHELL_SANDBOX_IMAGE")]
    default_image: String,
    #[arg(long, env = "OPENSHELL_VM_BOOTSTRAP_IMAGE")]
    bootstrap_image: Option<String>,
    #[arg(long, default_value_t = 2)]
    vcpus: u8,
    #[arg(long, default_value_t = 2048)]
    mem_mib: u32,
    #[arg(long, default_value_t = 4096)]
    overlay_disk_mib: u64,
    #[arg(long)]
    guest_tls_ca: Option<PathBuf>,
    #[arg(long)]
    expected_peer_pid: Option<i32>,
    #[arg(long)]
    gateway_uid: Option<u32>,
    #[arg(
        long,
        env = "OPENSHELL_DRIVER_ADMISSION_CONFIG_JSON",
        default_value = "{}"
    )]
    admission_config_json: openshell_core::resource_admission::DriverAdmissionConfig,
    #[arg(long, env = "OPENSHELL_LOG_LEVEL", default_value = "info")]
    log_level: String,
    #[arg(long, env = "OPENSHELL_GATEWAY_NAME")]
    gateway_name: Option<String>,
    #[command(flatten)]
    otlp: SupervisorOtlpArgs,
}

fn private_dir(path: &Path) -> Result<()> {
    if !path.is_absolute() {
        return Err("state and socket directories must be absolute".into());
    }
    let uid = rustix::process::geteuid().as_raw();
    for parent in path.ancestors().skip(1) {
        let metadata = match std::fs::symlink_metadata(parent) {
            Ok(metadata) => metadata,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
            Err(error) => return Err(error.into()),
        };
        if !metadata.is_dir()
            || (metadata.uid() != 0 && metadata.uid() != uid)
            || (metadata.mode() & 0o022 != 0 && metadata.mode() & 0o1000 == 0)
        {
            return Err("state and socket ancestors must be trusted directories, not writable by other users unless protected by the sticky bit".into());
        }
    }
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(path)?;
    let metadata = std::fs::symlink_metadata(path)?;
    if !metadata.is_dir() || metadata.uid() != uid || metadata.mode() & 0o077 != 0 {
        return Err(
            "state and socket directories must be real, owner-only directories owned by the driver UID".into(),
        );
    }
    Ok(())
}

fn lock_state(path: &Path) -> Result<File> {
    private_dir(path)?;
    let file = OpenOptions::new()
        .create(true)
        .read(true)
        .write(true)
        .truncate(false)
        .mode(0o600)
        .custom_flags(rustix::fs::OFlags::NOFOLLOW.bits().try_into()?)
        .open(path.join("driver.lock"))?;
    file.try_lock_exclusive()
        .map_err(|e| format!("driver state is already in use: {e}"))?;
    Ok(file)
}

fn preflight() -> Result<()> {
    let binary = launcher::operator_path("OPENSHELL_KUBE_VM_BINARY")?;
    let help = std::process::Command::new(binary).arg("--help").output()?;
    if !help.status.success()
        || ![help.stdout, help.stderr]
            .concat()
            .windows(b"-vsock-connect".len())
            .any(|s| s == b"-vsock-connect")
    {
        return Err(
            "kube-vm must support --vsock-connect; rebuild it with guest-initiated vsock support"
                .into(),
        );
    }
    launcher::check_kernel(&launcher::operator_path("OPENSHELL_KUBE_VM_KERNEL")?)?;
    OpenOptions::new()
        .read(true)
        .write(true)
        .open("/dev/kvm")
        .map_err(|error| format!("open /dev/kvm: {error}"))?;
    let status = std::process::Command::new("debugfs")
        .arg("-V")
        .output()?
        .status;
    if !status.success() {
        return Err("debugfs is required for offline ext4 provisioning".into());
    }
    if env!("KUBE_VM_RUNTIME_EMBEDDED") != "1" {
        return Err("build with OPENSHELL_VM_RUNTIME_COMPRESSED_DIR set to a matching OpenShell runtime bundle; this binary contains test-only runtime stubs".into());
    }
    Ok(())
}

async fn shutdown_signal() {
    let mut term = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
        .expect("install SIGTERM handler");
    tokio::select! {
        result = tokio::signal::ctrl_c() => {
            if let Err(error) = result {
                tracing::error!(%error, "SIGINT listener failed");
            }
        }
        _ = term.recv() => {}
    }
}

fn authenticated_incoming(
    listener: UnixListener,
    expected_uid: u32,
    expected_pid: Option<i32>,
) -> impl tokio_stream::Stream<Item = std::io::Result<UnixStream>> {
    UnixListenerStream::new(listener).filter_map(move |connection| match connection {
        Ok(stream) => match stream.peer_cred() {
            Ok(cred)
                if cred.uid() == expected_uid
                    && expected_pid.is_none_or(|pid| cred.pid() == Some(pid)) =>
            {
                Some(Ok(stream))
            }
            _ => {
                tracing::warn!("rejected compute-driver peer credentials");
                None
            }
        },
        Err(error) => Some(Err(error)),
    })
}

#[tokio::main]
async fn main() -> Result<()> {
    let argv: Vec<_> = std::env::args_os().collect();
    if argv.get(1).is_some_and(|a| a == "--internal-run-vm") {
        return launcher::run(launcher::parse(argv));
    }
    if argv.get(1).is_some_and(|a| a == "--internal-prepare-image") {
        if argv.len() != 3 {
            return Err("--internal-prepare-image requires exactly one request path".into());
        }
        return openshell_driver_vm::driver::run_image_preparation_worker(Path::new(&argv[2]))
            .await
            .map_err(Into::into);
    }
    let args = Args::parse();
    tracing_subscriber::fmt()
        .with_env_filter(&args.log_level)
        .with_writer(std::io::stderr)
        .init();
    preflight()?;
    if args.vcpus == 0 || args.mem_mib == 0 || args.overlay_disk_mib == 0 {
        return Err("VM CPU, memory and disk sizes must be positive".into());
    }
    let _lock = lock_state(&args.state_dir)?;
    private_dir(
        args.bind_socket
            .parent()
            .ok_or("socket must have a parent")?,
    )?;
    // Refuse existing endpoints, including stale sockets, instead of unlinking
    // a live driver's endpoint. Recovery is an explicit operator action.
    match args.bind_socket.symlink_metadata() {
        Ok(_) => {
            return Err("compute socket already exists; stop its owner before removing it".into());
        }
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
        Err(error) => return Err(error.into()),
    }
    let config = VmDriverConfig {
        state_dir: args.state_dir,
        launcher_bin: Some(std::env::current_exe()?),
        grpc_endpoint: args.grpc_endpoint,
        default_image: args.default_image.clone(),
        bootstrap_image: args.bootstrap_image.unwrap_or(args.default_image),
        vcpus: args.vcpus,
        mem_mib: args.mem_mib,
        overlay_disk_mib: args.overlay_disk_mib,
        guest_tls_ca: args.guest_tls_ca,
        resource_admission: args.admission_config_json.resource_admission,
        // Caller-owned VM knobs, host mounts, custom kernels and GPU devices
        // are not part of this backend's supported surface.
        allow_driver_config: false,
        gpu_enabled: false,
        enable_bind_mounts: false,
        supervisor_otlp: args.otlp.supervisor_otlp(),
        supervisor_gateway_name: args.gateway_name,
        log_level: args.log_level,
        ..VmDriverConfig::default()
    };
    if args.admission_config_json.allow_driver_config {
        return Err("caller-provided driver config is not supported".into());
    }
    let driver = VmDriver::new(config).await?;
    let cleanup = driver.clone();
    let listener = UnixListener::bind(&args.bind_socket)?;
    std::fs::set_permissions(&args.bind_socket, std::fs::Permissions::from_mode(0o600))?;
    let expected_uid = args
        .gateway_uid
        .unwrap_or_else(|| rustix::process::geteuid().as_raw());
    let expected_pid = args.expected_peer_pid;
    let incoming = authenticated_incoming(listener, expected_uid, expected_pid);
    tracing::info!(socket = %args.bind_socket.display(), "kube-vm compute driver listening");
    let result = tonic::transport::Server::builder()
        .add_service(ComputeDriverServer::new(driver::Driver(driver)))
        .serve_with_incoming_shutdown(incoming, shutdown_signal())
        .await;
    cleanup.remove_socket_root();
    std::fs::remove_file(args.bind_socket)?;
    result.map_err(Into::into)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn state_lock_excludes_another_driver() {
        let root = tempfile::tempdir().unwrap();
        let state = root.path().join("state");
        let lock = lock_state(&state).unwrap();
        assert!(lock_state(&state).is_err());
        drop(lock);
        assert!(lock_state(&state).is_ok());
    }

    #[test]
    fn rejects_symlink_state_directory() {
        let root = tempfile::tempdir().unwrap();
        let link = root.path().join("link");
        std::os::unix::fs::symlink(root.path(), &link).unwrap();
        assert!(private_dir(&link).is_err());
    }

    #[test]
    fn refuses_shared_directory_without_changing_permissions() {
        let root = tempfile::tempdir().unwrap();
        std::fs::set_permissions(root.path(), std::fs::Permissions::from_mode(0o755)).unwrap();
        assert!(private_dir(root.path()).is_err());
        assert_eq!(
            std::fs::metadata(root.path()).unwrap().mode() & 0o777,
            0o755
        );
    }

    #[test]
    fn refuses_writable_ancestors() {
        let root = tempfile::tempdir().unwrap();
        std::fs::set_permissions(root.path(), std::fs::Permissions::from_mode(0o777)).unwrap();
        assert!(private_dir(&root.path().join("state")).is_err());
        assert!(!root.path().join("state").exists());
    }

    #[tokio::test]
    async fn rejects_wrong_peer_uid_and_pid() {
        use tokio::io::AsyncReadExt;
        for (uid, pid) in [
            (
                if rustix::process::geteuid().as_raw() == 0 {
                    1
                } else {
                    0
                },
                None,
            ),
            (rustix::process::geteuid().as_raw(), Some(-1)),
        ] {
            let root = tempfile::tempdir().unwrap();
            let path = root.path().join("peer.sock");
            let listener = UnixListener::bind(&path).unwrap();
            let task = tokio::spawn(async move {
                let mut incoming = authenticated_incoming(listener, uid, pid);
                assert!(
                    tokio::time::timeout(std::time::Duration::from_millis(100), incoming.next())
                        .await
                        .is_err()
                );
            });
            let mut client = UnixStream::connect(&path).await.unwrap();
            let mut byte = [0];
            assert_eq!(
                tokio::time::timeout(std::time::Duration::from_secs(1), client.read(&mut byte))
                    .await
                    .unwrap()
                    .unwrap(),
                0
            );
            task.await.unwrap();
        }
    }
}
