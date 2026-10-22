package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"kube-vm/pkg/imageauth"
)

func newImageCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "image", Short: "Sign and verify complete disk images"}
	keygen := &cobra.Command{
		Use: "keygen <private-key> <public-key>", Args: cobra.ExactArgs(2),
		Short: "Create Ed25519 hex keys (private 0600, refuses overwrite)",
		RunE:  func(cmd *cobra.Command, args []string) error { return imageauth.Keygen(args[0], args[1]) },
	}
	var key string
	sign := &cobra.Command{
		Use: "sign <image> --signing-key <private-key>", Args: cobra.ExactArgs(1),
		Short: "Sign a clean, unmounted image; refuses existing sidecars",
		RunE: func(cmd *cobra.Command, args []string) error {
			if key == "" {
				return fmt.Errorf("--signing-key is required")
			}
			return imageauth.Sign(args[0], key)
		},
	}
	sign.Flags().StringVar(&key, "signing-key", "", "Ed25519 private hex key")
	var publicKeys []string
	verify := &cobra.Command{
		Use: "verify <image> --trusted-key <public-key>", Args: cobra.ExactArgs(1),
		Short: "Verify with explicit independent public keys or operator environment",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := imageauth.VerificationPolicyFromEnv(publicKeys)
			if err != nil {
				return err
			}
			f, digest, _, err := imageauth.Open(args[0], p)
			if err != nil {
				return err
			}
			defer f.Close()
			fmt.Fprintf(cmd.OutOrStdout(), "verified sha256=%x\n", digest)
			return nil
		},
	}
	verify.Flags().StringArrayVar(&publicKeys, "trusted-key", nil, "independently trusted Ed25519 public hex key (repeatable)")
	cmd.AddCommand(keygen, sign, verify)
	return cmd
}
