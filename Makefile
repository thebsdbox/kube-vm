GO ?= go
BIN ?= kube-vm
CLIENT ?= kube-vmctl
BUILDER ?= kube-vm-builder
# Unset uses shared config, then /run/kube-vm-builder/builder.sock.
BUILDER_SOCKET ?=
OUTDIR ?= bin
LDFLAGS ?=
DOCKER_TAG ?=
DOCKERFILE ?= 
DISK_DIR ?= disks
DISK_IMG ?= kube-vm-disk.img
DISK_SIZE ?= 2500M
NO_CACHE ?= false

.PHONY: all build build-vm build-client build-builder clean demo exit-demo build-disk

all: build

build: build-vm build-client

build-vm:
	$(GO) build -ldflags "$(LDFLAGS)" -o $(OUTDIR)/$(BIN) ./cmd/kube-vm
	sudo chown root:root $(OUTDIR)/$(BIN)
	sudo chmod u+s $(OUTDIR)/$(BIN)

build-client:
	$(GO) build -ldflags "$(LDFLAGS)" -o $(OUTDIR)/$(CLIENT) ./cmd/kubevmctl

build-builder:
	cd kube-vm-builder && $(GO) build -ldflags "$(LDFLAGS)" -o ../$(OUTDIR)/$(BUILDER) ./cmd/kube-vm-builder

clean:
	rm -f $(OUTDIR)/$(BIN) $(OUTDIR)/$(CLIENT) $(OUTDIR)/$(BUILDER)

demo: build build-builder
	screen -c ./kube-vm-screen.rc

exit-demo:
	screen -XS kube-vm-test quit

build-disk: build-client
	@if [ -z "$(DOCKER_TAG)" ]; then \
		echo "DOCKER_TAG is required (example: make build-disk DOCKER_TAG=my-image)"; \
		exit 1; \
	fi
	@if [ -n "$(MOUNT_DIR)" ]; then \
		echo "MOUNT_DIR is no longer supported; kube-vm-builder owns its mount workspace"; \
		exit 1; \
	fi
	$(OUTDIR)/$(CLIENT) $(if $(BUILDER_SOCKET),--builder-socket "$(BUILDER_SOCKET)") build-disk \
		--tag "$(DOCKER_TAG)" --disk-dir "$(DISK_DIR)" \
		--disk-image "$(DISK_IMG)" --disk-size "$(DISK_SIZE)" \
		$(if $(DOCKERFILE),--dockerfile "$(DOCKERFILE)") \
		--no-cache=$(NO_CACHE)