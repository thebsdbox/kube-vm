package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kube-vm-builder/pkg/builder"
	"kube-vm-builder/pkg/client"
	sharedconfig "kube-vm-builder/pkg/config"
	"kube-vm-builder/pkg/imageauth"
	"kube-vm-builder/pkg/protocol"
	"kube-vm-builder/pkg/server"

	"github.com/spf13/cobra"
)

func newRoot() *cobra.Command {
	var socket, configPath string
	root := &cobra.Command{Use: "kube-vm-builder", Short: "Standalone Docker/ext4 image builder and signer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&configPath, "config", sharedconfig.DefaultPath, "protected shared JSON configuration")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		cfg, err := sharedconfig.Load(configPath, cmd.Flags().Changed("config"), cmd.Name() != "serve")
		if err != nil {
			return err
		}
		if cmd.Name() == "serve" {
			if err := sharedconfig.Apply(cmd.Flags().Changed, cmd.Flags().Set, cfg.BuilderFlags()); err != nil {
				return err
			}
			if !cmd.Flags().Changed("token") {
				token := cfg.Builder.Token
				if value, present := os.LookupEnv("KUBEVM_BUILDER_TOKEN"); present {
					token = &value
				}
				if token != nil {
					if err := cmd.Flags().Set("token", *token); err != nil {
						return err
					}
				}
			}
		} else if cfg.Builder.Socket != nil && !cmd.Flags().Changed("builder-socket") {
			socket = *cfg.Builder.Socket
		}
		return nil
	}
	root.PersistentFlags().StringVar(&socket, "builder-socket", protocol.DefaultSocket, "private builder Unix socket")
	root.AddCommand(client.NewBuildCommand(func() string { return socket }), client.NewImageCommand(func() string { return socket }))
	root.AddCommand(newServe())
	local := &cobra.Command{Use: "local-image", Short: "Offline operator signing utilities (no daemon)"}
	var private, public string
	keygen := &cobra.Command{Use: "keygen", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error { return imageauth.Keygen(private, public) }}
	keygen.Flags().StringVar(&private, "private-key", "image.key", "new hex Ed25519 private key path (0600)")
	keygen.Flags().StringVar(&public, "public-key", "image.pub", "new hex Ed25519 public key path")
	var signKey string
	sign := &cobra.Command{Use: "sign IMAGE", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return imageauth.SignContext(cmd.Context(), args[0], signKey)
	}}
	sign.Flags().StringVar(&signKey, "key", "image.key", "operator private key path")
	var verifyKey string
	verify := &cobra.Command{Use: "verify IMAGE", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error { return imageauth.Verify(args[0], verifyKey) }}
	verify.Flags().StringVar(&verifyKey, "public-key", "image.pub", "independently trusted public key path")
	local.AddCommand(keygen, sign, verify)
	root.AddCommand(local)
	return root
}

func newServe() *cobra.Command {
	var config server.Config
	var removeStaleSocket bool
	var tlsCert, tlsKey string
	var address, socket, maxSize string
	cmd := &cobra.Command{
		Use: "serve", Short: "Serve the web UI and API (privileged operator operation; never setuid)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tlsConfig, err := sharedconfig.ServerTLS(tlsCert, tlsKey)
			if err != nil {
				return err
			}
			if err := server.ValidateTCP(address, config.Token, tlsConfig != nil); err != nil {
				return err
			}
			config.MaxBytes, err = builder.ParseDiskSize(maxSize)
			if err != nil {
				return err
			}
			service, err := server.New(config)
			if err != nil {
				return err
			}
			defer service.Close()
			if removeStaleSocket {
				if err := server.RemoveStaleSocket(socket); err != nil {
					return err
				}
			}
			unix, err := server.ListenUnix(socket)
			if err != nil {
				return err
			}
			defer unix.Close()
			listeners := []net.Listener{unix}
			if address != "" {
				tcp, err := net.Listen("tcp", address)
				if err != nil {
					return err
				}
				listeners = append(listeners, tcp)
				defer tcp.Close()
			}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			servers := make([]*http.Server, 0, len(listeners))
			done := make(chan error, len(listeners))
			for i, listener := range listeners {
				httpServer := &http.Server{Handler: service.Handler(i > 0), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
				if i > 0 {
					httpServer.TLSConfig = tlsConfig
				}
				servers = append(servers, httpServer)
				go func() {
					if i > 0 && tlsConfig != nil {
						done <- httpServer.ServeTLS(listener, "", "")
					} else {
						done <- httpServer.Serve(listener)
					}
				}()
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Builder socket:", socket)
			if address != "" {
				scheme := "http"
				if tlsConfig != nil {
					scheme = "https"
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Web UI: "+scheme+"://"+address+" (API requires configured bearer token)")
			}
			select {
			case <-ctx.Done():
			case err = <-done:
			}
			cancel()
			stop, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer stopCancel()
			for _, httpServer := range servers {
				if e := httpServer.Shutdown(stop); e != nil {
					_ = httpServer.Close()
					err = errors.Join(err, e)
				}
			}
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&address, "http", "127.0.0.1:9091", "literal IP web listener (non-loopback requires HTTPS); empty disables TCP")
	cmd.Flags().StringVar(&socket, "socket", protocol.DefaultSocket, "0600 Unix socket in an owner-controlled directory")
	cmd.Flags().BoolVar(&removeStaleSocket, "remove-stale-socket", false, "remove a confirmed stale, operator-owned socket before listening (stop the builder service first)")
	cmd.Flags().StringVar(&config.WorkDir, "work-dir", "/var/lib/kube-vm-builder", "absolute daemon-owned 0700 workspace (parent must exist)")
	cmd.Flags().StringVar(&config.ImageDir, "image-dir", sharedconfig.DefaultImageDir, "completed base disks directory (overrides kube_vm.image_dir)")
	cmd.Flags().StringVar(&config.KeyPath, "signing-key", "", "operator-configured private key path; never accepted from API clients")
	cmd.Flags().StringVar(&config.Token, "token", "", "HTTP bearer token (prefer protected config or environment)")
	cmd.Flags().StringVar(&tlsCert, "tls-cert", "", "TLS certificate PEM path (requires --tls-key)")
	cmd.Flags().StringVar(&tlsKey, "tls-key", "", "TLS private key PEM path (requires --tls-cert)")
	cmd.Flags().StringVar(&maxSize, "max-size", "64G", "maximum logical image size (16M to 1T); at most 32 workspace entries")
	return cmd
}

func main() {
	if imageauth.Elevated() {
		fmt.Fprintln(os.Stderr, "kube-vm-builder refuses setuid/setgid execution")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := newRoot().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
