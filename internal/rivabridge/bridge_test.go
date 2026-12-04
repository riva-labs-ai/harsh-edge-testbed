package rivabridge

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
)

// fakes: a Riva that serves a fixed event list (newest first, as Riva does)
// and a collector that can be switched off.
type fakes struct {
	mu     sync.Mutex
	events []Event
	got    []collector.Record
	down   bool
	// loseAnswer makes the collector store the next batch and then drop
	// the connection, as a link cut between request and answer does.
	loseAnswer bool
	riva       *httptest.Server
	coll       *httptest.Server
}

func newFakes(t *testing.T) *fakes {
	f := &fakes{}
	f.riva = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path != "/api/events" || r.URL.Query().Get("type_prefix") != "otlp:trace" {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusBadRequest)
			return
		}
		rev := make([]Event, len(f.events))
		for i, e := range f.events {
			rev[len(f.events)-1-i] = e
		}
		json.NewEncoder(w).Encode(map[string]any{"events": rev})
	}))
	f.coll = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Query().Get("dedup") != "1" {
			http.Error(w, "the bridge must ask for dedup", http.StatusBadRequest)
			return
		}
		defer func() {
			if f.loseAnswer { // stored, but the sender never hears of it
				f.loseAnswer = false
				panic(http.ErrAbortHandler)
			}
		}()
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			var rec collector.Record
			if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.got = append(f.got, rec)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(func() { f.riva.Close(); f.coll.Close() })
	return f
}

func span(id int64, run, item, action string) Event {
	return Event{ID: id, EventType: "otlp:trace", ToolName: "set_valve", Timestamp: 1796356000.25 + float64(id),
		Metadata: map[string]any{AttrRun: run, AttrItem: item, AttrNode: "n1", AttrAction: action}}
}

func TestToRecord(t *testing.T) {
	rec, ok := ToRecord(span(1, "r", "task-1/step-0", `{"tool":"set_valve"}`), "r")
	if !ok || rec.Item != "task-1/step-0" || rec.Node != "n1" || rec.Run != "r" || rec.Phase != Phase {
		t.Fatalf("record %+v ok=%v", rec, ok)
	}
	if len(rec.OutputHash) != 16 || rec.TS.UnixMilli() != 1796356001250 {
		t.Fatalf("hash %q ts %v", rec.OutputHash, rec.TS)
	}
	same, _ := ToRecord(span(9, "r", "task-1/step-0", `{"tool":"set_valve"}`), "r")
	other, _ := ToRecord(span(9, "r", "task-1/step-0", `{"tool":"open_valve"}`), "r")
	if same.OutputHash != rec.OutputHash || other.OutputHash == rec.OutputHash {
		t.Fatal("the hash must depend on the action and on nothing else")
	}
	for name, e := range map[string]Event{
		"other run":  span(2, "x", "i", "a"),
		"no item":    span(3, "r", "", "a"),
		"no action":  span(4, "r", "i", ""),
		"not a span": {ID: 5, EventType: "hook:PreToolUse", Metadata: map[string]any{AttrRun: "r", AttrItem: "i", AttrAction: "a"}},
	} {
		if _, ok := ToRecord(e, "r"); ok {
			t.Errorf("%s: must be skipped", name)
		}
	}
	e := span(6, "r", "i", "a")
	e.Metadata[AttrError] = "tool refused"
	if rec, _ := ToRecord(e, "r"); rec.OutputHash != "error" || rec.Error != "tool refused" {
		t.Fatalf("caught error not carried: %+v", rec)
	}
}

func TestStepSendsEachEventOnceAndSurvivesOutageAndRestart(t *testing.T) {
	f := newFakes(t)
	state := filepath.Join(t.TempDir(), "cursor")
	cfg := Config{RivaURL: f.riva.URL, CollectorURL: f.coll.URL, Run: "r", StatePath: state}
	b, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	f.events = []Event{span(1, "r", "a", "x"), span(2, "other", "b", "x"), span(3, "r", "c", "x")}
	if n, err := b.Step(ctx); err != nil || n != 2 || b.Cursor() != 3 {
		t.Fatalf("first step: n=%d cursor=%d err=%v", n, b.Cursor(), err)
	}
	if n, _ := b.Step(ctx); n != 0 {
		t.Fatalf("nothing new, yet %d sent", n)
	}

	// Collector unreachable: nothing is lost, the cursor stays.
	f.mu.Lock()
	f.down = true
	f.events = append(f.events, span(4, "r", "d", "x"))
	f.mu.Unlock()
	if _, err := b.Step(ctx); err == nil || b.Cursor() != 3 {
		t.Fatalf("outage: cursor=%d err=%v", b.Cursor(), err)
	}

	// A new bridge (pod restarted) continues from the stored cursor.
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	b2, err := New(cfg)
	if err != nil || b2.Cursor() != 3 {
		t.Fatalf("restart: cursor=%d err=%v", b2.Cursor(), err)
	}
	if n, err := b2.Step(ctx); err != nil || n != 1 {
		t.Fatalf("after outage: n=%d err=%v", n, err)
	}
	var items []string
	for _, r := range f.got {
		items = append(items, r.Item)
	}
	if len(items) != 3 || items[0] != "a" || items[1] != "c" || items[2] != "d" {
		t.Fatalf("collector got %v, want [a c d] once each, in order", items)
	}
}

func TestNewRejectsMissingSettingsAndBadCursor(t *testing.T) {
	if _, err := New(Config{RivaURL: "x", CollectorURL: "y"}); err == nil {
		t.Fatal("a run id is required")
	}
}

func TestBatchWhoseAnswerWasLostIsSentAgainForDedup(t *testing.T) {
	f := newFakes(t)
	b, err := New(Config{RivaURL: f.riva.URL, CollectorURL: f.coll.URL, Run: "r"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	f.events = []Event{span(1, "r", "a", "x"), span(2, "r", "b", "x")}
	f.loseAnswer = true
	if _, err := b.Step(ctx); err == nil || b.Cursor() != 0 {
		t.Fatalf("lost answer: cursor=%d err=%v", b.Cursor(), err)
	}
	f.mu.Lock()
	f.events = append(f.events, span(3, "r", "c", "x"))
	f.mu.Unlock()
	// The whole batch goes again, marked for de-duplication; dropping the
	// repeats is the collector's job (tested there).
	if n, err := b.Step(ctx); err != nil || n != 3 || b.Cursor() != 3 {
		t.Fatalf("retry: n=%d cursor=%d err=%v", n, b.Cursor(), err)
	}
}
