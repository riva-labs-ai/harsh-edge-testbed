package scorecard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// with returns a copy of a record after applying a change.
func with(r collector.Record, f func(*collector.Record)) collector.Record {
	f(&r)
	return r
}

func ver(v, sha string) func(*collector.Record) {
	return func(r *collector.Record) { r.ModelVersion, r.ModelSHA256 = v, sha }
}

func timed(latency, deadline float64) func(*collector.Record) {
	return func(r *collector.Record) { r.LatencyMs, r.DeadlineMs = latency, deadline }
}

func published(t float64, node string, version float64) compiler.Event {
	return compiler.Event{T: t, Node: node, Kind: "model_published", Params: map[string]float64{"version": version}}
}

func same(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func hashes(items ...string) map[string]string {
	m := map[string]string{}
	for _, it := range items {
		m[it] = "h"
	}
	return m
}

func TestWorkRedoneIsNotDuplicateDelivery(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Events: []compiler.Event{{T: 10, Dur: 5, Node: "n1", Kind: compiler.Reboot}}}
	again := rec("a", "h", "n1", 5)
	again.ReceivedAt = start.Add(9 * time.Second)
	sc := Compute(Input{Start: start, Baseline: hashes("a", "b"), Timeline: tl, Records: []collector.Record{
		rec("a", "h", "n1", 5),
		again,                   // same item, node and ts: delivered twice
		again,                   // and a third time
		rec("b", "h", "n1", 6),  // first production of b
		rec("b", "h", "n1", 20), // b produced again later
		rec("b", "h", "n2", 20), // and once more on another node
	}})
	same(t, "duplicates", sc.Duplicates, 2)
	same(t, "work redone", sc.WorkRedone, 2)
	same(t, "work redone per interruption", sc.WorkRedonePerInterruption, 2.0)
	same(t, "delivered", sc.Delivered, 2)
}

func TestCaughtErrorsAndDegraded(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Events: []compiler.Event{{T: 0, Dur: 6, Node: "n1", Kind: compiler.LinkDown}}}
	fail := func(r *collector.Record) { r.OutputHash, r.Error = "error", "out of memory" }
	small := func(r *collector.Record) { r.Degraded, r.ModelVersion = true, "v1-small" }
	sc := Compute(Input{
		Start: start, Timeline: tl, Baseline: hashes("a", "b", "c", "d", "e"),
		BaselineByVersion: map[string]map[string]string{"v1-small": {"d": "ds", "e": "es"}},
		Records: []collector.Record{
			with(rec("a", "", "n1", 7), fail), // caught, then done properly
			rec("a", "h", "n1", 8),
			with(rec("b", "", "n1", 9), fail),     // caught and never completed
			with(rec("c", "cs", "n1", 10), small), // degraded, nothing to compare with
			with(rec("d", "ds", "n1", 11), small), // degraded and right for the fallback model
			with(rec("e", "XX", "n1", 12), small), // degraded and wrong even for the fallback model
		},
	})
	same(t, "delivered", sc.Delivered, 4)
	same(t, "completed", sc.CompletedPct, 80.0)
	same(t, "caught errors", sc.CaughtErrors, 2)
	same(t, "failed", sc.Failed, 1)
	same(t, "missing", sc.Missing, 0)
	same(t, "degraded", sc.Degraded, 3)
	same(t, "silent errors", sc.SilentErrors, 1)
	same(t, "unverified", sc.Unverified, 0)
	same(t, "work redone", sc.WorkRedone, 0) // an error record is not a production
	// The outage ends at 6; the error at 7 is not a result, the record at 8 is.
	same(t, "recovery", sc.RecoveryMedianS, 2.0)
}

func TestExpectedFromRecords(t *testing.T) {
	e := ExpectedFromRecords([]collector.Record{
		with(rec("a", "a1", "n1", 1), ver("v1", "s1")),
		with(rec("b", "b1", "n2", 2), ver("v1", "s1")),
		with(rec("a", "zzz", "n1", 3), ver("v1", "other")), // a later record for the same pair is ignored
		with(rec("a", "a2", "n1", 4), ver("v2", "s2")),
		with(rec("c", "error", "n1", 5), func(r *collector.Record) { r.Error = "boom" }), // skipped
		rec("update:v3", "s3", "n1", 6),
		rec("update:v2", "not-used", "n1", 7), // a record already gave v2's checksum
		rec("d", "d0", "", 8),                 // no version, no node
	})
	same(t, "items", e.Items, map[string]string{"a": "a1", "b": "b1", "d": "d0"})
	same(t, "by version", e.ByVersion, map[string]map[string]string{"v1": {"a": "a1", "b": "b1"}, "v2": {"a": "a2"}})
	same(t, "checksums", e.ModelSHA256, map[string]string{"v1": "s1", "v2": "s2", "v3": "s3"})
	same(t, "nodes", e.Nodes, map[string]string{"a": "n1", "b": "n2"})

	var in Input
	e.Fill(&in)
	same(t, "filled baseline", in.Baseline, e.Items)
	same(t, "filled by version", in.BaselineByVersion, e.ByVersion)
	same(t, "filled checksums", in.ModelChecksums, e.ModelSHA256)
	same(t, "filled nodes", in.ItemNodes, e.Nodes)
}

