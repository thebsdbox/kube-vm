use clap::Parser;
use std::ffi::OsString;
use std::fs::{File, OpenOptions};
use std::io::{Read, Write};
use std::os::unix::fs::OpenOptionsExt;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

const INIT: &str = "/srv/openshell-vm-sandbox-init.sh";
const ENV_FILE: &str = "/upper/srv/openshell-env.sh";

type Result<T> = std::result::Result<T, Box<dyn std::error::Error + Send + Sync>>;

#[derive(Parser, Debug)]
pub struct LaunchArgs {
    #[arg(long)]
    internal_run_vm: bool,
    #[arg(long)]
    vm_root_disk: PathBuf,
    #[arg(long)]
    vm_overlay_disk: PathBuf,
    #[arg(long)]
    vm_image_disk: Option<PathBuf>,
    #[arg(long)]
    vm_kernel_image: Option<PathBuf>,
    #[arg(long)]
    vm_exec: String,
    #[arg(long, default_value = "/")]
    vm_workdir: String,
    #[arg(long, allow_hyphen_values = true)]
    vm_env: Vec<String>,
    #[arg(long)]
    vm_console_output: PathBuf,
    #[arg(long)]
    vm_vcpus: u8,
    #[arg(long)]
    vm_mem_mib: u32,
    #[arg(long, default_value_t = 1)]
    vm_krun_log_level: u32,
    #[arg(long)]
    vm_vsock_runtime_initiated: bool,
    #[arg(long)]
    vm_vsock_control_port: Option<u32>,
    #[arg(long)]
    vm_vsock_control_socket: Option<PathBuf>,
}

pub fn operator_path(name: &str) -> Result<PathBuf> {
    let path = PathBuf::from(std::env::var_os(name).ok_or_else(|| format!("{name} is required"))?);
    if !path.is_absolute() || !path.is_file() {
        return Err(format!("{name} must name an absolute, existing file").into());
    }
    Ok(path)
}

pub fn check_kernel(path: &Path) -> Result<()> {
    let mut header = [0; 0x206];
    File::open(path)?.read_exact(&mut header)?;
    if &header[0x202..0x206] != b"HdrS" {
        return Err("OPENSHELL_KUBE_VM_KERNEL must be an x86 Linux bzImage, not vmlinux".into());
    }
    Ok(())
}

fn environment_script(env: &[String]) -> Result<Vec<u8>> {
    let mut script = String::new();
    for entry in env {
        let (key, value) = entry
            .split_once('=')
            .ok_or("invalid guest environment entry")?;
        if key.is_empty()
            || !key
                .bytes()
                .enumerate()
                .all(|(i, b)| b == b'_' || b.is_ascii_alphabetic() || (i > 0 && b.is_ascii_digit()))
            || value.contains('\0')
        {
            return Err("invalid guest environment name or NUL value".into());
        }
        script.push_str(&format!(
            "export {key}='{}'\n",
            value.replace('\'', "'\\''")
        ));
    }
    Ok(script.into_bytes())
}

fn debugfs_quote(path: &Path) -> Result<String> {
    let path = path.to_str().ok_or("non-UTF8 disk provisioning path")?;
    if path.contains(['\n', '\r', '\0']) {
        return Err("invalid disk provisioning path".into());
    }
    Ok(format!(
        "\"{}\"",
        path.replace('\\', "\\\\").replace('"', "\\\"")
    ))
}

