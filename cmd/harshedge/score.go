package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/gaps"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/runner"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

const clusterNote = "Real workload on a cluster. The faults counted, linked and drawn here are the ones the runner applied, with times from its own clock (applied.json), not the plan. A power cut stops every process on the node at once but never loses data already handed to write(), so a missing fsync cannot be detected."

const plannedNote = "Real workload, scored against the planned timeline: no applied-faults log was given, so fault times are the plan's and may differ from what the workload really saw."

// scored is everything needed to score one real run and write its directory.
type scored struct {
	ID, Workload, Kind string
	Start              time.Time
	Records, Baseline  []collector.Record
	Timeline           *compiler.Timeline
	Applied            *runner.Applied // nil: score against the plan
	Dir                string
	// Inputs are the files the run was read from. A file of the run directory
	// that is one of them is left as it is, never written back: the records
	// in memory may be a filtered part of it.
	Inputs []string
}

// isInput reports whether path is one of the input files.
func (s scored) isInput(path string) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	for _, in := range s.Inputs {
		if ist, err := os.Stat(in); err == nil && os.SameFile(st, ist) {
			return true
		}
	}
	return false
}

// writeScored computes the scorecard and the gap report and writes
// timeline.json, records.jsonl, baseline.jsonl, run.json, report.json and
// report.html into the run directory (and applied.json when there is a log).
func writeScored(s scored) (runFile, error) {
	if len(s.Baseline) == 0 {
		return runFile{}, errors.New("the baseline has no records")
	}
	in := scorecard.Input{RunID: s.ID, Workload: s.Workload, Start: s.Start, Records: s.Records, Timeline: s.Timeline}
	exp := scorecard.ExpectedFromRecords(s.Baseline)
	exp.Fill(&in)
	note := plannedNote
	shown := *s.Timeline
	if s.Applied != nil {
		in.Applied = s.Applied.Events
		// The run ended when the runner says it did, not when the plan did.
		in.RunEndS = s.Applied.DurationS
		note = clusterNote
		// The page draws the faults as applied.
		shown.Events = append([]compiler.Event(nil), s.Applied.Events...)
		sort.SliceStable(shown.Events, func(i, j int) bool { return shown.Events[i].T < shown.Events[j].T })
	}
	rf := runFile{ID: s.ID, CreatedAt: time.Now().UTC().Truncate(time.Second), Kind: s.Kind, Note: note,
		Cards: []scorecard.Scorecard{scorecard.Compute(in)}}
	report := reportFile{ID: rf.ID, Kind: rf.Kind, Cards: rf.Cards, Gaps: gaps.DiagnoseAll(rf.Cards)}
	if s.Applied != nil {
		report.Drift = runner.Drift(s.Applied)
	}
	html, err := reportHTML(&shown, rf.Cards, note)
	if err != nil {
		return rf, err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return rf, err
	}
	for name, v := range map[string]any{"timeline.json": s.Timeline, "run.json": rf, "report.json": report} {
		if name == "timeline.json" && s.isInput(filepath.Join(s.Dir, name)) {
			continue
		}
		if err := writeJSONFile(filepath.Join(s.Dir, name), v); err != nil {
			return rf, err
		}
	}
	if path := filepath.Join(s.Dir, "applied.json"); s.Applied != nil && !s.isInput(path) {
		if err := runner.WriteApplied(path, s.Applied); err != nil {
			return rf, err
		}
	}
	if path := filepath.Join(s.Dir, "records.jsonl"); !s.isInput(path) {
		if err := collector.WriteFile(path, s.Records); err != nil {
			return rf, err
		}
	}
	if path := filepath.Join(s.Dir, "baseline.jsonl"); !s.isInput(path) {
		if err := collector.WriteFile(path, s.Baseline); err != nil {
			return rf, err
		}
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "report.html"), []byte(html), 0o644); err != nil {
		return rf, err
	}
	return rf, nil
}

// printScored prints what a scored run directory holds.
func printScored(tl *compiler.Timeline, rf runFile, applied *runner.Applied, dir string) {
	printCards(tl, rf)
	fmt.Print("\n", gaps.Text(gaps.DiagnoseAll(rf.Cards)))
	if applied != nil {
		fmt.Print("\nApplied against planned fault times:\n", runner.DriftText(applied))
		printSkipped(applied)
	}
	fmt.Printf("\nreport: %s\n", filepath.Join(dir, "report.html"))
}

