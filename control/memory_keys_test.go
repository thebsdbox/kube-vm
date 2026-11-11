package control

import (
	"encoding/json"
	"strings"
	"testing"

	"kube-vm/pkg/memorycrypt"
)

func TestMemoryKeysStatusWithoutVMHandler(t *testing.T) {
	previous := memorycrypt.Default
	memorycrypt.Default = &memorycrypt.Manager{}
	t.Cleanup(func() { memorycrypt.Default = previous })

	resp := handleRequest(Request{Action: "memory-keys", Payload: map[string]any{"operation": "status"}}, nil)
	if !resp.OK || resp.MemoryKeys == nil {
		t.Fatalf("status response: %+v", resp)
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"memory_keys":`) || !strings.Contains(string(data), `"configured":false`) {
		t.Fatalf("missing memory-key status: %s", data)
	}
}

func TestMemoryKeysRejectUnsupportedOperations(t *testing.T) {
	for _, operation := range []any{nil, true, "", "list", "export", "delete", "disable", "secret-operation"} {
		resp := handleRequest(Request{Action: "memory-keys", Payload: map[string]any{"operation": operation, "key": "never-echo-secret"}}, nil)
		if resp.OK || resp.MemoryKeys != nil || resp.Error == "" {
			t.Fatalf("operation %v accepted: %+v", operation, resp)
		}
		data, _ := json.Marshal(resp)
		if strings.Contains(string(data), "never-echo-secret") || strings.Contains(string(data), "secret-operation") {
			t.Fatal("response reflected request secrets")
		}
	}
}