fn write_environment(disk: &Path, env: &[String]) -> Result<()> {
    let bytes = environment_script(env)?;
    let mut source = tempfile::NamedTempFile::new()?;
    source.write_all(&bytes)?;
    source.flush()?;
    let mut commands = tempfile::NamedTempFile::new()?;
    writeln!(commands, "mkdir /upper")?;
    writeln!(commands, "mkdir /upper/srv")?;
    writeln!(commands, "rm {ENV_FILE}")?;
    writeln!(
        commands,
        "write {} {ENV_FILE}",
        debugfs_quote(source.path())?
    )?;
    writeln!(commands, "set_inode_field {ENV_FILE} mode 0100600")?;
    writeln!(commands, "set_inode_field {ENV_FILE} uid 0")?;
    writeln!(commands, "set_inode_field {ENV_FILE} gid 0")?;
    commands.flush()?;
    let result = Command::new("debugfs")
        .args(["-w", "-f"])
        .arg(commands.path())
        .arg(disk)
        .output()?;
    if !result.status.success() {
        return Err(format!("debugfs environment write failed: {}", result.status).into());
    }
    // debugfs can exit zero after a command error; verify the exact bytes.
    let readback = Command::new("debugfs")
        .args(["-R", &format!("cat {ENV_FILE}")])
        .arg(disk)
        .output()?;
    if !readback.status.success() || readback.stdout != bytes {
        return Err("debugfs did not persist the guest environment; refusing to boot".into());
    }
    let stat = Command::new("debugfs")
        .env("LC_ALL", "C")
        .args(["-R", &format!("stat {ENV_FILE}")])
        .arg(disk)
        .output()?;
    let metadata = String::from_utf8(stat.stdout)?;
    let fields: Vec<_> = metadata.split_whitespace().collect();
    if !stat.status.success()
        || [["Mode:", "0600"], ["User:", "0"], ["Group:", "0"]]
            .iter()
            .any(|expected| !fields.windows(2).any(|pair| pair == expected))
    {
        return Err("debugfs did not protect the guest environment; refusing to boot".into());
    }
    Ok(())
}

fn vm_command(args: &LaunchArgs, binary: &Path, kernel: &Path) -> Result<Command> {
    if args.vm_exec != INIT || args.vm_workdir != "/" {
        return Err(
            "only the stock OpenShell guest init and root working directory are supported".into(),
        );
    }
    if args.vm_vcpus == 0 || args.vm_mem_mib == 0 {
        return Err("VM CPU and memory must be positive".into());
    }
    if args.vm_kernel_image.is_some() {
        return Err("per-sandbox kernels are unsupported; use OPENSHELL_KUBE_VM_KERNEL".into());
    }
    for path in [&args.vm_root_disk, &args.vm_overlay_disk]
        .into_iter()
        .chain(args.vm_image_disk.iter())
    {
        if !path.is_absolute() || !path.is_file() {
            return Err("VM disks must be absolute, existing regular files".into());
        }
        if path.to_str().is_none_or(|p| p.ends_with(":ro")) {
            return Err("unsupported disk filename".into());
        }
    }
    use std::os::unix::fs::MetadataExt;
    let overlay = std::fs::metadata(&args.vm_overlay_disk)?;
    for path in std::iter::once(&args.vm_root_disk).chain(args.vm_image_disk.iter()) {
        let metadata = std::fs::metadata(path)?;
        if metadata.dev() == overlay.dev() && metadata.ino() == overlay.ino() {
            return Err("the writable overlay must not alias a read-only disk".into());
        }
    }
    let mut command = Command::new(binary);
    command
        .arg("--server=false")
        .arg("--serial-console")
        .arg("--kernel")
        .arg(kernel)
        .arg("--cpu")
        .arg(args.vm_vcpus.to_string())
        .arg("--mem")
        .arg(args.vm_mem_mib.to_string())
        .arg("--cmdline")
        .arg(format!(
            "console=ttyS0 root=/dev/vda rootfstype=ext4 ro panic=-1 reboot=t init={INIT}"
        ))
        .arg("--block")
        .arg(format!("{}:ro", disk_url(&args.vm_root_disk)?))
        .arg("--block")
        .arg(disk_url(&args.vm_overlay_disk)?);
    if let Some(image) = &args.vm_image_disk {
        command
            .arg("--block")
            .arg(format!("{}:ro", disk_url(image)?));
    }
    match (
        args.vm_vsock_runtime_initiated,
        args.vm_vsock_control_port,
        &args.vm_vsock_control_socket,
    ) {
        (true, Some(port), Some(socket)) if port != 0 && socket.is_absolute() => {
            command
                .arg("--vsock-connect")
                .arg(format!("{port}={}", socket.display()));
        }
        (false, None, None)
            if args
                .vm_env
                .iter()
                .any(|e| e == "OPENSHELL_VM_INIT_MODE=image-prep") => {}
        _ => {
            return Err(
                "an explicit runtime-initiated vsock mapping is required outside image preparation"
                    .into(),
            );
        }
    }
    // No TAP, NAT, virtiofs or host directory sharing: the supervisor is the
    // only network broker, matching the upstream VM outer-fence evidence.
    Ok(command)
}

