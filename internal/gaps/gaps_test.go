package gaps

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

// clean is a scorecard of a run that applied every kind of fault and showed
// no problem: no rule may fire on it and no rule may call it untested.
func clean() scorecard.Scorecard {
	return scorecard.Scorecard{
		RunID: "run-1", Profile: "remote-site", Workload: "resilient",
		BaselineItems: 1000, RecordsSeen: 1010, UpdateRecords: 6,
		Delivered: 1000, CompletedPct: 100, Interruptions: 4,
		Recoveries: 10, RecoveryMedianS: 3, RecoveryMaxS: 9,
		Faults:      map[string]int{"link_down": 6, "power_cut": 3, "reboot": 1, "throttle": 5, "model_file_flip": 2, "bit_flip": 3, "model_published": 6},
		FaultSource: "applied",
		Deadlines:   &scorecard.Deadlines{Items: 1000, ThrottledSamples: 200, NormalSamples: 800, P95ThrottledMs: 900, P95NormalMs: 400},
		Updates: &scorecard.Updates{Applied: 5, RolledBack: 1, Outcomes: []scorecard.UpdateOutcome{
			{Version: "v2", Node: "node-1", Outcome: scorecard.UpdateApplied, PublishedAtS: 100, Attempted: true, AttemptAtS: 130},
			{Version: "v2", Node: "node-2", Outcome: scorecard.UpdateApplied, PublishedAtS: 100, Attempted: true, AttemptAtS: 131},
			{Version: "v2", Node: "node-3", Outcome: scorecard.UpdateRolledBack, PublishedAtS: 100, Attempted: true, AttemptAtS: 140},
			{Version: "v3", Node: "node-1", Outcome: scorecard.UpdateApplied, PublishedAtS: 500, Attempted: true, AttemptAtS: 530},
			{Version: "v3", Node: "node-2", Outcome: scorecard.UpdateApplied, PublishedAtS: 500, Attempted: true, AttemptAtS: 531},
			{Version: "v3", Node: "node-3", Outcome: scorecard.UpdateApplied, PublishedAtS: 500, Attempted: true, AttemptAtS: 532},
		}},
		FleetSpread: &scorecard.FleetSpread{Versions: []string{"v1", "v2", "v3"}, LongestSplitS: 40, LongestSplitStartS: 100, Outputs: 1000, NonLatestOutputs: 30, NonLatestPct: 3},
		Coverage: &scorecard.Coverage{Covered: 2, CoveredPct: 100, Phases: []scorecard.PhaseCoverage{
			{Phase: "infer", Records: 1000, LinkDownHits: 6, PowerHits: 4, Covered: true},
			{Phase: "load", Records: 10, LinkDownHits: 2, PowerHits: 3, Covered: true},
		}},
	}
}

// link builds one cause link.
func link(i int, problem, cause, fault string) scorecard.CauseLink {
	return scorecard.CauseLink{Item: fmt.Sprintf("item-%03d", i), Problem: problem, Node: "node-1", AtS: float64(200 + i), Cause: cause, Fault: fault, FaultAtS: 190, GapS: float64(i)}
}

// withLinks sets the cause links of a scorecard from a list, with exact
// counts as scorecard.Compute would give them.
func withLinks(sc *scorecard.Scorecard, links ...scorecard.CauseLink) {
	cl := &scorecard.CauseLinks{Total: len(links), ByProblem: map[string]int{}, ByCause: map[string]int{}, ByFault: map[string]int{}, Links: links}
	for _, l := range links {
		cl.ByProblem[l.Problem]++
		if l.Cause != "" {
			cl.ByCause[l.Cause]++
		}
		if l.Fault == "" {
			cl.ByFault["none"]++
		} else {
			cl.ByFault[l.Fault]++
		}
	}
	sc.CauseLinks = cl
}

func ids(r Report) []string {
	out := []string{}
	for _, f := range r.Findings {
		out = append(out, f.ID)
	}
	return out
}