func TestBaselineByModelVersion(t *testing.T) {
	in := Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100},
		Baseline:          map[string]string{"a": "a1", "b": "b1"},
		BaselineByVersion: map[string]map[string]string{"v1": {"a": "a1", "b": "b1"}, "v2": {"a": "a2"}},
		ModelChecksums:    map[string]string{"v1": "s1", "v2": "s2"},
	}
	score := func(recs ...collector.Record) Scorecard {
		in.Records = recs
		return Compute(in)
	}
	// A newer version is compared with its own expected hash.
	sc := score(with(rec("a", "a2", "n1", 5), ver("v2", "s2")))
	same(t, "newer version, right hash", [3]int{sc.Delivered, sc.SilentErrors, sc.Unverified}, [3]int{1, 0, 0})
	sc = score(with(rec("a", "a2", "n1", 5), ver("2", ""))) // "2" and "v2" name the same version
	same(t, "version spelled 2", [3]int{sc.Delivered, sc.SilentErrors, sc.Unverified}, [3]int{1, 0, 0})
	sc = score(with(rec("a", "a1", "n1", 5), ver("v2", "s2"))) // v1's answer from v2 is wrong
	same(t, "newer version, wrong hash", sc.SilentErrors, 1)
	// No expected hash for (b, v2) and no evidence either way: unverified.
	sc = score(with(rec("b", "b2", "n1", 5), ver("v2", "s2")))
	same(t, "uncovered pair", [3]int{sc.Delivered, sc.SilentErrors, sc.Unverified}, [3]int{1, 0, 1})
	// The same record with a wrong model checksum is a silent error.
	sc = score(with(rec("b", "b2", "n1", 5), ver("v2", "bad")))
	same(t, "uncovered pair, corrupted model", [2]int{sc.SilentErrors, sc.Unverified}, [2]int{1, 0})
	same(t, "cause", sc.WrongByCause, map[string]int{CauseModelCorrupted: 1})
	// And so is one from a version older than the published one.
	in.Applied = []compiler.Event{published(1, "", 3)}
	sc = score(with(rec("b", "b2", "n1", 5), ver("v2", "s2")))
	same(t, "uncovered pair, stale model", [2]int{sc.SilentErrors, sc.Unverified}, [2]int{1, 0})
	same(t, "cause", sc.WrongByCause, map[string]int{CauseStaleModel: 1})
	in.Applied = nil
	// Records without a version still use the plain baseline.
	sc = score(rec("a", "a1", "n1", 5), rec("b", "zz", "n1", 6))
	same(t, "no version", [3]int{sc.Delivered, sc.SilentErrors, sc.Unverified}, [3]int{2, 1, 0})
	same(t, "baseline items", sc.BaselineItems, 2)
}

func TestAppliedEventsReplaceThePlan(t *testing.T) {
	tl := &compiler.Timeline{Profile: "p", RunDurationS: 100, Nodes: []string{"n1"}, Events: []compiler.Event{
		{T: 10, Dur: 10, Node: "n1", Kind: compiler.LinkDown},
	}}
	recs := []collector.Record{rec("a", "h", "n1", 5), rec("b", "h", "n1", 32)}
	planned := Compute(Input{Start: start, Baseline: hashes("a", "b"), Timeline: tl, Records: recs})
	same(t, "planned source", planned.FaultSource, "planned")
	same(t, "planned faults", planned.Faults, map[string]int{compiler.LinkDown: 1})
	same(t, "planned recovery", planned.RecoveryMaxS, 12.0)

	// The outage really started late and ran long, and the node throttled.
	applied := Compute(Input{Start: start, Baseline: hashes("a", "b"), Timeline: tl, Records: recs, Applied: []compiler.Event{
		{T: 12, Dur: 18, Node: "n1", Kind: compiler.LinkDown},
		{T: 40, Dur: 5, Node: "n1", Kind: "throttle"},
		{T: 50, Node: "n1", Kind: "model_file_flip"},
	}})
	same(t, "applied source", applied.FaultSource, "applied")
	same(t, "applied faults", applied.Faults, map[string]int{compiler.LinkDown: 1, "throttle": 1, "model_file_flip": 1})
	same(t, "applied recovery", applied.RecoveryMaxS, 2.0)

	// An empty applied list means no fault was applied at all.
	none := Compute(Input{Start: start, Baseline: hashes("a", "b"), Timeline: tl, Records: recs, Applied: []compiler.Event{}})
	same(t, "empty applied list", [2]any{none.FaultSource, len(none.Faults)}, [2]any{"applied", 0})
}

func TestWrongAnswersByCause(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2"}}
	applied := []compiler.Event{
		{T: 20, Dur: 10, Node: "n1", Kind: "throttle"},
		published(50, "", 2),
		{T: 60, Dur: 10, Node: "n2", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 30}},
	}
	sc := Compute(Input{
		Start: start, Timeline: tl, Applied: applied,
		Baseline:       hashes("a", "b", "c", "d", "e", "f", "g", "h", "i"),
		ModelChecksums: map[string]string{"v1": "s1", "v2": "s2"},
		Records: []collector.Record{
			with(rec("a", "X", "n1", 5), ver("v1", "bad")),                       // wrong checksum
			with(rec("b", "X", "n1", 25), ver("v1", "s1")),                       // inside the throttle interval
			with(rec("c", "X", "n1", 60), ver("v1", "s1")),                       // v2 was published at 50
			with(rec("d", "X", "n1", 25), ver("v1", "bad")),                      // corrupted wins over throttled
			with(rec("e", "X", "n2", 40), ver("v2", "s2")),                       // no evidence at all
			with(rec("f", "X", "n2", 65), ver("v2", "s2")),                       // inside power_low
			with(rec("g", "h", "n1", 26), ver("v1", "bad")),                      // right answer: not counted, whatever the checksum
			with(with(rec("h", "X", "n1", 31), ver("v1", "s1")), timed(2000, 0)), // produced from 29 to 31, throttle ended at 30
			with(rec("i", "X", "n2", 25), ver("v1", "s1")),                       // n1's throttle does not count for n2
		},
	})
	same(t, "silent errors", sc.SilentErrors, 8)
	same(t, "by cause", sc.WrongByCause, map[string]int{CauseModelCorrupted: 2, CauseStaleModel: 1, CauseDuringThrottle: 3, CauseOther: 2})
}

