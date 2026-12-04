package gaps

import (
	"fmt"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/scorecard"
)

// Rule ids. They are stable: reports, comparisons and tests refer to them.
const (
	NoAtomicUpdate   = "no_atomic_update"
	VersionSpread    = "fleet_version_spread"
	InMemoryQueue    = "in_memory_queue"
	NoDeduplication  = "no_deduplication"
	ModelNotVerified = "model_not_verified"
	NoVersionCheck   = "no_version_check"
	NoDegradedMode   = "no_degraded_mode"
	NoCheckpoint     = "no_checkpoint"
	ActsOffline      = "acts_while_link_down"
)

// Proof targets.
const (
	TargetZero  = "0"
	TargetLower = "lower"
)

// Rule is one row of the gap table: a signature in the scorecard, the gap it
// points to, the known fix, and the scorecard number that proves the fix.
type Rule struct {
	ID        string `json:"id"`
	Signature string `json:"signature"`
	Gap       string `json:"gap"`
	Fix       string `json:"fix"`
	// ProofMetric names the scorecard number by its JSON path. ProofTarget
	// is TargetZero or TargetLower.
	ProofMetric string `json:"proof_metric"`
	ProofTarget string `json:"proof_target"`

	// match returns nil when the signature is not in the scorecard.
	match func(scorecard.Scorecard) *match
	// proof reads the proof number. Lower is better for every rule.
	proof func(scorecard.Scorecard) float64
	// untested returns why the run could not have shown this gap, or "".
	untested func(scorecard.Scorecard) string
}

// match is what a rule found.
type match struct {
	affected   int
	unit       string
	of         int // population the affected count is a share of
	alwaysHigh bool
	ev         Evidence
}

// Rules returns the gap table in its fixed order.
func Rules() []Rule { return append([]Rule(nil), table...) }

const noUpdate = "no model update was published during the run"

// lateDuringThrottle is the number of items that missed their deadline while
// their node's CPU was capped. The scorecard gives it directly
// (deadlines.missed_items_throttled). A scorecard written before that number
// existed has it in the cause links: the items of cause during_throttle less
// the wrong ones of that cause.
func lateDuringThrottle(sc scorecard.Scorecard) int {
	if sc.Deadlines != nil && sc.Deadlines.MissedThrottled > 0 {
		return sc.Deadlines.MissedThrottled
	}
	if sc.CauseLinks == nil {
		return 0
	}
	n := sc.CauseLinks.ByCause[scorecard.CauseDuringThrottle] - sc.WrongByCause[scorecard.CauseDuringThrottle]
	if n < 0 {
		return 0
	}
	return n
}

// lostItems is the number of missing items that were lost, not merely never
// reached. A scorecard written before the split existed has no not-reached
// count, so all of its missing items count as lost.
func lostItems(sc scorecard.Scorecard) int {
	if n := sc.Missing - sc.MissingNotReached; n > 0 {
		return n
	}
	return 0
}

// duplicatedItems is the number of items delivered more than once. It falls
// back to the count of repeated records when the scorecard has no links.
func duplicatedItems(sc scorecard.Scorecard) int {
	if sc.CauseLinks != nil && sc.CauseLinks.ByProblem[scorecard.ProblemDuplicate] > 0 {
		return sc.CauseLinks.ByProblem[scorecard.ProblemDuplicate]
	}
	return sc.Duplicates
}

func num(name string, v float64) Number { return Number{name, v} }

