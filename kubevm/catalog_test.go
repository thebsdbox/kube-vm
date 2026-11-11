package kubevm

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCatalogPromotionPreservesPayloadAndRejectsStaleImport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vms", "saved-configs.json")
	s := &vmServer{configsPath: path}
	payload := map[string]any{"kernel": "new-kernel", "vsock": float64(1024), "vsock-cid": float64(7)}
	saved, err := s.SaveConfig(map[string]any{"id": "legacy", "name": "VM", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := s.PromoteConfig("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if promoted["source"] != "template" || promoted["created_at"] != saved["created_at"] || !reflect.DeepEqual(promoted["payload"], payload) {
		t.Fatalf("promotion changed boot settings or metadata: %#v", promoted)
	}
	imported, err := s.SaveConfig(map[string]any{
		"id": "legacy", "name": "stale browser", "source": "recent", "import_only": true,
		"payload": map[string]any{"kernel": "old-kernel"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(imported, promoted) {
		t.Fatalf("stale import overwrote template: %#v", imported)
	}
	reloaded := &vmServer{configsPath: path}
	if got := reloaded.Configs(); len(got) != 1 || !reflect.DeepEqual(got[0], promoted) {
		t.Fatalf("catalog reload = %#v, want %#v", got, promoted)
	}
	for _, source := range []string{"global", "invalid"} {
		if _, err := s.SaveConfig(map[string]any{"name": "bad", "source": source, "payload": payload}); err == nil {
			t.Errorf("accepted source %q", source)
		}
	}
	if _, err := s.PromoteConfig("missing"); err == nil {
		t.Fatal("promotion of missing ID succeeded")
	}
	if _, err := s.SaveConfig(map[string]any{"id": "global-default", "name": "overwrite", "payload": payload}); err == nil {
		t.Fatal("global default was overwritten")
	}
}

func TestCatalogNormalizesLegacySources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved-configs.json")
	if err := os.WriteFile(path, []byte(`[null,{"id":"old","name":"old","payload":{"kernel":"bzImage"}},{"id":"template","source":" TEMPLATE ","payload":{}}]`), 0600); err != nil {
		t.Fatal(err)
	}
	s := &vmServer{configsPath: path}
	items := s.Configs()
	if len(items) != 2 || items[0]["source"] != "saved" || items[1]["source"] != "template" {
		t.Fatalf("legacy catalog = %#v", items)
	}
}

func TestCatalogRejectsOperationScopedPlaintextOptions(t *testing.T) {
	s := &vmServer{configsPath: filepath.Join(t.TempDir(), "saved-configs.json")}
	for _, value := range []any{true, false, nil, "true"} {
		if _, err := s.SaveConfig(map[string]any{
			"name": "one-shot must not become a template", "source": "template",
			"payload": map[string]any{"snapshot": "snapshot.snap", "no_encryption": value},
		}); err == nil {
			t.Fatalf("saved an operation-scoped no_encryption value: %v", value)
		}
	}
	if _, err := os.Stat(s.configsPath); !os.IsNotExist(err) {
		t.Fatalf("rejected option created a catalog: %v", err)
	}
}

func TestNormalizeCatalogCOWPayload(t *testing.T) {
	payload := map[string]any{"block": "extra.img", "cow_base": "base.img", "cow_overlay": "overlay.img"}
	if err := normalizeCOWPayload(payload); err != nil {
		t.Fatal(err)
	}
	want := []string{"extra.img", "cow:base.img?overlay=overlay.img"}
	if got := asStringSlice(payload, "block"); !reflect.DeepEqual(got, want) {
		t.Fatalf("blocks = %#v, want %#v", got, want)
	}
	if err := normalizeCOWPayload(payload); err != nil {
		t.Fatal(err)
	}
	if got := asStringSlice(payload, "block"); !reflect.DeepEqual(got, want) {
		t.Fatalf("HTTP-normalized payload duplicated disks: %#v", got)
	}
	for _, invalid := range []map[string]any{
		{"cow_base": "base.img"}, {"cow_overlay": "overlay.img"}, {"cow_base": 1},
	} {
		if err := normalizeCOWPayload(invalid); err == nil {
			t.Errorf("accepted invalid CoW fields: %#v", invalid)
		}
	}
}