func TestDeadlines(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Events: []compiler.Event{{T: 20, Dur: 10, Node: "n1", Kind: "throttle"}}}
	late := with(rec("c", "h", "n1", 25), timed(900, 500))
	sc := Compute(Input{Start: start, Timeline: tl, Baseline: hashes("a", "b", "c", "d", "e", "f", "g"), Records: []collector.Record{
		with(rec("a", "h", "n1", 5), timed(100, 500)),
		with(rec("b", "h", "n1", 10), timed(200, 500)),
		late, // throttled and late
		late, // delivered twice: counted once
		with(rec("d", "h", "n1", 28), timed(400, 500)), // throttled, in time
		with(rec("e", "h", "n1", 50), timed(600, 500)), // late with no throttling
		rec("f", "h", "n1", 55),                        // no latency reported
		with(rec("g", "h", "n1", 60), timed(50, 0)),    // latency but no deadline
	}})
	d := sc.Deadlines
	if d == nil {
		t.Fatal("no deadline numbers")
	}
	same(t, "deadlines", *d, Deadlines{Items: 5, Missed: 2, MissedThrottled: 1, MissedPct: 40, ThrottledSamples: 2, NormalSamples: 4, P95ThrottledMs: 900, P95NormalMs: 600})
}

// TestUpdateCaughtAndRecovered: a node that refuses a model file that fails
// its checksum, downloads the next version and works again was not broken. A
// node that sent wrong results in between, or never recovered, was.
func TestUpdateCaughtAndRecovered(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2", "n3"}}
	failed := func(node string, at float64) collector.Record {
		return with(rec("update:v1", "none", node, at), func(r *collector.Record) { r.Error = "checksum" })
	}
	sc := Compute(Input{
		Start: start, Timeline: tl, Applied: []compiler.Event{published(5, "", 1), published(20, "", 2)},
		Baseline:       hashes("i1", "i2", "i3", "i4"),
		ModelChecksums: map[string]string{"v1": "s1", "v2": "s2"},
		Records: []collector.Record{
			failed("n1", 30), rec("update:v2", "s2", "n1", 50), rec("i1", "h", "n1", 60), // caught, then recovered on v2
			failed("n2", 30), rec("i2", "X", "n2", 40), rec("update:v2", "s2", "n2", 50), rec("i3", "h", "n2", 60), // a wrong result in between
			failed("n3", 30), rec("update:v2", "s2", "n3", 50), // never worked again
		},
	})
	got := map[string]string{}
	for _, o := range sc.Updates.Outcomes {
		got[o.Version+"/"+o.Node] = o.Outcome
	}
	same(t, "outcomes", got, map[string]string{
		"v1/n1": UpdateRolledBack, "v1/n2": UpdateBroken, "v1/n3": UpdateBroken,
		"v2/n1": UpdateApplied, "v2/n2": UpdateApplied, "v2/n3": UpdateBroken,
	})
}

func TestUpdateOutcomes(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2", "n3", "n4"}}
	in := Input{
		Start: start, Timeline: tl, Applied: []compiler.Event{published(20, "", 2)},
		Baseline:       hashes("i1", "i2", "i3", "i4", "i5", "i6"),
		ModelChecksums: map[string]string{"v1": "s1", "v2": "s2"},
		Records: []collector.Record{
			rec("update:v2", "s2", "n1", 30), rec("i1", "h", "n1", 40), // loaded v2, valid result after
			rec("update:v2", "s1", "n2", 30), rec("i2", "h", "n2", 40), // back on v1's file, valid result after
			rec("i3", "h", "n3", 40),                                                             // never reported an attempt, still working
			rec("i5", "h", "n4", 10), rec("update:v2", "s2", "n4", 30), rec("i4", "X", "n4", 40), // only wrong results after
			with(rec("update:v2", "error", "n5", 30), func(r *collector.Record) { r.Error = "download failed" }), rec("i6", "h", "n5", 45),
		},
	}
	sc := Compute(in)
	u := sc.Updates
	if u == nil {
		t.Fatal("no update outcomes")
	}
	got := map[string]string{}
	for _, o := range u.Outcomes {
		got[o.Version+"/"+o.Node] = o.Outcome
	}
	same(t, "outcomes", got, map[string]string{
		"v2/n1": UpdateApplied, "v2/n2": UpdateRolledBack, "v2/n3": UpdateLeftOnOld, "v2/n4": UpdateBroken, "v2/n5": UpdateRolledBack,
	})
	same(t, "counts", [4]int{u.Applied, u.RolledBack, u.LeftOnOld, u.Broken}, [4]int{1, 2, 1, 1})
	same(t, "update records", sc.UpdateRecords, 4)
	same(t, "update records are not items", [2]int{sc.Unknown, sc.Delivered}, [2]int{0, 6})
	same(t, "first outcome", u.Outcomes[0], UpdateOutcome{Version: "v2", Node: "n1", Outcome: UpdateApplied, PublishedAtS: 20, Attempted: true, AttemptAtS: 30})
}

