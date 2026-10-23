package kubevm

import (
	"fmt"
	"os"
	"path/filepath"

	"kube-vm/pkg/imageauth"
	"kube-vm/vmconfig"
	"kube-vm/webui"
)

func (s *vmServer) imagePolicy() (webui.ImagePolicy, error) {
	p, err := imageauth.PolicyFromEnv()
	return webui.ImagePolicy{
		Required: p.Required, TrustedKeys: len(p.TrustedKeys),
		MaxBytes: p.MaxBytes, AllowSnapshots: p.AllowSnapshots,
	}, err
}

func (s *vmServer) verifyBaseDisk(disk string) (webui.ImageVerification, error) {
	var result webui.ImageVerification
	if !s.imageVerifyMu.TryLock() {
		return result, webui.ErrImageVerificationBusy
	}
	defer s.imageVerifyMu.Unlock()
	known := false
	for _, candidate := range s.listBaseDisks() {
		if candidate == disk {
			known = true
			break
		}
	}
	if !known {
		return result, fmt.Errorf("unknown base disk")
	}
	resolved, err := vmconfig.ResolveBaseDisk(disk)
	if err != nil {
		return result, err
	}
	p, err := imageauth.VerificationPolicyFromEnv(nil)
	if err != nil {
		return result, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return result, err
	}
	defer root.Close()
	f, digest, verified, err := imageauth.OpenLocal(root, filepath.Base(resolved), p)
	if err != nil {
		return result, err
	}
	st, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return result, statErr
	}
	if closeErr != nil {
		return result, closeErr
	}
	return webui.ImageVerification{Verified: verified, SHA256: fmt.Sprintf("%x", digest), Length: st.Size()}, nil
}
