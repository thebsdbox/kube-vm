# Container image bundling kube-vm, kubevmctl and kube-vm-builder.
# Running VMs requires access to /dev/kvm (and /dev/net/tun for TAP networking).
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
# Also prefetch the builder's own dependencies; make build-builder compiles it from the module cache.
RUN go mod download \
	&& cd "$(go list -m -f '{{.Dir}}' github.com/thebsdbox/kube-vm-builder)" \
	&& go mod download
COPY . .
RUN CGO_ENABLED=0 make build build-builder LDFLAGS="-s -w" OUTDIR=/out

FROM debian:trixie-slim
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates e2fsprogs iproute2 \
	&& rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/kube-vm"]
