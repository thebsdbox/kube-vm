package webui

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestParseStartRequestSSHAccess(t *testing.T) {
	for _, access := range []string{`{"user":"root"}`, `{"home":"/home/guest"}`, `{"user":"guest","home":"/home/guest"}`} {
		for _, form := range []bool{false, true} {
			body := `{"uid":"test","base_disk":"/base.img","ssh_access":` + access + `,"provision":[{"path":"/etc/app"}]}`
			contentType := "application/json"
			if form {
				body = url.Values{"uid": {"test"}, "base_disk": {"/base.img"}, "ssh_access": {access}, "provision": {`[{"path":"/etc/app"}]`}}.Encode()
				contentType = "application/x-www-form-urlencoded"
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			uid, payload, err := parseStartRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal([]byte(access), &want); err != nil {
				t.Fatal(err)
			}
			if uid != "test" || !reflect.DeepEqual(payload["ssh_access"], want) || payload["provision"] == nil {
				t.Fatalf("unexpected payload (%s): uid=%q payload=%#v", contentType, uid, payload)
			}
		}
	}
}

func TestParseStartRequestPlaintextSnapshotOption(t *testing.T) {
	for _, contentType := range []string{"application/json", "application/x-www-form-urlencoded"} {
		for _, value := range []string{"true", "false", "on", "1", "null", "\"true\""} {
			body := `{"snapshot":"snapshot.snap","no_encryption":` + value + `}`
			if contentType != "application/json" {
				body = url.Values{"snapshot": {"snapshot.snap"}, "no_encryption": {value}}.Encode()
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(body))
			r.Header.Set("Content-Type", contentType)
			_, payload, err := parseStartRequest(r)
			if value == "true" || value == "false" {
				if err != nil || payload["no_encryption"] != (value == "true") {
					t.Fatalf("%s value=%s not parsed as boolean: %v", contentType, value, err)
				}
			} else if err == nil {
				t.Fatalf("%s accepted invalid no_encryption=%s", contentType, value)
			}
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start?no_encryption=false", strings.NewReader("snapshot=snapshot.snap&no_encryption=true"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, _, err := parseStartRequest(r); err == nil {
		t.Fatal("duplicate plaintext authorization was accepted")
	}
}

func TestParseStartRequestNestedVirtualizationOption(t *testing.T) {
	for _, value := range []string{"true", "false", "on"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(url.Values{"nested_virtualization": {value}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_, payload, err := parseStartRequest(req)
		want := value != "false"
		if err != nil || payload["nested_virtualization"] != want {
			t.Fatalf("value=%s payload=%#v err=%v", value, payload, err)
		}
	}
	for _, values := range [][]string{{"true", "false"}, {"1"}, {""}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(url.Values{"nested_virtualization": values}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if _, _, err := parseStartRequest(req); err == nil {
			t.Errorf("accepted invalid nested_virtualization values %#v", values)
		}
	}
}

func TestParseStartRequestRejectsInvalidSSHAccess(t *testing.T) {
	for _, access := range []string{
		`null`, `{}`, `[]`, `true`, `1`, `"root"`, `{"user":true}`, `{"user":12}`,
		`{"home":[]}`, `{"home":{}}`, `{"user":null}`, `{"home":null}`,
		`{"user":""}`, `{"home":" "}`, `{"user":"root","home":12}`,
	} {
		for _, contentType := range []string{"application/json", "application/x-www-form-urlencoded"} {
			body := `{"ssh_access":` + access + `}`
			if contentType != "application/json" {
				body = url.Values{"ssh_access": {access}}.Encode()
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			if _, _, err := parseStartRequest(req); err == nil {
				t.Errorf("accepted invalid ssh_access (%s): %s", contentType, access)
			}
		}
	}
	for _, values := range [][]string{{`{"user":"root"}`, `{"user":"guest"}`}, {`not JSON`}, {`{"user":"root"} {}`}, {""}} {
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(url.Values{"ssh_access": values}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if _, _, err := parseStartRequest(req); err == nil {
			t.Errorf("accepted invalid form ssh_access: %#v", values)
		}
	}
}

func TestParseStartRequestSSHAccessAbsent(t *testing.T) {
	for _, form := range []bool{false, true} {
		body, contentType := `{}`, "application/json"
		if form {
			body, contentType = "", "application/x-www-form-urlencoded"
		}
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		_, payload, err := parseStartRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, present := payload["ssh_access"]; present {
			t.Fatal("absent SSH access added to payload")
		}
	}
}

func TestStartSSHAccessAPIValidation(t *testing.T) {
	for _, form := range []bool{false, true} {
		for _, tc := range []struct {
			access string
			status int
		}{
			{`{"user":"root"}`, http.StatusOK},
			{`{"home":"/home/guest"}`, http.StatusOK},
			{`{"user":"guest","home":"/home/guest"}`, http.StatusOK},
			{`{}`, http.StatusBadRequest},
			{`null`, http.StatusBadRequest},
			{`{"user":false}`, http.StatusBadRequest},
			{`[]`, http.StatusBadRequest},
		} {
			calls := 0
			handler := newHandler(Service{Start: func(uid string, payload map[string]any) (string, error) {
				calls++
				var want any
				if err := json.Unmarshal([]byte(tc.access), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(payload["ssh_access"], want) {
					t.Fatalf("start lost SSH access: %#v", payload)
				}
				return uid, nil
			}}, "", newConsoleManager())
			body := `{"uid":"test","base_disk":"/base.img","ssh_access":` + tc.access + `}`
			contentType := "application/json"
			if form {
				body = url.Values{"uid": {"test"}, "base_disk": {"/base.img"}, "ssh_access": {tc.access}}.Encode()
				contentType = "application/x-www-form-urlencoded"
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.status || (tc.status == http.StatusOK) != (calls == 1) {
				t.Errorf("form=%v access=%s status=%d calls=%d", form, tc.access, resp.Code, calls)
			}
		}
	}
}

func TestStartDoesNotDefaultToSSHAccess(t *testing.T) {
	for _, form := range []bool{false, true} {
		calls := 0
		handler := newHandler(Service{
			DefaultStartPayload: func() map[string]any { return map[string]any{"base_disk": "/base.img"} },
			Start: func(uid string, payload map[string]any) (string, error) {
				calls++
				if _, ok := payload["ssh_access"]; ok {
					t.Fatalf("unexpected SSH opt-in: %#v", payload)
				}
				return "test", nil
			},
		}, "", newConsoleManager())
		body, contentType := `{}`, "application/json"
		if form {
			body, contentType = "", "application/x-www-form-urlencoded"
		}
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK || calls != 1 {
			t.Fatalf("status=%d calls=%d", resp.Code, calls)
		}
	}
}

func TestParseStartRequestProvision(t *testing.T) {
	data := []byte{0, 0xff, 0x80, '\n'}
	entries := []any{
		map[string]any{"path": "/etc/private/key", "data": base64.StdEncoding.EncodeToString(data), "mode": "0600", "uid": 123.0, "gid": 456.0},
		map[string]any{"path": "/etc/private", "directory": true, "mode": "0700"},
	}
	for _, form := range []bool{false, true} {
		t.Run(map[bool]string{false: "JSON", true: "form"}[form], func(t *testing.T) {
			provision, _ := json.Marshal(entries)
			body := `{"uid":"test","base_disk":"/base.img","provision":` + string(provision) + `}`
			contentType := "application/json"
			if form {
				body = url.Values{"uid": {"test"}, "base_disk": {"/base.img"}, "provision": {string(provision)}}.Encode()
				contentType = "application/x-www-form-urlencoded"
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			uid, payload, err := parseStartRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			if uid != "test" || payload["base_disk"] != "/base.img" || !reflect.DeepEqual(payload["provision"], entries) {
				t.Fatalf("unexpected payload: uid=%q, payload=%#v", uid, payload)
			}
			if _, ok := payload["block"]; ok {
				t.Fatal("absent CoW fields must not create a block device")
			}
		})
	}
}

func TestParseStartRequestRejectsInvalidProvision(t *testing.T) {
	for _, provision := range []string{
		`{}`, `"host/path"`, `[{"path":"/key","data":"not base64!"}]`,
		`[{"path":"/key","data":123}]`, `[{"path":"/key","source":"/host/secret"}]`,
		`[{"path":"/a/../key"}]`, `[{"path":"/key","mode":"0888"}]`,
		`[{"path":"/key","uid":-1}]`, `[{"path":"/key","gid":1.5}]`,
		`[{"path":"/key","directory":true,"data":"YQ=="}]`,
		`[{"path":"/key"},{"path":"/key"}]`,
		`[` + strings.Repeat(`{"path":"/key"},`, 128) + `{"path":"/last"}]`,
	} {
		for _, contentType := range []string{"application/json", "application/x-www-form-urlencoded"} {
			body := `{"provision":` + provision + `}`
			if contentType != "application/json" {
				body = url.Values{"provision": {provision}}.Encode()
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			if _, _, err := parseStartRequest(req); err == nil {
				t.Errorf("accepted invalid provision (%s): %.100s", contentType, provision)
			}
		}
	}
}

func TestParseStartRequestProvisionAbsentOrNull(t *testing.T) {
	for _, body := range []string{`{}`, `{"provision":null}`, `{"provision":[]}`} {
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if _, _, err := parseStartRequest(req); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("provision=%5B%5D&provision=%5B%5D"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, _, err := parseStartRequest(req); err == nil {
		t.Fatal("accepted multiple provision fields")
	}
}

func TestStartProvisionAPIValidation(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"uid":"test","base_disk":"/base.img","provision":[{"path":"/key","data":"AP+A"}]}`, http.StatusOK},
		{`{"uid":"test","cow_base":"/base.img","cow_overlay":"/new.overlay","provision":[{"path":"/key","data":"AP+A"}]}`, http.StatusOK},
		{`{"provision":[{"path":"/key","data":"bad!"}]}`, http.StatusBadRequest},
		{`{"cow_base":"/base.img","provision":[{"path":"/key"}]}`, http.StatusBadRequest},
		{`{"cow_base":12}`, http.StatusBadRequest},
		{`{} {"provision":[{"path":"/key"}]}`, http.StatusBadRequest},
		{`null`, http.StatusBadRequest},
	} {
		calls := 0
		handler := newHandler(Service{Start: func(uid string, payload map[string]any) (string, error) {
			calls++
			if _, ok := payload["provision"]; !ok {
				t.Fatal("start lost provisioning entries")
			}
			return uid, nil
		}}, "", newConsoleManager())
		req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != tc.status || (tc.status == http.StatusOK) != (calls == 1) {
			t.Errorf("body=%s status=%d calls=%d", tc.body, resp.Code, calls)
		}
	}
}

func TestParseStartRequestFormIncludesVhost(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=testvm&tap=tap0&vhost=true&nat=false&snapshot=/tmp/test.snap"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	uid, payload, err := parseStartRequest(req)
	if err != nil {
		t.Fatalf("parseStartRequest returned error: %v", err)
	}
	if uid != "testvm" {
		t.Fatalf("uid = %q, want %q", uid, "testvm")
	}
	if got := payload["vhost"]; got != "true" {
		t.Fatalf("payload[vhost] = %#v, want %q", got, "true")
	}
	if got := payload["tap"]; got != "tap0" {
		t.Fatalf("payload[tap] = %#v, want %q", got, "tap0")
	}
	if got := payload["snapshot"]; got != "/tmp/test.snap" {
		t.Fatalf("payload[snapshot] = %#v, want %q", got, "/tmp/test.snap")
	}
}

func TestStartRequestPreservesNetworkInterfaces(t *testing.T) {
	want := []any{
		map[string]any{"tap": "", "nat": true, "vhost": false},
		map[string]any{"tap": "tap1", "nat": false, "vhost": true},
	}
	handler := newHandler(Service{Start: func(uid string, payload map[string]any) (string, error) {
		if uid != "multi" || !reflect.DeepEqual(payload["nics"], want) {
			t.Errorf("start uid=%q nics=%#v, want %q %#v", uid, payload["nics"], "multi", want)
		}
		if payload["nat"] != true {
			t.Errorf("legacy NAT = %#v, want true", payload["nat"])
		}
		return uid, nil
	}}, "", newConsoleManager())
	request := httptest.NewRequest(http.MethodPost, "/api/v1/vms/start", strings.NewReader(
		`{"uid":"multi","nics":[{"tap":"","nat":true,"vhost":false},{"tap":"tap1","nat":false,"vhost":true}],"nat":true}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("start status = %d, want 200: %s", response.Code, response.Body.String())
	}
}

func TestParseStartRequestFormBuildsCOWBlockSpec(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("cow_base=/var/lib/base.img&cow_overlay=/var/lib/vm.overlay&block=/data/seed.img:ro"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	_, payload, err := parseStartRequest(req)
	if err != nil {
		t.Fatalf("parseStartRequest returned error: %v", err)
	}
	blocks, ok := payload["block"].([]string)
	if !ok {
		t.Fatalf("payload[block] type = %T, want []string", payload["block"])
	}
	if len(blocks) != 2 {
		t.Fatalf("len(blocks) = %d, want 2", len(blocks))
	}
	if blocks[0] != "/data/seed.img:ro" {
		t.Fatalf("blocks[0] = %q, want %q", blocks[0], "/data/seed.img:ro")
	}
	if want := "cow:/var/lib/base.img?overlay=%2Fvar%2Flib%2Fvm.overlay"; blocks[1] != want {
		t.Fatalf("blocks[1] = %q, want %q", blocks[1], want)
	}
}

func TestParseStartRequestFormPreservesSelectedBaseDisk(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=testvm&base_disk=/var/lib/kube-vm/base-disks/ubuntu.img&block=/data/seed.img:ro"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	_, payload, err := parseStartRequest(req)
	if err != nil {
		t.Fatalf("parseStartRequest returned error: %v", err)
	}
	if got := payload["base_disk"]; got != "/var/lib/kube-vm/base-disks/ubuntu.img" {
		t.Fatalf("payload[base_disk] = %#v, want %q", got, "/var/lib/kube-vm/base-disks/ubuntu.img")
	}
}

func TestParseStartRequestFormIncludesSerialConsole(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=testvm&serial_console=on"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	_, payload, err := parseStartRequest(req)
	if err != nil {
		t.Fatalf("parseStartRequest returned error: %v", err)
	}
	if got := payload["serial_console"]; got != "on" {
		t.Fatalf("payload[serial_console] = %#v, want %q", got, "on")
	}
}

func TestAuthorizedAcceptsBearerAndHeaderToken(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=testvm"))
	req.Header.Set("Authorization", "Bearer secret-token")
	if !authorized(req, "secret-token") {
		t.Fatalf("authorized with bearer token returned false")
	}

	req2 := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader("uid=testvm"))
	req2.Header.Set("X-Auth-Token", "  secret-token  ")
	if !authorized(req2, "secret-token") {
		t.Fatalf("authorized with raw token header returned false")
	}
}

func TestConsoleReadOnlyPollRequestAllowsNoAuth(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/console/poll?id=session123&offset=0&console_mode=ro", nil)
	if !consoleReadOnlyPollRequest(req) {
		t.Fatal("consoleReadOnlyPollRequest returned false for read-only poll")
	}

	req2 := httptest.NewRequest("GET", "/api/v1/console/poll?id=session123&offset=0&console_mode=rw", nil)
	if consoleReadOnlyPollRequest(req2) {
		t.Fatal("consoleReadOnlyPollRequest returned true for read-write poll")
	}
}

func TestParseStartRequestGuestConfig(t *testing.T) {
	const good = `{"hostname":"web","network":{"interfaces":[{"name":"eth0","mode":"static","addresses":["10.0.0.5/24"],"gateway":"10.0.0.1"}]}}`
	for _, tt := range []struct {
		config string
		valid  bool
	}{
		{good, true},
		{`{"hostname":"web","unknown":true}`, false},
		{`{"network":{"interfaces":[{"name":"eth0","mode":"static"}]}}`, false},
	} {
		for _, form := range []bool{false, true} {
			body := `{"uid":"test","kernel":"/vmlinuz","guest_config":` + tt.config + `}`
			contentType := "application/json"
			if form {
				body = url.Values{"uid": {"test"}, "kernel": {"/vmlinuz"}, "guest_config": {tt.config}}.Encode()
				contentType = "application/x-www-form-urlencoded"
			}
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			_, payload, err := parseStartRequest(req)
			if tt.valid != (err == nil) {
				t.Fatalf("%s %s: err = %v", contentType, tt.config, err)
			}
			if tt.valid && payload["guest_config"] == nil {
				t.Fatalf("%s: guest_config dropped: %#v", contentType, payload)
			}
		}
	}
}
