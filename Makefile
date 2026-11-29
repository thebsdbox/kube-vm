GO ?= go
BIN ?= kube-vm
CLIENT ?= kubevmctl
BUILDER ?= kube-vm-builder
BUILDER_MODULE ?= github.com/thebsdbox/kube-vm-builder
# Defaults to the version pinned in go.mod so the daemon matches the client/protocol kube-vm uses.
BUILDER_VERSION ?= $(shell $(GO) list -m -f '{{.Version}}' $(BUILDER_MODULE))
# Unset uses shared config, then /run/kube-vm-builder/builder.sock.
BUILDER_SOCKET ?=
OUTDIR ?= bin
PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
DESTDIR ?=
INSTALL ?= install
CONFIG ?= /etc/kube-vm/config.json
LDFLAGS ?=
DOCKER_TAG ?=
DOCKERFILE ?= 
DISK_DIR ?= disks
DISK_IMG ?= kube-vm-disk.img
DISK_SIZE ?= 2500M
NO_CACHE ?= false

.PHONY: all build build-vm build-client build-builder install clean demo exit-demo build-disk

all: build

build: build-vm build-client

build-vm:
	$(GO) build -ldflags "$(LDFLAGS)" -o "$(OUTDIR)/$(BIN)" ./cmd/kube-vm

build-client:
	$(GO) build -ldflags "$(LDFLAGS)" -o "$(OUTDIR)/$(CLIENT)" ./cmd/kubevmctl

build-builder:
	@test -n "$(BUILDER_VERSION)" || { echo "cannot determine $(BUILDER_MODULE) version from go.mod; set BUILDER_VERSION" >&2; exit 1; }
	GOBIN="$(abspath $(OUTDIR))" $(GO) install -ldflags "$(LDFLAGS)" $(BUILDER_MODULE)/cmd/kube-vm-builder@$(BUILDER_VERSION)
	@test "$(BUILDER)" = kube-vm-builder || mv -f "$(OUTDIR)/kube-vm-builder" "$(OUTDIR)/$(BUILDER)"

install:
	$(INSTALL) -d "$(DESTDIR)$(BINDIR)"
	$(INSTALL) -m 0755 "$(OUTDIR)/$(BIN)" "$(DESTDIR)$(BINDIR)/$(BIN)"
	$(INSTALL) -m 0755 "$(OUTDIR)/$(CLIENT)" "$(DESTDIR)$(BINDIR)/$(CLIENT)"
	$(INSTALL) -m 0755 "$(OUTDIR)/$(BUILDER)" "$(DESTDIR)$(BINDIR)/$(BUILDER)"

clean:
	rm -f $(OUTDIR)/$(BIN) $(OUTDIR)/$(CLIENT) $(OUTDIR)/$(BUILDER)

demo:
	@test -z "$(DESTDIR)" || { echo "demo cannot run from a staging DESTDIR; use the installed BINDIR" >&2; exit 1; }
	@test -x "$(BINDIR)/$(BIN)" && test -x "$(BINDIR)/$(BUILDER)" || { echo "demo requires installed binaries in $(BINDIR); run make install first" >&2; exit 1; }
	KUBE_VM_DEMO_VM="$(abspath $(BINDIR))/$(BIN)" \
		KUBE_VM_DEMO_BUILDER="$(abspath $(BINDIR))/$(BUILDER)" \
		KUBE_VM_DEMO_CONFIG="$(abspath $(CONFIG))" \
		screen -c "$(CURDIR)/kube-vm-screen.rc"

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