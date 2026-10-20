package diskimage

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseEntriesRoundTrip(t *testing.T) {
	requests := []RequestEntry{
		{Path: "/root/.ssh/key", Data: []byte{0, 255, 10}, UID: 1000, GID: 1001},
		{Path: "/root/.ssh", Directory: true},
		{Path: "/empty", Mode: "0o640"},
	}
	raw, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}
	var wire any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{requests, wire} {
		entries, err := ParseEntries(value)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 3 || entries[0].Path != "/root/.ssh" || !entries[0].Directory ||
			entries[0].Mode != 0o700 || entries[1].Mode != 0o600 || entries[2].Mode != 0o640 {
			t.Fatal("defaults or directory ordering incorrect")
		}
		file := entries[1]
		if string(file.Data) != string(requests[0].Data) || file.UID != 1000 || file.GID != 1001 {
			t.Fatal("file data or ownership changed")
		}
	}
}

func TestParseEntriesRejectsInvalidRequestsWithoutContents(t *testing.T) {
	for _, input := range []string{
		`{}`, `"sensitive-invalid-payload"`, `[null]`,
		`[{"path":"/a","data":"sensitive-invalid-base64"}]`,
		`[{"path":"/a","unknown":"sensitive"}]`,
		`[{"path":"/a","mode":600}]`,
		`[{"path":"/a","mode":"4755"}]`,
		`[{"path":"/a","uid":-1}]`,
		`[{"path":"/a","gid":4294967296}]`,
		`[{"path":"/a","uid":1.5}]`,
		`[{"path":"/a","directory":"true"}]`,
		`[{"path":"/a","directory":true,"data":"c2Vuc2l0aXZl"}]`,
		`[{"path":"/a/../sensitive"}]`,
		`[{"path":"/a"},{"path":"/a"}]`,
	} {
		t.Run(input, func(t *testing.T) {
			var value any
			if err := json.Unmarshal([]byte(input), &value); err != nil {
				t.Fatal(err)
			}
			_, err := ParseEntries(value)
			if err == nil {
				t.Fatal("invalid provisioning accepted")
			}
			if strings.Contains(err.Error(), "sensitive") {
				t.Fatal("request content included in error")
			}
		})
	}
	for _, value := range []any{nil, []RequestEntry{}} {
		if entries, err := ParseEntries(value); err != nil || len(entries) != 0 {
			t.Fatalf("empty request: %v", err)
		}
	}
}

func TestParseEntriesLimits(t *testing.T) {
	requests := make([]RequestEntry, MaxProvisionEntries+1)
	if _, err := ParseEntries(requests); err == nil {
		t.Fatal("entry count not limited")
	}
	if _, err := ParseEntries([]RequestEntry{{Path: "/large", Data: make([]byte, MaxProvisionBytes+1)}}); err == nil {
		t.Fatal("file contents not limited")
	}
}
