package collector

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandlerStoresRecords(t *testing.T) {
	var buf bytes.Buffer
	c := New(&buf)
	fixed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return fixed }
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	body := `{"run":"r-1","item":"img-1","output_hash":"aa","ts":"2026-12-01T09:59:00Z","received_at":"2020-01-01T00:00:00Z"}
{"run":"r-1","item":"img-2","output_hash":"bb"}
`
	resp, err := http.Post(srv.URL+"/v1/results", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("stored %d lines", len(lines))
	}
	if !strings.Contains(lines[0], `"received_at":"2026-12-01T10:00:00Z"`) {
		t.Errorf("client-supplied received_at must be replaced: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"ts":"2026-12-01T10:00:00Z"`) {
		t.Errorf("missing ts should default to receive time: %s", lines[1])
	}
}

func TestHandlerRejectsBadBatchWhole(t *testing.T) {
	var buf bytes.Buffer
	srv := httptest.NewServer(New(&buf).Handler())
	defer srv.Close()
	for _, body := range []string{
		"{\"item\":\"a\",\"output_hash\":\"x\"}\n{\"item\":\"b\"}\n",
		"not json",
		"",
	} {
		resp, err := http.Post(srv.URL+"/v1/results", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: status %d", body, resp.StatusCode)
		}
	}
	if buf.Len() != 0 {
		t.Errorf("a rejected batch stored data: %s", buf.String())
	}
	resp, _ := http.Get(srv.URL + "/v1/results")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status %d", resp.StatusCode)
	}
}

func TestFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	in := []Record{{Run: "r", Item: "a", OutputHash: "h", Node: "n1", TS: time.Unix(100, 0).UTC(), ReceivedAt: time.Unix(160, 0).UTC()}}
	if err := WriteFile(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadFile(path)
	if err != nil || len(out) != 1 || out[0] != in[0] {
		t.Fatalf("round trip: %v %+v", err, out)
	}
}