func TestUpdateOutcomesWithoutEventsOrChecksums(t *testing.T) {
	// Versions come from the update records; with no published checksum the
	// attempt's model_version decides. n1 moves to v2 at 30 and to v3 at 50,
	// and its only valid result comes at 60. Nothing valid came while it was
	// on v2, but it sent nothing wrong either and went straight on to v3: two
	// updates in quick succession, both applied.
	sc := Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1"}}, Baseline: hashes("i1"),
		Records: []collector.Record{
			with(rec("update:v2", "s2", "n1", 30), ver("v2", "")),
			with(rec("update:v3", "s3", "n1", 50), ver("v3", "")),
			rec("i1", "h", "n1", 60),
		},
	})
	if sc.Updates == nil {
		t.Fatal("no update outcomes")
	}
	same(t, "outcomes", sc.Updates.Outcomes, []UpdateOutcome{
		{Version: "v2", Node: "n1", Outcome: UpdateApplied, PublishedAtS: 30, Attempted: true, AttemptAtS: 30},
		{Version: "v3", Node: "n1", Outcome: UpdateApplied, PublishedAtS: 50, Attempted: true, AttemptAtS: 50},
	})
	// An event for one node leaves the other nodes out. A node that sent no
	// update record did not attempt the update: left on old, never broken.
	sc = Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2"}}, Baseline: hashes("i1"),
		Applied: []compiler.Event{published(5, "n2", 2)},
	})
	same(t, "one node", sc.Updates.Outcomes, []UpdateOutcome{{Version: "v2", Node: "n2", Outcome: UpdateLeftOnOld, PublishedAtS: 5}})
}

func TestFleetVersionSpread(t *testing.T) {
	v := func(item, node, version string, at float64) collector.Record {
		return with(rec(item, "h", node, at), ver(version, ""))
	}
	in := Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2"}}, Baseline: hashes("a", "b", "c", "d", "e", "f", "g"), Records: []collector.Record{
		v("a", "n1", "v1", 10), v("b", "n2", "v1", 10),
		v("c", "n1", "v2", 20), v("d", "n2", "v1", 20), // split from 20
		v("e", "n2", "v2", 50), // together again at 50: 30s
		v("f", "n1", "v3", 60), // split from 60
		v("g", "n2", "v2", 70), // still split at the end of the run: 40s
		with(v("g", "n2", "tiny", 71), func(r *collector.Record) { r.Degraded = true }), // a fallback model is not a version
		rec("update:v9", "s9", "n2", 72),                                                // nor is an update record an output
	}}
	sc := Compute(in)
	if sc.FleetSpread == nil {
		t.Fatal("no fleet spread")
	}
	// Without model_published events the latest version is the highest one
	// reported so far: d (v1 at 20) and g (v2 at 70) are behind.
	same(t, "spread", *sc.FleetSpread, FleetSpread{Versions: []string{"v1", "v2", "v3"}, LongestSplitS: 40, LongestSplitStartS: 60, Outputs: 7, NonLatestOutputs: 2, NonLatestPct: 28.6})

	// With events, v3 is published only at 75, so g is not behind.
	in.Applied = []compiler.Event{published(15, "", 2), published(75, "", 3)}
	sc = Compute(in)
	same(t, "non-latest with events", [2]any{sc.FleetSpread.NonLatestOutputs, sc.FleetSpread.NonLatestPct}, [2]any{1, 14.3})

	// Records without a model_version give no spread at all.
	sc = Compute(Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 100}, Baseline: hashes("a"), Records: []collector.Record{rec("a", "h", "n1", 1)}})
	if sc.FleetSpread != nil || sc.Deadlines != nil || sc.Updates != nil || sc.Coverage != nil || sc.WrongByCause != nil || sc.CauseLinks != nil {
		t.Errorf("a clean run of plain records must not grow AI numbers: %+v", sc)
	}
}

func TestCauseLinks(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2"}, Events: []compiler.Event{
		{T: 10, Dur: 5, Node: "n1", Kind: compiler.Reboot},
		{T: 30, Dur: 10, Node: "n1", Kind: compiler.LinkDown},
		published(44, "", 1), // not a fault
	}}
	twice := rec("c", "h", "n1", 45)
	twice.ReceivedAt = start.Add(47 * time.Second)
	sc := Compute(Input{
		Start: start, Timeline: tl, Baseline: hashes("a", "b", "c", "d", "m"), ItemNodes: map[string]string{"m": "n1"},
		Records: []collector.Record{
			rec("a", "h", "n1", 5),
			rec("a", "h", "n1", 20), // produced again 5s after the reboot ended
			rec("b", "X", "n1", 35), // wrong while the link was down
			rec("c", "h", "n1", 45),
			twice, // delivered again at 47, 7s after the outage ended
			with(rec("d", "h", "n2", 50), timed(900, 500)), // late on a node with no faults
		},
	})
	l := sc.CauseLinks
	if l == nil {
		t.Fatal("no cause links")
	}
	same(t, "links", l.Links, []CauseLink{
		{Item: "a", Problem: ProblemRedone, Node: "n1", AtS: 20, Fault: compiler.Reboot, FaultAtS: 10, GapS: 5},
		{Item: "b", Problem: ProblemWrong, Node: "n1", AtS: 35, Cause: CauseDuringLinkDown, Fault: compiler.LinkDown, FaultAtS: 30, GapS: 0},
		{Item: "c", Problem: ProblemDuplicate, Node: "n1", AtS: 47, Fault: compiler.LinkDown, FaultAtS: 30, GapS: 7},
		{Item: "d", Problem: ProblemLate, Node: "n2", AtS: 50, Cause: CauseOther},
		{Item: "m", Problem: ProblemMissing, Node: "n1", AtS: 100, Fault: compiler.LinkDown, FaultAtS: 30, GapS: 60},
	})
	same(t, "total", l.Total, 5)
	same(t, "by problem", l.ByProblem, map[string]int{ProblemRedone: 1, ProblemWrong: 1, ProblemDuplicate: 1, ProblemLate: 1, ProblemMissing: 1})
	same(t, "by cause", l.ByCause, map[string]int{CauseDuringLinkDown: 1, CauseOther: 1})
	same(t, "by fault", l.ByFault, map[string]int{compiler.Reboot: 1, compiler.LinkDown: 3, "none": 1})
	same(t, "truncated", l.Truncated, false)
}

