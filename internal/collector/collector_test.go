package collector

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestAIFieldsAreStored(t *testing.T) {
	var buf bytes.Buffer
	srv := httptest.NewServer(New(&buf).Handler())
	defer srv.Close()
	body := `{"run":"r-42","item":"img-00317","output_hash":"9f2c","node":"node-2","ts":"2026-12-01T10:15:04Z","model_version":"v7","model_sha256":"abc","phase":"infer","latency_ms":184,"deadline_ms":500,"error":"","degraded":true}
{"item":"img-00318","output_hash":"error","error":"model checksum mismatch","phase":"load"}
`
	resp, err := http.Post(srv.URL+"/v1/results", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	path := filepath.Join(t.TempDir(), "r.jsonl")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadFile(path)
	if err != nil || len(recs) != 2 {
		t.Fatalf("read back: %v %+v", err, recs)
	}
	a := recs[0]
	if a.ModelVersion != "v7" || a.ModelSHA256 != "abc" || a.Phase != "infer" || a.LatencyMs != 184 || a.DeadlineMs != 500 || a.Error != "" || !a.Degraded {
		t.Errorf("AI fields were not stored: %+v", a)
	}
	if b := recs[1]; b.Error != "model checksum mismatch" || b.Phase != "load" || b.Degraded {
		t.Errorf("error record: %+v", b)
	}
	// A second trip through the file keeps every field.
	if err := WriteFile(path, recs); err != nil {
		t.Fatal(err)
	}
	again, err := ReadFile(path)
	if err != nil || len(again) != 2 || again[0] != recs[0] || again[1] != recs[1] {
		t.Fatalf("round trip: %v %+v", err, again)
	}
}

func TestOldRecordsStayUnchanged(t *testing.T) {
	// A record written before the AI fields existed loads, and writing it
	// back adds none of the new keys.
	old := `{"run":"r","item":"a","output_hash":"h","node":"n1","ts":"2026-12-01T09:59:00Z","received_at":"2026-12-01T10:00:00Z"}` + "\n"
	path := filepath.Join(t.TempDir(), "old.jsonl")
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadFile(path)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v %+v", err, recs)
	}
	if err := WriteFile(path, recs); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != old {
		t.Errorf("old record changed:\n got %s\nwant %s", got, old)
	}
}

func TestValidateRejectsNegativeTimes(t *testing.T) {
	if err := (Record{Item: "a", OutputHash: "h", LatencyMs: -1}).Validate(); err == nil {
		t.Error("want error for negative latency_ms")
	}
	if err := (Record{Item: "a", OutputHash: "h", DeadlineMs: -1}).Validate(); err == nil {
		t.Error("want error for negative deadline_ms")
	}
	if err := (Record{Item: "a", OutputHash: "error", Error: "boom"}).Validate(); err != nil {
		t.Errorf("an error record is valid: %v", err)
	}
}

func TestRecordsEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.jsonl")
	// Before the file exists the answer is empty, not an error.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv := httptest.NewServer(New(f).HandlerWithRecords(path))
	defer srv.Close()
	get := func(q string) []Record {
		t.Helper()
		resp, err := http.Get(srv.URL + "/v1/records" + q)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		out := filepath.Join(t.TempDir(), "got.jsonl")
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(resp.Body); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		recs, err := ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
	if n := len(get("")); n != 0 {
		t.Fatalf("empty collector returned %d records", n)
	}
	body := "{\"run\":\"a\",\"item\":\"i1\",\"output_hash\":\"x\"}\n{\"run\":\"b\",\"item\":\"i2\",\"output_hash\":\"y\"}\n{\"run\":\"a\",\"item\":\"i3\",\"output_hash\":\"z\"}\n"
	resp, err := http.Post(srv.URL+"/v1/results", "application/x-ndjson", strings.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post: %v %v", err, resp)
	}
	if n := len(get("")); n != 3 {
		t.Errorf("all records: got %d, want 3", n)
	}
	a := get("?run=a")
	if len(a) != 2 || a[0].Item != "i1" || a[1].Item != "i3" {
		t.Errorf("run filter: got %+v", a)
	}
	if resp, _ := http.Post(srv.URL+"/v1/records", "text/plain", strings.NewReader("x")); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /v1/records: status %d", resp.StatusCode)
	}
	// The plain handler does not expose the records.
	plain := httptest.NewServer(New(f).Handler())
	defer plain.Close()
	if resp, _ := http.Get(plain.URL + "/v1/records"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("plain handler serves /v1/records: status %d", resp.StatusCode)
	}
}

// A record sent without a ts is marked, so the scorecard knows its ts is the
// time of receipt and not a production time. A client cannot set the mark.
func TestMissingTSIsMarked(t *testing.T) {
	var buf bytes.Buffer
	c := New(&buf)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()
	body := `{"item":"a","output_hash":"aa"}
{"item":"b","output_hash":"bb","ts":"2026-12-01T09:59:00Z","ts_missing":true}
`
	resp, err := http.Post(srv.URL+"/v1/results", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("stored %d lines", len(lines))
	}
	if !strings.Contains(lines[0], `"ts_missing":true`) {
		t.Errorf("record without ts is not marked: %s", lines[0])
	}
	if strings.Contains(lines[1], "ts_missing") {
		t.Errorf("record with a ts is marked: %s", lines[1])
	}
}

func TestDedupDropsRepeatsOnlyWhenAsked(t *testing.T) {
	var buf bytes.Buffer
	srv := httptest.NewServer(New(&buf).Handler())
	defer srv.Close()
	rec := `{"run":"r","item":"a","output_hash":"h","node":"n1","ts":"2026-12-01T10:00:00Z"}` + "\n"
	post := func(path, body string) string {
		resp, err := http.Post(srv.URL+path, "application/x-ndjson", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return strings.TrimSpace(string(b))
	}
	// Default: a repeat is stored, the scorecard counts it.
	post("/v1/results", rec)
	post("/v1/results", rec)
	if n := strings.Count(buf.String(), "\n"); n != 2 {
		t.Fatalf("without dedup %d records stored, want 2", n)
	}
	// Asked for: the repeat is dropped, a new production is kept.
	other := strings.Replace(rec, "10:00:00Z", "10:00:05Z", 1)
	if got := post("/v1/results?dedup=1", rec+other); got != `{"accepted":1,"duplicates_dropped":1}` {
		t.Fatalf("dedup answer %s", got)
	}
	if n := strings.Count(buf.String(), "\n"); n != 3 {
		t.Fatalf("with dedup %d records stored, want 3", n)
	}
}
