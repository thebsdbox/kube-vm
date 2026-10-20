package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"kube-vm/control"
	"kube-vm/pkg/diskimage"
)

var sshAccessPrompter = promptSSHAccessTarget

type startSSHFlags struct {
	enabled    bool
	user, home string
}

func (s *startSSHFlags) register(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.BoolVar(&s.enabled, "ssh-access", false, "authorize this VM's generated SSH key in the guest before boot")
	flags.StringVar(&s.user, "ssh-user", "", "existing guest username for --ssh-access (prompts if no user or home is supplied)")
	flags.StringVar(&s.home, "ssh-home", "", "existing guest account's home directory for --ssh-access")
}

func (s *startSSHFlags) request(snapshot, base string, blocks []string) (*diskimage.SSHAccess, error) {
	if !s.enabled {
		if s.user != "" || s.home != "" {
			return nil, fmt.Errorf("--ssh-user and --ssh-home require --ssh-access")
		}
		return nil, nil
	}
	if snapshot != "" {
		return nil, fmt.Errorf("--ssh-access cannot be combined with --snapshot")
	}
	if strings.TrimSpace(base) == "" && len(blocks) == 0 {
		return nil, fmt.Errorf("--ssh-access requires --base-disk or a fresh --cow-block")
	}
	request := &diskimage.SSHAccess{User: strings.TrimSpace(s.user), Home: strings.TrimSpace(s.home)}
	if request.User == "" && request.Home == "" {
		target, err := sshAccessPrompter()
		if err != nil {
			return nil, err
		}
		target = strings.TrimSpace(target)
		if strings.HasPrefix(target, "/") {
			request.Home = target
		} else {
			request.User = target
		}
	}
	return diskimage.ParseSSHAccess(request)
}

func promptSSHAccessTarget() (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("--ssh-access requires --ssh-user or --ssh-home when no terminal is available")
	}
	defer tty.Close()
	if _, err := fmt.Fprint(tty, "Guest SSH username or absolute home directory: "); err != nil {
		return "", err
	}
	target, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("read guest SSH target: %w", err)
	}
	return strings.TrimSpace(target), nil
}

// Resolve once so the selected address, account, and key refer to the same VM.
func resolveSSHConnection(socket, target string) (string, *control.VMDetails, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", nil, fmt.Errorf("ssh target is required")
	}
	if net.ParseIP(target) != nil {
		return target, nil, nil
	}
	resp, err := dialVM(socket, "examine", map[string]any{"uid": target})
	if err != nil {
		return "", nil, err
	}
	if !resp.OK {
		if resp.Error != "" {
			return "", nil, fmt.Errorf("%s", resp.Error)
		}
		return "", nil, fmt.Errorf("control request failed")
	}
	if resp.VM == nil {
		return "", nil, fmt.Errorf("control request returned no VM details")
	}
	host := strings.TrimSpace(resp.VM.NATGuestIP)
	if host == "" {
		return "", nil, fmt.Errorf("vm %s does not have a guest IP address", target)
	}
	return host, resp.VM, nil
}
