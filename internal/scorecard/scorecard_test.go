package scorecard

import (
	"strings"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

var start = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func rec(item, hash, node string, at float64) collector.Record {
	ts := start.Add(time.Duration(at * float64(time.Second)))
	return collector.Record{Item: item, OutputHash: hash, Node: node, TS: ts, ReceivedAt: ts}
}

func TestComputeHandCheckedCase(t *testing.T) {
	baseline := map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5"}
	tl := &compiler.Timeline{Profile: "test", RunDurationS: 100, Nodes: []string{"n1", "n2"}, Events: []compiler.Event{
		{T: 10, Dur: 10, Node: "n1", Kind: compiler.LinkDown}, // ends 20, next good n1 result at 26 -> 6s
		{T: 30, Dur: 5, Node: "n1", Kind: compiler.Reboot},    // ends 35, n1: 40 is wrong, 44 is good -> 9s
		{T: 50, Dur: 10, Node: "n2", Kind: compiler.PowerCut}, // ends 60, n2 never reports again
		{T: 95, Dur: 20, Node: "n1", Kind: compiler.LinkDown}, // runs past the end, not measured
		{T: 70, Dur: 0, Node: "n1", Kind: compiler.BitFlip},
	}}
	records := []collector.Record{
		rec("a", "1", "n1", 5),
		rec("b", "2", "n2", 6),
		rec("a", "1", "n1", 26),  // produced again: work redone
		rec("c", "X", "n1", 40),  // silent error
		rec("c", "3", "n1", 44),  // produced again, correct this time; item still counts as a silent error
		rec("zz", "9", "n1", 45), // not in the baseline
		rec("b", "2", "n2", 6),   // the same production delivered again: duplicate
	}
	records[6].ReceivedAt = start.Add(8 * time.Second)
	sc := Compute(Input{RunID: "r", Workload: "w", Start: start, Baseline: baseline, Records: records, Timeline: tl})

	check := func(name string, got, want any) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	check("delivered", sc.Delivered, 3)
	check("completed_pct", sc.CompletedPct, 60.0)
	check("missing", sc.Missing, 2)
	check("duplicates", sc.Duplicates, 1)
	check("records", sc.RecordsSeen, 7)
	check("fault source", sc.FaultSource, "planned")
	check("unknown", sc.Unknown, 1)
	check("silent errors", sc.SilentErrors, 1)
	check("silent error pct", sc.SilentErrorPct, 33.3)
	check("interruptions", sc.Interruptions, 2)
	check("work redone", sc.WorkRedone, 2)
	check("work redone per interruption", sc.WorkRedonePerInterruption, 1.0)
	check("recoveries", sc.Recoveries, 2)
	check("no result after", sc.NoResultAfter, 1)
	check("recovery median", sc.RecoveryMedianS, 7.5)
	check("recovery max", sc.RecoveryMaxS, 9.0)
	check("faults link_down", sc.Faults[compiler.LinkDown], 2)
}

func TestEmptyRun(t *testing.T) {
	sc := Compute(Input{Baseline: map[string]string{"a": "1"}, Timeline: &compiler.Timeline{RunDurationS: 10}})
	if sc.CompletedPct != 0 || sc.Missing != 1 || sc.SilentErrorPct != 0 || sc.WorkRedonePerInterruption != 0 {
		t.Errorf("%+v", sc)
	}
}

func TestHTMLReport(t *testing.T) {
	tl := &compiler.Timeline{Profile: "orbit-leo", RunDurationS: 100, TimeScale: 10, EnvDurationS: 1000, Nodes: []string{"n1"}, Events: []compiler.Event{
		{T: 10, Dur: 10, Node: "n1", Kind: compiler.LinkDown},
		{T: 70, Dur: 0, Node: "n1", Kind: compiler.BitFlip},
	}}
	a := Scorecard{RunID: "r", Profile: "orbit-leo", Workload: "naive <b>", BaselineItems: 5, CompletedPct: 60}
	b := Scorecard{RunID: "r", Profile: "orbit-leo", Workload: "resilient", BaselineItems: 5, CompletedPct: 100}
	html, err := HTML(tl, []Scorecard{a, b}, "Synthetic workload.")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<!DOCTYPE html>", "orbit-leo", "naive &lt;b&gt;", "resilient", "60%", "100%", "<svg", "Synthetic workload."} {
		if !strings.Contains(html, want) {
			t.Errorf("report is missing %q", want)
		}
	}
}

// A bit flip in a model file shows nothing unless the flipped node sends a
// record afterwards. The scorecard counts the flips that were followed by one.
func TestModelFlipsWithOutputAfter(t *testing.T) {
	baseline := map[string]string{"a": "1", "b": "2", "c": "3"}
	tl := &compiler.Timeline{Profile: "test", RunDurationS: 100, Nodes: []string{"n1", "n2"}, Events: []compiler.Event{
		{T: 10, Node: "n1", Kind: compiler.ModelFileFlip}, // n1 produces again at 20
		{T: 30, Node: "n2", Kind: compiler.ModelFileFlip}, // n2 produced only before it
		{T: 25, Node: "n1", Kind: compiler.ModelFileFlip}, // n1 produced nothing after 20
	}}
	records := []collector.Record{rec("a", "1", "n1", 5), rec("b", "2", "n2", 6), rec("c", "3", "n1", 20)}
	sc := Compute(Input{RunID: "r", Workload: "w", Start: start, Baseline: baseline, Records: records, Timeline: tl})
	if sc.ModelFlips == nil || sc.ModelFlips.Applied != 3 || sc.ModelFlips.WithOutputAfter != 1 {
		t.Fatalf("model flips = %+v, want 3 applied, 1 with output after", sc.ModelFlips)
	}
	// No flip in the run: the number is left out.
	tl.Events = []compiler.Event{{T: 10, Node: "n1", Kind: compiler.BitFlip}}
	if sc = Compute(Input{RunID: "r", Workload: "w", Start: start, Baseline: baseline, Records: records, Timeline: tl}); sc.ModelFlips != nil {
		t.Fatalf("model flips = %+v in a run without one", sc.ModelFlips)
	}
}
