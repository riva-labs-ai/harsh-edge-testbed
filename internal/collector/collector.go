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

// Record is one unit of work reported by a workload.
type Record struct {
	Run        string    `json:"run"`
	Item       string    `json:"item"`
	OutputHash string    `json:"output_hash"`
	Node       string    `json:"node,omitempty"`
	TS         time.Time `json:"ts"`                    // when the workload produced it
	ReceivedAt time.Time `json:"received_at,omitempty"` // when the collector got it
}

// Validate checks the fields every record needs.
func (r Record) Validate() error {
	if r.Item == "" || r.OutputHash == "" {
		return errors.New("item and output_hash are required")
	}
	return nil
}

// Collector appends records to a JSON Lines file.
type Collector struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
}

// New returns a collector writing to w.
func New(w io.Writer) *Collector { return &Collector{w: w, now: time.Now} }

// Add stamps and stores one record.
func (c *Collector) Add(r Record) error {
	if err := r.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.ReceivedAt.IsZero() {
		r.ReceivedAt = c.now().UTC()
	}
	if r.TS.IsZero() {
		r.TS = r.ReceivedAt
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = c.w.Write(append(line, '\n'))
	return err
}

// Handler serves POST /v1/results (one JSON record, or one per line) and
// GET /healthz.
func (c *Collector) Handler() http.Handler {
	mux := http.NewServeMux()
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
			batch = append(batch, r)
		}
		if len(batch) == 0 {
			http.Error(w, "no records", http.StatusBadRequest)
			return
		}
		for _, r := range batch {
			if err := c.Add(r); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusAccepted)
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
