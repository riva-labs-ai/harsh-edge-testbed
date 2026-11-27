// Package scorecard compares the records of a run with its baseline and the
// fault timeline, and reduces them to five numbers.
package scorecard

import (
	"math"
	"sort"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// Input is everything needed to score one run.
type Input struct {
	RunID    string
	Workload string
	Start    time.Time
	Baseline map[string]string // item -> expected output hash
	Records  []collector.Record
	Timeline *compiler.Timeline
}

// Scorecard is the result for one run.
type Scorecard struct {
	RunID    string `json:"run_id"`
	Profile  string `json:"profile"`
	Workload string `json:"workload"`

	BaselineItems int `json:"baseline_items"`
	RecordsSeen   int `json:"records_received"`

	// 1. Completed: share of baseline items delivered at least once.
	Delivered    int     `json:"items_delivered"`
	CompletedPct float64 `json:"completed_pct"`

	// 2. Work redone: items delivered more than once because progress was
	// lost, per interruption (power cut or reboot). Items that never arrived
	// are counted under completed and data integrity, since records alone
	// cannot say whether a fault or a closed link kept them back.
	Interruptions             int     `json:"interruptions"`
	WorkRedone                int     `json:"work_redone_items"`
	WorkRedonePerInterruption float64 `json:"work_redone_per_interruption"`

	// 3. Recovery time: from the end of a link outage, power cut or reboot
	// to the next correct result received from that node.
	RecoveryMedianS float64 `json:"recovery_median_s"`
	RecoveryMaxS    float64 `json:"recovery_max_s"`
	Recoveries      int     `json:"recoveries_measured"`
	NoResultAfter   int     `json:"faults_with_no_result_after"`

	// 4. Silent errors: items delivered with a hash that differs from the
	// baseline. The workload raised no error; only the baseline shows it.
	SilentErrors   int     `json:"silent_error_items"`
	SilentErrorPct float64 `json:"silent_error_pct_of_delivered"`

	// 5. Data integrity at the collector.
	Missing    int `json:"missing_items"`
	Duplicates int `json:"duplicate_records"`
	Unknown    int `json:"unknown_items"` // records for items not in the baseline

	Faults map[string]int `json:"faults"`
}

// Compute scores one run.
func Compute(in Input) Scorecard {
	sc := Scorecard{
		RunID: in.RunID, Workload: in.Workload, Profile: in.Timeline.Profile,
		BaselineItems: len(in.Baseline), RecordsSeen: len(in.Records), Faults: map[string]int{},
	}
	seen := map[string]int{}
	wrong := map[string]bool{}
	type hit struct {
		at float64
		ok bool
	}
	byNode := map[string][]hit{}
	for _, r := range in.Records {
		want, known := in.Baseline[r.Item]
		if !known {
			sc.Unknown++
			continue
		}
		seen[r.Item]++
		ok := r.OutputHash == want
		if !ok {
			wrong[r.Item] = true
		}
		byNode[r.Node] = append(byNode[r.Node], hit{r.ReceivedAt.Sub(in.Start).Seconds(), ok})
	}
	for _, hits := range byNode {
		sort.Slice(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	}

	sc.Delivered = len(seen)
	for _, n := range seen {
		sc.Duplicates += n - 1
	}
	sc.Missing = sc.BaselineItems - sc.Delivered
	sc.SilentErrors = len(wrong)
	sc.CompletedPct = pct(sc.Delivered, sc.BaselineItems)
	sc.SilentErrorPct = pct(sc.SilentErrors, sc.Delivered)

	var recov []float64
	for _, e := range in.Timeline.Events {
		sc.Faults[e.Kind]++
		if e.Kind == compiler.PowerCut || e.Kind == compiler.Reboot {
			sc.Interruptions++
		}
		if e.Kind != compiler.LinkDown && e.Kind != compiler.PowerCut && e.Kind != compiler.Reboot {
			continue
		}
		if e.End() >= in.Timeline.RunDurationS {
			continue // still in progress when the run ended
		}
		hits := byNode[e.Node]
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
	sc.WorkRedone = sc.Duplicates
	if sc.Interruptions > 0 {
		sc.WorkRedonePerInterruption = round1(float64(sc.WorkRedone) / float64(sc.Interruptions))
	}
	sc.Recoveries = len(recov)
	if len(recov) > 0 {
		sort.Float64s(recov)
		sc.RecoveryMedianS = round1(median(recov))
		sc.RecoveryMaxS = round1(recov[len(recov)-1])
	}
	return sc
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return round1(100 * float64(a) / float64(b))
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
