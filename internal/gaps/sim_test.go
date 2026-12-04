package gaps

import (
	"sort"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/sim"
)

// simCards scores the naive and the resilient simulated workload on a
// built-in profile, the way "harshedge simulate" does, with the applied
// fault list and the baseline taken from a fault-free run. loadPct sizes the
// job as a share of what sim.AutoItems would give.
func simCards(t *testing.T, name string, loadPct int, deadlineS float64) (naive, resilient scorecard.Scorecard) {
	t.Helper()
	p, err := profile.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	p.TimeScale = 10
	tl, err := compiler.Compile(p, compiler.NodeNames(3), 6*3600)
	if err != nil {
		t.Fatal(err)
	}
	const workS = 2.0
	items := sim.AutoItems(tl, workS) * loadPct / 100
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	quiet := *tl
	quiet.Events = nil
	quiet.Heat.ThrottleAtC = 0
	baseRecs, err := sim.Run(&quiet, sim.Workload{Variant: sim.Naive, Items: items, WorkS: workS}, start, "base")
	if err != nil {
		t.Fatal(err)
	}
	expected := scorecard.ExpectedFromRecords(baseRecs)
	if len(expected.Items) != items {
		t.Fatalf("%s: baseline finished %d of %d items", name, len(expected.Items), items)
	}
	card := func(variant string) scorecard.Scorecard {
		w := sim.Workload{Variant: variant, Items: items, WorkS: workS, DeadlineS: deadlineS}
		recs, applied, err := sim.RunApplied(tl, w, start, "run-"+variant)
		if err != nil {
			t.Fatal(err)
		}
		in := scorecard.Input{RunID: "run", Workload: variant, Start: start, Records: recs, Timeline: tl, Applied: applied}
		expected.Fill(&in)
		return scorecard.Compute(in)
	}
	return card(sim.Naive), card(sim.Resilient)
}

func has(r Report, id string) bool {
	for _, f := range r.Findings {
		if f.ID == id {
			return true
		}
	}
	return false
}

// The job is sized to half of sim.AutoItems so that the resilient workload
// finishes inside the run on every profile. TestUnfinishedJobIsNotALoss
// covers the full size.
const simLoadPct = 50

func TestSimNaiveShowsExpectedGaps(t *testing.T) {
	want := map[string][]string{
		"drone-fleet": {NoCheckpoint},
		"remote-site": {NoCheckpoint},
		"orbit-leo":   {NoCheckpoint, ModelNotVerified},
	}
	for _, name := range profile.Builtin() {
		naive, _ := simCards(t, name, simLoadPct, 0)
		r := Diagnose(naive)
		for _, id := range want[name] {
			if !has(r, id) {
				t.Errorf("%s naive: no %s in %v", name, id, ids(r))
			}
		}
		// The simulator has no model updates, never delivers twice and (with
		// no deadline set) has no late items, so those rules cannot fire.
		for _, id := range []string{NoAtomicUpdate, VersionSpread, NoDeduplication, NoVersionCheck, NoDegradedMode} {
			if has(r, id) {
				t.Errorf("%s naive: unexpected %s", name, id)
			}
		}
		t.Logf("%s naive: %v (work redone %d, missing %d, model_corrupted %d)", name, ids(r), naive.WorkRedone, naive.Missing, naive.WrongByCause[scorecard.CauseModelCorrupted])
	}
	if len(want) != len(profile.Builtin()) {
		t.Errorf("built-in profiles changed: %v", profile.Builtin())
	}
}

