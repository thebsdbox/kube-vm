use openshell_core::proto::compute::v1::compute_driver_server::ComputeDriver;
use openshell_core::proto::compute::v1::*;
use openshell_driver_vm::VmDriver;
use tonic::{Request, Response, Status};

#[derive(Clone)]
pub struct Driver(pub VmDriver);

fn check_backend(sandbox: Option<&DriverSandbox>) -> Result<(), Status> {
    if sandbox
        .and_then(|s| s.spec.as_ref())
        .is_some_and(|s| s.isolation_backend.is_some())
    {
        return Err(Status::unimplemented(
            "external isolation backends are not supported",
        ));
    }
    Ok(())
}

#[tonic::async_trait]
impl ComputeDriver for Driver {
    async fn get_capabilities(
        &self,
        request: Request<GetCapabilitiesRequest>,
    ) -> Result<Response<GetCapabilitiesResponse>, Status> {
        let mut response = ComputeDriver::get_capabilities(&self.0, request).await?;
        let capabilities = response.get_mut();
        capabilities.driver_name = "kube-vm".into();
        capabilities.driver_version = env!("CARGO_PKG_VERSION").into();
        if let Some(extension) = &mut capabilities.extension {
            extension.implementation_name = "thebsdbox/kube-vm".into();
            extension.implementation_version = env!("CARGO_PKG_VERSION").into();
        }
        Ok(response)
    }

    async fn authenticate_sandbox(
        &self,
        request: Request<AuthenticateSandboxRequest>,
    ) -> Result<Response<AuthenticateSandboxResponse>, Status> {
        ComputeDriver::authenticate_sandbox(&self.0, request).await
    }

    async fn validate_sandbox_create(
        &self,
        request: Request<ValidateSandboxCreateRequest>,
    ) -> Result<Response<ValidateSandboxCreateResponse>, Status> {
        check_backend(request.get_ref().sandbox.as_ref())?;
        ComputeDriver::validate_sandbox_create(&self.0, request).await
    }

    async fn get_sandbox(
        &self,
        request: Request<GetSandboxRequest>,
    ) -> Result<Response<GetSandboxResponse>, Status> {
        ComputeDriver::get_sandbox(&self.0, request).await
    }

    async fn list_sandboxes(
        &self,
        request: Request<ListSandboxesRequest>,
    ) -> Result<Response<ListSandboxesResponse>, Status> {
        ComputeDriver::list_sandboxes(&self.0, request).await
    }

    async fn create_sandbox(
        &self,
        request: Request<CreateSandboxRequest>,
    ) -> Result<Response<CreateSandboxResponse>, Status> {
        check_backend(request.get_ref().sandbox.as_ref())?;
        ComputeDriver::create_sandbox(&self.0, request).await
    }

    async fn stop_sandbox(
        &self,
        request: Request<StopSandboxRequest>,
    ) -> Result<Response<StopSandboxResponse>, Status> {
        ComputeDriver::stop_sandbox(&self.0, request).await
    }

    async fn start_sandbox(
        &self,
        request: Request<StartSandboxRequest>,
    ) -> Result<Response<StartSandboxResponse>, Status> {
        if request.get_ref().resume || request.get_ref().restart_if_restore_fails {
            return Err(Status::unimplemented(
                "kube-vm sandbox resume is not supported",
            ));
        }
        if request.get_ref().isolation_backend.is_some() {
            return Err(Status::unimplemented(
                "external isolation backends are not supported",
            ));
        }
        check_backend(request.get_ref().sandbox.as_ref())?;
        ComputeDriver::start_sandbox(&self.0, request).await
    }

    async fn suspend_sandbox(
        &self,
        _request: Request<SuspendSandboxRequest>,
    ) -> Result<Response<SuspendSandboxResponse>, Status> {
        Err(Status::unimplemented(
            "kube-vm does not support retaining live vsock state",
        ))
    }

    async fn delete_sandbox(
        &self,
        request: Request<DeleteSandboxRequest>,
    ) -> Result<Response<DeleteSandboxResponse>, Status> {
        ComputeDriver::delete_sandbox(&self.0, request).await
    }

    type WatchSandboxesStream = <VmDriver as ComputeDriver>::WatchSandboxesStream;

    async fn watch_sandboxes(
        &self,
        request: Request<WatchSandboxesRequest>,
    ) -> Result<Response<Self::WatchSandboxesStream>, Status> {
        ComputeDriver::watch_sandboxes(&self.0, request).await
    }

    async fn ensure_workspace(
        &self,
        request: Request<EnsureWorkspaceRequest>,
    ) -> Result<Response<EnsureWorkspaceResponse>, Status> {
        ComputeDriver::ensure_workspace(&self.0, request).await
    }

