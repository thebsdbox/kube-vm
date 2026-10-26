package client

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"kube-vm-builder/pkg/protocol"
)

func matchingIdentity() error {
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return fmt.Errorf("builder commands refuse setuid/setgid execution; use a non-setuid client")
	}
	return nil
}

func NewBuildCommand(socket func() string) *cobra.Command {
	var request protocol.Request
	var dockerfile, directory, mount string
	cmd := &cobra.Command{
		Use:   "build-disk --tag IMAGE",
		Short: "Ask kube-vm-builder to build an ext4 disk and download it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := matchingIdentity(); err != nil {
				return err
			}
			if cmd.Flags().Changed("mount-dir") {
				return fmt.Errorf("--mount-dir is no longer supported: the builder owns its private mount workspace")
			}
			if !protocol.ValidName(request.Name) {
				return fmt.Errorf("invalid --disk-image name")
			}
			if request.Tag == "" {
				return fmt.Errorf("--tag is required")
			}
			request.Action = "build"
			request.Dockerfile = ""
			if dockerfile != "" {
				var reader io.Reader = cmd.InOrStdin()
				if dockerfile != "-" {
					f, err := os.Open(dockerfile)
					if err != nil {
						return err
					}
					defer f.Close()
					reader = f
				}
				b, err := io.ReadAll(io.LimitReader(reader, protocol.MaxRequestBytes+1))
				if err != nil {
					return err
				}
				if len(b) > protocol.MaxRequestBytes {
					return fmt.Errorf("Dockerfile exceeds request size limit")
				}
				request.Dockerfile = string(b)
			}
			c := New(socket())
			defer c.Close()
			result, err := c.Operate(cmd.Context(), request, cmd.OutOrStdout())
			if err != nil {
				return err
			}
			if result.Name != request.Name {
				return fmt.Errorf("builder returned unexpected artifact name")
			}
			suffixes := []string{""}
			if result.Signed {
				suffixes = append(suffixes, ".manifest", ".sig")
			}
			for _, suffix := range suffixes {
				if err := c.Download(cmd.Context(), result.Name+suffix, directory); err != nil {
					return err
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Downloaded "+filepath.Join(directory, result.Name))
			return nil
		},
	}
	cmd.Flags().StringVarP(&request.Tag, "tag", "t", "", "Docker image tag available on the builder daemon")
	cmd.Flags().StringVarP(&dockerfile, "dockerfile", "f", "", "client Dockerfile path, or - for stdin; only its contents are sent (no COPY context)")
	cmd.Flags().BoolVar(&request.NoCache, "no-cache", false, "build the Dockerfile without using the Docker layer cache")
	cmd.Flags().StringVar(&directory, "disk-dir", "disks", "client-local download directory (not sent to daemon)")
	cmd.Flags().StringVar(&request.Name, "disk-image", "kube-vm-disk.img", "artifact filename (no paths)")
	cmd.Flags().StringVar(&request.Size, "disk-size", "2500M", "ext4 disk size, subject to daemon size cap")
	cmd.Flags().StringVar(&mount, "mount-dir", "", "unsupported legacy flag: daemon owns mounts")
	cmd.Flags().BoolVar(&request.Sign, "sign", false, "sign image with operator-configured daemon key")
	return cmd
}

// NewImageCommand never accepts private key material or server filesystem paths.
func NewImageCommand(socket func() string) *cobra.Command {
	image := &cobra.Command{Use: "image", Short: "Manage signing through kube-vm-builder"}
	sign := &cobra.Command{Use: "sign ARTIFACT", Short: "Sign an artifact built in this server session", Args: cobra.ExactArgs(1)}
	sign.RunE = func(cmd *cobra.Command, args []string) error {
		if err := matchingIdentity(); err != nil {
			return err
		}
		if !protocol.ValidName(args[0]) {
			return fmt.Errorf("invalid artifact name")
		}
		c := New(socket())
		defer c.Close()
		result, err := c.Operate(cmd.Context(), protocol.Request{Action: "sign", Name: args[0]}, cmd.OutOrStdout())
		if err == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "Signed "+result.Name+" (sidecars remain on builder; use image download)")
		}
		return err
	}
	keygen := &cobra.Command{Use: "keygen", Short: "Generate the operator-configured daemon key once; print public key only", Args: cobra.NoArgs}
	keygen.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := matchingIdentity(); err != nil {
			return err
		}
		c := New(socket())
		defer c.Close()
		result, err := c.Operate(cmd.Context(), protocol.Request{Action: "keygen"}, cmd.OutOrStdout())
		if err == nil {
			fmt.Fprintln(cmd.OutOrStdout(), result.PublicKey)
		}
		return err
	}
	var directory string
	download := &cobra.Command{Use: "download ARTIFACT", Short: "Download a builder-owned artifact or its .manifest/.sig sidecar", Args: cobra.ExactArgs(1)}
	download.Flags().StringVar(&directory, "disk-dir", "disks", "client-local destination directory")
	download.RunE = func(cmd *cobra.Command, args []string) error {
		if err := matchingIdentity(); err != nil {
			return err
		}
		c := New(socket())
		defer c.Close()
		return c.Download(cmd.Context(), args[0], directory)
	}
	image.AddCommand(sign, keygen, download)
	return image
}