func TestSimResilientHasNoFalseAlarms(t *testing.T) {
	for _, name := range profile.Builtin() {
		_, res := simCards(t, name, simLoadPct, 0)
		r := Diagnose(res)
		got := ids(r)
		sort.Strings(got)
		t.Logf("%s resilient: %v (missing %d, silent errors %d, caught %d, flips %d)", name, got, res.Missing, res.SilentErrors, res.CaughtErrors, res.Faults["model_file_flip"])
		if name == "orbit-leo" {
			// The resilient workload checks the model file before each item.
			// A flip that lands while an item is in progress still corrupts
			// that one item, and the scorecard counts it as a silent error.
			// So the rule may fire here, for at most one item per flip.
			for _, f := range r.Findings {
				if f.ID != ModelNotVerified || f.Affected > res.Faults["model_file_flip"] || f.Severity != SeverityLow {
					t.Errorf("%s resilient: unexpected finding %+v", name, f)
				}
			}
			continue
		}
		if len(got) != 0 {
			t.Errorf("%s resilient: findings %v", name, got)
		}
	}
}

func TestSimCompareNaiveToResilient(t *testing.T) {
	for _, name := range profile.Builtin() {
		naive, res := simCards(t, name, simLoadPct, 0)
		cmp := Compare(naive, res)
		verdicts := map[string]string{}
		for _, g := range cmp.Gaps {
			verdicts[g.ID] = g.Verdict
			if g.Verdict == Regressed {
				t.Errorf("%s: %s regressed from naive to resilient: %+v", name, g.ID, g)
			}
		}
		if verdicts[NoCheckpoint] != Fixed {
			t.Errorf("%s: no_checkpoint is %q, want fixed", name, verdicts[NoCheckpoint])
		}
		if name == "orbit-leo" {
			if v := verdicts[ModelNotVerified]; v != Fixed && v != Improved {
				t.Errorf("%s: model_not_verified is %q", name, v)
			}
		}
		t.Logf("%s: %v", name, verdicts)
	}
}

// On a job too large to finish, the items a node had not reached when the
// run ended are missing but not lost: the in-memory queue rule must not fire
// for the resilient workload, whose queue is on disk, and going from naive to
// resilient must not read as a regression. This is the size the CLI uses.
func TestUnfinishedJobIsNotALoss(t *testing.T) {
	for _, name := range profile.Builtin() {
		naive, res := simCards(t, name, 100, 0)
		if res.MissingLost != 0 || res.MissingNotReached != res.Missing {
			t.Errorf("%s resilient: missing %d, lost %d, not reached %d", name, res.Missing, res.MissingLost, res.MissingNotReached)
		}
		if r := Diagnose(res); has(r, InMemoryQueue) {
			t.Errorf("%s resilient: in-memory queue fired on %d items it had not reached", name, res.Missing)
		}
		for _, g := range Compare(naive, res).Gaps {
			if g.ID == InMemoryQueue && g.Verdict == Regressed {
				t.Errorf("%s: %+v", name, g)
			}
		}
		t.Logf("%s: naive missing %d (lost %d), resilient missing %d (lost %d)", name, naive.Missing, naive.MissingLost, res.Missing, res.MissingLost)
	}
}

// With a deadline set, neither simulated workload has a fallback for a
// throttled CPU, so both show the degraded-mode gap.
func TestSimDeadlineUnderThrottle(t *testing.T) {
	naive, res := simCards(t, "remote-site", simLoadPct, 4)
	for _, sc := range []scorecard.Scorecard{naive, res} {
		r := Diagnose(sc)
		if !has(r, NoDegradedMode) {
			t.Errorf("%s: no degraded-mode finding in %v (missed %d)", sc.Workload, ids(r), sc.Deadlines.Missed)
			continue
		}
		f := finding(t, r, NoDegradedMode)
		if f.Affected <= 0 || f.Affected > sc.Deadlines.Missed || len(f.Evidence.Examples) == 0 {
			t.Errorf("%s: %+v", sc.Workload, f)
		}
		for _, e := range f.Evidence.Examples {
			if e.Problem != scorecard.ProblemLate || e.Cause != scorecard.CauseDuringThrottle {
				t.Errorf("%s: wrong example %+v", sc.Workload, e)
			}
		}
	}
}
