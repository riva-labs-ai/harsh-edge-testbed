package gaps

import (
	"fmt"
	"math"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

// Verdicts of a comparison, per gap.
const (
	// Fixed: the gap was found before and not after, and the after run
	// applied the fault that exposes it.
	Fixed = "fixed"
	// Improved: found in both runs, proof number lower after.
	Improved = "improved"
	// Unchanged: found in both runs, proof number the same.
	Unchanged = "unchanged"
	// Regressed: found in both runs with a higher proof number after, or
	// found only after.
	Regressed = "regressed"
	// NotProven: found before and not after, but the after run never
	// applied the fault that exposes it, so the fix is not shown.
	NotProven = "not_proven"
)

// GapChange is the verdict for one gap between two runs.
type GapChange struct {
	ID      string `json:"id"`
	Gap     string `json:"gap"`
	Verdict string `json:"verdict"`
	// The proof number in each run, and where a fix must bring it.
	ProofMetric string  `json:"proof_metric"`
	ProofTarget string  `json:"proof_target"`
	Before      float64 `json:"before"`
	After       float64 `json:"after"`
	// Whether the rule fired, and its affected count, in each run.
	FoundBefore    bool   `json:"found_before"`
	FoundAfter     bool   `json:"found_after"`
	AffectedBefore int    `json:"affected_before"`
	AffectedAfter  int    `json:"affected_after"`
	AffectedUnit   string `json:"affected_unit"`
	Note           string `json:"note,omitempty"`
}

// Comparison is the before and after of one workload.
type Comparison struct {
	Before Report `json:"before"`
	After  Report `json:"after"`
	// Gaps holds one entry per gap found in either run, in table order.
	Gaps []GapChange `json:"gaps"`
	// Counts is the number of gaps per verdict.
	Counts map[string]int `json:"counts"`
	// Notes say what weakens the comparison: runs that differ in more than
	// the workload's code, or a run too short to trust.
	Notes []string `json:"notes,omitempty"`
}

// Compare gives a verdict for each gap found in either of two scorecards of
// the same workload: before a fix and after it.
func Compare(before, after scorecard.Scorecard) Comparison {
	c := Comparison{Before: Diagnose(before), After: Diagnose(after), Gaps: []GapChange{}, Counts: map[string]int{}}
	find := func(r Report, id string) *Finding {
		for i := range r.Findings {
			if r.Findings[i].ID == id {
				return &r.Findings[i]
			}
		}
		return nil
	}
	for _, r := range table {
		fb, fa := find(c.Before, r.ID), find(c.After, r.ID)
		if fb == nil && fa == nil {
			continue
		}
		g := GapChange{ID: r.ID, Gap: r.Gap, ProofMetric: r.ProofMetric, ProofTarget: r.ProofTarget, Before: r.proof(before), After: r.proof(after), FoundBefore: fb != nil, FoundAfter: fa != nil}
		if fb != nil {
			g.AffectedBefore, g.AffectedUnit = fb.Affected, fb.AffectedUnit
		}
		if fa != nil {
			g.AffectedAfter, g.AffectedUnit = fa.Affected, fa.AffectedUnit
		}
		switch {
		case fa == nil:
			if reason := r.untested(after); reason != "" {
				g.Verdict = NotProven
				g.Note = "Not found after, but " + reason + " in the after run, so the fix is not shown."
			} else {
				g.Verdict = Fixed
			}
		case fb == nil:
			g.Verdict = Regressed
			g.Note = "New: not found in the before run."
			if reason := r.untested(before); reason != "" {
				g.Note = "New, but " + reason + " in the before run, so it may have been there already."
			}
		case g.After < g.Before:
			g.Verdict = Improved
		case g.After > g.Before:
			g.Verdict = Regressed
		default:
			g.Verdict = Unchanged
		}
		c.Gaps = append(c.Gaps, g)
		c.Counts[g.Verdict]++
	}

	if before.Workload != after.Workload {
		c.Notes = append(c.Notes, fmt.Sprintf("The runs are of different workloads (%q and %q).", before.Workload, after.Workload))
	}
	if before.Profile != after.Profile {
		c.Notes = append(c.Notes, fmt.Sprintf("The runs used different profiles (%q and %q), so they did not face the same faults.", before.Profile, after.Profile))
	}
	if before.BaselineItems != after.BaselineItems {
		c.Notes = append(c.Notes, fmt.Sprintf("The runs expected different numbers of items (%d and %d); counts are not directly comparable.", before.BaselineItems, after.BaselineItems))
	}
	if before.FaultSource != after.FaultSource {
		c.Notes = append(c.Notes, fmt.Sprintf("Fault times come from different sources (%q and %q).", before.FaultSource, after.FaultSource))
	}
	if v := c.Before.Coverage; v.Verdict != CoverageTrusted {
		c.Notes = append(c.Notes, "Before run: "+v.Message)
	}
	if v := c.After.Coverage; v.Verdict != CoverageTrusted {
		c.Notes = append(c.Notes, "After run: "+v.Message+" A verdict of fixed from this run is weaker for it.")
	}
	return c
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
