package sim

import (
	"reflect"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

var start = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func quiet(nodes int, dur float64) *compiler.Timeline {
	return &compiler.Timeline{Profile: "quiet", RunDurationS: dur, TimeScale: 1, EnvDurationS: dur, Nodes: compiler.NodeNames(nodes), NormalBudgetPct: 100}
}

func score(t *testing.T, tl *compiler.Timeline, w Workload) scorecard.Scorecard {
	t.Helper()
	recs, err := Run(tl, w, start, "r")
	if err != nil {
		t.Fatal(err)
	}
	return scorecard.Compute(scorecard.Input{RunID: "r", Workload: w.Variant, Start: start, Baseline: Baseline(w.Items), Records: recs, Timeline: tl})
}

func TestFaultFreeRunIsPerfect(t *testing.T) {
	for _, v := range []string{Naive, Resilient} {
		sc := score(t, quiet(3, 600), Workload{Variant: v, Items: 300})
		if sc.CompletedPct != 100 || sc.Duplicates != 0 || sc.WorkRedone != 0 || sc.SilentErrors != 0 || sc.Missing != 0 || sc.CaughtErrors != 0 {
			t.Errorf("%s: %+v", v, sc)
		}
	}
}

func TestThroughputMatchesBudget(t *testing.T) {
	// One node at a 50% budget for 100s with 2 CPU-seconds per item: 25 items.
	tl := quiet(1, 100)
	tl.NormalBudgetPct = 50
	sc := score(t, tl, Workload{Variant: Naive, Items: 1000})
	if sc.Delivered != 25 {
		t.Errorf("delivered %d, want 25", sc.Delivered)
	}
}

func TestLinkOutageDelaysButLosesNothing(t *testing.T) {
	tl := quiet(1, 200)
	tl.Events = []compiler.Event{{T: 10, Dur: 50, Node: "node-1", Kind: compiler.LinkDown}}
	recs, _ := Run(tl, Workload{Variant: Naive, Items: 50}, start, "r")
	if len(recs) != 50 {
		t.Fatalf("got %d records", len(recs))
	}
	for _, r := range recs {
		off := r.ReceivedAt.Sub(start).Seconds()
		if off > 10 && off < 60 {
			t.Fatalf("record received at %vs during the outage", off)
		}
	}
}

func TestRebootNaiveRedoesResilientResumes(t *testing.T) {
	tl := quiet(1, 400)
	tl.Events = []compiler.Event{{T: 100, Dur: 20, Node: "node-1", Kind: compiler.Reboot}}
	naive := score(t, tl, Workload{Variant: Naive, Items: 100})
	// 50 items sent before the reboot are done again afterwards. That is
	// work redone, not duplicate delivery: each record arrives once.
	if naive.WorkRedone != 50 || naive.WorkRedonePerInterruption != 50 || naive.Duplicates != 0 || naive.CompletedPct != 100 {
		t.Errorf("naive: %+v", naive)
	}
	res := score(t, tl, Workload{Variant: Resilient, Items: 100})
	if res.WorkRedone != 0 || res.Duplicates != 0 || res.CompletedPct != 100 {
		t.Errorf("resilient: %+v", res)
	}
	if naive.CauseLinks == nil || naive.CauseLinks.ByProblem[scorecard.ProblemRedone] != 50 || naive.CauseLinks.ByFault[compiler.Reboot] != 50 {
		t.Errorf("naive cause links: %+v", naive.CauseLinks)
	}
	if res.CauseLinks != nil {
		t.Errorf("resilient cause links: %+v", res.CauseLinks)
	}
}

func TestRebootDuringOutageLosesNaiveBuffer(t *testing.T) {
	tl := quiet(1, 120)
	tl.Events = []compiler.Event{
		{T: 0, Dur: 200, Node: "node-1", Kind: compiler.LinkDown}, // never connects
		{T: 50, Dur: 10, Node: "node-1", Kind: compiler.PowerCut},
	}
	if recs, _ := Run(tl, Workload{Variant: Naive, Items: 20}, start, "r"); len(recs) != 0 {
		t.Errorf("no link, so nothing should arrive; got %d", len(recs))
	}
}

func TestBitFlipSilentErrors(t *testing.T) {
	tl := quiet(1, 400)
	tl.Events = []compiler.Event{{T: 100, Dur: 0, Node: "node-1", Kind: compiler.BitFlip}}
	w := Workload{Items: 100, FlipHitsOutputPct: 100}
	w.Variant = Naive
	naive := score(t, tl, w)
	// 50 items are done by t=100; the other 50 come from a corrupted model.
	if naive.SilentErrors != 50 {
		t.Errorf("naive silent errors = %d, want 50", naive.SilentErrors)
	}
	w.Variant = Resilient
	res := score(t, tl, w)
	// The flip lands between items or during one; at most the item in flight is wrong.
	if res.SilentErrors > 1 || res.CompletedPct != 100 {
		t.Errorf("resilient: %+v", res)
	}
}

func TestBuiltinProfilesRunAndAreDeterministic(t *testing.T) {
	for _, name := range profile.Builtin() {
		p, _ := profile.Load(name)
		p.TimeScale = 10
		tl, err := compiler.Compile(p, compiler.NodeNames(3), 6*3600)
		if err != nil {
			t.Fatal(err)
		}
		w := Workload{Variant: Resilient, Items: AutoItems(tl, 2)}
		a := score(t, tl, w)
		b := score(t, tl, w)
		if a.CompletedPct != b.CompletedPct || a.RecordsSeen != b.RecordsSeen || a.SilentErrors != b.SilentErrors {
			t.Errorf("%s: two runs differ", name)
		}
		if a.RecordsSeen == 0 {
			t.Errorf("%s: no records at all", name)
		}
	}
}

func TestRejectsBadWorkload(t *testing.T) {
	if _, err := Run(quiet(1, 10), Workload{Variant: "x", Items: 1}, start, "r"); err == nil {
		t.Error("want error for unknown variant")
	}
	if _, err := Run(quiet(1, 10), Workload{Variant: Naive}, start, "r"); err == nil {
		t.Error("want error for zero items")
	}
}

// scoreAI scores a run the way an AI run is scored: the baseline, the model
// checksums and the item nodes come from the records of a fault-free run, and
// the faults are the ones the run applied.
func scoreAI(t *testing.T, tl *compiler.Timeline, w Workload) (scorecard.Scorecard, []collector.Record, []compiler.Event) {
	t.Helper()
	calm := *tl
	calm.Events = nil
	calm.Heat.ThrottleAtC = 0
	base, err := Run(&calm, Workload{Variant: Naive, Items: w.Items, WorkS: w.WorkS}, start, "base")
	if err != nil {
		t.Fatal(err)
	}
	recs, applied, err := RunApplied(tl, w, start, "r")
	if err != nil {
		t.Fatal(err)
	}
	in := scorecard.Input{RunID: "r", Workload: w.Variant, Start: start, Records: recs, Timeline: tl, Applied: applied}
	scorecard.ExpectedFromRecords(base).Fill(&in)
	return scorecard.Compute(in), recs, applied
}

func TestRecordsCarryModelFields(t *testing.T) {
	recs, err := Run(quiet(2, 100), Workload{Variant: Resilient, Items: 20, DeadlineS: 5}, start, "r")
	if err != nil || len(recs) != 20 {
		t.Fatalf("%v, %d records", err, len(recs))
	}
	for _, r := range recs {
		if r.ModelVersion != ModelVersion || r.ModelSHA256 != ModelSHA256() || r.Phase != "infer" || r.Error != "" || r.Degraded {
			t.Fatalf("model fields: %+v", r)
		}
		// 2.1 CPU-seconds per item in whole-second steps: 2 or 3 seconds.
		if r.LatencyMs < 2000 || r.LatencyMs > 3000 || r.DeadlineMs != 5000 {
			t.Fatalf("latency: %+v", r)
		}
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	if len(ModelSHA256()) != 64 {
		t.Errorf("model checksum %q is not a sha256", ModelSHA256())
	}
	// Without a deadline the records carry none.
	recs, _ = Run(quiet(1, 100), Workload{Variant: Naive, Items: 5}, start, "r")
	if recs[0].DeadlineMs != 0 || recs[0].LatencyMs != 2000 {
		t.Errorf("naive record: %+v", recs[0])
	}
}

func TestBitFlipNaiveCorruptedResilientCaught(t *testing.T) {
	tl := quiet(1, 400)
	tl.Events = []compiler.Event{{T: 100, Dur: 0, Node: "node-1", Kind: compiler.BitFlip}}
	naive, recs, applied := scoreAI(t, tl, Workload{Variant: Naive, Items: 100, FlipHitsOutputPct: 100})
	// The naive variant never checks: 50 wrong outputs, each with a model
	// checksum that shows why.
	if naive.SilentErrors != 50 || naive.CaughtErrors != 0 || !reflect.DeepEqual(naive.WrongByCause, map[string]int{scorecard.CauseModelCorrupted: 50}) {
		t.Errorf("naive: %+v", naive)
	}
	wrong := 0
	for _, r := range recs {
		if r.ModelSHA256 != ModelSHA256() {
			wrong++
		}
	}
	if wrong != 50 {
		t.Errorf("%d naive records carry a wrong model checksum, want 50", wrong)
	}
	if l := naive.CauseLinks; l == nil || l.ByProblem[scorecard.ProblemWrong] != 50 || l.ByFault["model_file_flip"] != 50 || l.ByCause[scorecard.CauseModelCorrupted] != 50 {
		t.Errorf("naive cause links: %+v", l)
	}
	if naive.FaultSource != "applied" || naive.Faults["model_file_flip"] != 1 || naive.Faults[compiler.BitFlip] != 1 || len(applied) != 2 {
		t.Errorf("applied events: %v, faults %v", applied, naive.Faults)
	}

	res, recs, _ := scoreAI(t, tl, Workload{Variant: Resilient, Items: 100, FlipHitsOutputPct: 100})
	// The resilient variant checks before each item: it reports the mismatch
	// once, reloads and carries on. At most the item in flight is wrong.
	if res.CaughtErrors != 1 || res.Failed != 0 || res.SilentErrors > 1 || res.CompletedPct != 100 || res.WorkRedone != 0 {
		t.Errorf("resilient: %+v", res)
	}
	caught := 0
	for _, r := range recs {
		if r.Error != "" {
			caught++
			if r.Phase != "load" || r.OutputHash != "error" || r.ModelSHA256 == ModelSHA256() || r.ModelSHA256 == "" {
				t.Errorf("error record: %+v", r)
			}
		}
	}
	if caught != 1 {
		t.Errorf("%d error records, want 1", caught)
	}
	if res.Coverage == nil || len(res.Coverage.Phases) != 2 {
		t.Errorf("resilient phases: %+v", res.Coverage)
	}
}

func TestRunAppliedReportsThrottleIntervals(t *testing.T) {
	tl := quiet(1, 600)
	tl.Events = []compiler.Event{{T: 300, Dur: 20, Node: "node-1", Kind: compiler.Reboot}}
	tl.Heat = profile.Heat{AmbientC: 20, RiseCPerS: 1, CoolPerS: 0.01, ThrottleAtC: 60, ResumeAtC: 50, ThrottleCapPct: 25}
	sc, recs, applied := scoreAI(t, tl, Workload{Variant: Resilient, Items: 1000, DeadlineS: 4})
	var throttles []compiler.Event
	for i, e := range applied {
		if e.Kind == "throttle" {
			throttles = append(throttles, e)
			if e.Dur <= 0 || e.End() > tl.RunDurationS || e.Params["cap_pct"] != 25 {
				t.Errorf("throttle interval: %+v", e)
			}
		}
		if i > 0 && e.T < applied[i-1].T {
			t.Errorf("applied events are not sorted at %d", i)
		}
	}
	if len(throttles) == 0 {
		t.Fatalf("no throttle interval in %v", applied)
	}
	if len(applied) != len(throttles)+1 || len(tl.Events) != 1 {
		t.Errorf("applied should be the plan plus the throttle intervals: %v", applied)
	}
	// At a 25% cap an item takes about 8.4s against a 4s deadline.
	d := sc.Deadlines
	if d == nil || d.Missed == 0 || d.ThrottledSamples == 0 || d.NormalSamples == 0 || d.P95ThrottledMs <= d.P95NormalMs {
		t.Errorf("deadlines: %+v", d)
	}
	if sc.Faults["throttle"] != len(throttles) {
		t.Errorf("faults: %v", sc.Faults)
	}
	// Run returns the same records and does not report the events.
	again, err := Run(tl, Workload{Variant: Resilient, Items: 1000, DeadlineS: 4}, start, "r")
	if err != nil || !reflect.DeepEqual(again, recs) {
		t.Errorf("Run and RunApplied differ: %v", err)
	}
}

func TestRunsAreDeterministicRecordForRecord(t *testing.T) {
	p, err := profile.Load("remote-site")
	if err != nil {
		t.Skip("no remote-site profile:", err)
	}
	p.TimeScale = 10
	tl, err := compiler.Compile(p, compiler.NodeNames(3), 6*3600)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{Naive, Resilient} {
		w := Workload{Variant: v, Items: AutoItems(tl, 2)}
		a, ea, _ := RunApplied(tl, w, start, "r")
		b, eb, _ := RunApplied(tl, w, start, "r")
		if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(ea, eb) {
			t.Errorf("%s: two runs differ", v)
		}
	}
}

func TestBuiltinProfilesSeparateNaiveFromResilient(t *testing.T) {
	// The split of work redone from duplicates must leave the two variants
	// clearly apart on every builtin profile that interrupts nodes.
	for _, name := range profile.Builtin() {
		p, _ := profile.Load(name)
		p.TimeScale = 10
		tl, err := compiler.Compile(p, compiler.NodeNames(3), 6*3600)
		if err != nil {
			t.Fatal(err)
		}
		items := AutoItems(tl, 2)
		naive, _, _ := scoreAI(t, tl, Workload{Variant: Naive, Items: items})
		res, _, _ := scoreAI(t, tl, Workload{Variant: Resilient, Items: items})
		t.Logf("%s: naive redone %d dup %d silent %d %v caught %d completed %g%% | resilient redone %d dup %d silent %d %v caught %d completed %g%%",
			name, naive.WorkRedone, naive.Duplicates, naive.SilentErrors, naive.WrongByCause, naive.CaughtErrors, naive.CompletedPct,
			res.WorkRedone, res.Duplicates, res.SilentErrors, res.WrongByCause, res.CaughtErrors, res.CompletedPct)
		if res.WorkRedone != 0 || res.Duplicates != 0 || naive.Duplicates != 0 {
			t.Errorf("%s: resilient redone %d, duplicates %d / %d", name, res.WorkRedone, res.Duplicates, naive.Duplicates)
		}
		if naive.Interruptions > 0 && naive.WorkRedone <= res.WorkRedone {
			t.Errorf("%s: naive redid %d items over %d interruptions, resilient %d", name, naive.WorkRedone, naive.Interruptions, res.WorkRedone)
		}
		if naive.SilentErrors < res.SilentErrors || naive.CaughtErrors != 0 {
			t.Errorf("%s: silent errors naive %d resilient %d, naive caught %d", name, naive.SilentErrors, res.SilentErrors, naive.CaughtErrors)
		}
		if n := naive.WrongByCause[scorecard.CauseModelCorrupted]; n != naive.SilentErrors {
			t.Errorf("%s: %d of %d naive silent errors traced to the model file", name, n, naive.SilentErrors)
		}
	}
}

func TestPlannedModelFileFlipAlwaysCorrupts(t *testing.T) {
	tl := quiet(1, 400)
	tl.Events = []compiler.Event{{T: 100, Node: "node-1", Kind: "model_file_flip"}}
	// The chance for ordinary bit flips plays no part.
	naive, _, applied := scoreAI(t, tl, Workload{Variant: Naive, Items: 100, FlipHitsOutputPct: 0.0001})
	if naive.SilentErrors != 50 || naive.WrongByCause[scorecard.CauseModelCorrupted] != 50 {
		t.Errorf("naive: %+v", naive)
	}
	if len(applied) != 1 {
		t.Errorf("the planned flip must not be reported twice: %v", applied)
	}
	res, _, _ := scoreAI(t, tl, Workload{Variant: Resilient, Items: 100, FlipHitsOutputPct: 0.0001})
	if res.CaughtErrors != 1 || res.SilentErrors > 1 || res.CompletedPct != 100 {
		t.Errorf("resilient: %+v", res)
	}
}

// The synthetic workload cannot update its model, so the model_published
// events of the timeline are not in the applied list and the scorecard
// reports no update outcome and no stale output for it. Every built-in
// profile has a model section; 48h at 20x publishes several versions.
func TestModelPublishedIsNotApplied(t *testing.T) {
	p, err := profile.Load("drone-fleet")
	if err != nil {
		t.Fatal(err)
	}
	p.TimeScale = 20
	tl, err := compiler.Compile(p, compiler.NodeNames(3), 48*3600)
	if err != nil {
		t.Fatal(err)
	}
	planned := 0
	for _, e := range tl.Events {
		if e.Kind == compiler.ModelPublished {
			planned++
		}
	}
	if planned == 0 {
		t.Fatal("the timeline publishes no model version: the test shows nothing")
	}
	for _, v := range []string{Naive, Resilient} {
		recs, applied, err := RunApplied(tl, Workload{Variant: v, Items: 600}, start, "r")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range applied {
			if e.Kind == compiler.ModelPublished {
				t.Fatalf("%s: applied list holds %+v", v, e)
			}
		}
		if len(applied) < len(tl.Events)-planned {
			t.Errorf("%s: %d applied events, the plan has %d besides the publications", v, len(applied), len(tl.Events)-planned)
		}
		sc := scorecard.Compute(scorecard.Input{Start: start, Baseline: Baseline(600), Records: recs, Timeline: tl, Applied: applied})
		if sc.Updates != nil || sc.FleetSpread == nil || sc.FleetSpread.NonLatestOutputs != 0 || sc.WrongByCause[scorecard.CauseStaleModel] != 0 {
			t.Errorf("%s: updates %+v, spread %+v, by cause %v", v, sc.Updates, sc.FleetSpread, sc.WrongByCause)
		}
	}
}