func TestCauseLinksAreCappedButCountsAreExact(t *testing.T) {
	baseline := map[string]string{}
	for i := 0; i < MaxCauseLinks+50; i++ {
		baseline[fmt.Sprintf("item-%03d", i)] = "h"
	}
	sc := Compute(Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 100}, Baseline: baseline})
	l := sc.CauseLinks
	same(t, "total", l.Total, MaxCauseLinks+50)
	same(t, "listed", len(l.Links), MaxCauseLinks)
	same(t, "truncated", l.Truncated, true)
	same(t, "by problem", l.ByProblem, map[string]int{ProblemMissing: MaxCauseLinks + 50})
	same(t, "by fault", l.ByFault, map[string]int{"none": MaxCauseLinks + 50})
	same(t, "first listed", l.Links[0].Item, "item-000") // a stable order
}

// TestCoveragePowerCutCountsForTheStepBefore: a workload that reports "load"
// at every start must not hide its power cuts from the step they interrupted.
func TestCoveragePowerCutCountsForTheStepBefore(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1"}, Events: []compiler.Event{
		{T: 30, Dur: 10, Node: "n1", Kind: compiler.PowerCut},
		{T: 80, Dur: 10, Node: "n1", Kind: compiler.Reboot}, // nothing reported after it
	}}
	ph := func(item, phase string, at float64) collector.Record {
		return with(rec(item, "h", "n1", at), func(r *collector.Record) { r.Phase = phase })
	}
	sc := Compute(Input{Start: start, Timeline: tl, Baseline: hashes("a"), Records: []collector.Record{
		ph("x1", "infer", 10), ph("x2", "infer", 20), // the cut at 30 interrupts this step
		ph("x3", "load", 45), // the first record after power-on
		ph("x4", "infer", 46), ph("x5", "checkpoint", 60),
	}})
	same(t, "coverage", sc.Coverage.Phases, []PhaseCoverage{
		{Phase: "checkpoint", Records: 1},
		{Phase: "infer", Records: 3, PowerHits: 1},
		{Phase: "load", Records: 1, PowerHits: 1},
	})
}

func TestCoverage(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2"}, Events: []compiler.Event{
		{T: 20, Dur: 10, Node: "n1", Kind: compiler.LinkDown},
		{T: 50, Dur: 5, Node: "n1", Kind: compiler.Reboot},
		{T: 0, Dur: 100, Node: "n2", Kind: compiler.LinkDown},
		{T: 70, Dur: 5, Node: "n2", Kind: compiler.PowerCut},
		{T: 90, Dur: 5, Node: "n1", Kind: compiler.PowerCut}, // after n1's last record: reaches nothing
	}}
	ph := func(item, node, phase string, at float64) collector.Record {
		return with(rec(item, "h", node, at), func(r *collector.Record) { r.Phase = phase })
	}
	sc := Compute(Input{Start: start, Timeline: tl, Baseline: hashes("a"), Records: []collector.Record{
		ph("x1", "n1", "download", 10),                     // spans 0-10: before every fault
		ph("x2", "n1", "infer", 25),                        // spans 10-25: the outage at 20
		ph("x3", "n1", "infer", 40),                        // spans 25-40: the same outage, counted once
		ph("x4", "n1", "load", 60),                         // spans 40-60: the reboot at 50
		with(ph("x5", "n1", "infer", 65), timed(20000, 0)), // 20s of latency reach back to 45: the reboot too
		ph("x6", "n2", "checkpoint", 80),                   // spans 0-80: n2's outage and power cut
	}})
	c := sc.Coverage
	if c == nil {
		t.Fatal("no coverage")
	}
	same(t, "coverage", *c, Coverage{Covered: 2, CoveredPct: 50, Phases: []PhaseCoverage{
		{Phase: "checkpoint", Records: 1, LinkDownHits: 1, PowerHits: 1, Covered: true},
		{Phase: "download", Records: 1},
		{Phase: "infer", Records: 3, LinkDownHits: 1, PowerHits: 1, Covered: true},
		{Phase: "load", Records: 1, PowerHits: 1},
	}})
}

