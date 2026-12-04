// Package scorecard compares the records of a run with its baseline and the
// fault timeline. It reduces them to five numbers for any workload, plus four
// numbers, cause links and a coverage figure for AI workloads whose records
// carry the optional fields (see ai.go).
package scorecard

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// UpdatePrefix starts the item name of an update record: "update:<version>".
// Update records report which model file a node loaded. They feed the update
// outcome only and are left out of the five basic numbers.
const UpdatePrefix = "update:"

// Input is everything needed to score one run.
type Input struct {
	RunID    string
	Workload string
	Start    time.Time
	// Baseline is the expected output hash per item, whatever the model
	// version. It decides which items the run was supposed to deliver.
	Baseline map[string]string
	// BaselineByVersion is the expected output hash per model version and
	// item (model_version -> item -> hash). Optional. A record that carries a
	// model_version is compared with the hash for that version when there is
	// one, so a newer model's output is not counted as a silent error.
	BaselineByVersion map[string]map[string]string
	// ModelChecksums is the expected checksum of the model file per model
	// version. Optional. It is the evidence for a corrupted model file and
	// the published checksum that an update record is compared with.
	ModelChecksums map[string]string
	// ItemNodes names the node expected to produce each item. Optional. It
	// lets a missing item be linked to the faults on that node.
	ItemNodes map[string]string
	// ItemOrder is the position of each item in the order the fault-free run
	// produced them. Optional. Only the order of two items of the same node
	// matters. With ItemNodes it tells a missing item the node had passed
	// (lost) from one in the tail of work it never got to (not reached).
	ItemOrder map[string]int

	Records  []collector.Record
	Timeline *compiler.Timeline
	// Applied is the list of faults as they were really applied, with real
	// times. Optional. It may hold kinds the planned timeline lacks, such as
	// "throttle" intervals, "model_file_flip" and "model_published". When it
	// is nil the planned events of the timeline are used.
	Applied []compiler.Event
	// RunEndS is when the run ended, in seconds from Start. Optional: 0 means
	// the planned length of the timeline, and without a timeline the latest
	// of the event ends and the record times. Pass it when the run really
	// ended at another time than planned (the applied log knows).
	RunEndS float64
}

// ModelFlips counts the model_file_flip events of a run and how many of them
// were followed by a record produced on the flipped node. An event with no
// node counts as followed when any node produced a record after it.
type ModelFlips struct {
	Applied         int `json:"applied"`
	WithOutputAfter int `json:"with_output_after"`
}

// Scorecard is the result for one run.
type Scorecard struct {
	RunID    string `json:"run_id"`
	Profile  string `json:"profile"`
	Workload string `json:"workload"`

	BaselineItems int `json:"baseline_items"`
	RecordsSeen   int `json:"records_received"`
	UpdateRecords int `json:"update_records,omitempty"` // records named "update:<version>"

	// 1. Completed: share of baseline items delivered at least once. An item
	// is delivered when at least one record for it carries no error.
	Delivered    int     `json:"items_delivered"`
	CompletedPct float64 `json:"completed_pct"`

	// 2. Work redone: how many times an item was produced again, per
	// interruption (power cut or reboot). Two records are two productions of
	// an item when they differ in node or production time (ts). Records that
	// carry an error are not productions. Items that never arrived are
	// counted under completed and data integrity, since records alone cannot
	// say whether a fault or a closed link kept them back.
	Interruptions             int     `json:"interruptions"`
	WorkRedone                int     `json:"work_redone_items"`
	WorkRedonePerInterruption float64 `json:"work_redone_per_interruption"`

	// 3. Recovery time: from the end of a link outage, power cut or reboot
	// to the next result received from that node that is neither a caught
	// error nor wrong.
	RecoveryMedianS float64 `json:"recovery_median_s"`
	RecoveryMaxS    float64 `json:"recovery_max_s"`
	Recoveries      int     `json:"recoveries_measured"`
	NoResultAfter   int     `json:"faults_with_no_result_after"`

	// ModelFlips says whether the bit flips in model files could have shown
	// anything: a flip on a node that sent no record afterwards (the run
	// ended, or its link stayed down) tested nothing. Nil in a scorecard
	// written before this number existed.
	ModelFlips *ModelFlips `json:"model_file_flips,omitempty"`

	// 4. Silent errors: items with at least one record whose hash differs
	// from the expected hash while the record carries no error. The workload
	// raised no error; only the baseline shows it.
	SilentErrors   int     `json:"silent_error_items"`
	SilentErrorPct float64 `json:"silent_error_pct_of_delivered"`

	// Caught errors: items with at least one record that carries an error.
	// The workload knew, so these are not silent errors. Failed is the part
	// of them that never got a result without an error.
	CaughtErrors int `json:"caught_error_items"`
	Failed       int `json:"failed_items"`
	// Degraded: items with at least one record marked degraded. A degraded
	// record is compared only with the baseline for its own model version;
	// without one it counts here and nowhere else.
	Degraded int `json:"degraded_items"`
	// Unverified: items with a record from a model version that the
	// per-version baseline does not cover for that item, with a hash that
	// differs from the plain baseline and no evidence of a stale or corrupted
	// model. The scorecard cannot say whether such an output is right.
	Unverified int `json:"unverified_items"`

	// 5. Data integrity at the collector. Missing items never arrived in any
	// form. They are split in two. A missing item is not reached when its
	// expected node and its place in the baseline order are known
	// (Input.ItemNodes, Input.ItemOrder) and no record names an item of that
	// node that comes later in the order: it lies in the tail of work the
	// node never got to before the run ended. Every other missing item is
	// lost: the node had passed it, or nothing is known about it.
	// MissingLost + MissingNotReached = Missing.
	// Duplicates counts repeated deliveries: records beyond the first for the
	// same production (same item, node and ts). Records the workload sent
	// without a ts cannot be told apart by time; two of them with the same
	// item, node and output_hash count as one production delivered twice.
	Missing           int `json:"missing_items"`
	MissingLost       int `json:"missing_lost_items"`
	MissingNotReached int `json:"missing_not_reached_items"`
	Duplicates        int `json:"duplicate_records"`
	Unknown           int `json:"unknown_items"` // records for items not in the baseline

	// Faults counts events by kind. FaultSource says where they came from:
	// "applied" (Input.Applied) or "planned" (the timeline).
	Faults      map[string]int `json:"faults"`
	FaultSource string         `json:"fault_source"`

	// The AI numbers. Each is left out when the records do not carry the
	// fields it needs.
	WrongByCause map[string]int `json:"wrong_by_cause,omitempty"`       // 6
	Deadlines    *Deadlines     `json:"deadlines,omitempty"`            // 7
	Updates      *Updates       `json:"updates,omitempty"`              // 8
	FleetSpread  *FleetSpread   `json:"fleet_version_spread,omitempty"` // 9
	CauseLinks   *CauseLinks    `json:"cause_links,omitempty"`
	Coverage     *Coverage      `json:"coverage,omitempty"`
}

