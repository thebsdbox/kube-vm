module kube-vm

go 1.26.0

require (
	github.com/cavaliergopher/cpio v1.0.1
	github.com/diskfs/go-diskfs v1.9.4
	github.com/google/go-cmp v0.7.0
	github.com/guptarohit/asciigraph v0.10.0
	github.com/spf13/cobra v1.10.2
	golang.org/x/crypto v0.23.0
	golang.org/x/sys v0.48.0
	golang.org/x/term v0.20.0
	kube-vm-builder v0.0.0
)

require (
	github.com/google/uuid v1.6.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
)

replace kube-vm-builder => ./kube-vm-builder