func finding(t *testing.T, r Report, id string) Finding {
	t.Helper()
	for _, f := range r.Findings {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no finding %s in %v", id, ids(r))
	return Finding{}
}

// crafted returns, per rule id, a change to the clean scorecard that shows
// the rule's signature and nothing else.
func crafted() map[string]func(*scorecard.Scorecard) {
	return map[string]func(*scorecard.Scorecard){
		NoAtomicUpdate: func(sc *scorecard.Scorecard) {
			sc.Updates.Applied, sc.Updates.Broken = 4, 1
			sc.Updates.Outcomes[4].Outcome = scorecard.UpdateBroken
		},
		VersionSpread: func(sc *scorecard.Scorecard) {
			sc.FleetSpread.NonLatestOutputs, sc.FleetSpread.NonLatestPct = 250, 25
			sc.Updates.Applied, sc.Updates.LeftOnOld = 4, 1
			sc.Updates.Outcomes[5] = scorecard.UpdateOutcome{Version: "v3", Node: "node-3", Outcome: scorecard.UpdateLeftOnOld, PublishedAtS: 500}
		},
		InMemoryQueue: func(sc *scorecard.Scorecard) {
			sc.Missing, sc.Delivered, sc.CompletedPct = 40, 960, 96
			var ls []scorecard.CauseLink
			for i := 0; i < 40; i++ {
				l := link(i, scorecard.ProblemMissing, "", "link_down")
				l.AtS = 2160
				ls = append(ls, l)
			}
			withLinks(sc, ls...)
		},
		NoDeduplication: func(sc *scorecard.Scorecard) {
			sc.Duplicates = 12
			var ls []scorecard.CauseLink
			for i := 0; i < 9; i++ {
				ls = append(ls, link(i, scorecard.ProblemDuplicate, "", "link_down"))
			}
			withLinks(sc, ls...)
		},
		ModelNotVerified: func(sc *scorecard.Scorecard) {
			sc.SilentErrors, sc.SilentErrorPct = 7, 0.7
			sc.WrongByCause = map[string]int{scorecard.CauseModelCorrupted: 7}
			var ls []scorecard.CauseLink
			for i := 0; i < 7; i++ {
				ls = append(ls, link(i, scorecard.ProblemWrong, scorecard.CauseModelCorrupted, "model_file_flip"))
			}
			withLinks(sc, ls...)
		},
		NoVersionCheck: func(sc *scorecard.Scorecard) {
			sc.SilentErrors, sc.SilentErrorPct = 20, 2
			sc.WrongByCause = map[string]int{scorecard.CauseStaleModel: 20}
			var ls []scorecard.CauseLink
			for i := 0; i < 20; i++ {
				ls = append(ls, link(i, scorecard.ProblemWrong, scorecard.CauseStaleModel, "link_down"))
			}
			withLinks(sc, ls...)
		},
		NoDegradedMode: func(sc *scorecard.Scorecard) {
			sc.Deadlines.Missed, sc.Deadlines.MissedThrottled, sc.Deadlines.MissedPct, sc.Deadlines.P95ThrottledMs = 150, 150, 15, 5200
			var ls []scorecard.CauseLink
			for i := 0; i < 150; i++ {
				ls = append(ls, link(i, scorecard.ProblemLate, scorecard.CauseDuringThrottle, "throttle"))
			}
			withLinks(sc, ls...)
			// As in a real scorecard, only the first links are listed.
			sc.CauseLinks.Links, sc.CauseLinks.Truncated = ls[:scorecard.MaxCauseLinks], true
		},
		ActsOffline: func(sc *scorecard.Scorecard) {
			sc.SilentErrors, sc.SilentErrorPct = 9, 0.9
			sc.WrongByCause = map[string]int{scorecard.CauseDuringLinkDown: 9}
			var ls []scorecard.CauseLink
			for i := 0; i < 9; i++ {
				ls = append(ls, link(i, scorecard.ProblemWrong, scorecard.CauseDuringLinkDown, "link_down"))
			}
			withLinks(sc, ls...)
		},
		NoCheckpoint: func(sc *scorecard.Scorecard) {
			sc.WorkRedone, sc.WorkRedonePerInterruption = 300, 75
			var ls []scorecard.CauseLink
			for i := 0; i < 90; i++ {
				f := "power_cut"
				if i%3 == 0 {
					f = "reboot"
				}
				ls = append(ls, link(i, scorecard.ProblemRedone, "", f))
			}
			withLinks(sc, ls...)
		},
	}
}

func TestCleanScorecardHasNoFindings(t *testing.T) {
	r := Diagnose(clean())
	if len(r.Findings) != 0 || len(r.Untested) != 0 {
		t.Fatalf("clean scorecard: findings %v, untested %+v", ids(r), r.Untested)
	}
	if r.Coverage.Verdict != CoverageTrusted {
		t.Fatalf("coverage verdict %q", r.Coverage.Verdict)
	}
	if r.Findings == nil {
		t.Fatal("Findings must be an empty list, not null, in JSON")
	}
}

func TestEmptyScorecard(t *testing.T) {
	r := Diagnose(scorecard.Scorecard{})
	if len(r.Findings) != 0 {
		t.Fatalf("findings on an empty scorecard: %v", ids(r))
	}
	// Nothing was applied, so every gap is untested.
	if len(r.Untested) != len(Rules()) {
		t.Fatalf("untested %d, want %d: %+v", len(r.Untested), len(Rules()), r.Untested)
	}
	if r.Coverage.Verdict != CoverageUnknown {
		t.Fatalf("coverage verdict %q", r.Coverage.Verdict)
	}
}

func TestEachRuleFiresAlone(t *testing.T) {
	cases := crafted()
	if len(cases) != len(Rules()) {
		t.Fatalf("%d crafted cases for %d rules", len(cases), len(Rules()))
	}
	for _, rule := range Rules() {
		sc := clean()
		cases[rule.ID](&sc)
		r := Diagnose(sc)
		if got := ids(r); !reflect.DeepEqual(got, []string{rule.ID}) {
			t.Errorf("%s: fired %v", rule.ID, got)
			continue
		}
		f := r.Findings[0]
		if f.Rank != 1 || f.Gap != rule.Gap || f.Fix != rule.Fix || f.Proof.Name != rule.ProofMetric || f.ProofTarget != rule.ProofTarget {
			t.Errorf("%s: finding does not carry the rule: %+v", rule.ID, f)
		}
		if f.Affected <= 0 || f.AffectedOf <= 0 || f.AffectedUnit == "" || f.Proof.Value <= 0 || len(f.Evidence.Numbers) == 0 {
			t.Errorf("%s: missing counts or evidence: %+v", rule.ID, f)
		}
		if len(r.Untested) != 0 {
			t.Errorf("%s: untested %+v", rule.ID, r.Untested)
		}
	}
}

func TestFindingDetails(t *testing.T) {
	get := func(id string) Finding {
		sc := clean()
		crafted()[id](&sc)
		return finding(t, Diagnose(sc), id)
	}

	f := get(NoCheckpoint)
	if f.Affected != 90 || f.AffectedUnit != "items" || f.AffectedOf != 1000 || f.AffectedPct != 9 || f.Severity != SeverityMedium {
		t.Errorf("no_checkpoint affected: %+v", f)
	}
	if f.Proof.Value != 75 || f.Evidence.LinksListed != 90 || len(f.Evidence.Examples) != MaxExamples {
		t.Errorf("no_checkpoint evidence: proof %v, links %d, examples %d", f.Proof.Value, f.Evidence.LinksListed, len(f.Evidence.Examples))
	}
	if want := []Number{{"power_cut", 60}, {"reboot", 30}}; !reflect.DeepEqual(f.Evidence.LastFaults, want) {
		t.Errorf("no_checkpoint last faults %v, want %v", f.Evidence.LastFaults, want)
	}
	if e := f.Evidence.Examples[0]; e.Item != "item-000" || e.Fault != "reboot" || e.FaultAtS != 190 || e.Node != "node-1" {
		t.Errorf("no_checkpoint first example %+v", e)
	}

	f = get(NoDeduplication)
	if f.Affected != 9 || f.Proof.Value != 12 || f.Severity != SeverityLow {
		t.Errorf("no_deduplication: %+v", f)
	}

	f = get(NoAtomicUpdate)
	if f.Affected != 1 || f.AffectedOf != 6 || f.Severity != SeverityHigh || len(f.Evidence.Updates) != 1 || f.Evidence.Updates[0].Node != "node-2" || f.Evidence.Updates[0].Version != "v3" {
		t.Errorf("no_atomic_update: %+v", f)
	}

	f = get(NoDegradedMode)
	if f.Affected != 150 || f.Severity != SeverityHigh || f.Evidence.LinksListed != 100 || f.ProofTarget != TargetLower {
		t.Errorf("no_degraded_mode: %+v", f)
	}
	if !strings.Contains(strings.Join(f.Evidence.Notes, " "), "first 100 of 150") {
		t.Errorf("no_degraded_mode: truncation not stated: %v", f.Evidence.Notes)
	}

	f = get(VersionSpread)
	if f.Affected != 250 || f.AffectedUnit != "outputs" || f.Proof.Value != 25 || len(f.Evidence.Updates) != 1 {
		t.Errorf("fleet_version_spread: %+v", f)
	}

	f = get(InMemoryQueue)
	if f.Affected != 40 || f.Proof.Value != 40 || f.Evidence.Examples[0].Fault != "link_down" {
		t.Errorf("in_memory_queue: %+v", f)
	}
}

// Signatures that are close to a rule but must not fire it.
func TestNearMisses(t *testing.T) {
	cases := map[string]func(*scorecard.Scorecard){
		"spread exactly at the threshold": func(sc *scorecard.Scorecard) { sc.FleetSpread.NonLatestPct = SpreadHighPct },
		"missing items without a link outage": func(sc *scorecard.Scorecard) {
			sc.Missing = 5
			delete(sc.Faults, "link_down")
		},
		"missing items the nodes had not reached": func(sc *scorecard.Scorecard) {
			sc.Missing, sc.MissingNotReached = 5, 5
			l := link(1, scorecard.ProblemMissing, "", "link_down")
			l.NotReached = true
			withLinks(sc, l)
		},
		"work redone without an interruption": func(sc *scorecard.Scorecard) {
			sc.WorkRedone, sc.Interruptions = 5, 0
		},
		"deadline misses not during a throttle": func(sc *scorecard.Scorecard) {
			sc.Deadlines.Missed = 3
			withLinks(sc, link(1, scorecard.ProblemLate, scorecard.CauseOther, "power_cut"), link(2, scorecard.ProblemLate, scorecard.CauseOther, "power_cut"), link(3, scorecard.ProblemLate, scorecard.CauseOther, ""))
		},
		"silent errors of another cause": func(sc *scorecard.Scorecard) {
			sc.SilentErrors = 4
			sc.WrongByCause = map[string]int{scorecard.CauseOther: 3, scorecard.CauseDuringThrottle: 1}
			withLinks(sc, link(1, scorecard.ProblemWrong, scorecard.CauseOther, "bit_flip"), link(2, scorecard.ProblemWrong, scorecard.CauseDuringThrottle, "throttle"))
		},
		"updates rolled back or left on old": func(sc *scorecard.Scorecard) {
			sc.Updates.Applied, sc.Updates.RolledBack, sc.Updates.LeftOnOld = 2, 2, 2
		},
		"caught errors only": func(sc *scorecard.Scorecard) { sc.CaughtErrors, sc.Failed, sc.Degraded = 9, 2, 30 },
	}
	for name, change := range cases {
		sc := clean()
		change(&sc)
		if r := Diagnose(sc); len(r.Findings) != 0 {
			t.Errorf("%s: fired %v", name, ids(r))
		}
	}
}

// Work redone and duplicate deliveries are separate numbers and separate gaps.
func TestRedoneAndDuplicatesAreDifferentGaps(t *testing.T) {
	sc := clean()
	sc.WorkRedone, sc.WorkRedonePerInterruption = 8, 2
	if got := ids(Diagnose(sc)); !reflect.DeepEqual(got, []string{NoCheckpoint}) {
		t.Errorf("work redone only: %v", got)
	}
	sc = clean()
	sc.Duplicates = 8
	if got := ids(Diagnose(sc)); !reflect.DeepEqual(got, []string{NoDeduplication}) {
		t.Errorf("duplicates only: %v", got)
	}
	byID := map[string]Rule{}
	for _, r := range Rules() {
		byID[r.ID] = r
	}
	if a, b := byID[NoCheckpoint], byID[NoDeduplication]; a.Gap == b.Gap || a.Fix == b.Fix || a.ProofMetric == b.ProofMetric {
		t.Errorf("rules not distinct: %+v / %+v", a, b)
	}
}

func TestRuleTable(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Rules() {
		if r.ID == "" || r.Signature == "" || r.Gap == "" || r.Fix == "" || r.ProofMetric == "" || (r.ProofTarget != TargetZero && r.ProofTarget != TargetLower) {
			t.Errorf("incomplete rule %+v", r)
		}
		if seen[r.ID] || seen[r.Gap] {
			t.Errorf("rule %s repeats an id or gap", r.ID)
		}
		seen[r.ID], seen[r.Gap] = true, true
		// The testbed cannot detect a missing fsync, so no rule may name one.
		for _, s := range []string{r.Signature, r.Gap, r.Fix} {
			if l := strings.ToLower(s); strings.Contains(l, "fsync") || strings.Contains(l, "unsynced") {
				t.Errorf("rule %s claims lost unsynced data: %q", r.ID, s)
			}
		}
	}
	if len(seen) != 18 {
		t.Errorf("want 9 rules, got %d", len(seen)/2)
	}
	// Rules returns a copy: changing it must not change the table.
	rs := Rules()
	rs[0].Gap = "changed"
	if Rules()[0].Gap == "changed" {
		t.Error("Rules exposes the table itself")
	}
}

func TestBrokenUpdateWordedAsProcessLevel(t *testing.T) {
	sc := clean()
	crafted()[NoAtomicUpdate](&sc)
	notes := strings.Join(finding(t, Diagnose(sc), NoAtomicUpdate).Evidence.Notes, " ")
	if !strings.Contains(notes, "process level") || !strings.Contains(notes, "does not test loss of data that was written but not yet synced") {
		t.Errorf("notes do not state the limit: %s", notes)
	}
}

func TestRankingSeverityAndOrder(t *testing.T) {
	sc := clean()
	c := crafted()
	// Apply by hand so the cause links of several rules can be merged.
	sc.WorkRedone, sc.WorkRedonePerInterruption = 300, 75 // no links: 300 repeat productions
	sc.Duplicates = 300                                   // ties with work redone; earlier in the table
	c[NoAtomicUpdate](&sc)                                // 1 node update
	sc.Missing = 5                                        // 5 items
	sc.WrongByCause = map[string]int{scorecard.CauseModelCorrupted: 500}
	sc.SilentErrors = 500
	r := Diagnose(sc)
	want := []string{ModelNotVerified, NoDeduplication, NoCheckpoint, InMemoryQueue, NoAtomicUpdate}
	if got := ids(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	for i, f := range r.Findings {
		if f.Rank != i+1 {
			t.Errorf("rank %d at position %d", f.Rank, i)
		}
	}
	sev := map[string]string{ModelNotVerified: SeverityHigh, NoDeduplication: SeverityHigh, NoCheckpoint: SeverityHigh, InMemoryQueue: SeverityLow, NoAtomicUpdate: SeverityHigh}
	for _, f := range r.Findings {
		if f.Severity != sev[f.ID] {
			t.Errorf("%s severity %s, want %s", f.ID, f.Severity, sev[f.ID])
		}
	}
	if f := finding(t, r, NoCheckpoint); f.AffectedUnit != "repeat productions" || f.Affected != 300 {
		t.Errorf("no_checkpoint without links: %+v", f)
	}
	for pct, want := range map[float64]string{0: SeverityLow, 0.9: SeverityLow, 1: SeverityMedium, 9.9: SeverityMedium, 10: SeverityHigh} {
		if got := severity(pct, false); got != want {
			t.Errorf("severity(%g) = %s, want %s", pct, got, want)
		}
	}
}

func TestDeterministic(t *testing.T) {
	build := func() scorecard.Scorecard {
		sc := clean()
		c := crafted()
		c[NoCheckpoint](&sc)
		sc.Duplicates, sc.Missing = 4, 9
		c[NoAtomicUpdate](&sc)
		return sc
	}
	a, _ := json.Marshal(Diagnose(build()))
	text := Text([]Report{Diagnose(build())})
	html, _ := HTML([]Report{Diagnose(build())})
	for i := 0; i < 20; i++ {
		b, _ := json.Marshal(Diagnose(build()))
		h, _ := HTML([]Report{Diagnose(build())})
		if string(a) != string(b) || text != Text([]Report{Diagnose(build())}) || html != h {
			t.Fatal("output differs between identical runs")
		}
	}
}

func TestCoverageVerdict(t *testing.T) {
	sc := clean()
	v := CoverageOf(sc)
	if v.Verdict != CoverageTrusted || v.ThresholdPct != MinCoveragePct || v.Phases != 2 || v.Covered != 2 || len(v.Uncovered) != 0 {
		t.Errorf("covered run: %+v", v)
	}

	sc.Coverage = &scorecard.Coverage{Covered: 3, CoveredPct: 60, Phases: []scorecard.PhaseCoverage{
		{Phase: "publish", Records: 40, LinkDownHits: 2, PowerHits: 0},
		{Phase: "download", Records: 3, LinkDownHits: 0, PowerHits: 0},
		{Phase: "infer", Records: 900, LinkDownHits: 6, PowerHits: 4, Covered: true},
		{Phase: "load", Records: 9, LinkDownHits: 1, PowerHits: 1, Covered: true},
		{Phase: "checkpoint", Records: 900, LinkDownHits: 6, PowerHits: 4, Covered: true},
	}}
	v = CoverageOf(sc)
	if v.Verdict != CoverageTooShort || v.CoveredPct != 60 || len(v.Uncovered) != 2 || v.Uncovered[0].Phase != "download" || v.Uncovered[1].Phase != "publish" {
		t.Errorf("short run: %+v", v)
	}
	if !strings.Contains(v.Message, "too short to trust") || !strings.Contains(v.Message, "threshold 100%") || !strings.Contains(v.Message, "3 of 5 steps") {
		t.Errorf("short run message: %s", v.Message)
	}

	// A scorecard percentage rounded up must not pass the threshold.
	sc.Coverage = &scorecard.Coverage{Covered: 1999, CoveredPct: 100, Phases: make([]scorecard.PhaseCoverage, 2000)}
	if v = CoverageOf(sc); v.Verdict != CoverageTooShort {
		t.Errorf("rounded coverage passed: %+v", v.Verdict)
	}

	sc.Coverage = nil
	v = CoverageOf(sc)
	if v.Verdict != CoverageUnknown || !strings.Contains(v.Message, "threshold 100%") {
		t.Errorf("no phases: %+v", v)
	}
	if msg := Diagnose(sc).Coverage.Message; msg != v.Message {
		t.Errorf("Diagnose does not carry the verdict: %s", msg)
	}
}

func TestUntested(t *testing.T) {
	sc := clean()
	sc.Faults = map[string]int{"link_down": 2}
	sc.Interruptions = 0
	sc.Updates, sc.FleetSpread = nil, nil
	sc.Deadlines.ThrottledSamples = 0
	r := Diagnose(sc)
	got := map[string]string{}
	for _, u := range r.Untested {
		got[u.ID] = u.Reason
	}
	want := map[string]string{
		NoAtomicUpdate:   "no model update was published during the run",
		VersionSpread:    "the records carry no model_version",
		ModelNotVerified: "no bit flip was applied",
		NoVersionCheck:   "no model update was published during the run",
		NoDegradedMode:   "no item was produced while a node was throttled or on low power",
		NoCheckpoint:     "no power cut or reboot was applied",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("untested:\n got %v\nwant %v", got, want)
	}
	// A rule that fired is never also untested.
	sc.Duplicates = 1
	delete(sc.Faults, "link_down")
	r = Diagnose(sc)
	for _, u := range r.Untested {
		if u.ID == NoDeduplication {
			t.Error("fired rule listed as untested")
		}
	}
	if got := ids(r); !reflect.DeepEqual(got, []string{NoDeduplication}) {
		t.Errorf("fired %v", got)
	}
}

func TestCompare(t *testing.T) {
	c := crafted()
	before := clean()
	before.Workload = "naive"
	c[NoCheckpoint](&before)                                                // 300 redone over 4 interruptions
	before.Duplicates = 10                                                  // stays 10
	before.Missing = 50                                                     // falls to 20
	c[NoAtomicUpdate](&before)                                              // 1 broken, rises to 2
	before.WrongByCause = map[string]int{scorecard.CauseModelCorrupted: 30} // not exercised after

	after := clean()
	after.Workload = "naive"
	after.Duplicates = 10
	after.Missing = 20
	c[NoAtomicUpdate](&after)
	after.Updates.Broken, after.Updates.Applied = 2, 3
	after.Updates.Outcomes[3].Outcome = scorecard.UpdateBroken
	delete(after.Faults, "model_file_flip")
	delete(after.Faults, "bit_flip")
	after.Deadlines.Missed = 60 // new after
	var ls []scorecard.CauseLink
	for i := 0; i < 60; i++ {
		ls = append(ls, link(i, scorecard.ProblemLate, scorecard.CauseDuringThrottle, "throttle"))
	}
	withLinks(&after, ls...)

	cmp := Compare(before, after)
	type row struct {
		verdict       string
		before, after float64
	}
	got := map[string]row{}
	var order []string
	for _, g := range cmp.Gaps {
		got[g.ID] = row{g.Verdict, g.Before, g.After}
		order = append(order, g.ID)
	}
	want := map[string]row{
		NoAtomicUpdate:   {Regressed, 1, 2},
		InMemoryQueue:    {Improved, 50, 20},
		NoDeduplication:  {Unchanged, 10, 10},
		ModelNotVerified: {NotProven, 30, 0},
		NoDegradedMode:   {Regressed, 0, 60},
		NoCheckpoint:     {Fixed, 75, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("verdicts:\n got %v\nwant %v", got, want)
	}
	if wantOrder := []string{NoAtomicUpdate, InMemoryQueue, NoDeduplication, ModelNotVerified, NoDegradedMode, NoCheckpoint}; !reflect.DeepEqual(order, wantOrder) {
		t.Errorf("order %v, want table order %v", order, wantOrder)
	}
	if want := map[string]int{Regressed: 2, Improved: 1, Unchanged: 1, NotProven: 1, Fixed: 1}; !reflect.DeepEqual(cmp.Counts, want) {
		t.Errorf("counts %v", cmp.Counts)
	}
	for _, g := range cmp.Gaps {
		switch g.ID {
		case NoCheckpoint:
			if !g.FoundBefore || g.FoundAfter || g.AffectedBefore != 90 || g.AffectedAfter != 0 || g.Note != "" {
				t.Errorf("no_checkpoint change %+v", g)
			}
		case ModelNotVerified:
			if !strings.Contains(g.Note, "no bit flip was applied in the after run") {
				t.Errorf("not_proven note: %q", g.Note)
			}
		case NoDegradedMode:
			if !strings.HasPrefix(g.Note, "New") || g.FoundBefore {
				t.Errorf("new gap: %+v", g)
			}
		}
	}
	if len(cmp.Notes) != 0 {
		t.Errorf("notes on comparable runs: %v", cmp.Notes)
	}

	// Same scorecard twice: nothing changes. Clean twice: nothing listed.
	same := Compare(before, before)
	for _, g := range same.Gaps {
		if g.Verdict != Unchanged {
			t.Errorf("same run: %s is %s", g.ID, g.Verdict)
		}
	}
	if none := Compare(clean(), clean()); len(none.Gaps) != 0 || none.Gaps == nil {
		t.Errorf("clean runs: %+v", none.Gaps)
	}

	// Runs that differ in more than the code are flagged.
	after.Profile, after.BaselineItems, after.FaultSource, after.Coverage = "orbit-leo", 900, "planned", nil
	notes := strings.Join(Compare(before, after).Notes, "\n")
	for _, s := range []string{"different profiles", "different numbers of items", "different sources", "After run: Coverage unknown"} {
		if !strings.Contains(notes, s) {
			t.Errorf("notes lack %q:\n%s", s, notes)
		}
	}
}

// The scorecard rounds work redone per interruption to one decimal; a small
// remainder must not read as fixed.
func TestSmallWorkRedoneIsNotFixed(t *testing.T) {
	before := clean()
	before.WorkRedone, before.WorkRedonePerInterruption = 300, 75
	after := clean()
	after.Interruptions, after.WorkRedone, after.WorkRedonePerInterruption = 100, 2, 0
	g := Compare(before, after).Gaps[0]
	if g.ID != NoCheckpoint || g.Verdict != Improved || g.After != 0.02 {
		t.Errorf("%+v", g)
	}
}

func TestText(t *testing.T) {
	sc := clean()
	c := crafted()
	c[NoCheckpoint](&sc)
	c[NoAtomicUpdate](&sc)
	sc.Faults = map[string]int{"link_down": 6, "power_cut": 3, "reboot": 1, "throttle": 5, "model_published": 6}
	sc.Coverage.Phases[1].Covered, sc.Coverage.Covered, sc.Coverage.CoveredPct = false, 1, 50
	out := Text(DiagnoseAll([]scorecard.Scorecard{sc, clean()}))
	for _, s := range []string{
		"GAP REPORT: RESILIENT (RUN RUN-1, PROFILE REMOTE-SITE, APPLIED FAULTS)",
		"Run too short to trust: coverage 50%, 1 of 2 steps",
		"(threshold 100%)",
		"not covered - load: 2 link outages, 3 power cuts or reboots over 10 records",
		"2 gaps found, ranked by items affected.",
		"1. No checkpoint [medium] - 90 items (9% of 1000)",
		"work_redone_items = 300; interruptions = 4; work_redone_per_interruption = 75",
		"most recent fault before, over 90 listed cause links: 60 power_cut, 30 reboot",
		"item-000 redone on node-1 at 200s; most recent fault reboot at 190s, still active",
		"item-001 redone on node-1 at 201s; most recent fault power_cut at 190s, ended 1s earlier",
		"proof:     work_redone_per_interruption = 75 now; a re-run must show 0",
		"2. No atomic update [high] - 1 node updates (16.7% of 6)",
		"update:v3 on node-2: broken, published at 500s, attempted at 531s",
		"Not tested by this run (absence proves nothing):",
		"Model file not verified: no bit flip was applied",
		"No gaps found by the rule table.",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("text lacks %q", s)
		}
	}
	if t.Failed() {
		t.Log("\n" + out)
	}
}

func TestCompareText(t *testing.T) {
	before := clean()
	c := crafted()
	c[NoCheckpoint](&before)
	before.Missing = 50
	after := clean()
	after.Missing = 20
	after.RunID = "run-2"
	out := CompareText(Compare(before, after))
	for _, s := range []string{
		"before: run run-1, resilient, 2 gaps",
		"after:  run run-2, resilient, 1 gap",
		"1 fixed, 1 improved.",
		"IMPROVED   In-memory queue",
		"missing_lost_items: 50 -> 20 (target 0)",
		"FIXED      No checkpoint",
		"work_redone_per_interruption: 75 -> 0 (target 0)",
		"affected: 90 -> 0 items",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("text lacks %q", s)
		}
	}
	if t.Failed() {
		t.Log("\n" + out)
	}
	if out := CompareText(Compare(clean(), clean())); !strings.Contains(out, "No gaps found in either run.") {
		t.Errorf("clean comparison: %s", out)
	}
}

func TestHTMLFragment(t *testing.T) {
	sc := clean()
	c := crafted()
	c[NoCheckpoint](&sc)
	c[NoAtomicUpdate](&sc)
	sc.Workload = `<script>alert(1)</script>`
	sc.CauseLinks.Links[0].Item = `a<b>&"c`
	out, err := HTML(DiagnoseAll([]scorecard.Scorecard{sc, clean()}))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`<section class="gaps">`, `<tr class="gap gap-medium" id="gap-no_checkpoint">`, `<strong>No checkpoint</strong>`,
		`gap-coverage-trusted`, "threshold 100%", "work_redone_per_interruption = 75 now",
		"update:v3 on node-2: broken", "a&lt;b&gt;&amp;&#34;c redone on node-1", "No gaps found by the rule table.",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("html lacks %q", s)
		}
	}
	for _, s := range []string{"<script>", "<html", "<body", "<style", "<b>"} {
		if strings.Contains(out, s) {
			t.Errorf("html contains %q", s)
		}
	}
	if n := strings.Count(out, "<section"); n != 2 || strings.Count(out, "</section>") != 2 {
		t.Errorf("%d sections", n)
	}
	if t.Failed() {
		t.Log("\n" + out)
	}

	before := clean()
	c[NoCheckpoint](&before)
	out, err = CompareHTML(Compare(before, clean()))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`<section class="gaps gaps-compare">`, `<tr class="gap gap-fixed">`, "<strong>fixed</strong>", "work_redone_per_interruption: 75 -&gt; 0 (target 0)", "1 fixed."} {
		if !strings.Contains(out, s) {
			t.Errorf("compare html lacks %q:\n%s", s, out)
		}
	}
}