// holdsRun reports whether a directory already holds the result of a run.
func holdsRun(dir string) bool {
	for _, name := range []string{"run.json", "applied.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func cmdScore(args []string) error {
	fs := flag.NewFlagSet("score", flag.ContinueOnError)
	records := fs.String("records", "", "records of the run, JSON Lines (required)")
	baseline := fs.String("baseline", "", "records of a fault-free run, JSON Lines (required); records for several model versions may be in one file")
	timeline := fs.String("timeline", "", "the compiled timeline, from \"harshedge plan -format json\" (required)")
	applied := fs.String("applied", "", "applied-faults log written by \"harshedge run\" (applied.json); without it the plan is scored")
	workload := fs.String("workload", "workload", "name of the workload shown on the scorecard")
	runID := fs.String("run-id", "", "run id (default: the log's, else the run field of the first record)")
	only := fs.String("run", "", "use only the records whose run field has this value (default: all records in the file)")
	start := fs.String("start", "", "start of the run, RFC 3339 (default: the log's start time, else the time of the earliest record)")
	outDir := fs.String("out", "", "directory for the result (default: .harshedge/runs/<run-id>, or .harshedge/runs/<run-id>-rescored when that directory already holds a run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *records == "" || *baseline == "" || *timeline == "" {
		return errors.New("-records, -baseline and -timeline are required")
	}
	recs, err := collector.ReadFile(*records)
	if err != nil {
		return err
	}
	if *only != "" {
		kept := recs[:0]
		for _, r := range recs {
			if r.Run == *only {
				kept = append(kept, r)
			}
		}
		recs = kept
	}
	base, err := collector.ReadFile(*baseline)
	if err != nil {
		return err
	}
	var tl compiler.Timeline
	if err := readJSONFile(*timeline, &tl); err != nil {
		return fmt.Errorf("timeline: %w", err)
	}
	s := scored{ID: *runID, Workload: *workload, Kind: "score", Records: recs, Baseline: base, Timeline: &tl,
		Inputs: []string{*records, *baseline, *timeline, *applied}}
	if *applied != "" {
		if s.Applied, err = runner.ReadApplied(*applied); err != nil {
			return err
		}
		s.Start = s.Applied.StartedAt
		if s.ID == "" {
			s.ID = s.Applied.RunID
		}
	}
	if *start != "" {
		if s.Start, err = time.Parse(time.RFC3339, *start); err != nil {
			return fmt.Errorf("bad -start %q: use RFC 3339, for example 2026-12-03T10:00:00Z", *start)
		}
	}
	if s.Start.IsZero() {
		for _, r := range recs {
			if !r.TS.IsZero() && (s.Start.IsZero() || r.TS.Before(s.Start)) {
				s.Start = r.TS
			}
		}
		if s.Start.IsZero() {
			return errors.New("no start time: the records carry no ts; pass -start or -applied")
		}
		fmt.Fprintf(os.Stderr, "note: no start time given, using the earliest record (%s)\n", s.Start.Format(time.RFC3339))
	}
	if s.ID == "" && len(recs) > 0 {
		s.ID = recs[0].Run
	}
	if s.ID == "" {
		s.ID = time.Now().UTC().Format("20060102-150405") + "-score"
	}
	s.Dir = *outDir
	if s.Dir == "" {
		s.Dir = filepath.Join(stateDir, "runs", s.ID)
		// Never replace the result of the run itself by a re-score of it.
		if holdsRun(s.Dir) {
			s.Dir += "-rescored"
			fmt.Fprintf(os.Stderr, "note: %s already holds a run; writing to %s (pass -out to choose)\n", filepath.Join(stateDir, "runs", s.ID), s.Dir)
		}
	}
	rf, err := writeScored(s)
	if err != nil {
		return err
	}
	if *outDir == "" {
		_ = os.WriteFile(filepath.Join(stateDir, "latest"), []byte(s.Dir+"\n"), 0o644)
	}
	printScored(&tl, rf, s.Applied, s.Dir)
	return nil
}
