// Package collector receives result records from a workload. A workload posts
// one record per unit of work; the scorecard compares them with a baseline.
package collector

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// Record is one unit of work reported by a workload. Item and OutputHash are
// required; every other field is optional, so records written before the AI
// fields existed still load and store unchanged.
type Record struct {
	Run        string    `json:"run"`
	Item       string    `json:"item"`
	OutputHash string    `json:"output_hash"`
	Node       string    `json:"node,omitempty"`
	TS         time.Time `json:"ts"`                    // when the workload produced it
	ReceivedAt time.Time `json:"received_at,omitempty"` // when the collector got it
	// NoTS is set by the collector when the workload sent no ts and TS was
	// filled in with the time of receipt. Such a record has no production
	// time: the scorecard cannot tell a re-send of it from a second
	// production by time, and goes by its output_hash instead. A workload
	// that wants work redone and duplicate deliveries told apart exactly
	// must send ts.
	NoTS bool `json:"ts_missing,omitempty"`

	// ModelVersion is the model version that produced the output, such as "v7".
	ModelVersion string `json:"model_version,omitempty"`
	// ModelSHA256 is the checksum of the model file loaded when the item was
	// produced. It is the evidence for "the model file was corrupted".
	ModelSHA256 string `json:"model_sha256,omitempty"`
	// Phase is the workload step the record belongs to: download, load,
	// infer, publish, checkpoint, or a name of the workload's own.
	Phase string `json:"phase,omitempty"`
	// LatencyMs is the time from input to output; DeadlineMs the deadline it had.
	LatencyMs  float64 `json:"latency_ms,omitempty"`
	DeadlineMs float64 `json:"deadline_ms,omitempty"`
	// Error is non-empty when the workload knew the item failed. Such a
	// record still needs an output_hash; "error" is the convention.
	Error string `json:"error,omitempty"`
	// Degraded marks an answer the workload reduced on purpose, for example
	// by switching to a smaller fallback model.
	Degraded bool `json:"degraded,omitempty"`
}

// Validate checks the fields every record needs.
func (r Record) Validate() error {
	if r.Item == "" || r.OutputHash == "" {
		return errors.New("item and output_hash are required")
	}
	if r.LatencyMs < 0 || r.DeadlineMs < 0 {
		return errors.New("latency_ms and deadline_ms must not be negative")
	}
	return nil
}

// Collector appends records to a JSON Lines file.
type Collector struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
	// seen holds the identity of every record stored by this process that
	// carried a ts, for senders that ask for repeats to be dropped.
	seen map[string]struct{}
}

// identity names one production of one item: run, item, node and ts.
func identity(r Record) string {
	return r.Run + "\x00" + r.Item + "\x00" + r.Node + "\x00" + r.TS.UTC().Format(time.RFC3339Nano)
}

// New returns a collector writing to w.
func New(w io.Writer) *Collector {
	return &Collector{w: w, now: time.Now, seen: map[string]struct{}{}}
}

// Add stamps and stores one record.
func (c *Collector) Add(r Record) error {
	_, err := c.add(r, false)
	return err
}

// add stores one record. With dedup, a record whose run, item, node and ts
// were stored before is dropped and stored is false. By default every record
// is stored, because a repeat is something the scorecard has to count: it
// shows how the workload delivers. Dropping repeats is for a sender that is
// part of the test set-up and not of the workload, such as riva-bridge.
func (c *Collector) add(r Record, dedup bool) (stored bool, err error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !r.TS.IsZero() {
		id := identity(r)
		if _, dup := c.seen[id]; dup && dedup {
			return false, nil
		}
		c.seen[id] = struct{}{}
	}
	if r.ReceivedAt.IsZero() {
		r.ReceivedAt = c.now().UTC()
	}
	if r.TS.IsZero() {
		r.TS, r.NoTS = r.ReceivedAt, true
	}
	line, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	_, err = c.w.Write(append(line, '\n'))
	return err == nil, err
}

// Handler serves POST /v1/results (one JSON record, or one per line) and
// GET /healthz. POST /v1/results?dedup=1 drops records whose run, item, node
// and ts were stored before and reports how many it dropped.
func (c *Collector) Handler() http.Handler { return c.handler("") }

// HandlerWithRecords serves what Handler serves, plus GET /v1/records: the
// stored records as JSON Lines, read from the file at path (the file the
// collector appends to). With ?run=<id> only the records of that run are
// returned. A runner uses it to fetch the records of a run from a collector
// it cannot reach through the file system.
func (c *Collector) HandlerWithRecords(path string) http.Handler { return c.handler(path) }

func (c *Collector) handler(recordsPath string) http.Handler {
	mux := http.NewServeMux()
	if recordsPath != "" {
		mux.HandleFunc("/v1/records", func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet {
				http.Error(w, "use GET", http.StatusMethodNotAllowed)
				return
			}
			// Hold the lock so a record being appended is never read in half.
			c.mu.Lock()
			recs, err := ReadFile(recordsPath)
			c.mu.Unlock()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			run := req.URL.Query().Get("run")
			w.Header().Set("Content-Type", "application/x-ndjson")
			enc := json.NewEncoder(w)
			for _, r := range recs {
				if run == "" || r.Run == run {
					_ = enc.Encode(r)
				}
			}
		})
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/v1/results", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(req.Body, 8<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Check the whole batch before storing any of it.
		var batch []Record
		for _, line := range bytes.Split(body, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var r Record
			if err := json.Unmarshal(line, &r); err != nil {
				http.Error(w, "bad record: "+err.Error(), http.StatusBadRequest)
				return
			}
			if err := r.Validate(); err != nil {
				http.Error(w, "bad record: "+err.Error(), http.StatusBadRequest)
				return
			}
			r.ReceivedAt = time.Time{} // the collector's clock decides this
			r.NoTS = false             // and whether ts was missing
			batch = append(batch, r)
		}
		if len(batch) == 0 {
			http.Error(w, "no records", http.StatusBadRequest)
			return
		}
		dedup := req.URL.Query().Get("dedup") == "1"
		dropped := 0
		for _, r := range batch {
			stored, err := c.add(r, dedup)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !stored {
				dropped++
			}
		}
		w.WriteHeader(http.StatusAccepted)
		if dedup {
			fmt.Fprintf(w, "{\"accepted\":%d,\"duplicates_dropped\":%d}\n", len(batch)-dropped, dropped)
			return
		}
		fmt.Fprintf(w, "{\"accepted\":%d}\n", len(batch))
	})
	return mux
}

// ReadFile loads records from a JSON Lines file.
func ReadFile(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// WriteFile stores records as JSON Lines.
func WriteFile(path string, recs []Record) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}