func TestJSONRoundTrip(t *testing.T) {
	before := clean()
	c := crafted()
	c[NoCheckpoint](&before)
	c[NoAtomicUpdate](&before)
	cmp := Compare(before, clean())
	b, err := json.Marshal(cmp)
	if err != nil {
		t.Fatal(err)
	}
	var back Comparison
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cmp, back) {
		t.Errorf("comparison changed in a JSON round trip:\n%s", b)
	}
	for _, key := range []string{`"findings"`, `"coverage"`, `"threshold_pct":100`, `"proof":{"name":"work_redone_per_interruption","value":75}`, `"proof_target":"0"`, `"verdict":"fixed"`, `"affected_unit":"items"`, `"examples"`, `"last_faults"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("JSON lacks %s", key)
		}
	}
	if _, err := json.Marshal(Rules()); err != nil {
		t.Errorf("rule table does not serialise: %v", err)
	}
}

// Only lost items fire the in-memory queue rule; the tail a node had not
// reached is reported beside it and never as an example.
func TestInMemoryQueueCountsLostItemsOnly(t *testing.T) {
	sc := clean()
	sc.Missing, sc.MissingLost, sc.MissingNotReached = 40, 10, 30
	tail := link(1, scorecard.ProblemMissing, "", "throttle")
	tail.NotReached = true
	withLinks(&sc, link(0, scorecard.ProblemMissing, "", "link_down"), tail)
	f := finding(t, Diagnose(sc), InMemoryQueue)
	if f.Affected != 10 || f.Proof.Value != 10 || f.Evidence.LinksListed != 1 || len(f.Evidence.Examples) != 1 || f.Evidence.Examples[0].NotReached {
		t.Errorf("%+v", f)
	}
	// A scorecard from before the split: every missing item counts.
	sc.MissingLost, sc.MissingNotReached = 0, 0
	if f := finding(t, Diagnose(sc), InMemoryQueue); f.Affected != 40 {
		t.Errorf("old scorecard: affected %d", f.Affected)
	}
}

// The degraded-mode rule reads the scorecard's own count of items late
// under throttle; a scorecard without it falls back to the cause links.
func TestNoDegradedModeReadsMissedThrottled(t *testing.T) {
	sc := clean()
	sc.Deadlines.Missed, sc.Deadlines.MissedThrottled = 9, 4
	if f := finding(t, Diagnose(sc), NoDegradedMode); f.Affected != 4 || f.Proof.Name != "deadlines.missed_items_throttled" || f.Proof.Value != 4 {
		t.Errorf("%+v", f)
	}
	sc.Deadlines.MissedThrottled = 0
	sc.WrongByCause = map[string]int{scorecard.CauseDuringThrottle: 1}
	withLinks(&sc, link(1, scorecard.ProblemLate, scorecard.CauseDuringThrottle, "throttle"), link(2, scorecard.ProblemLate, scorecard.CauseDuringThrottle, "throttle"), link(3, scorecard.ProblemWrong, scorecard.CauseDuringThrottle, "throttle"))
	if f := finding(t, Diagnose(sc), NoDegradedMode); f.Affected != 2 {
		t.Errorf("fallback: affected %d", f.Affected)
	}
}

// A model file flip that no record followed tested nothing: the gap is listed
// as not tested instead of passing in silence. A scorecard written before the
// count existed is judged as before.
func TestModelFlipWithNoOutputAfterIsUntested(t *testing.T) {
	untested := func(sc scorecard.Scorecard) string {
		for _, u := range Diagnose(sc).Untested {
			if u.ID == ModelNotVerified {
				return u.Reason
			}
		}
		return ""
	}
	sc := clean()
	sc.Faults = map[string]int{}
	for k, v := range clean().Faults {
		sc.Faults[k] = v
	}
	sc.Faults[compiler.ModelFileFlip] = 2
	sc.ModelFlips = &scorecard.ModelFlips{Applied: 2, WithOutputAfter: 0}
	if got := untested(sc); !strings.Contains(got, "no node sent a record after") {
		t.Errorf("flip with no output after: untested reason %q", got)
	}
	sc.ModelFlips.WithOutputAfter = 1
	if got := untested(sc); got != "" {
		t.Errorf("flip with output after called untested: %q", got)
	}
	sc.ModelFlips = nil // an older scorecard
	if got := untested(sc); got != "" {
		t.Errorf("older scorecard called untested: %q", got)
	}
	// Bit flips were applied but none changed a model file.
	delete(sc.Faults, compiler.ModelFileFlip)
	sc.Faults[compiler.BitFlip] = 3
	sc.FaultSource = "applied"
	if got := untested(sc); !strings.Contains(got, "no bit flip changed a model file") {
		t.Errorf("bit flips that missed the model: untested reason %q", got)
	}
}
