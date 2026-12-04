// Package gaps is the Fix layer: it reads a scorecard and names the
// engineering gaps behind its numbers, each with a known fix and the
// scorecard number that will show the fix worked.
//
// Everything here is decided by a fixed rule table (rules.go). The same
// scorecard always gives the same findings in the same order. Nothing is
// random and nothing is inferred beyond what the rules state.
//
// A stated limit of the testbed applies to every finding: faults interrupt
// the workload at process level (the node's processes stop without warning).
// Data already handed to write() survives, so a missing fsync cannot be
// detected and no finding claims one.
package gaps

import (
	"fmt"
	"math"
	"sort"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

// Thresholds. Each is also printed in the output that uses it.
const (
	// MinCoveragePct is the share of workload steps that must have been hit
	// by at least one link outage and at least one power cut or reboot for
	// the run to be trusted. Below it the run was too short: a step that no
	// fault reached says nothing about how the workload handles that fault.
	MinCoveragePct = 100.0

	// SpreadHighPct is the share of outputs produced on a model version older
	// than the latest published one above which fleet version spread counts
	// as high.
	SpreadHighPct = 10.0

	// SeverityHighPct and SeverityMediumPct are the shares of the affected
	// population (baseline items for most rules) at which a finding is rated
	// high or medium. Below SeverityMediumPct it is low.
	SeverityHighPct   = 10.0
	SeverityMediumPct = 1.0

	// MaxExamples is how many example items a finding carries.
	MaxExamples = 5
)

// Severities.
const (
	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"
)

// Coverage verdicts.
const (
	// CoverageTrusted: every step met MinCoveragePct.
	CoverageTrusted = "trusted"
	// CoverageTooShort: too few steps were hit by both kinds of fault.
	CoverageTooShort = "too_short"
	// CoverageUnknown: the records carry no phase, so coverage could not be
	// measured. The run is not confirmed long enough.
	CoverageUnknown = "unknown"
)

// Number is one named number, usually a scorecard field by its JSON name.
type Number struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Evidence is what in the scorecard supports a finding.
type Evidence struct {
	// Numbers are the scorecard numbers the rule looked at.
	Numbers []Number `json:"numbers"`
	// LinksListed is how many of the scorecard's listed cause links belong
	// to this finding. The scorecard lists at most scorecard.MaxCauseLinks
	// links, earliest first, so this can be lower than the items affected.
	LinksListed int `json:"cause_links_listed"`
	// LastFaults counts those links by the kind of the most recent fault on
	// the item's node ("none" when there was none), sorted by name.
	LastFaults []Number `json:"last_faults,omitempty"`
	// Examples are the first MaxExamples of those links: item id, node,
	// time, cause, and the kind and time of the most recent fault.
	Examples []scorecard.CauseLink `json:"examples,omitempty"`
	// Updates are the update outcomes behind an update finding.
	Updates []scorecard.UpdateOutcome `json:"updates,omitempty"`
	// Notes say what the evidence cannot show.
	Notes []string `json:"notes,omitempty"`
}

// Finding is one gap found in one scorecard.
type Finding struct {
	Rank      int    `json:"rank"` // 1 is the gap with the most items affected
	ID        string `json:"id"`   // the rule that fired
	Gap       string `json:"gap"`
	Signature string `json:"signature"`
	Severity  string `json:"severity"`
	// Affected is the count the ranking uses, in AffectedUnit. AffectedOf
	// is the population it is a share of.
	Affected     int     `json:"affected"`
	AffectedUnit string  `json:"affected_unit"`
	AffectedOf   int     `json:"affected_of"`
	AffectedPct  float64 `json:"affected_pct"`

	Evidence Evidence `json:"evidence"`
	Fix      string   `json:"fix"`
	// Proof is the scorecard number that will show the fix worked, with its
	// value in this run. ProofTarget is where a re-run must bring it.
	Proof       Number `json:"proof"`
	ProofTarget string `json:"proof_target"`
}

// Untested names a gap the run could not have shown, because the fault that
// exposes it was never applied. Its absence from the findings proves nothing.
type Untested struct {
	ID     string `json:"id"`
	Gap    string `json:"gap"`
	Reason string `json:"reason"`
}

// CoverageVerdict says whether the run was long enough to trust.
type CoverageVerdict struct {
	Verdict      string  `json:"verdict"`
	CoveredPct   float64 `json:"covered_pct"`
	ThresholdPct float64 `json:"threshold_pct"` // MinCoveragePct
	Phases       int     `json:"phases"`
	Covered      int     `json:"phases_covered"`
	// Uncovered lists the steps that lack a link outage, a power cut or
	// reboot, or both.
	Uncovered []scorecard.PhaseCoverage `json:"uncovered,omitempty"`
	Message   string                    `json:"message"`
}

// Report is the gap report for one scorecard.
type Report struct {
	RunID       string          `json:"run_id"`
	Profile     string          `json:"profile"`
	Workload    string          `json:"workload"`
	FaultSource string          `json:"fault_source"`
	Coverage    CoverageVerdict `json:"coverage"`
	Findings    []Finding       `json:"findings"`
	Untested    []Untested      `json:"untested,omitempty"`
}

// CoverageOf gives the coverage verdict for a scorecard.
func CoverageOf(sc scorecard.Scorecard) CoverageVerdict {
	v := CoverageVerdict{ThresholdPct: MinCoveragePct}
	c := sc.Coverage
	if c == nil || len(c.Phases) == 0 {
		v.Verdict = CoverageUnknown
		v.Message = fmt.Sprintf("Coverage unknown: the records carry no phase, so it cannot be shown that faults reached each workload step (threshold %g%% of steps). Treat the run as not confirmed long enough.", MinCoveragePct)
		return v
	}
	v.CoveredPct, v.Phases, v.Covered = c.CoveredPct, len(c.Phases), c.Covered
	for _, p := range c.Phases {
		if !p.Covered {
			v.Uncovered = append(v.Uncovered, p)
		}
	}
	sort.SliceStable(v.Uncovered, func(i, j int) bool { return v.Uncovered[i].Phase < v.Uncovered[j].Phase })
	// The share is recomputed from the counts so that rounding in the
	// scorecard cannot lift a run over the threshold.
	share := 100 * float64(c.Covered) / float64(len(c.Phases))
	if share >= MinCoveragePct {
		v.Verdict = CoverageTrusted
		v.Message = fmt.Sprintf("Coverage %g%%: %d of %s hit by at least one link outage and one power cut or reboot (threshold %g%%). The run is long enough to trust.", c.CoveredPct, c.Covered, plural(len(c.Phases), "step"), MinCoveragePct)
		return v
	}
	v.Verdict = CoverageTooShort
	v.Message = fmt.Sprintf("Run too short to trust: coverage %g%%, %d of %s hit by at least one link outage and one power cut or reboot (threshold %g%%). A gap missing from this report may only mean no fault reached that step. Run longer or raise the time scale.", c.CoveredPct, c.Covered, plural(len(c.Phases), "step"), MinCoveragePct)
	return v
}

// Diagnose applies the rule table to one scorecard. Findings are ranked by
// items affected, most first; rules that tie keep the order of the table.
func Diagnose(sc scorecard.Scorecard) Report {
	rep := Report{RunID: sc.RunID, Profile: sc.Profile, Workload: sc.Workload, FaultSource: sc.FaultSource, Coverage: CoverageOf(sc), Findings: []Finding{}}
	for _, r := range table {
		m := r.match(sc)
		if m == nil {
			if reason := r.untested(sc); reason != "" {
				rep.Untested = append(rep.Untested, Untested{ID: r.ID, Gap: r.Gap, Reason: reason})
			}
			continue
		}
		f := Finding{
			ID: r.ID, Gap: r.Gap, Signature: r.Signature, Fix: r.Fix,
			Affected: m.affected, AffectedUnit: m.unit, AffectedOf: m.of, AffectedPct: share(m.affected, m.of),
			Evidence:    m.ev,
			Proof:       Number{Name: r.ProofMetric, Value: r.proof(sc)},
			ProofTarget: r.ProofTarget,
		}
		f.Severity = severity(f.AffectedPct, m.alwaysHigh)
		rep.Findings = append(rep.Findings, f)
	}
	sort.SliceStable(rep.Findings, func(i, j int) bool { return rep.Findings[i].Affected > rep.Findings[j].Affected })
	for i := range rep.Findings {
		rep.Findings[i].Rank = i + 1
	}
	return rep
}

// DiagnoseAll applies Diagnose to each scorecard of a run, in order.
func DiagnoseAll(cards []scorecard.Scorecard) []Report {
	out := make([]Report, 0, len(cards))
	for _, c := range cards {
		out = append(out, Diagnose(c))
	}
	return out
}

func severity(pct float64, alwaysHigh bool) string {
	switch {
	case alwaysHigh || pct >= SeverityHighPct:
		return SeverityHigh
	case pct >= SeverityMediumPct:
		return SeverityMedium
	}
	return SeverityLow
}

// share is a percentage to one decimal, 0 when the population is empty.
func share(a, b int) float64 {
	if b <= 0 {
		return 0
	}
	return math.Round(1000*float64(a)/float64(b)) / 10
}

// linkEvidence picks the listed cause links with the given problem (and
// cause, unless it is empty) and summarises them.
func linkEvidence(sc scorecard.Scorecard, problem, cause string, ev *Evidence) {
	cl := sc.CauseLinks
	if cl == nil {
		return
	}
	byFault := map[string]int{}
	for _, l := range cl.Links {
		// A missing item its node never reached is not evidence of a loss.
		if l.Problem != problem || (cause != "" && l.Cause != cause) || l.NotReached {
			continue
		}
		ev.LinksListed++
		if l.Fault == "" {
			byFault["none"]++
		} else {
			byFault[l.Fault]++
		}
		if len(ev.Examples) < MaxExamples {
			ev.Examples = append(ev.Examples, l)
		}
	}
	names := make([]string, 0, len(byFault))
	for k := range byFault {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		ev.LastFaults = append(ev.LastFaults, Number{k, float64(byFault[k])})
	}
	if cl.Truncated {
		ev.Notes = append(ev.Notes, fmt.Sprintf("The scorecard lists only the first %d of %d cause links, so the examples and last-fault counts cover the earliest problems only.", len(cl.Links), cl.Total))
	}
}

// faults is the number of applied (or planned) events of the given kinds.
func faults(sc scorecard.Scorecard, kinds ...string) int {
	n := 0
	for _, k := range kinds {
		n += sc.Faults[k]
	}
	return n
}

// Event kinds that only the applied list carries; internal/compiler has no
// constant for the first.
const kindThrottle = "throttle"

func linkOutages(sc scorecard.Scorecard) int { return faults(sc, compiler.LinkDown) }

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