fn disk_url(path: &Path) -> Result<String> {
    url::Url::from_file_path(path)
        .map(|url| url.to_string())
        .map_err(|_| "invalid absolute disk path".into())
}

pub fn run(args: LaunchArgs) -> Result<()> {
    let binary = operator_path("OPENSHELL_KUBE_VM_BINARY")?;
    let kernel = operator_path("OPENSHELL_KUBE_VM_KERNEL")?;
    check_kernel(&kernel)?;
    let mut command = vm_command(&args, &binary, &kernel)?;
    openshell_driver_vm::procguard::die_with_parent()
        .map_err(|error| format!("cannot bind VM lifetime to driver: {error}"))?;
    write_environment(&args.vm_overlay_disk, &args.vm_env)?;
    let log = OpenOptions::new()
        .create(true)
        .append(true)
        .mode(0o600)
        .custom_flags(rustix::fs::OFlags::NOFOLLOW.bits().try_into()?)
        .open(&args.vm_console_output)?;
    command
        .stdin(Stdio::null())
        .stdout(log.try_clone()?)
        .stderr(log);
    Err(command.exec().into())
}

pub fn parse(args: Vec<OsString>) -> LaunchArgs {
    LaunchArgs::parse_from(args)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(root: &Path) -> LaunchArgs {
        for name in ["root.ext4", "overlay.ext4", "image.ext4"] {
            std::fs::write(root.join(name), b"disk").unwrap();
        }
        LaunchArgs {
            internal_run_vm: true,
            vm_root_disk: root.join("root.ext4"),
            vm_overlay_disk: root.join("overlay.ext4"),
            vm_image_disk: Some(root.join("image.ext4")),
            vm_kernel_image: None,
            vm_exec: INIT.into(),
            vm_workdir: "/".into(),
            vm_env: vec!["OPENSHELL_VM_BOUNDARY_CONFIG=/protected/config.json".into()],
            vm_console_output: root.join("console.log"),
            vm_vcpus: 2,
            vm_mem_mib: 2048,
            vm_krun_log_level: 1,
            vm_vsock_runtime_initiated: true,
            vm_vsock_control_port: Some(5500),
            vm_vsock_control_socket: Some(root.join("supervisor.sock")),
        }
    }

    #[test]
    fn command_has_no_network_and_attaches_disks_in_order() {
        let root = tempfile::tempdir().unwrap();
        let args = args(root.path());
        let command = vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).unwrap();
        let argv: Vec<_> = command
            .get_args()
            .map(|a| a.to_string_lossy().into_owned())
            .collect();
        assert_eq!(argv[0], "--server=false");
        let disks: Vec<_> = argv
            .windows(2)
            .filter(|a| a[0] == "--block")
            .map(|a| a[1].as_str())
            .collect();
        assert_eq!(
            disks,
            vec![
                format!("{}:ro", disk_url(&args.vm_root_disk).unwrap()),
                disk_url(&args.vm_overlay_disk).unwrap(),
                format!("{}:ro", disk_url(&args.vm_image_disk.unwrap()).unwrap()),
            ]
        );
        assert!(argv.contains(&"--vsock-connect".into()));
        for forbidden in ["--nat", "--tap", "--vsock", "--cow-block"] {
            assert!(!argv.iter().any(|a| a == forbidden));
        }
    }

    #[test]
    fn rejects_missing_transport_and_custom_kernel() {
        let root = tempfile::tempdir().unwrap();
        let mut args = args(root.path());
        args.vm_vsock_control_socket = None;
        assert!(vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).is_err());
        args.vm_env = vec!["OPENSHELL_VM_INIT_MODE=image-prep".into()];
        args.vm_vsock_control_port = None;
        args.vm_vsock_runtime_initiated = false;
        assert!(vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).is_ok());
        args.vm_kernel_image = Some("/untrusted/kernel".into());
        assert!(vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).is_err());
    }

    #[test]
    fn rejects_overlay_aliases_and_encodes_disk_urls() {
        let root = tempfile::tempdir().unwrap();
        let mut args = args(root.path());
        std::fs::remove_file(&args.vm_overlay_disk).unwrap();
        std::fs::hard_link(&args.vm_root_disk, &args.vm_overlay_disk).unwrap();
        assert!(vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).is_err());
        args.vm_overlay_disk = args.vm_root_disk.clone();
        assert!(vm_command(&args, Path::new("/bin/kube-vm"), Path::new("/kernel")).is_err());
        assert_eq!(
            disk_url(Path::new("/a?overlay=bad#x%")).unwrap(),
            "file:///a%3Foverlay=bad%23x%25"
        );
    }

    #[test]
    fn requires_linux_bzimage_header() {
        let root = tempfile::tempdir().unwrap();
        let kernel = root.path().join("bzImage");
        let mut bytes = vec![0; 0x206];
        std::fs::write(&kernel, &bytes).unwrap();
        assert!(check_kernel(&kernel).is_err());
        bytes[0x202..0x206].copy_from_slice(b"HdrS");
        std::fs::write(&kernel, &bytes).unwrap();
        check_kernel(&kernel).unwrap();
    }

    #[test]
    fn environment_cannot_execute_shell_content() {
        let value = "a'$(printf injected)`printf injected`\nsecond line";
        let script = environment_script(&[format!("VALUE={value}")]).unwrap();
        let mut command = Command::new("sh");
        command.args([
            "-c",
            &format!(
                "{}printf '%s' \"$VALUE\"",
                String::from_utf8(script).unwrap()
            ),
        ]);
        let output = command.output().unwrap();
        assert!(output.status.success());
        assert_eq!(output.stdout, value.as_bytes());
        for entry in ["BAD-NAME=x", "1BAD=x", "NO_EQUALS", "X=a\0b"] {
            assert!(environment_script(&[entry.into()]).is_err());
        }
    }

    #[test]
    fn writes_and_replaces_environment_on_real_ext4() {
        let root = tempfile::tempdir().unwrap();
        let disk = root.path().join("overlay.ext4");
        File::create(&disk).unwrap().set_len(32 << 20).unwrap();
        assert!(
            Command::new("mkfs.ext4")
                .args(["-q", "-F"])
                .arg(&disk)
                .status()
                .unwrap()
                .success()
        );
        write_environment(&disk, &["VALUE=first".into()]).unwrap();
        write_environment(&disk, &["VALUE=second'\nline".into()]).unwrap();
        let stat = Command::new("debugfs")
            .args(["-R", &format!("stat {ENV_FILE}")])
            .arg(&disk)
            .output()
            .unwrap();
        assert!(
            String::from_utf8_lossy(&stat.stdout).contains("Mode:  0600"),
            "{}",
            String::from_utf8_lossy(&stat.stdout)
        );
        let invalid = root.path().join("not-ext4");
        std::fs::write(&invalid, b"not ext4").unwrap();
        assert!(write_environment(&invalid, &["VALUE=no".into()]).is_err());
    }
}