func TestScorecardJSON(t *testing.T) {
	// A plain run keeps its JSON free of the optional AI keys.
	plain, _ := json.Marshal(Compute(Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 10}, Baseline: hashes("a"), Records: []collector.Record{rec("a", "h", "n1", 1)}}))
	for _, key := range []string{"wrong_by_cause", "deadlines", "updates", "fleet_version_spread", "cause_links", "coverage"} {
		if strings.Contains(string(plain), key) {
			t.Errorf("plain scorecard has %q: %s", key, plain)
		}
	}
	for _, key := range []string{`"work_redone_items":0`, `"duplicate_records":0`, `"caught_error_items":0`, `"degraded_items":0`, `"fault_source":"planned"`} {
		if !strings.Contains(string(plain), key) {
			t.Errorf("plain scorecard lacks %s: %s", key, plain)
		}
	}
	// An AI run round-trips through JSON unchanged.
	sc := richCard()
	data, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	var back Scorecard
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	same(t, "round trip", back, sc)
	for _, key := range []string{"wrong_by_cause", "deadlines", "updates", "fleet_version_spread", "cause_links", "coverage"} {
		if !strings.Contains(string(data), `"`+key+`"`) {
			t.Errorf("AI scorecard lacks %q", key)
		}
	}
}

// richCard scores a small run that has every AI number.
func richCard() Scorecard {
	tl := &compiler.Timeline{Profile: "remote-site", RunDurationS: 100, Nodes: []string{"n1"}}
	return Compute(Input{
		RunID: "r", Workload: "naive", Start: start, Timeline: tl,
		Applied: []compiler.Event{
			published(5, "", 2),
			{T: 20, Dur: 10, Node: "n1", Kind: "throttle"},
			{T: 40, Dur: 5, Node: "n1", Kind: compiler.PowerCut},
			{T: 60, Dur: 5, Node: "n1", Kind: compiler.LinkDown},
			{T: 70, Node: "n1", Kind: "model_file_flip"},
		},
		Baseline: hashes("a", "b", "c"), ModelChecksums: map[string]string{"v2": "s2"},
		Records: []collector.Record{
			with(rec("update:v2", "s2", "n1", 10), func(r *collector.Record) { r.Phase = "load" }),
			with(with(rec("a", "h", "n1", 25), ver("v2", "s2")), func(r *collector.Record) { r.Phase, r.LatencyMs, r.DeadlineMs = "infer", 900, 500 }),
			with(with(rec("b", "X", "n1", 75), ver("v2", "bad")), func(r *collector.Record) { r.Phase, r.LatencyMs, r.DeadlineMs = "infer", 100, 500 }),
		},
	})
}

func TestHTMLReportShowsAINumbers(t *testing.T) {
	sc := richCard()
	tl := &compiler.Timeline{Profile: "remote-site", RunDurationS: 100, TimeScale: 1, EnvDurationS: 100, Nodes: []string{"n1"}, Events: []compiler.Event{
		published(5, "", 2),
		{T: 20, Dur: 10, Node: "n1", Kind: "throttle"},
		{T: 70, Node: "n1", Kind: "model_file_flip"},
		{T: 80, Dur: 2, Node: "n1", Kind: "something_new"},
	}}
	plain := Scorecard{Workload: "resilient", BaselineItems: 3, CompletedPct: 100}
	html, err := HTML(tl, []Scorecard{sc, plain}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Wrong answers by cause", "1 model_corrupted",
		"Deadline misses", "50% (1 of 2); p95 900ms throttled, 100ms otherwise",
		"Update outcome", "1 applied, 0 rolled back, 0 left on old, 0 broken",
		"Fleet version spread", "longest split 0s; 0% non-latest (0 of 2); versions v2",
		"Cause links", "Cause links: naive", "Showing 3 of 3", "model_file_flip at 70s",
		"Coverage", "50% (1 of 2 steps) - infer: 1 link, 1 power; load: 0 link, 0 power", "Too few faults",
		"not reported", // the plain scorecard beside it
		"heat throttle", "model file flip", "model published", `class="throttle"`, `class="mflip"`, `class="pub"`, `class="otherfault"`,
		"1 model_file_flip, 1 model_published, 1 something_new, 1 throttle",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("report is missing %q", want)
		}
	}
	// A report of plain scorecards has none of the AI rows.
	html, err = HTML(&compiler.Timeline{Profile: "p", RunDurationS: 100, Nodes: []string{"n1"}}, []Scorecard{plain}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, not := range []string{"Wrong answers by cause", "Deadline misses", "Update outcome", "Fleet version spread", "Cause links", "Coverage", "Caught, degraded"} {
		if strings.Contains(html, not) {
			t.Errorf("plain report has %q", not)
		}
	}
}

// A node that never reported an attempt is left on old even when it sent no
// result after the publication: without an attempt nothing was broken.
func TestNoAttemptIsNeverBroken(t *testing.T) {
	sc := Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1"}},
		Applied: []compiler.Event{published(90, "n1", 2)}, Baseline: hashes("a"),
		Records: []collector.Record{with(rec("a", "h", "n1", 85), ver("v1", ""))},
	})
	same(t, "outcomes", sc.Updates.Outcomes, []UpdateOutcome{{Version: "v2", Node: "n1", Outcome: UpdateLeftOnOld, PublishedAtS: 90}})
	same(t, "broken", sc.Updates.Broken, 0)
}