// table is the fixed rule table. The order is the tie-break for ranking and
// the order of a comparison.
var table = []Rule{
	{
		ID:          NoAtomicUpdate,
		Signature:   "Update outcome = broken: after a model update the node sent no valid result",
		Gap:         "No atomic update",
		Fix:         "Download to a second slot, verify the checksum, switch atomically, and roll back to the old model when a smoke test fails.",
		ProofMetric: "updates.broken",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			u := sc.Updates
			if u == nil || u.Broken == 0 {
				return nil
			}
			m := &match{affected: u.Broken, unit: "node updates", of: len(u.Outcomes), alwaysHigh: true}
			m.ev.Numbers = []Number{num("updates.broken", float64(u.Broken)), num("updates.applied", float64(u.Applied)), num("updates.rolled_back", float64(u.RolledBack)), num("updates.left_on_old", float64(u.LeftOnOld))}
			for _, o := range u.Outcomes {
				if o.Outcome == scorecard.UpdateBroken {
					m.ev.Updates = append(m.ev.Updates, o)
				}
			}
			m.ev.Notes = []string{
				"The testbed interrupts updates at process level (the node's processes stop, or the link drops, part-way through a download or switch). It does not test loss of data that was written but not yet synced to disk.",
				"A node whose link stayed down from the update to the end of the run, or that updated too close to the end for a result to follow, also reads as broken. Check the attempt times against the fault timeline.",
			}
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 {
			if sc.Updates == nil {
				return 0
			}
			return float64(sc.Updates.Broken)
		},
		untested: func(sc scorecard.Scorecard) string {
			if sc.Updates == nil {
				return noUpdate
			}
			return ""
		},
	},
	{
		ID:          VersionSpread,
		Signature:   fmt.Sprintf("Fleet version spread high: more than %g%% of outputs came from a model older than the latest published", SpreadHighPct),
		Gap:         "No resume or staged rollout",
		Fix:         "Make downloads resumable, have every node report its model version, and roll out in stages.",
		ProofMetric: "fleet_version_spread.non_latest_pct",
		ProofTarget: TargetLower,
		match: func(sc scorecard.Scorecard) *match {
			s := sc.FleetSpread
			if s == nil || s.NonLatestPct <= SpreadHighPct {
				return nil
			}
			m := &match{affected: s.NonLatestOutputs, unit: "outputs", of: s.Outputs}
			m.ev.Numbers = []Number{num("fleet_version_spread.non_latest_pct", s.NonLatestPct), num("fleet_version_spread.non_latest_outputs", float64(s.NonLatestOutputs)), num("fleet_version_spread.outputs_with_version", float64(s.Outputs)), num("fleet_version_spread.longest_split_s", s.LongestSplitS), num("fleet_version_spread.longest_split_start_s", s.LongestSplitStartS)}
			if sc.Updates != nil {
				m.ev.Numbers = append(m.ev.Numbers, num("updates.left_on_old", float64(sc.Updates.LeftOnOld)))
				for _, o := range sc.Updates.Outcomes {
					if o.Outcome == scorecard.UpdateLeftOnOld && len(m.ev.Updates) < MaxExamples {
						m.ev.Updates = append(m.ev.Updates, o)
					}
				}
			}
			m.ev.Notes = []string{fmt.Sprintf("Versions seen: %v. Threshold: non-latest outputs above %g%%.", s.Versions, SpreadHighPct)}
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 {
			if sc.FleetSpread == nil {
				return 0
			}
			return sc.FleetSpread.NonLatestPct
		},
		untested: func(sc scorecard.Scorecard) string {
			if sc.FleetSpread == nil {
				return "the records carry no model_version"
			}
			if sc.Updates == nil && len(sc.FleetSpread.Versions) < 2 {
				return noUpdate
			}
			return ""
		},
	},
	{
		ID:          InMemoryQueue,
		Signature:   "Lost items in a run with link outages: items that never arrived although their node went on to later work",
		Gap:         "In-memory queue",
		Fix:         "Keep unsent results in a disk-backed queue and deliver at least once (for example MQTT QoS 1), removing a result only after the far side acknowledged it.",
		ProofMetric: "missing_lost_items",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			lost := lostItems(sc)
			if lost == 0 || linkOutages(sc) == 0 {
				return nil
			}
			m := &match{affected: lost, unit: "items", of: sc.BaselineItems}
			m.ev.Numbers = []Number{num("missing_lost_items", float64(lost)), num("missing_not_reached_items", float64(sc.MissingNotReached)), num("missing_items", float64(sc.Missing)), num("faults.link_down", float64(linkOutages(sc))), num("interruptions", float64(sc.Interruptions))}
			linkEvidence(sc, scorecard.ProblemMissing, "", &m.ev)
			if m.ev.LinksListed == 0 {
				m.ev.Notes = append(m.ev.Notes, "No example items: missing items are dated at the end of the run, so they come last in the scorecard's list of cause links and were cut from it or never linked.")
			}
			m.ev.Notes = append(m.ev.Notes, "A lost item never arrived in any form although its node delivered work that comes later in the baseline order. Results held in memory are lost when the process stops while the link is down or before they were sent. Items in the tail of work a node had not reached when the run ended are counted apart (missing_not_reached_items) and are not part of this finding. When the scorecard was not given the baseline order and the node of each item, it cannot tell the two apart and every missing item counts as lost. For a lost item the fault shown is the last one on its node before the end of the run.")
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 { return float64(lostItems(sc)) },
		untested: func(sc scorecard.Scorecard) string {
			if linkOutages(sc) == 0 {
				return "no link outage was applied"
			}
			return ""
		},
	},
	{
		ID:          NoDeduplication,
		Signature:   "Duplicate deliveries: the same result (same item, node and production time) received more than once",
		Gap:         "Delivery without de-duplication",
		Fix:         "Give every result a stable item id and drop repeats on it at the receiver, so that a re-send after a lost acknowledgement is harmless.",
		ProofMetric: "duplicate_records",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			if sc.Duplicates == 0 {
				return nil
			}
			m := &match{affected: duplicatedItems(sc), unit: "items", of: sc.BaselineItems}
			m.ev.Numbers = []Number{num("duplicate_records", float64(sc.Duplicates)), num("faults.link_down", float64(linkOutages(sc))), num("interruptions", float64(sc.Interruptions))}
			linkEvidence(sc, scorecard.ProblemDuplicate, "", &m.ev)
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 { return float64(sc.Duplicates) },
		untested: func(sc scorecard.Scorecard) string {
			if linkOutages(sc) == 0 && sc.Interruptions == 0 {
				return "no link outage, power cut or reboot was applied, so nothing forced a re-send"
			}
			return ""
		},
	},
	{
		ID:          ModelNotVerified,
		Signature:   "Silent errors with cause model_corrupted: wrong outputs from a model file whose checksum differs from the published one",
		Gap:         "Model file not verified",
		Fix:         "Check the model file's checksum before loading it and keep a known-good copy to fall back to.",
		ProofMetric: "wrong_by_cause.model_corrupted",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			n := sc.WrongByCause[scorecard.CauseModelCorrupted]
			if n == 0 {
				return nil
			}
			m := &match{affected: n, unit: "items", of: sc.BaselineItems}
			m.ev.Numbers = []Number{num("wrong_by_cause.model_corrupted", float64(n)), num("silent_error_items", float64(sc.SilentErrors)), num("caught_error_items", float64(sc.CaughtErrors)), num("faults.model_file_flip", float64(faults(sc, compiler.ModelFileFlip))), num("faults.bit_flip", float64(faults(sc, compiler.BitFlip)))}
			linkEvidence(sc, scorecard.ProblemWrong, scorecard.CauseModelCorrupted, &m.ev)
			if sc.CaughtErrors > 0 {
				m.ev.Notes = append(m.ev.Notes, fmt.Sprintf("The workload reported errors itself on %s. If those are checksum failures, the check runs too rarely: a file that changes between the check and the output still gives a wrong answer.", plural(sc.CaughtErrors, "item")))
			}
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 {
			return float64(sc.WrongByCause[scorecard.CauseModelCorrupted])
		},
		untested: func(sc scorecard.Scorecard) string {
			if faults(sc, compiler.ModelFileFlip, compiler.BitFlip) == 0 {
				return "no bit flip was applied"
			}
			// A flip shows nothing unless the flipped node sends a record
			// afterwards. A scorecard without the count predates it.
			if f := sc.ModelFlips; f != nil && f.WithOutputAfter == 0 {
				return "no node sent a record after a bit flip in its model file"
			}
			if sc.ModelFlips == nil && sc.FaultSource == "applied" && faults(sc, compiler.ModelFileFlip) == 0 {
				return "no bit flip changed a model file"
			}
			return ""
		},
	},
	{
		ID:          NoVersionCheck,
		Signature:   "Silent errors with cause stale_model: wrong outputs from a model older than the latest published",
		Gap:         "No model version check",
		Fix:         "Compare the loaded model version with the latest published one before serving; mark or hold back outputs from a superseded model until the update lands.",
		ProofMetric: "wrong_by_cause.stale_model",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			n := sc.WrongByCause[scorecard.CauseStaleModel]
			if n == 0 {
				return nil
			}
			m := &match{affected: n, unit: "items", of: sc.BaselineItems}
			m.ev.Numbers = []Number{num("wrong_by_cause.stale_model", float64(n)), num("silent_error_items", float64(sc.SilentErrors))}
			if s := sc.FleetSpread; s != nil {
				m.ev.Numbers = append(m.ev.Numbers, num("fleet_version_spread.non_latest_outputs", float64(s.NonLatestOutputs)))
			}
			linkEvidence(sc, scorecard.ProblemWrong, scorecard.CauseStaleModel, &m.ev)
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 {
			return float64(sc.WrongByCause[scorecard.CauseStaleModel])
		},
		untested: func(sc scorecard.Scorecard) string {
			if sc.Updates == nil {
				return noUpdate
			}
			return ""
		},
	},
	{
		ID:          NoDegradedMode,
		Signature:   "Deadline misses with cause during_throttle: items produced too late while the node's CPU was capped",
		Gap:         "No degraded mode",
		Fix:         "Switch to a smaller fallback model under a CPU cap, schedule by deadline, and read the environment API to see the cap coming.",
		ProofMetric: "deadlines.missed_items_throttled",
		ProofTarget: TargetLower,
		match: func(sc scorecard.Scorecard) *match {
			n := lateDuringThrottle(sc)
			d := sc.Deadlines
			if d == nil || d.Missed == 0 || n == 0 {
				return nil
			}
			m := &match{affected: n, unit: "items", of: d.Items}
			m.ev.Numbers = []Number{num("deadlines.missed_items_throttled", float64(n)), num("deadlines.missed_items", float64(d.Missed)), num("deadlines.items_with_deadline", float64(d.Items)), num("deadlines.p95_latency_ms_throttled", d.P95ThrottledMs), num("deadlines.p95_latency_ms_not_throttled", d.P95NormalMs), num("degraded_items", float64(sc.Degraded)), num("faults.throttle", float64(faults(sc, kindThrottle))), num("faults.power_low", float64(faults(sc, compiler.PowerLow)))}
			linkEvidence(sc, scorecard.ProblemLate, scorecard.CauseDuringThrottle, &m.ev)
			m.ev.Notes = append(m.ev.Notes, "deadlines.missed_items_throttled counts the items whose first late result was produced while the node was throttled or on low power, whatever model version the node ran.")
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 { return float64(lateDuringThrottle(sc)) },
		untested: func(sc scorecard.Scorecard) string {
			if sc.Deadlines == nil || sc.Deadlines.Items == 0 {
				return "the records carry no deadline"
			}
			if sc.Deadlines.ThrottledSamples == 0 {
				return "no item was produced while a node was throttled or on low power"
			}
			return ""
		},
	},
	{
		ID:          ActsOffline,
		Signature:   "Silent errors with cause during_link_down: wrong outputs produced while the node's link was down",
		Gap:         "Acts on stale input while the link is down",
		Fix:         "Do not act on a cached or guessed answer when the remote endpoint cannot be reached: wait, queue the task or fall back to a safe no-op, and mark anything done without it.",
		ProofMetric: "wrong_by_cause.during_link_down",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			n := sc.WrongByCause[scorecard.CauseDuringLinkDown]
			if n == 0 {
				return nil
			}
			m := &match{affected: n, unit: "items", of: sc.BaselineItems}
			m.ev.Numbers = []Number{num("wrong_by_cause.during_link_down", float64(n)), num("silent_error_items", float64(sc.SilentErrors)), num("faults.link_down", float64(linkOutages(sc)))}
			linkEvidence(sc, scorecard.ProblemWrong, scorecard.CauseDuringLinkDown, &m.ev)
			return m
		},
		proof: func(sc scorecard.Scorecard) float64 {
			return float64(sc.WrongByCause[scorecard.CauseDuringLinkDown])
		},
		untested: func(sc scorecard.Scorecard) string {
			if linkOutages(sc) == 0 {
				return "no link outage was applied"
			}
			return ""
		},
	},
	{
		ID:          NoCheckpoint,
		Signature:   "Work redone in a run with power cuts or reboots: items produced again",
		Gap:         "No checkpoint",
		Fix:         "Checkpoint after each item and spool finished results to disk, so a restart resumes where it stopped.",
		ProofMetric: "work_redone_per_interruption",
		ProofTarget: TargetZero,
		match: func(sc scorecard.Scorecard) *match {
			if sc.WorkRedone == 0 || sc.Interruptions == 0 {
				return nil
			}
			m := &match{affected: sc.WorkRedone, unit: "repeat productions", of: sc.BaselineItems}
			if sc.CauseLinks != nil && sc.CauseLinks.ByProblem[scorecard.ProblemRedone] > 0 {
				m.affected, m.unit = sc.CauseLinks.ByProblem[scorecard.ProblemRedone], "items"
			}
			m.ev.Numbers = []Number{num("work_redone_items", float64(sc.WorkRedone)), num("interruptions", float64(sc.Interruptions)), num("work_redone_per_interruption", sc.WorkRedonePerInterruption), num("faults.power_cut", float64(faults(sc, compiler.PowerCut))), num("faults.reboot", float64(faults(sc, compiler.Reboot)))}
			linkEvidence(sc, scorecard.ProblemRedone, "", &m.ev)
			return m
		},
		// The scorecard rounds the rate to one decimal. A run with any work
		// redone must not read as 0, so the rate is taken from the counts.
		proof: func(sc scorecard.Scorecard) float64 {
			if sc.Interruptions == 0 {
				return 0
			}
			return round3(float64(sc.WorkRedone) / float64(sc.Interruptions))
		},
		untested: func(sc scorecard.Scorecard) string {
			if sc.Interruptions == 0 {
				return "no power cut or reboot was applied"
			}
			return ""
		},
	},
}
