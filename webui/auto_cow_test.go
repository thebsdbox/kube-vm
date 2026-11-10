package webui

import (
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"kube-vm/vmconfig"
)

func TestParseStartRequestAutoCOW(t *testing.T) {
	manual, err := vmconfig.EncodeCOWBlockSpec("/images/base image.raw", "/vms/manual overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		json       string
		form       url.Values
		wantBlocks []string
		wantBase   string
		wantAuto   bool
	}{
		{
			name:       "custom base without overlay",
			json:       `{"uid":" test ","auto_cow":true,"cow_base":" /images/base image.raw "}`,
			form:       url.Values{"uid": {" test "}, "auto_cow": {"true"}, "cow_base": {" /images/base image.raw "}},
			wantBlocks: []string{"/images/base image.raw"}, wantAuto: true,
		},
		{
			name:     "selected catalog base",
			json:     `{"uid":"test","auto_cow":true,"base_disk":"base.raw"}`,
			form:     url.Values{"uid": {"test"}, "auto_cow": {"on"}, "base_disk": {"base.raw"}},
			wantBase: "base.raw", wantAuto: true,
		},
		{
			name:       "raw block list",
			json:       `{"uid":"test","auto_cow":true,"block":["/images/base.raw","/installer.iso:ro"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"on"}, "block": {"/images/base.raw\n/installer.iso:ro"}},
			wantBlocks: []string{"/images/base.raw", "/installer.iso:ro"}, wantAuto: true,
		},
		{
			name:       "raw block string",
			json:       `{"uid":"test","auto_cow":true,"block":"/images/base.raw"}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"true"}, "block": {"/images/base.raw"}},
			wantBlocks: []string{"/images/base.raw"}, wantAuto: true,
		},
		{
			name:       "append custom base preserving other devices",
			json:       `{"uid":"test","auto_cow":true,"cow_base":"/images/base.raw","block":["mem:8192","/installer.iso:ro"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"on"}, "cow_base": {"/images/base.raw"}, "block": {"mem:8192,/installer.iso:ro"}},
			wantBlocks: []string{"mem:8192", "/installer.iso:ro", "/images/base.raw"}, wantAuto: true,
		},
		{
			name:       "manual pair with automatic option",
			json:       `{"uid":"test","auto_cow":true,"cow_base":"/images/base image.raw","cow_overlay":"/vms/manual overlay","block":["mem:8192"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"true"}, "cow_base": {"/images/base image.raw"}, "cow_overlay": {"/vms/manual overlay"}, "block": {"mem:8192"}},
			wantBlocks: []string{"mem:8192", manual}, wantAuto: true,
		},
		{
			name:       "manual pair with option disabled",
			json:       `{"uid":"test","auto_cow":false,"cow_base":"/images/base image.raw","cow_overlay":"/vms/manual overlay"}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"false"}, "cow_base": {"/images/base image.raw"}, "cow_overlay": {"/vms/manual overlay"}},
			wantBlocks: []string{manual},
		},
		{
			name:       "disabled option remains a boolean",
			json:       `{"uid":"test","auto_cow":false,"block":["/images/base.raw"]}`,
			form:       url.Values{"uid": {"test"}, "auto_cow": {"false"}, "block": {"/images/base.raw"}},
			wantBlocks: []string{"/images/base.raw"},
		},
	} {
		for _, format := range []string{"JSON", "form"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				body, contentType := tc.json, "application/json"
				if format == "form" {
					body, contentType = tc.form.Encode(), "application/x-www-form-urlencoded"
				}
				req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
				req.Header.Set("Content-Type", contentType)
				uid, payload, err := parseStartRequest(req)
				if err != nil {
					t.Fatal(err)
				}
				enabled, ok := payload["auto_cow"].(bool)
				if uid != "test" || !ok || enabled != tc.wantAuto {
					t.Fatalf("uid=%q auto_cow=%#v, want test and bool %v", uid, payload["auto_cow"], tc.wantAuto)
				}
				if tc.wantBlocks == nil {
					if _, present := payload["block"]; present {
						t.Fatalf("selected catalog base unexpectedly allocated block spec: %#v", payload)
					}
				} else if !reflect.DeepEqual(payload["block"], tc.wantBlocks) {
					t.Fatalf("blocks = %#v, want %#v", payload["block"], tc.wantBlocks)
				}
				if tc.wantBase != "" && payload["base_disk"] != tc.wantBase {
					t.Fatalf("selected base lost: %#v", payload)
				}
				for _, key := range []string{"cow_base", "cow_overlay"} {
					if _, present := payload[key]; present {
						t.Fatalf("unnormalized %s retained: %#v", key, payload)
					}
				}
			})
		}
	}
}

func TestParseStartRequestAutoCOWRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{
		`{"auto_cow":"true","cow_base":"/base.raw"}`,
		`{"auto_cow":"on","cow_base":"/base.raw"}`,
		`{"auto_cow":1,"cow_base":"/base.raw"}`,
		`{"auto_cow":null,"cow_base":"/base.raw"}`,
		`{"auto_cow":{},"cow_base":"/base.raw"}`,
		`{"auto_cow":[],"cow_base":"/base.raw"}`,
		`{"auto_cow":true,"cow_base":true,"block":["/base.raw"]}`,
		`{"auto_cow":true,"cow_base":null,"block":["/base.raw"]}`,
		`{"auto_cow":true,"cow_base":"/base.raw","cow_overlay":123}`,
		`{"auto_cow":true,"cow_base":"/base.raw","cow_overlay":null}`,
		`{"auto_cow":true,"cow_base":"/base.raw","snapshot":"/checkpoint"}`,
		`{"auto_cow":true,"base_disk":"base.raw","snapshot":"/checkpoint"}`,
		`{"auto_cow":true,"block":["/base.raw"],"snapshot":"/checkpoint"}`,
		`{"auto_cow":true}`,
		`{"auto_cow":true,"cow_base":" ","block":[" "]}`,
		`{"auto_cow":false,"cow_base":"/base.raw"}`,
		`{"cow_base":"/base.raw"}`,
	} {
		t.Run(body, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if _, _, err := parseStartRequest(req); err == nil {
				t.Fatal("invalid automatic CoW request accepted")
			}
		})
	}
}

func TestParseStartRequestAutoCOWRejectsInvalidForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		form url.Values
	}{
		{"invalid boolean", url.Values{"auto_cow": {"yes"}, "cow_base": {"/base.raw"}}},
		{"numeric boolean", url.Values{"auto_cow": {"1"}, "cow_base": {"/base.raw"}}},
		{"empty boolean", url.Values{"auto_cow": {""}, "cow_base": {"/base.raw"}}},
		{"duplicate true", url.Values{"auto_cow": {"true", "true"}, "cow_base": {"/base.raw"}}},
		{"conflicting booleans", url.Values{"auto_cow": {"false", "on"}, "cow_base": {"/base.raw"}}},
		{"snapshot custom base", url.Values{"auto_cow": {"on"}, "cow_base": {"/base.raw"}, "snapshot": {"/checkpoint"}}},
		{"snapshot catalog base", url.Values{"auto_cow": {"true"}, "base_disk": {"base.raw"}, "snapshot": {"/checkpoint"}}},
		{"snapshot raw block", url.Values{"auto_cow": {"on"}, "block": {"/base.raw"}, "snapshot": {"/checkpoint"}}},
		{"no image", url.Values{"auto_cow": {"on"}}},
		{"blank image", url.Values{"auto_cow": {"true"}, "cow_base": {" "}, "block": {" "}}},
		{"disabled lone base", url.Values{"auto_cow": {"false"}, "cow_base": {"/base.raw"}}},
		{"unchecked lone base", url.Values{"cow_base": {"/base.raw"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/vms/start", strings.NewReader(tc.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if _, _, err := parseStartRequest(req); err == nil {
				t.Fatal("invalid automatic CoW request accepted")
			}
		})
	}
}

func TestAutoCOWFrontendContract(t *testing.T) {
	tag := regexp.MustCompile(`<input\b[^>]*\bid="start-auto-cow"[^>]*>`).FindString(frontendHTML)
	if tag == "" || !strings.Contains(tag, `name="auto_cow"`) || !strings.Contains(tag, `type="checkbox"`) || strings.Contains(tag, "checked") {
		t.Fatalf("automatic CoW must have an unchecked opt-in checkbox: %s", tag)
	}
	section := func(start, end string) string {
		t.Helper()
		a, b := strings.Index(frontendHTML, start), strings.Index(frontendHTML, end)
		if a < 0 || b <= a {
			t.Fatalf("missing frontend section %q through %q", start, end)
		}
		return frontendHTML[a:b]
	}
	for _, tc := range []struct {
		name, start, end string
		want             []string
	}{
		{
			name:  "collect strict boolean and allow automatic overlay",
			start: "function collectFormConfig(", end: "function applyFormConfig(",
			want: []string{
				"auto_cow: startFormEl.elements.namedItem('auto_cow')?.checked === true",
				"if (config.auto_cow && config.snapshot)",
				"if (config.auto_cow && !(config.base_disk || config.cow_base || blockValueToList(config.block).length))",
			},
		},
		{
			name:  "reusable configuration preserves boolean and base",
			start: "function normalizeConfigPayload(", end: "function normalizeBlockFields(",
			want: []string{"auto_cow: cfg.auto_cow === true", "cow_base: extracted.cow_base", "cow_overlay: extracted.cow_overlay", "block: extracted.block"},
		},
		{
			name:  "save global configuration with normalized payload",
			start: "async function saveConfigToServer(", end: "async function promoteConfigOnServer(",
			want: []string{"payload: normalizeConfigPayload(cfg)", "JSON.stringify("},
		},
		{
			name:  "save recent configuration with normalized payload",
			start: "function saveRecentConfigs(", end: "function guestVSockPortFromCmdline(",
			want: []string{"payload: normalizeConfigPayload(item.payload || {})", "localStorage.setItem("},
		},
		{
			name:  "reload checkbox including resetting absent option",
			start: "function applyFormConfig(", end: "function configSummary(",
			want: []string{"const autoCOWInput = startFormEl.elements.namedItem('auto_cow')", "if (autoCOWInput) autoCOWInput.checked = cfg.auto_cow === true"},
		},
		{
			name:  "load and restart saved configuration through the form",
			start: "function renderConfigRows(", end: "function setSavedConfigsVisible(",
			want: []string{"const cfg = normalizeConfigPayload(rec.item.payload || {})", "applyFormConfig(cfg)", "startFormEl.requestSubmit()"},
		},
		{
			name:  "send strict boolean instead of native checkbox string",
			start: "startFormEl.addEventListener('submit'", end: "const refreshBtn =",
			want: []string{"const runConfig = collectFormConfig()", "payload.auto_cow = runConfig.auto_cow", "body: JSON.stringify(payload)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := section(tc.start, tc.end)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("missing frontend contract %q", want)
				}
			}
		})
	}
}