// Verdicts for one record.
const (
	stOK         = iota // matches the expected hash, or degraded with nothing to compare with
	stWrong             // differs from the expected hash, no error raised
	stError             // the workload reported an error
	stUnverified        // no expected hash for this item at this model version
)

// obs is one record of a baseline item with its times and verdict.
type obs struct {
	r      *collector.Record
	at     float64 // produced, seconds from the start of the run
	recv   float64 // received, seconds from the start of the run
	status int
}

// valid reports whether the record is a usable result.
func (o obs) valid() bool { return o.status == stOK || o.status == stUnverified }

// prodKey identifies one production of an item: item, node and production
// time. A record the workload sent without a ts (the collector filled it in
// with the time of receipt) has no production time; its output hash stands
// in, so the same result sent twice is one production.
type prodKey struct {
	item, node string
	ts         int64
	hash       string
}

func keyOf(r *collector.Record) prodKey {
	if r.NoTS {
		return prodKey{item: r.Item, node: r.Node, hash: r.OutputHash}
	}
	return prodKey{item: r.Item, node: r.Node, ts: r.TS.UnixNano()}
}

// itemAgg collects what the records say about one item.
type itemAgg struct {
	delivered, errored, degraded, unverified bool
	hasDeadline                              bool
	prods                                    map[prodKey]bool // productions without an error
	// The first record by production time that showed each problem, for the
	// cause links.
	wrong, late, redone, dup *obs
}

