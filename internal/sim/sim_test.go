package sim

import (
	"testing"
	"time"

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
		if sc.CompletedPct != 100 || sc.Duplicates != 0 || sc.SilentErrors != 0 || sc.Missing != 0 {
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
	// 50 items sent before the reboot are done again afterwards.
	if naive.Duplicates != 50 || naive.CompletedPct != 100 {
		t.Errorf("naive: %+v", naive)
	}
	res := score(t, tl, Workload{Variant: Resilient, Items: 100})
	if res.Duplicates != 0 || res.CompletedPct != 100 {
		t.Errorf("resilient: %+v", res)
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
