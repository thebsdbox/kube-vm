package config

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"kube-vm-builder/pkg/imageauth"
)

func bootstrapOptions(t *testing.T) BootstrapOptions {
	t.Helper()
	dir := privateDir(t)
	return BootstrapOptions{ConfigPath: filepath.Join(dir, "etc", "config.json"), DataDir: filepath.Join(dir, "data"), RuntimeDir: filepath.Join(dir, "run")}
}

func TestLayoutDirectoryErrorIdentifiesDirectory(t *testing.T) {
	for _, mode := range []os.FileMode{0755, 0777} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			parent := privateDir(t)
			path := filepath.Join(parent, "unsafe")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			_, err := layoutDirectory(path, false)
			if err == nil {
				t.Fatal("expected unsafe permissions to be rejected")
			}
			for _, want := range []string{fmt.Sprintf("%q", path), fmt.Sprintf("owner UID %d", os.Geteuid()), fmt.Sprintf("mode %04o", mode), fmt.Sprintf("current UID %d", os.Geteuid())} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if mode == 0755 && !strings.Contains(err.Error(), "mode 0700") {
				t.Errorf("error does not explain required mode: %v", err)
			}
		})
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBootstrapKeepsExistingReadableBaseDiskDirectory(t *testing.T) {
	o := bootstrapOptions(t)
	if err := os.Mkdir(o.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(o.DataDir, "base-disks")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "existing")
	if err := os.WriteFile(disk, []byte("existing disk"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0755 || string(readBytes(t, disk)) != "existing disk" {
		t.Fatal("existing base disks changed")
	}
}

func TestBootstrapInitAndReset(t *testing.T) {
	o := bootstrapOptions(t)
	if err := Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(o.ConfigPath, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Layout.DataDir != o.DataDir || *cfg.KubeVM.VMDir != filepath.Join(o.DataDir, "vms") || *cfg.KubeVM.ImageDir != filepath.Join(o.DataDir, "base-disks") || *cfg.KubeVM.SnapshotDir != filepath.Join(o.DataDir, "snapshots") || *cfg.Builder.WorkDir != filepath.Join(o.DataDir, "builder") || *cfg.Builder.Socket != filepath.Join(o.RuntimeDir+"-builder", "builder.sock") {
		t.Fatal("generated paths do not match layout")
	}
	for _, token := range []*string{cfg.KubeVM.WebToken, cfg.Builder.Token} {
		b, e := hex.DecodeString(*token)
		if e != nil || len(b) != 32 {
			t.Fatal("invalid token entropy")
		}
	}
	if *cfg.KubeVM.WebToken == *cfg.Builder.Token {
		t.Fatal("shared API tokens")
	}
	keyPath := *cfg.Builder.SigningKey
	private := readBytes(t, keyPath)
	pubPath := filepath.Join(filepath.Dir(keyPath), "image.pub")
	pub, err := hex.DecodeString(strings.TrimSpace(string(readBytes(t, pubPath))))
	if err != nil {
		t.Fatal(err)
	}
	priv, err := hex.DecodeString(strings.TrimSpace(string(private)))
	if err != nil || !ed25519.Verify(pub, []byte("test"), ed25519.Sign(priv, []byte("test"))) {
		t.Fatal("invalid image identity")
	}
	imagePath := filepath.Join(o.DataDir, "base-disks", "signed.img")
	if err := os.WriteFile(imagePath, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := imageauth.Sign(imagePath, keyPath); err != nil {
		t.Fatal(err)
	}
	if err := imageauth.Verify(imagePath, pubPath); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{o.ConfigPath, keyPath, pubPath, *cfg.KubeVM.TLSCert, *cfg.KubeVM.TLSKey} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("unsafe file permissions: %s", p)
		}
	}
	for _, p := range []string{filepath.Dir(o.ConfigPath), filepath.Dir(keyPath), o.DataDir, o.RuntimeDir, *cfg.KubeVM.VMDir, *cfg.KubeVM.ImageDir, *cfg.KubeVM.SnapshotDir, *cfg.Builder.WorkDir, filepath.Dir(*cfg.Builder.Socket)} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0700 {
			t.Fatalf("unsafe directory permissions: %s", p)
		}
	}
	block, _ := pem.Decode(readBytes(t, *cfg.KubeVM.TLSCert))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		if err := cert.VerifyHostname(host); err != nil {
			t.Fatal(err)
		}
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: "localhost"}); err != nil {
		t.Fatal(err)
	}
	configBefore := readBytes(t, o.ConfigPath)
	if err := Bootstrap(o); err == nil {
		t.Fatal("repeated init succeeded")
	}
	if !bytes.Equal(configBefore, readBytes(t, o.ConfigPath)) || !bytes.Equal(private, readBytes(t, keyPath)) {
		t.Fatal("init overwrote existing files")
	}
	o.Reset = true
	if err := Bootstrap(o); err == nil {
		t.Fatal("unconfirmed reset succeeded")
	}
	if !bytes.Equal(configBefore, readBytes(t, o.ConfigPath)) {
		t.Fatal("unconfirmed reset mutated configuration")
	}
	preserved := []string{filepath.Join(*cfg.KubeVM.VMDir, "vm.disk"), filepath.Join(*cfg.KubeVM.SnapshotDir, "saved.state"), filepath.Join(*cfg.KubeVM.ImageDir, "base.img"), filepath.Join(*cfg.Builder.WorkDir, "artifact.img")}
	for _, p := range preserved {
		if err := os.WriteFile(p, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	o.Force = true
	if err := Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	after, err := Load(o.ConfigPath, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if *after.KubeVM.WebToken == *cfg.KubeVM.WebToken || *after.Builder.Token == *cfg.Builder.Token || *after.KubeVM.TLSKey == *cfg.KubeVM.TLSKey {
		t.Fatal("reset failed to renew credentials")
	}
	if !bytes.Equal(private, readBytes(t, keyPath)) {
		t.Fatal("reset rotated signing identity")
	}
	if err := imageauth.Verify(imagePath, pubPath); err != nil {
		t.Fatal("reset invalidated existing image signature:", err)
	}
	for _, p := range preserved {
		if string(readBytes(t, p)) != "preserve" {
			t.Fatal("reset changed data")
		}
	}
	backups, _ := filepath.Glob(o.ConfigPath + ".backup-*")
	if len(backups) != 1 || !bytes.Equal(configBefore, readBytes(t, backups[0])) {
		t.Fatal("configuration backup missing")
	}
	st, _ := os.Stat(backups[0])
	if st.Mode().Perm() != 0600 {
		t.Fatal("backup is not protected")
	}
}

func memoryKeyFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	files := make(map[string][]byte)
	files[filepath.Join(dir, id+".key")] = bytes.Repeat([]byte{0xa5}, 32)
	files[filepath.Join(dir, strings.Repeat("b", 64)+".key")] = bytes.Repeat([]byte{0x5a}, 32)
	files[filepath.Join(dir, "active")] = []byte(id + "\n")
	for path, data := range files {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestBootstrapMemoryKeyDirectory(t *testing.T) {
	for _, name := range []string{"disabled", "enable", "retain", "same", "relocate"} {
		t.Run(name, func(t *testing.T) {
			o := bootstrapOptions(t)
			keyDir := filepath.Join(filepath.Dir(o.DataDir), "custom-memory-keys")
			files := memoryKeyFiles(t, keyDir)
			configured := name == "retain" || name == "same" || name == "relocate"
			if configured {
				o.MemoryKeyDir = keyDir
			}
			if err := Bootstrap(o); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(o.ConfigPath, true, false)
			if err != nil {
				t.Fatal(err)
			}
			if configured {
				if cfg.KubeVM.MemoryKeyDir == nil || *cfg.KubeVM.MemoryKeyDir != keyDir {
					t.Fatal("init lost memory key directory")
				}
			} else if cfg.KubeVM.MemoryKeyDir != nil {
				t.Fatal("init enabled encryption without an explicit choice")
			}
			before := readBytes(t, o.ConfigPath)
			o.Reset, o.Force, o.MemoryKeyDir = true, true, ""
			if name == "enable" || name == "same" {
				o.MemoryKeyDir = keyDir
			} else if name == "relocate" {
				o.MemoryKeyDir = keyDir + "-other"
			}
			err = Bootstrap(o)
			if name == "relocate" {
				if err == nil || !strings.Contains(err.Error(), "cannot change") {
					t.Fatalf("key relocation accepted: %v", err)
				}
				if !bytes.Equal(before, readBytes(t, o.ConfigPath)) {
					t.Fatal("rejected relocation changed configuration")
				}
				if _, err := os.Stat(o.MemoryKeyDir); !os.IsNotExist(err) {
					t.Fatal("rejected relocation created a key directory")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				after, err := Load(o.ConfigPath, true, false)
				if err != nil {
					t.Fatal(err)
				}
				if name == "disabled" {
					if after.KubeVM.MemoryKeyDir != nil {
						t.Fatal("reset enabled encryption without an explicit choice")
					}
				} else if after.KubeVM.MemoryKeyDir == nil || *after.KubeVM.MemoryKeyDir != keyDir {
					t.Fatal("reset lost memory key directory")
				}
			}
			for path, data := range files {
				if !bytes.Equal(data, readBytes(t, path)) {
					t.Fatalf("reset changed memory key material or active marker: %s", path)
				}
			}
		})
	}
}

func TestBootstrapRejectsUnsafeLayouts(t *testing.T) {
	for _, kind := range []string{"symlink", "permissions", "key-exists", "config-symlink", "config-permissions", "signing-symlink", "signing-mismatch", "signing-missing", "signing-permissions", "signing-path", "relocation", "corrupt"} {
		t.Run(kind, func(t *testing.T) {
			o := bootstrapOptions(t)
			dir := filepath.Dir(o.DataDir)
			switch kind {
			case "symlink":
				if err := os.Symlink(dir, o.DataDir); err != nil {
					t.Fatal(err)
				}
			case "permissions":
				if err := os.Mkdir(o.RuntimeDir, 0755); err != nil {
					t.Fatal(err)
				}
			case "key-exists":
				if err := os.MkdirAll(filepath.Join(filepath.Dir(o.ConfigPath), "keys"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.pub"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := Bootstrap(o); err != nil {
					t.Fatal(err)
				}
				o.Reset, o.Force = true, true
				switch kind {
				case "config-symlink":
					if err := os.Rename(o.ConfigPath, o.ConfigPath+".real"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(o.ConfigPath+".real", o.ConfigPath); err != nil {
						t.Fatal(err)
					}
				case "config-permissions":
					os.Chmod(o.ConfigPath, 0644)
				case "signing-symlink":
					key := filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.key")
					if err := os.Rename(key, key+".real"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(key+".real", key); err != nil {
						t.Fatal(err)
					}
				case "signing-mismatch":
					os.WriteFile(filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.pub"), bytes.Repeat([]byte("0"), 64), 0600)
				case "signing-missing":
					os.Remove(filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.key"))
				case "signing-permissions":
					os.Chmod(filepath.Join(filepath.Dir(o.ConfigPath), "keys", "image.key"), 0644)
				case "signing-path":
					cfg, e := Load(o.ConfigPath, true, false)
					if e != nil {
						t.Fatal(e)
					}
					path := filepath.Join(dir, "elsewhere.key")
					cfg.Builder.SigningKey = &path
					data, e := json.Marshal(cfg)
					if e != nil {
						t.Fatal(e)
					}
					if e := os.WriteFile(o.ConfigPath, data, 0600); e != nil {
						t.Fatal(e)
					}
				case "relocation":
					o.DataDir = filepath.Join(dir, "other")
				case "corrupt":
					os.WriteFile(o.ConfigPath, []byte(`{"secret-value":`), 0600)
					o.DataDir, o.RuntimeDir = "", ""
				}
			}
			before, _ := os.ReadFile(o.ConfigPath)
			if err := Bootstrap(o); err == nil || strings.Contains(err.Error(), "secret-value") {
				t.Fatalf("unsafe bootstrap result: %v", err)
			}
			after, _ := os.ReadFile(o.ConfigPath)
			if !bytes.Equal(before, after) {
				t.Fatal("failed operation changed configuration")
			}
			if kind == "key-exists" {
				keyDir := filepath.Join(filepath.Dir(o.ConfigPath), "keys")
				if string(readBytes(t, filepath.Join(keyDir, "image.pub"))) != "keep" {
					t.Fatal("existing key overwritten")
				}
				if _, err := os.Stat(filepath.Join(keyDir, "image.key")); !os.IsNotExist(err) {
					t.Fatal("partial signing identity created")
				}
			}
			if kind == "symlink" || kind == "permissions" {
				if _, err := os.Stat(filepath.Dir(o.ConfigPath)); !os.IsNotExist(err) {
					t.Fatal("preflight mutated layout")
				}
			}
		})
	}
}

func TestBootstrapExplicitRecovery(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		name := "manual"
		if malformed {
			name = "malformed"
		}
		t.Run(name, func(t *testing.T) {
			o := bootstrapOptions(t)
			keyDir := filepath.Join(filepath.Dir(o.DataDir), "custom-memory-keys")
			files := memoryKeyFiles(t, keyDir)
			o.MemoryKeyDir = keyDir
			if err := Bootstrap(o); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(o.ConfigPath, true, false)
			if err != nil {
				t.Fatal(err)
			}
			key := readBytes(t, *cfg.Builder.SigningKey)
			dataFile := filepath.Join(o.DataDir, "snapshots", "keep.state")
			if err := os.WriteFile(dataFile, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg.Layout = nil
			source, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if malformed {
				source = []byte(`{"secret-credential":`)
			}
			if err := os.WriteFile(o.ConfigPath, source, 0600); err != nil {
				t.Fatal(err)
			}
			o.Reset, o.Force = true, true
			o.MemoryKeyDir = ""
			if malformed {
				err := Bootstrap(o)
				if err == nil || !strings.Contains(err.Error(), "--memory-key-dir") || strings.Contains(err.Error(), "secret-credential") {
					t.Fatalf("unsafe malformed recovery result: %v", err)
				}
				if !bytes.Equal(source, readBytes(t, o.ConfigPath)) {
					t.Fatal("rejected recovery changed malformed configuration")
				}
				if backups, err := filepath.Glob(o.ConfigPath + ".backup-*"); err != nil || len(backups) != 0 {
					t.Fatal("rejected recovery created a backup")
				}
				for path, data := range files {
					if !bytes.Equal(data, readBytes(t, path)) {
						t.Fatal("rejected recovery changed memory keys or active marker")
					}
				}
				o.MemoryKeyDir = keyDir
			}
			if err := Bootstrap(o); err != nil {
				t.Fatal(err)
			}
			after, err := Load(o.ConfigPath, true, false)
			if err != nil {
				t.Fatal(err)
			}
			if after.KubeVM.MemoryKeyDir == nil || *after.KubeVM.MemoryKeyDir != keyDir {
				t.Fatal("recovery lost memory encryption policy")
			}
			for path, data := range files {
				if !bytes.Equal(data, readBytes(t, path)) {
					t.Fatal("recovery changed memory keys or active marker")
				}
			}
			if !bytes.Equal(key, readBytes(t, *cfg.Builder.SigningKey)) || string(readBytes(t, dataFile)) != "keep" {
				t.Fatal("recovery replaced signing identity or data")
			}
			backups, _ := filepath.Glob(o.ConfigPath + ".backup-*")
			if len(backups) != 1 || !bytes.Equal(source, readBytes(t, backups[0])) {
				t.Fatal("recovery did not back up exact original")
			}
		})
	}
}

func TestBootstrapRejectsElevatedIdentity(t *testing.T) {
	if os.Getenv("KUBEVM_TEST_ELEVATED_BOOTSTRAP") == "1" {
		if err := syscall.Setregid(0, 1); err != nil {
			os.Exit(2)
		}
		if !Elevated() {
			os.Exit(3)
		}
		err := Bootstrap(BootstrapOptions{ConfigPath: "/does-not-exist/config.json"})
		if err == nil || !strings.Contains(err.Error(), "setuid") {
			os.Exit(4)
		}
		os.Exit(0)
	}
	// Changing identities in a subprocess avoids changing Go runtime threads.
	if os.Geteuid() != 0 {
		t.Skip("identity-mismatch subprocess needs root")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestBootstrapRejectsElevatedIdentity$")
	cmd.Env = append(os.Environ(), "KUBEVM_TEST_ELEVATED_BOOTSTRAP=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("identity test: %v: %s", err, output)
	}
}

func TestBootstrapIdentityPolicy(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		uid, euid, gid, egid int
		elevated             bool
	}{
		{"ordinary-user", 1000, 1000, 1000, 1000, false},
		{"ordinary-sudo-root", 0, 0, 0, 0, false},
		{"setuid-root", 1000, 0, 1000, 1000, true},
		{"setgid", 1000, 1000, 1000, 0, true},
		{"different-real-root", 0, 1000, 0, 0, true},
	} {
		if got := elevatedIdentity(tc.uid, tc.euid, tc.gid, tc.egid); got != tc.elevated {
			t.Errorf("%s: elevated=%t", tc.name, got)
		}
	}
}

func TestCertificateECDSAP256(t *testing.T) {
	certPEM, keyPEM, err := certificate()
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal("invalid TLS key pair:", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if cert.PublicKeyAlgorithm != x509.ECDSA || cert.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		t.Fatalf("unexpected TLS algorithms: %v, %v", cert.PublicKeyAlgorithm, cert.SignatureAlgorithm)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Fatal("TLS certificate must use ECDSA P-256")
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "PRIVATE KEY" {
		t.Fatal("TLS private key must use PKCS#8 PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	priv, ok := key.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() || !pub.Equal(&priv.PublicKey) {
		t.Fatal("PKCS#8 key does not match P-256 certificate")
	}
	// Go's TLS client does not expose signature scheme configuration.
	hello := &tls.ClientHelloInfo{
		ServerName:        "localhost",
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedVersions: []uint16{tls.VersionTLS12},
		CipherSuites:      []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		SupportedCurves:   []tls.CurveID{tls.CurveP256},
		SupportedPoints:   []uint8{0},
	}
	if err := hello.SupportsCertificate(&pair); err != nil {
		t.Fatal("ECDSA-only client cannot use generated certificate:", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			serverConn, clientConn := net.Pipe()
			defer serverConn.Close()
			defer clientConn.Close()
			deadline := time.Now().Add(5 * time.Second)
			if err := serverConn.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if err := clientConn.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			server := tls.Server(serverConn, &tls.Config{
				Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12,
			})
			client := tls.Client(clientConn, &tls.Config{
				RootCAs: pool, ServerName: "localhost", MinVersion: version, MaxVersion: version,
				CurvePreferences: []tls.CurveID{tls.CurveP256},
				CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
			})
			done := make(chan error, 1)
			go func() { done <- server.Handshake() }()
			clientErr := client.Handshake()
			serverErr := <-done
			if clientErr != nil || serverErr != nil {
				t.Fatalf("TLS handshake: client=%v, server=%v", clientErr, serverErr)
			}
		})
	}
}

func TestServerTLS(t *testing.T) {
	o := bootstrapOptions(t)
	if err := Bootstrap(o); err != nil {
		t.Fatal(err)
	}
	cfg, _ := Load(o.ConfigPath, true, false)
	serverTLS, err := ServerTLS(*cfg.KubeVM.TLSCert, *cfg.KubeVM.TLSKey)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+*cfg.KubeVM.WebToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, "ok")
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	defer func() { srv.Close(); <-done }()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(readBytes(t, *cfg.KubeVM.TLSCert))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	defer client.CloseIdleConnections()
	for _, authorized := range []bool{false, true} {
		req, _ := http.NewRequest("GET", "https://"+listener.Addr().String(), nil)
		if authorized {
			req.Header.Set("Authorization", "Bearer "+*cfg.KubeVM.WebToken)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := http.StatusUnauthorized
		if authorized {
			want = http.StatusOK
		}
		if resp.StatusCode != want {
			t.Fatal("TLS authentication failed")
		}
	}
	for _, pair := range [][2]string{{*cfg.KubeVM.TLSCert, ""}, {"", *cfg.KubeVM.TLSKey}, {*cfg.KubeVM.TLSCert, *cfg.Builder.SigningKey}} {
		if _, err := ServerTLS(pair[0], pair[1]); err == nil {
			t.Fatal("invalid certificate pair accepted")
		}
		_, otherKey, err := certificate()
		if err != nil {
			t.Fatal(err)
		}
		otherKeyPath := filepath.Join(filepath.Dir(o.ConfigPath), "other.key")
		if err := os.WriteFile(otherKeyPath, otherKey, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ServerTLS(*cfg.KubeVM.TLSCert, otherKeyPath); err == nil {
			t.Fatal("mismatched valid certificate/key accepted")
		}
	}
	if tc, err := ServerTLS("", ""); tc != nil || err != nil {
		t.Fatal("legacy HTTP disabled")
	}
}