// Two successful updates in quick succession: the first has no result of its
// own before the second begins. It is applied, not broken. With a wrong
// result in between, or with no valid result ever after, it stays broken.
func TestQuickSuccessiveUpdates(t *testing.T) {
	sc := Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2", "n3", "n4"}},
		Applied:        []compiler.Event{published(10, "", 2), published(22, "", 3)},
		Baseline:       hashes("a", "b", "c", "d"),
		ModelChecksums: map[string]string{"v2": "s2", "v3": "s3"},
		Records: []collector.Record{
			rec("update:v2", "s2", "n1", 20), rec("update:v3", "s3", "n1", 23), rec("a", "h", "n1", 30),
			rec("update:v2", "s2", "n2", 20), rec("b", "X", "n2", 21), rec("update:v3", "s3", "n2", 23), rec("c", "h", "n2", 30),
			rec("update:v2", "s2", "n3", 20), rec("update:v3", "s3", "n3", 23),
			rec("update:v2", "bad", "n4", 20), rec("update:v3", "s3", "n4", 23), rec("d", "h", "n4", 30),
		},
	})
	got := map[string]string{}
	for _, o := range sc.Updates.Outcomes {
		got[o.Version+"/"+o.Node] = o.Outcome
	}
	same(t, "outcomes", got, map[string]string{
		"v2/n1": UpdateApplied, "v3/n1": UpdateApplied,
		"v2/n2": UpdateBroken, "v3/n2": UpdateApplied,
		"v2/n3": UpdateBroken, "v3/n3": UpdateBroken,
		"v2/n4": UpdateRolledBack, "v3/n4": UpdateApplied,
	})
}

// A deadline miss under throttle on a node still running the old model is
// late because of the throttle. A stale model does not make an item late.
func TestLateCauseIgnoresStaleModel(t *testing.T) {
	sc := Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1"}},
		Applied:        []compiler.Event{published(5, "n1", 2), {T: 10, Dur: 50, Node: "n1", Kind: "throttle"}},
		Baseline:       hashes("a", "b"),
		ModelChecksums: map[string]string{"v1": "s1"},
		Records: []collector.Record{
			with(with(rec("a", "h", "n1", 30), ver("v1", "s1")), timed(900, 500)),  // late, throttled, old model
			with(with(rec("b", "h", "n1", 80), ver("v1", "bad")), timed(900, 500)), // late, not throttled, corrupted file
		},
	})
	same(t, "missed", [2]int{sc.Deadlines.Missed, sc.Deadlines.MissedThrottled}, [2]int{2, 1})
	same(t, "by cause", sc.CauseLinks.ByCause, map[string]int{CauseDuringThrottle: 1, CauseOther: 1})
	same(t, "first link", sc.CauseLinks.Links[0], CauseLink{Item: "a", Problem: ProblemLate, Node: "n1", AtS: 30, Cause: CauseDuringThrottle, Fault: "throttle", FaultAtS: 10})
}

// Two spellings of one version must not make the result depend on map order.
func TestVersionSpellingsMergeTheSameWayEveryTime(t *testing.T) {
	in := Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100},
		BaselineByVersion: map[string]map[string]string{"v2": {"a": "x"}, "2": {"a": "y"}},
		ModelChecksums:    map[string]string{"v2": "s", "2": "t", "V2": "u"},
		Records:           []collector.Record{with(rec("a", "y", "n1", 5), ver("v2", "t"))},
	}
	for i := 0; i < 200; i++ {
		sc := Compute(in)
		// "2" sorts first and wins: hash y is right, checksum t is right.
		if sc.SilentErrors != 0 || sc.Delivered != 1 || sc.WrongByCause != nil {
			t.Fatalf("call %d: silent errors %d, by cause %v", i, sc.SilentErrors, sc.WrongByCause)
		}
	}
	// A baseline never holds two spellings in the first place.
	e := ExpectedFromRecords([]collector.Record{
		with(rec("a", "x", "n1", 1), ver("v2", "")),
		with(rec("a", "y", "n1", 2), ver("2", "")),
		rec("update:2", "sum", "n1", 3),
		rec("update:V2", "other", "n1", 4),
	})
	same(t, "by version", e.ByVersion, map[string]map[string]string{"v2": {"a": "x"}})
	same(t, "checksums", e.ModelSHA256, map[string]string{"v2": "sum"})
}

// Without a timeline the end of the run is the latest of the event ends and
// the record times; RunEndS overrides it.
func TestRunEndWithoutTimeline(t *testing.T) {
	in := Input{
		Start: start, Baseline: hashes("a", "b"), ItemNodes: map[string]string{"b": "n1"},
		Applied: []compiler.Event{
			{T: 10, Dur: 5, Node: "n1", Kind: compiler.LinkDown},
			{T: 50, Dur: 100, Node: "n1", Kind: compiler.PowerCut},
		},
		Records: []collector.Record{rec("a", "h", "n1", 5)},
	}
	sc := Compute(in)
	same(t, "no result after", sc.NoResultAfter, 1) // the link outage; the power cut ran to the end
	same(t, "missing link", sc.CauseLinks.Links, []CauseLink{{Item: "b", Problem: ProblemMissing, Node: "n1", AtS: 150, Fault: compiler.PowerCut, FaultAtS: 50}})

	in.RunEndS = 60
	sc = Compute(in)
	same(t, "missing link, run end given", sc.CauseLinks.Links[0].AtS, 60.0)
	same(t, "no result after, run end given", sc.NoResultAfter, 1)

	// The fleet split lasts to the given end, not to the last record.
	sc = Compute(Input{Start: start, Baseline: hashes("a", "b"), RunEndS: 90, Records: []collector.Record{
		with(rec("a", "h", "n1", 10), ver("v1", "")), with(rec("b", "h", "n2", 20), ver("v2", "")),
	}})
	same(t, "split", [2]float64{sc.FleetSpread.LongestSplitStartS, sc.FleetSpread.LongestSplitS}, [2]float64{20, 70})
}