// Compute scores one run.
func Compute(in Input) Scorecard {
	c := newCtx(in)
	sc := Scorecard{
		RunID: in.RunID, Workload: in.Workload, Profile: c.tl.Profile,
		BaselineItems: len(c.known), RecordsSeen: len(in.Records),
		Faults: map[string]int{}, FaultSource: c.source,
	}
	items := map[string]*itemAgg{}
	seenKey := map[prodKey]bool{}
	type hit struct {
		at float64
		ok bool
	}
	byNode := map[string][]hit{}
	lastProduced := map[string]float64{} // node -> time of its last record, by production time
	producedAny := false
	lastAny := 0.0
	// Records are taken by production time, not in the order given: records
	// can arrive out of order (a spooled result delivered late), and "the
	// first record that showed a problem" must be the first in time. Records
	// with the same ts keep the order given.
	order := make([]int, len(in.Records))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return in.Records[order[i]].TS.Before(in.Records[order[j]].TS) })
	// Records of baseline items. The capacity is fixed up front so pointers
	// into the slice stay valid while it fills.
	all := make([]obs, 0, len(in.Records))
	var updates []*collector.Record
	for _, i := range order {
		r := &in.Records[i]
		if strings.HasPrefix(r.Item, UpdatePrefix) {
			sc.UpdateRecords++
			updates = append(updates, r)
			continue
		}
		if !c.known[r.Item] {
			sc.Unknown++
			continue
		}
		o := obs{r: r, at: c.secs(r.TS), recv: c.secs(r.ReceivedAt), status: c.judge(r)}
		all = append(all, o)
		if at, seen := lastProduced[r.Node]; !seen || o.at > at {
			lastProduced[r.Node] = o.at
		}
		if !producedAny || o.at > lastAny {
			producedAny, lastAny = true, o.at
		}
		a := items[r.Item]
		if a == nil {
			a = &itemAgg{prods: map[prodKey]bool{}}
			items[r.Item] = a
		}
		k := keyOf(r)
		if seenKey[k] {
			sc.Duplicates++
			if a.dup == nil {
				a.dup = &all[len(all)-1]
			}
		}
		first := !seenKey[k]
		seenKey[k] = true
		switch o.status {
		case stError:
			a.errored = true
		case stWrong:
			if a.wrong == nil {
				a.wrong = &all[len(all)-1]
			}
		case stUnverified:
			a.unverified = true
		}
		if o.status != stError {
			a.delivered = true
			if !a.prods[k] {
				if len(a.prods) > 0 && a.redone == nil {
					a.redone = &all[len(all)-1]
				}
				a.prods[k] = true
			}
		}
		if r.Degraded && o.status != stError {
			a.degraded = true
		}
		if first && r.LatencyMs > 0 && r.DeadlineMs > 0 {
			a.hasDeadline = true
			if r.LatencyMs > r.DeadlineMs && a.late == nil {
				a.late = &all[len(all)-1]
			}
		}
		byNode[r.Node] = append(byNode[r.Node], hit{o.recv, o.valid()})
	}
	for _, hits := range byNode {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	}

	for _, a := range items {
		if a.delivered {
			sc.Delivered++
		}
		if a.errored {
			sc.CaughtErrors++
			if !a.delivered {
				sc.Failed++
			}
		}
		if a.wrong != nil {
			sc.SilentErrors++
		}
		if a.degraded {
			sc.Degraded++
		}
		if a.unverified {
			sc.Unverified++
		}
		if n := len(a.prods); n > 1 {
			sc.WorkRedone += n - 1
		}
	}
	sc.Missing = sc.BaselineItems - len(items)
	notReached := c.notReached(items)
	sc.MissingNotReached = len(notReached)
	sc.MissingLost = sc.Missing - sc.MissingNotReached
	sc.CompletedPct = pct(sc.Delivered, sc.BaselineItems)
	sc.SilentErrorPct = pct(sc.SilentErrors, sc.Delivered)

	var recov []float64
	for _, e := range c.events {
		sc.Faults[e.Kind]++
		if e.Kind == compiler.PowerCut || e.Kind == compiler.Reboot {
			sc.Interruptions++
		}
		if e.Kind == compiler.ModelFileFlip {
			if sc.ModelFlips == nil {
				sc.ModelFlips = &ModelFlips{}
			}
			sc.ModelFlips.Applied++
			last, seen := lastProduced[e.Node]
			if e.Node == "" {
				last, seen = lastAny, producedAny
			}
			if seen && last > e.T {
				sc.ModelFlips.WithOutputAfter++
			}
		}
		if e.Kind != compiler.LinkDown && e.Kind != compiler.PowerCut && e.Kind != compiler.Reboot {
			continue
		}
		if c.runEnd > 0 && e.End() >= c.runEnd {
			continue // still in progress when the run ended
		}
		// An event with an empty node is for every node: each one recovers
		// on its own.
		nodes := []string{e.Node}
		if e.Node == "" {
			nodes = c.allNodes(sortedKeys(byNode))
		}
		for _, node := range nodes {
			hits := byNode[node]
			i := sort.Search(len(hits), func(i int) bool { return hits[i].at >= e.End() })
			for i < len(hits) && !hits[i].ok {
				i++
			}
			if i == len(hits) {
				sc.NoResultAfter++
				continue
			}
			recov = append(recov, hits[i].at-e.End())
		}
	}
	if sc.Interruptions > 0 {
		sc.WorkRedonePerInterruption = round1(float64(sc.WorkRedone) / float64(sc.Interruptions))
	}
	sc.Recoveries = len(recov)
	if len(recov) > 0 {
		sort.Float64s(recov)
		sc.RecoveryMedianS = round1(median(recov))
		sc.RecoveryMaxS = round1(recov[len(recov)-1])
	}

	sc.WrongByCause = c.wrongByCause(items)
	sc.Deadlines = c.deadlines(all, items)
	sc.Updates = c.updates(updates, all)
	sc.FleetSpread = c.fleetSpread()
	sc.CauseLinks = c.causeLinks(items, notReached)
	sc.Coverage = c.coverage()
	return sc
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// p95 is the nearest-rank 95th percentile of a sorted list.
func p95(sorted []float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(math.Ceil(0.95*float64(len(sorted))))-1]
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return round1(100 * float64(a) / float64(b))
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
