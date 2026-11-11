package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestImageDirectoryResolution(t *testing.T) {
	for _, tc := range []struct {
		name, data, primary, legacy string
	}{
		{"standalone", `{}`, DefaultImageDir, ""},
		{"old managed", `{"layout":{"data_dir":"/var/lib/kube-vm"},"kube_vm":{"image_dir":"/var/lib/kube-vm/images"}}`, DefaultImageDir, "/var/lib/kube-vm/images"},
		{"relocated managed", `{"layout":{"data_dir":"/srv/kube-vm"},"kube_vm":{"image_dir":"/srv/kube-vm/images"}}`, "/srv/kube-vm/base-disks", "/srv/kube-vm/images"},
		{"custom", `{"layout":{"data_dir":"/var/lib/kube-vm"},"kube_vm":{"image_dir":"/srv/custom"}}`, "/srv/custom", ""},
		{"unmanaged images", `{"kube_vm":{"image_dir":"/var/lib/kube-vm/images"}}`, "/var/lib/kube-vm/images", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c Config
			if err := json.Unmarshal([]byte(tc.data), &c); err != nil {
				t.Fatal(err)
			}
			primary, legacy := c.ImageDirectories()
			if primary != tc.primary || legacy != tc.legacy {
				t.Fatalf("directories: %q %q", primary, legacy)
			}
			if got := *c.BuilderFlags()["image-dir"].(*string); got != tc.primary {
				t.Fatalf("builder output: %s", got)
			}
			if c.KubeVM.ImageDir != nil && *c.VMFlags()["image-dir"].(*string) != tc.primary {
				t.Fatal("VM and builder disagree")
			}
		})
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	base, _ := os.Getwd()
	for {
		if _, err := Load(filepath.Join(base, ".missing-config-test"), false, false); err == nil {
			break
		}
		if filepath.Dir(base) == base {
			t.Fatal("no secure test directory")
		}
		base = filepath.Dir(base)
	}
	dir, err := os.MkdirTemp(base, ".config-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadStrictAndOptional(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "config.json")
	if _, err := Load(path, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, true, false); err == nil {
		t.Fatal("explicit missing accepted")
	}
	for _, data := range []string{
		`null`, `[]`, ``, `{"builder":{"unknown":"secret-value"}}`,
		`{"kube_vm":{"web_port":"secret-value"}}`, `{} {}`, `{} trailing`,
		`{"kube_vm":{"memory_key_dir":false}}`,
		strings.Repeat(" ", MaxBytes+1),
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path, true, false)
		if err == nil || strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("unsafe parse result: %v", err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"kube_vm":{"server":false,"web_port":0,"web_token":""},"builder":{"enabled":false,"http":""}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KubeVM.Server == nil || *cfg.KubeVM.Server || cfg.KubeVM.WebPort == nil || *cfg.KubeVM.WebPort != 0 || cfg.KubeVM.WebToken == nil || *cfg.KubeVM.WebToken != "" || cfg.Builder.HTTP == nil {
		t.Fatal("lost explicit zero fields")
	}
}

func TestMemoryKeyDirectoryConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, data, want string
		present          bool
	}{
		{"absent", `{}`, "", false},
		{"null", `{"kube_vm":{"memory_key_dir":null}}`, "", false},
		{"empty", `{"kube_vm":{"memory_key_dir":""}}`, "", true},
		{"custom", `{"kube_vm":{"memory_key_dir":"/srv/private/memory-keys"}}`, "/srv/private/memory-keys", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "config.json")
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path, true, false)
			if err != nil {
				t.Fatal(err)
			}
			pointer := cfg.KubeVM.MemoryKeyDir
			if (pointer != nil) != tc.present || pointer != nil && *pointer != tc.want {
				t.Fatal("memory key directory presence/value lost")
			}
			data, err := json.Marshal(cfg.KubeVM)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, present := fields["memory_key_dir"]; present != tc.present {
				t.Fatal("memory_key_dir omitempty semantics changed")
			}
			for _, values := range []map[string]any{cfg.KubeVM.Flags(), cfg.VMFlags()} {
				if value, ok := values["memory-key-dir"].(*string); !ok || value != pointer {
					t.Fatal("memory key directory flag mapping lost")
				}
				for _, explicit := range []bool{false, true} {
					got := make(map[string]string)
					if err := Apply(func(name string) bool { return explicit && name == "memory-key-dir" }, func(name, value string) error {
						got[name] = value
						return nil
					}, values); err != nil {
						t.Fatal(err)
					}
					value, applied := got["memory-key-dir"]
					if applied != (tc.present && !explicit) || applied && value != tc.want {
						t.Fatalf("memory key directory precedence: %v", got)
					}
				}
			}
		})
	}
}

func TestProtectedFileAndParents(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0644, 0660, 0400} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path, true, false); err == nil {
			t.Fatalf("accepted %o", mode)
		}
	}
	os.Chmod(path, 0600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(link, true, false); err == nil {
		t.Fatal("accepted symlink file")
	}
	parentLink := filepath.Join(dir, "parent")
	if err := os.Symlink(dir, parentLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(parentLink, "config.json"), true, false); err == nil {
		t.Fatal("accepted symlink directory")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(fifo, true, false); err == nil {
		t.Fatal("accepted FIFO")
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := Load(path, true, false); err == nil {
		t.Fatal("accepted writable ancestor")
	}
}

func TestApplyAndProxyEnablement(t *testing.T) {
	s, zero, no := "", 0, false
	got := map[string]string{}
	if err := Apply(func(name string) bool { return name == "explicit" }, func(k, v string) error { got[k] = v; return nil }, map[string]any{
		"empty": &s, "zero": &zero, "false": &no, "explicit": &s, "absent": (*string)(nil),
	}); err != nil {
		t.Fatal(err)
	}

	if len(got) != 3 || got["zero"] != "0" || got["false"] != "false" {
		t.Fatalf("%v", got)
	}
	socket, yes := "/run/builder.sock", true
	for _, tc := range []struct {
		b    Builder
		want string
	}{
		{Builder{}, ""}, {Builder{Socket: &socket}, socket},
		{Builder{Enabled: &yes}, "/default"}, {Builder{Enabled: &no, Socket: &socket}, ""},
	} {
		if got := tc.b.ProxySocket("/default"); got != tc.want {
			t.Fatalf("%q want %q", got, tc.want)
		}
	}
}

func TestOwnerAndFileTypePolicy(t *testing.T) {
	for _, tc := range []struct {
		mode uint32
		uid  uint32
		want bool
	}{
		{unix.S_IFREG | 0600, uint32(os.Geteuid()), true},
		{unix.S_IFREG | 0600, 0, true},
		{unix.S_IFREG | 0600, ^uint32(0), false},
		{unix.S_IFREG | 0600 | unix.S_ISUID, uint32(os.Geteuid()), false},
		{unix.S_IFLNK | 0600, uint32(os.Geteuid()), false},
		{unix.S_IFIFO | 0600, uint32(os.Geteuid()), false},
	} {
		if got := safeFile(unix.Stat_t{Mode: tc.mode, Uid: tc.uid}); got != tc.want {
			t.Errorf("mode=%o uid=%d safe=%t", tc.mode, tc.uid, got)
		}
	}
}
