// Package rivabridge turns the tool-call spans that Riva
// (https://github.com/riva-labs-ai/riva) has stored into harshedge records,
// so an agent that only emits OpenTelemetry traces can be scored without
// knowing the workload contract.
//
// The agent pushes one OTLP span per action to Riva's receiver
// (POST /otlp/v1/traces). Riva stores each span as an event: the span name as
// tool_name, the start time as timestamp, and the span attributes as
// metadata. It does not keep the span status, end time or span id, so
// everything the scorecard needs must be in the attributes:
//
//	harshedge.run     the run id (events of other runs are ignored)
//	harshedge.item    the unit of work, for example "task-0007/step-1"
//	harshedge.node    the node the agent runs on
//	harshedge.action  what was done, in a canonical form; its hash is the
//	                  record's output_hash
//	harshedge.error   optional: the agent knew the action failed
//
// The bridge polls GET /api/events, takes the events it has not sent yet
// (Riva's event id is the cursor), and posts them to the collector. The
// cursor is written only after the collector accepted the batch, so a batch
// whose answer was lost with the link is sent again. The bridge is part of
// the test set-up, not of the agent, and its repeats must not be scored as
// the agent's: it posts with ?dedup=1, and the collector drops a record whose
// run, item, node and ts it already holds.
package rivabridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
)

// Span attribute keys the bridge reads.
const (
	AttrRun    = "harshedge.run"
	AttrItem   = "harshedge.item"
	AttrNode   = "harshedge.node"
	AttrAction = "harshedge.action"
	AttrError  = "harshedge.error"
)

// Phase is the phase put on every record made from a span.
const Phase = "act"

// Event is one row of Riva's /api/events answer, as far as the bridge uses it.
type Event struct {
	ID        int64          `json:"id"`
	EventType string         `json:"event_type"`
	ToolName  string         `json:"tool_name"`
	Timestamp float64        `json:"timestamp"` // span start, unix seconds
	Metadata  map[string]any `json:"metadata"`
}

// Config is what a bridge needs.
type Config struct {
	RivaURL      string // e.g. http://127.0.0.1:8585
	CollectorURL string // e.g. http://collector.far.svc:8080
	Run          string // only events with this harshedge.run are sent
	StatePath    string // file holding the cursor; empty keeps it in memory
	// Hours and Limit bound the query. Riva returns the newest Limit events
	// of the last Hours, so both must cover the whole run.
	Hours  float64
	Limit  int
	Client *http.Client
	Logf   func(format string, a ...any)
}

// Bridge moves events from Riva to the collector.
type Bridge struct {
	cfg    Config
	cursor int64
}

// New returns a bridge that continues after the cursor stored at StatePath.
func New(cfg Config) (*Bridge, error) {
	if cfg.RivaURL == "" || cfg.CollectorURL == "" || cfg.Run == "" {
		return nil, fmt.Errorf("riva url, collector url and run id are required")
	}
	if cfg.Hours <= 0 {
		cfg.Hours = 24
	}
	if cfg.Limit <= 0 {
		cfg.Limit = 100000
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	b := &Bridge{cfg: cfg}
	if cfg.StatePath != "" {
		data, err := os.ReadFile(cfg.StatePath)
		switch {
		case err == nil:
			v, perr := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
			if perr != nil {
				return nil, fmt.Errorf("cursor file %s: %w", cfg.StatePath, perr)
			}
			b.cursor = v
		case !os.IsNotExist(err):
			return nil, err
		}
	}
	return b, nil
}

// Cursor is the id of the last event handed to the collector.
func (b *Bridge) Cursor() int64 { return b.cursor }

// ToRecord converts one event. ok is false for events that are not spans of
// this run or lack an item or action.
func ToRecord(e Event, run string) (rec collector.Record, ok bool) {
	if !strings.HasPrefix(e.EventType, "otlp:trace") {
		return rec, false
	}
	if attr(e, AttrRun) != run {
		return rec, false
	}
	item, action := attr(e, AttrItem), attr(e, AttrAction)
	if item == "" || action == "" {
		return rec, false
	}
	sum := sha256.Sum256([]byte(action))
	sec := int64(e.Timestamp)
	rec = collector.Record{
		Run: run, Item: item, OutputHash: hex.EncodeToString(sum[:])[:16],
		Node:  attr(e, AttrNode),
		TS:    time.Unix(sec, int64((e.Timestamp-float64(sec))*1e9)).UTC().Round(time.Millisecond),
		Phase: Phase, Error: attr(e, AttrError),
	}
	if rec.Error != "" {
		rec.OutputHash = "error"
	}
	return rec, true
}

func attr(e Event, key string) string {
	switch v := e.Metadata[key].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// Step fetches the events after the cursor and posts them. It returns how
// many records the collector accepted. On any error the cursor is unchanged.
func (b *Bridge) Step(ctx context.Context) (int, error) {
	events, err := b.fetch(ctx)
	if err != nil {
		return 0, fmt.Errorf("riva: %w", err)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	var recs []collector.Record
	last := b.cursor
	for _, e := range events {
		if e.ID <= b.cursor {
			continue
		}
		last = e.ID
		if rec, ok := ToRecord(e, b.cfg.Run); ok {
			recs = append(recs, rec)
		}
	}
	n := len(recs)
	if n > 0 {
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		for _, r := range recs {
			if err := enc.Encode(r); err != nil {
				return 0, err
			}
		}
		if err := b.post(ctx, &body); err != nil {
			return 0, fmt.Errorf("collector: %w", err)
		}
	}
	if last != b.cursor {
		if err := b.save(last); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Run calls Step every interval until ctx ends. Errors are logged and tried
// again: the link to the collector is expected to go away.
func (b *Bridge) Run(ctx context.Context, interval time.Duration) {
	for {
		n, err := b.Step(ctx)
		switch {
		case err != nil:
			b.cfg.Logf("riva-bridge: %v (cursor stays at %d)", err, b.cursor)
		case n > 0:
			b.cfg.Logf("riva-bridge: sent %d records, cursor %d", n, b.cursor)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (b *Bridge) fetch(ctx context.Context) ([]Event, error) {
	q := url.Values{}
	q.Set("type_prefix", "otlp:trace")
	q.Set("hours", strconv.FormatFloat(b.cfg.Hours, 'f', -1, 64))
	q.Set("limit", strconv.Itoa(b.cfg.Limit))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.cfg.RivaURL, "/")+"/api/events?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /api/events: %s", resp.Status)
	}
	var out struct {
		Events []Event `json:"events"`
		Error  string  `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, fmt.Errorf("%s", out.Error)
	}
	if len(out.Events) >= b.cfg.Limit {
		b.cfg.Logf("riva-bridge: Riva returned %d events, the query limit: older events may be cut off", len(out.Events))
	}
	return out.Events, nil
}

func (b *Bridge) post(ctx context.Context, body io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.cfg.CollectorURL, "/")+"/v1/results?dedup=1", body)
	if err != nil {
		return err
	}
	resp, err := b.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("POST /v1/results: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// save stores the cursor with a rename, so a power cut leaves the old or the
// new value and never half of one.
func (b *Bridge) save(v int64) error {
	b.cursor = v
	if b.cfg.StatePath == "" {
		return nil
	}
	tmp := b.cfg.StatePath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, v); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, b.cfg.StatePath)
}