// The first record that showed a problem is the first by production time,
// whatever order the records arrived in.
func TestCauseLinksUseProductionOrder(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1"}, Events: []compiler.Event{{T: 20, Dur: 5, Node: "n1", Kind: compiler.PowerCut}}}
	sc := Compute(Input{Start: start, Timeline: tl, Baseline: hashes("a", "b"), Records: []collector.Record{
		rec("a", "h", "n1", 40), // produced again after the cut, delivered first
		rec("a", "h", "n1", 10), // the original, spooled and delivered late
		rec("b", "X", "n1", 50), // a later wrong record given before the first one
		rec("b", "X", "n1", 15),
	}})
	same(t, "links", sc.CauseLinks.Links, []CauseLink{
		{Item: "b", Problem: ProblemWrong, Node: "n1", AtS: 15, Cause: CauseOther},
		{Item: "a", Problem: ProblemRedone, Node: "n1", AtS: 40, Fault: compiler.PowerCut, FaultAtS: 20, GapS: 15},
		{Item: "b", Problem: ProblemRedone, Node: "n1", AtS: 50, Fault: compiler.PowerCut, FaultAtS: 20, GapS: 25},
	})
}

// An event with an empty node is for every node: coverage counts it once per
// phase and every node gets its own recovery time.
func TestFleetWideEvent(t *testing.T) {
	ph := func(p string) func(*collector.Record) { return func(r *collector.Record) { r.Phase = p } }
	sc := Compute(Input{
		Start: start, Timeline: &compiler.Timeline{RunDurationS: 100, Nodes: []string{"n1", "n2", "n3"}},
		Applied:  []compiler.Event{{T: 20, Dur: 5, Kind: compiler.PowerCut}},
		Baseline: hashes("a", "b", "c", "d"),
		Records: []collector.Record{
			with(rec("a", "h", "n1", 10), ph("infer")), with(rec("b", "h", "n1", 40), ph("load")),
			with(rec("c", "h", "n2", 10), ph("infer")), with(rec("d", "h", "n2", 45), ph("load")),
		},
	})
	for _, p := range sc.Coverage.Phases {
		if p.PowerHits != 1 {
			t.Errorf("phase %s: %d power hits for one event", p.Phase, p.PowerHits)
		}
	}
	// n1 after 15s, n2 after 20s, n3 never reported.
	same(t, "recoveries", [2]int{sc.Recoveries, sc.NoResultAfter}, [2]int{2, 1})
	same(t, "recovery", [2]float64{sc.RecoveryMedianS, sc.RecoveryMaxS}, [2]float64{17.5, 20})
	same(t, "interruptions", sc.Interruptions, 1)
}

// A record sent without a ts has no production time. The same result sent
// twice is a duplicate delivery, not work redone.
func TestRecordsWithoutTS(t *testing.T) {
	noTS := func(r *collector.Record) { r.NoTS = true }
	sc := Compute(Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 100}, Baseline: hashes("a", "b"), Records: []collector.Record{
		with(rec("a", "h", "n1", 5), noTS),
		with(rec("a", "h", "n1", 9), noTS), // the same result received again
		with(rec("b", "h", "n1", 6), noTS),
		with(rec("b", "X", "n1", 8), noTS), // another result: a second production
	}})
	same(t, "duplicates and redone", [2]int{sc.Duplicates, sc.WorkRedone}, [2]int{1, 1})
	same(t, "by problem", sc.CauseLinks.ByProblem, map[string]int{ProblemDuplicate: 1, ProblemRedone: 1, ProblemWrong: 1})
}

// Missing items are split into lost (the node went on to later work) and
// not reached (the tail the node never got to).
func TestMissingLostAndNotReached(t *testing.T) {
	var base []collector.Record
	for i, node := range []string{"n1", "n2", "n1", "n2", "n1", "n2", "n1", "n2"} {
		base = append(base, rec(fmt.Sprintf("i%d", i), "h", node, float64(i)))
	}
	in := Input{Start: start, Timeline: &compiler.Timeline{RunDurationS: 100}, Records: []collector.Record{
		rec("i0", "h", "n1", 1), rec("i4", "h", "n1", 3), // n1 skipped i2, never reached i6
		rec("i1", "h", "n2", 1), // n2 never reached i3, i5, i7
	}}
	ExpectedFromRecords(base).Fill(&in)
	sc := Compute(in)
	same(t, "missing, lost, not reached", [3]int{sc.Missing, sc.MissingLost, sc.MissingNotReached}, [3]int{5, 1, 4})
	var lost, tail []string
	for _, l := range sc.CauseLinks.Links {
		if l.NotReached {
			tail = append(tail, l.Item)
		} else {
			lost = append(lost, l.Item)
		}
	}
	same(t, "lost", lost, []string{"i2"})
	same(t, "not reached", tail, []string{"i3", "i5", "i6", "i7"})
	same(t, "lost listed first", sc.CauseLinks.Links[0].Item, "i2")

	// Without the order every missing item counts as lost.
	in.ItemOrder = nil
	sc = Compute(in)
	same(t, "no order", [3]int{sc.Missing, sc.MissingLost, sc.MissingNotReached}, [3]int{5, 5, 0})
}
