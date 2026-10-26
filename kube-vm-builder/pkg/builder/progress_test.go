package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	controlapi "github.com/moby/buildkit/api/services/control"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func buildKitFrame(t *testing.T, status *controlapi.StatusResponse) string {
	t.Helper()
	data, err := proto.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(map[string]any{"id": "moby.buildkit.trace", "aux": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(frame) + "\n"
}

func TestBuildKitProgress(t *testing.T) {
	now := timestamppb.Now()
	input := buildKitFrame(t, &controlapi.StatusResponse{
		Vertexes: []*controlapi.Vertex{
			{Name: "pending"},
			{Name: "RUN echo hello", Started: now},
			{Name: "COPY files", Cached: true, Completed: now},
			{Name: "exporting image", Completed: now},
			{Name: "RUN false", Error: "exit code 1"},
		},
		Statuses: []*controlapi.VertexStatus{{ID: "downloading layer", Current: 5, Total: 10}},
		Logs: []*controlapi.VertexLog{
			{Stream: 1, Msg: []byte("hello from stdout\n")},
			{Stream: 2, Msg: []byte("hello from stderr\n")},
		},
		Warnings: []*controlapi.VertexWarning{{Short: []byte("build warning")}},
	}) + "{\"aux\":{\"ID\":\"sha256:result\"}}\n"
	var out bytes.Buffer
	if err := consumeDockerLogs(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"RUN echo hello: RUNNING", "COPY files: CACHED", "exporting image: DONE",
		"RUN false: ERROR: exit code 1", "downloading layer: 5/10",
		"hello from stdout\n", "hello from stderr\n", "WARNING: build warning",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), "pending") {
		t.Fatal("pending vertex reported as running")
	}
}

func TestBuildKitInvalidProgress(t *testing.T) {
	for _, aux := range []string{`{}`, `"not base64"`, `"//8="`} {
		input := `{"id":"moby.buildkit.trace","aux":` + aux + "}\n"
		if err := consumeDockerLogs(strings.NewReader(input), io.Discard); err == nil {
			t.Fatalf("accepted malformed trace %s", aux)
		}
	}
}

type failingLogWriter struct{}

func (failingLogWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestBuildKitLogWriteFailure(t *testing.T) {
	input := buildKitFrame(t, &controlapi.StatusResponse{
		Logs: []*controlapi.VertexLog{{Msg: []byte("live output\n")}},
	})
	if err := consumeDockerLogs(strings.NewReader(input), failingLogWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost log writer error: %v", err)
	}
}

func TestDockerBuildNoCache(t *testing.T) {
	for _, noCache := range []bool{false, true} {
		t.Run(map[bool]string{false: "cached-default", true: "no-cache"}[noCache], func(t *testing.T) {
			frame := buildKitFrame(t, &controlapi.StatusResponse{
				Logs: []*controlapi.VertexLog{{Msg: []byte("RUN output\n")}},
			})
			called := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/build") {
					t.Errorf("unexpected Docker request %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected request", 400)
					return
				}
				called = true
				if got := r.URL.Query().Get("nocache") == "1"; got != noCache {
					t.Errorf("Docker nocache = %t, want %t", got, noCache)
				}
				if r.URL.Query().Get("version") != "2" {
					t.Error("BuildKit was disabled")
				}
				io.Copy(io.Discard, r.Body)
				io.WriteString(w, frame)
			}))
			defer server.Close()
			t.Setenv("DOCKER_HOST", server.URL)
			t.Setenv("DOCKER_API_VERSION", "1.47")
			t.Setenv("DOCKER_TLS_VERIFY", "")
			t.Setenv("DOCKER_CERT_PATH", "")
			var out bytes.Buffer
			if err := dockerBuildImage(context.Background(), "guest:test", "FROM scratch\n", noCache, &out); err != nil {
				t.Fatal(err)
			}
			if !called || out.String() != "RUN output\n" {
				t.Fatalf("missing build request or output: %q", out.String())
			}
		})
	}
}