    async fn delete_workspace(
        &self,
        request: Request<DeleteWorkspaceRequest>,
    ) -> Result<Response<DeleteWorkspaceResponse>, Status> {
        ComputeDriver::delete_workspace(&self.0, request).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use openshell_core::extension_protocol::{ExtensionFamily, gateway_metadata};
    use openshell_core::proto::compute::v1::compute_driver_client::ComputeDriverClient;
    use openshell_core::proto::compute::v1::compute_driver_server::ComputeDriverServer;
    use openshell_driver_vm::VmDriverConfig;
    use tokio::net::{UnixListener, UnixStream};
    use tonic::transport::{Endpoint, Server};

    #[tokio::test]
    async fn compute_contract_over_authenticated_unix_socket() {
        let root = tempfile::tempdir().unwrap();
        let image = "example.invalid/sandbox:prebuilt".to_string();
        let native = VmDriver::new(VmDriverConfig {
            state_dir: root.path().join("state"),
            grpc_endpoint: "http://127.0.0.1:18081".into(),
            default_image: image.clone(),
            bootstrap_image: image,
            ..VmDriverConfig::default()
        })
        .await
        .unwrap();
        let cleanup = native.clone();
        let path = root.path().join("compute.sock");
        let listener = UnixListener::bind(&path).unwrap();
        let (stop, stopped) = tokio::sync::oneshot::channel();
        let task = tokio::spawn(async move {
            Server::builder()
                .add_service(ComputeDriverServer::new(Driver(native)))
                .serve_with_incoming_shutdown(
                    crate::authenticated_incoming(
                        listener,
                        rustix::process::geteuid().as_raw(),
                        None,
                    ),
                    async {
                        stopped.await.ok();
                    },
                )
                .await
                .unwrap();
        });
        let channel = Endpoint::from_static("http://[::]:50051")
            .connect_with_connector(tower::service_fn(move |_| {
                let path = path.clone();
                async move {
                    UnixStream::connect(path)
                        .await
                        .map(hyper_util::rt::TokioIo::new)
                }
            }))
            .await
            .unwrap();
        let mut client = ComputeDriverClient::new(channel);
        let caps = client
            .get_capabilities(GetCapabilitiesRequest {
                gateway: Some(gateway_metadata(ExtensionFamily::Compute)),
            })
            .await
            .unwrap()
            .into_inner();
        assert_eq!(caps.driver_name, "kube-vm");
        assert!(
            !caps
                .resource_capabilities
                .unwrap()
                .gpu
                .unwrap()
                .default_selection_supported
        );
        assert!(
            !caps
                .extension
                .unwrap()
                .supported_capabilities
                .iter()
                .any(|c| c == "openshell.compute.suspend-resume")
        );
        assert!(
            client
                .list_sandboxes(ListSandboxesRequest {})
                .await
                .unwrap()
                .into_inner()
                .sandboxes
                .is_empty()
        );
        client
            .ensure_workspace(EnsureWorkspaceRequest {
                workspace: "test".into(),
            })
            .await
            .unwrap();
        let error = client
            .suspend_sandbox(SuspendSandboxRequest {
                sandbox: "test".into(),
            })
            .await
            .unwrap_err();
        assert_eq!(error.code(), tonic::Code::Unimplemented);
        let error = client
            .start_sandbox(StartSandboxRequest {
                resume: true,
                ..Default::default()
            })
            .await
            .unwrap_err();
        assert_eq!(error.code(), tonic::Code::Unimplemented);
        let error = client
            .create_sandbox(CreateSandboxRequest { sandbox: None })
            .await
            .unwrap_err();
        assert_eq!(error.code(), tonic::Code::InvalidArgument);
        let error = client
            .create_sandbox(CreateSandboxRequest {
                sandbox: Some(DriverSandbox {
                    id: "11111111-1111-4111-8111-111111111111".into(),
                    spec: Some(DriverSandboxSpec::default()),
                    ..Default::default()
                }),
            })
            .await
            .unwrap_err();
        assert!(error.message().contains("authentication"), "{error}");
        let sandbox = DriverSandbox {
            id: "11111111-1111-4111-8111-111111111111".into(),
            spec: Some(DriverSandboxSpec {
                resource_requirements: Some(ResourceRequirements {
                    gpu: Some(GpuResourceRequirements { count: Some(1) }),
                }),
                ..Default::default()
            }),
            ..Default::default()
        };
        let error = client
            .validate_sandbox_create(ValidateSandboxCreateRequest {
                sandbox: Some(sandbox),
            })
            .await
            .unwrap_err();
        assert!(error.message().to_lowercase().contains("gpu"), "{error}");
        assert!(
            client
                .list_sandboxes(ListSandboxesRequest {})
                .await
                .unwrap()
                .into_inner()
                .sandboxes
                .is_empty()
        );
        stop.send(()).unwrap();
        drop(client);
        task.await.unwrap();
        cleanup.remove_socket_root();
    }
}
