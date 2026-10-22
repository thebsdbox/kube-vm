package diskimage

import (
	"os"
	"path/filepath"
	"testing"

	"kube-vm/pkg/imageauth"
)

func TestSignaturePolicyAppliesToProvisionAndSSH(t *testing.T) {
	base := sshBase(t, "/root", "root:x:0:0:root:/root:/bin/sh\n")
	dir := t.TempDir()
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	if err := imageauth.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBEVM_REQUIRE_IMAGE_SIGNATURES", "true")
	t.Setenv("KUBEVM_TRUSTED_IMAGE_KEYS", public)
	key := sshTestKey(t)
	for _, ssh := range []bool{false, true} {
		overlay := filepath.Join(t.TempDir(), "overlay")
		var err error
		if ssh {
			_, err = ProvisionWithSSH(base, overlay, nil, SSHAccess{User: "root"}, key)
		} else {
			err = Provision(base, overlay, []Entry{{Path: "/new-file", Mode: 0600}})
		}
		if err == nil {
			t.Fatal("unsigned provisioning accepted")
		}
		if _, err := os.Stat(overlay); !os.IsNotExist(err) {
			t.Fatal("failed provisioning left overlay")
		}
	}
	if err := imageauth.Sign(base, private); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay")
	if err := Provision(base, overlay, []Entry{{Path: "/new-file", Data: []byte("data"), Mode: 0600}}); err != nil {
		t.Fatal(err)
	}
	sshOverlay := filepath.Join(t.TempDir(), "ssh-overlay")
	if _, err := ProvisionWithSSH(base, sshOverlay, nil, SSHAccess{User: "root"}, key); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(base, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte("tamper"), 8<<20)
	f.Close()
	for _, ssh := range []bool{false, true} {
		overlay := filepath.Join(t.TempDir(), "overlay")
		var err error
		if ssh {
			_, err = ProvisionWithSSH(base, overlay, nil, SSHAccess{User: "root"}, key)
		} else {
			err = Provision(base, overlay, []Entry{{Path: "/new", Mode: 0600}})
		}
		if err == nil {
			t.Fatal("tampered provisioning accepted")
		}
	}
}
