package scorecard

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// Event kinds that only the applied event list carries. internal/compiler
// does not define them yet, so they are spelled out here.
const (
	kindThrottle      = "throttle"        // interval: the node's CPU was capped by heat
	kindModelFileFlip = "model_file_flip" // instant: one bit flipped in the model file
	kindPublished     = "model_published" // instant: params["version"] = N, model version "v<N>"
)

// Causes of a wrong or late answer. A wrong answer takes the first of the
// five that holds; a late answer is during_throttle or other. Each is decided by evidence in the
// record, never by how close a fault was in time.
const (
	// CauseModelCorrupted: the record's model_sha256 differs from the
	// expected checksum for its model_version.
	CauseModelCorrupted = "model_corrupted"
	// CauseStaleModel: the record's model_version is older than the latest
	// version published before the record was produced. A cause of wrong
	// answers only; a late answer is never put down to it.
	CauseStaleModel = "stale_model"
	// CauseDuringThrottle: the record was produced inside a throttle or
	// power_low interval on its node.
	CauseDuringThrottle = "during_throttle"
	// CauseDuringLinkDown: the record was produced inside a link_down
	// interval on its node: the workload acted while what it needs from the
	// far side (a remote model endpoint, class D) could not be reached.
	CauseDuringLinkDown = "during_link_down"
	// For a wrong answer the link is checked before the throttle: an outage
	// is short and specific, while a low-power period covers half a day and
	// would otherwise claim every wrong answer inside it.
	// CauseOther: none of the above could be shown.
	CauseOther = "other"
)

// Deadlines is number 7.
//
// An item has a deadline when at least one of its records carries both
// latency_ms and deadline_ms above 0. It missed when any such record has
// latency_ms > deadline_ms. A repeated delivery of the same production is
// counted once. The p95 figures use every production with latency_ms above
// 0, split by whether the record was produced inside a throttle or power_low
// interval on its node (see CauseDuringThrottle). p95 is nearest-rank.
// MissedThrottled is the part of Missed whose first late record was produced
// inside such an interval: the late items a degraded mode would have saved.
type Deadlines struct {
	Items           int     `json:"items_with_deadline"`
	Missed          int     `json:"missed_items"`
	MissedThrottled int     `json:"missed_items_throttled"`
	MissedPct       float64 `json:"missed_pct"`

	ThrottledSamples int     `json:"latency_samples_throttled"`
	NormalSamples    int     `json:"latency_samples_not_throttled"`
	P95ThrottledMs   float64 `json:"p95_latency_ms_throttled"`
	P95NormalMs      float64 `json:"p95_latency_ms_not_throttled"`
}

// Update outcomes.
const (
	UpdateApplied    = "applied"
	UpdateRolledBack = "rolled_back"
	UpdateLeftOnOld  = "left_on_old"
	UpdateBroken     = "broken"
)

// Updates is number 8: one outcome per published version and node.
//
// The versions are those of the model_published events, plus any version
// named by an update record. A version is published for a node at the time
// of the first model_published event for it on that node (an event with an
// empty node is for every node); without an event, at the first update
// record for the version from any node. The nodes are those of the timeline
// plus those that sent records.
//
// For version V and node n, the attempt is the last record from n with item
// "update:V" by production time. The window runs from the attempt to the next
// update record from n for another version, or to the end of the run. A valid
// record is a record of a baseline item from n, produced in the window, that
// carries no error and is not wrong. The rules, first match wins:
//
//  1. left_on_old: n sent no update record for V. Without an attempt there
//     is no update that could have broken anything; a node that went quiet
//     shows up under completed and missing items instead.
//  2. broken: the window holds no valid record. One case is not broken: the
//     window was closed by the node's attempt at another version, n sent no
//     wrong result in it, and a valid record from n follows later. The node
//     moved on to the next version before it produced anything (two updates
//     in quick succession, or a bad file it caught itself) and needed no
//     manual fix. Such an attempt is judged by rules 3 and 4.
//  3. applied: the attempt carries no error and its output_hash equals the
//     published checksum of V (Input.ModelChecksums). When no checksum is
//     known for V, the attempt's model_version must name V instead.
//  4. rolled_back: anything else. The node reported the attempt, did not end
//     on V, and kept producing valid results.
//
// Limits: a node whose link stayed down from the update to the end of the run
// delivers nothing and so reads as broken, and so does an update attempted
// too close to the end for a result to follow.
type Updates struct {
	Applied    int             `json:"applied"`
	RolledBack int             `json:"rolled_back"`
	LeftOnOld  int             `json:"left_on_old"`
	Broken     int             `json:"broken"`
	Outcomes   []UpdateOutcome `json:"outcomes"`
}

// UpdateOutcome is the outcome of one published version on one node.
type UpdateOutcome struct {
	Version      string  `json:"version"`
	Node         string  `json:"node"`
	Outcome      string  `json:"outcome"`
	PublishedAtS float64 `json:"published_at_s"`
	Attempted    bool    `json:"attempted"`
	AttemptAtS   float64 `json:"attempt_at_s,omitempty"`
}

// FleetSpread is number 9. It uses the records that carry a model_version,
// leaving out update records, records with an error and degraded records (a
// fallback model is not a rollout version).
//
// Longest split: a node is taken to run the version of its latest record
// until its next one. The fleet is split while at least two nodes that have
// reported are on different versions. LongestSplitS is the longest unbroken
// split; a split still open at the end lasts to the end of the run.
//
// Non-latest outputs: a production is non-latest when its version number is
// below the latest version published for its node at or before its ts
// (model_published events). Without such events the latest version is the
// highest one any node had reported by that time. Versions that are not
// numbers ("v7" and "7" are; "canary" is not) cannot be ranked and count as
// latest.
type FleetSpread struct {
	Versions           []string `json:"versions"`
	LongestSplitS      float64  `json:"longest_split_s"`
	LongestSplitStartS float64  `json:"longest_split_start_s"`
	Outputs            int      `json:"outputs_with_version"`
	NonLatestOutputs   int      `json:"non_latest_outputs"`
	NonLatestPct       float64  `json:"non_latest_pct"`
}

// Problems a cause link can describe.
const (
	ProblemWrong     = "wrong"     // a silent error
	ProblemLate      = "late"      // missed its deadline
	ProblemMissing   = "missing"   // never arrived
	ProblemDuplicate = "duplicate" // the same production delivered again
	ProblemRedone    = "redone"    // produced again
)

// MaxCauseLinks caps the list in CauseLinks. The counts beside it stay exact.
const MaxCauseLinks = 100

// CauseLink ties one problem item to the evidence for its cause and to the
// most recent fault on its node.
type CauseLink struct {
	Item    string  `json:"item"`
	Problem string  `json:"problem"`
	Node    string  `json:"node,omitempty"`
	AtS     float64 `json:"at_s"`
	// Cause is set for wrong and late items only.
	Cause string `json:"cause,omitempty"`
	// Fault is the kind of the most recent fault on the node that started at
	// or before AtS; empty when there was none or the node is not known.
	Fault    string  `json:"fault,omitempty"`
	FaultAtS float64 `json:"fault_at_s,omitempty"`
	// GapS is the time from the end of that fault to AtS, 0 while the fault
	// was still active.
	GapS float64 `json:"gap_s"`
	// NotReached marks a missing item in the tail of work its node never got
	// to (see Scorecard.Missing). Such an item was not lost to a fault.
	NotReached bool `json:"not_reached,omitempty"`
}

// CauseLinks lists the problem items with their causes.
//
// One link is made per item and problem, from the first record that showed
// the problem:
//
//   - wrong: the first wrong record; AtS is its production time.
//   - late: the first record over its deadline; AtS is its production time.
//   - redone: the first record that was a second production; AtS is its
//     production time.
//   - duplicate: the first repeated delivery; AtS is when it was received.
//   - missing: no record at all. The node comes from Input.ItemNodes and AtS
//     is the end of the run, so the fault is the last one on that node.
//     Lost items sort before items that were not reached.
//
// The fault is the most recent event on that node (or on every node) that
// started at or before AtS; model_published is not a fault and is skipped.
// Links are sorted by AtS, then problem, then item, and the list is cut at
// MaxCauseLinks. Total and the three count maps cover every link.
type CauseLinks struct {
	Total     int            `json:"total"`
	ByProblem map[string]int `json:"by_problem"`
	ByCause   map[string]int `json:"by_cause,omitempty"` // wrong and late items
	ByFault   map[string]int `json:"by_fault"`           // fault kind, or "none"
	Truncated bool           `json:"truncated"`
	Links     []CauseLink    `json:"links"`
}

// Coverage says whether the run's faults reached each step of the workload.
//
// A phase is covered when at least one link_down and at least one power_cut
// or reboot overlapped a record of that phase on the same node. A record
// spans the time from the node's previous record (the start of the run for
// its first) to its own production time, stretched back by latency_ms when
// that reaches further: the time the node spent getting to this record. A
// node that is off sends nothing, so a power cut is seen in the span of the
// record that follows it. That record is often a different step (a workload
// that reports "load" at every start would take every power cut for its load
// step), so a power cut or reboot also counts for the phase of the node's
// last record before it began: the step the node was last seen doing when
// the power went. This applies only when the node reported again afterwards;
// a cut after a node's last record says nothing about any step. Every record
// with a phase counts, update and error records included.
type Coverage struct {
	Phases     []PhaseCoverage `json:"phases"`
	Covered    int             `json:"phases_covered"`
	CoveredPct float64         `json:"covered_pct"`
}

// PhaseCoverage is the coverage of one phase. The hit counts are numbers of
// distinct fault events: an event for every node (empty node) counts once.
type PhaseCoverage struct {
	Phase        string `json:"phase"`
	Records      int    `json:"records"`
	LinkDownHits int    `json:"link_down_hits"`
	PowerHits    int    `json:"power_cut_or_reboot_hits"`
	Covered      bool   `json:"covered"`
}

// ctx holds the inputs of one Compute call in the forms the numbers need.
type ctx struct {
	in     Input
	tl     *compiler.Timeline
	events []compiler.Event
	source string
	runEnd float64 // seconds from the start; see Input.RunEndS

	known  map[string]bool              // items the run should deliver
	byVer  map[string]map[string]string // canonical version -> item -> hash
	sums   map[string]string            // canonical version -> model checksum
	nodeEv map[string][]compiler.Event  // events per node, by start time
}

func newCtx(in Input) *ctx {
	c := &ctx{in: in, tl: in.Timeline, source: "planned", known: map[string]bool{}, byVer: map[string]map[string]string{}, sums: map[string]string{}, nodeEv: map[string][]compiler.Event{}}
	if c.tl == nil {
		c.tl = &compiler.Timeline{}
	}
	c.events, c.runEnd = c.tl.Events, c.tl.RunDurationS
	if in.Applied != nil {
		c.events, c.source = in.Applied, "applied"
	}
	if in.RunEndS > 0 {
		c.runEnd = in.RunEndS
	}
	if c.runEnd <= 0 {
		// No length given: the run lasted at least until its last event
		// ended and its last record was produced or received.
		for _, e := range c.events {
			c.runEnd = math.Max(c.runEnd, e.End())
		}
		for i := range in.Records {
			c.runEnd = math.Max(c.runEnd, math.Max(c.secs(in.Records[i].TS), c.secs(in.Records[i].ReceivedAt)))
		}
	}
	for item := range in.Baseline {
		c.known[item] = true
	}
	// Two spellings of one version ("v2" and "2") are merged. The keys are
	// taken in sorted order and the first spelling wins, so the result does
	// not depend on map order.
	for _, v := range sortedKeys(in.BaselineByVersion) {
		cv := canon(v)
		if c.byVer[cv] == nil {
			c.byVer[cv] = map[string]string{}
		}
		for item, h := range in.BaselineByVersion[v] {
			c.known[item] = true
			if _, ok := c.byVer[cv][item]; !ok {
				c.byVer[cv][item] = h
			}
		}
	}
	for _, v := range sortedKeys(in.ModelChecksums) {
		if _, ok := c.sums[canon(v)]; !ok {
			c.sums[canon(v)] = in.ModelChecksums[v]
		}
	}
	return c
}

// secs converts a time to seconds from the start of the run.
func (c *ctx) secs(t time.Time) float64 { return t.Sub(c.in.Start).Seconds() }

// versionNum reads "v7", "V7" or "7" as 7.
func versionNum(v string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimLeft(v, "vV"), 64)
	return n, err == nil && v != ""
}

// canon gives one spelling per version: "v<N>" for numbers, else unchanged.
func canon(v string) string {
	if n, ok := versionNum(v); ok {
		return fmt.Sprintf("v%g", n)
	}
	return v
}

func onNode(e compiler.Event, node string) bool { return e.Node == node || e.Node == "" }

// eventsOn returns the events that apply to a node, by start time.
func (c *ctx) eventsOn(node string) []compiler.Event {
	if evs, ok := c.nodeEv[node]; ok {
		return evs
	}
	var evs []compiler.Event
	for _, e := range c.events {
		if onNode(e, node) {
			evs = append(evs, e)
		}
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].T < evs[j].T })
	c.nodeEv[node] = evs
	return evs
}

// throttled reports whether [from, to] overlaps a throttle or power_low
// interval on the node.
func (c *ctx) throttled(node string, from, to float64) bool {
	for _, e := range c.eventsOn(node) {
		if e.T > to {
			break
		}
		if (e.Kind == kindThrottle || e.Kind == compiler.PowerLow) && e.End() >= from {
			return true
		}
	}
	return false
}

// linkDown reports whether [from, to] overlaps a link_down interval on the
// node.
func (c *ctx) linkDown(node string, from, to float64) bool {
	for _, e := range c.eventsOn(node) {
		if e.T > to {
			break
		}
		if e.Kind == compiler.LinkDown && e.End() >= from {
			return true
		}
	}
	return false
}

// producedIn is the time the record took to produce: from ts - latency_ms to ts.
func (c *ctx) producedIn(r *collector.Record) (from, to float64) {
	to = c.secs(r.TS)
	return to - r.LatencyMs/1000, to
}

// latestPublished returns the highest version published for the node at or
// before the given time.
func (c *ctx) latestPublished(node string, at float64) (float64, bool) {
	latest, found := 0.0, false
	for _, e := range c.eventsOn(node) {
		if e.T > at {
			break
		}
		if v, ok := e.Params["version"]; ok && e.Kind == kindPublished && (!found || v > latest) {
			latest, found = v, true
		}
	}
	return latest, found
}

// stale reports whether the record came from a model version older than the
// latest one published before it was produced.
func (c *ctx) stale(r *collector.Record) bool {
	n, ok := versionNum(r.ModelVersion)
	if !ok {
		return false
	}
	latest, found := c.latestPublished(r.Node, c.secs(r.TS))
	return found && n < latest
}

// corrupted reports whether the record's model checksum differs from the
// expected checksum for its model version.
func (c *ctx) corrupted(r *collector.Record) bool {
	want, ok := c.sums[canon(r.ModelVersion)]
	return ok && r.ModelSHA256 != "" && r.ModelSHA256 != want
}

// judge gives the verdict for one record of a baseline item. The rules, first
// match wins:
//
//  1. The record carries an error: caught error.
//  2. It carries a model_version with an expected hash for this item: right
//     when the hashes match, wrong when they differ. Degraded or not.
//  3. It is degraded: accepted. There is nothing to compare a deliberately
//     reduced answer with.
//  4. Its hash equals the plain baseline hash of the item: right.
//  5. It carries a model_version that the per-version baseline does not cover
//     for this item, or the item has no plain baseline hash: wrong when the
//     record is shown to come from a corrupted or stale model, else
//     unverified.
//  6. Otherwise: wrong.
func (c *ctx) judge(r *collector.Record) int {
	if r.Error != "" {
		return stError
	}
	if r.ModelVersion != "" {
		if want, ok := c.byVer[canon(r.ModelVersion)][r.Item]; ok {
			if r.OutputHash == want {
				return stOK
			}
			return stWrong
		}
	}
	if r.Degraded {
		return stOK
	}
	want, ok := c.in.Baseline[r.Item]
	if ok && r.OutputHash == want {
		return stOK
	}
	if !ok || (r.ModelVersion != "" && len(c.byVer) > 0) {
		if c.corrupted(r) || c.stale(r) {
			return stWrong
		}
		return stUnverified
	}
	return stWrong
}

// lateCause names why a record missed its deadline. Only a capped CPU is
// evidence for that: a stale or corrupted model makes an answer wrong, not
// slow.
func (c *ctx) lateCause(r *collector.Record) string {
	if from, to := c.producedIn(r); c.throttled(r.Node, from, to) {
		return CauseDuringThrottle
	}
	return CauseOther
}

// cause names why a record is wrong. The checks run in this order and the
// first that holds wins.
func (c *ctx) cause(r *collector.Record) string {
	from, to := c.producedIn(r)
	switch {
	case c.corrupted(r):
		return CauseModelCorrupted
	case c.stale(r):
		return CauseStaleModel
	case c.linkDown(r.Node, from, to):
		return CauseDuringLinkDown
	case c.throttled(r.Node, from, to):
		return CauseDuringThrottle
	}
	return CauseOther
}

// wrongByCause is number 6: the silent-error items split by the cause of
// their first wrong record. The counts add up to SilentErrors.
func (c *ctx) wrongByCause(items map[string]*itemAgg) map[string]int {
	var out map[string]int
	for _, a := range items {
		if a.wrong == nil {
			continue
		}
		if out == nil {
			out = map[string]int{}
		}
		out[c.cause(a.wrong.r)]++
	}
	return out
}

// deadlines is number 7. It is nil when no record carries latency_ms.
func (c *ctx) deadlines(all []obs, items map[string]*itemAgg) *Deadlines {
	var in, out []float64
	seen := map[prodKey]bool{}
	for _, o := range all {
		if k := keyOf(o.r); o.r.LatencyMs <= 0 || seen[k] {
			continue
		} else {
			seen[k] = true
		}
		if from, to := c.producedIn(o.r); c.throttled(o.r.Node, from, to) {
			in = append(in, o.r.LatencyMs)
		} else {
			out = append(out, o.r.LatencyMs)
		}
	}
	if len(in)+len(out) == 0 {
		return nil
	}
	sort.Float64s(in)
	sort.Float64s(out)
	d := &Deadlines{ThrottledSamples: len(in), NormalSamples: len(out), P95ThrottledMs: p95(in), P95NormalMs: p95(out)}
	for _, a := range items {
		if a.hasDeadline {
			d.Items++
		}
		if a.late != nil {
			d.Missed++
			if c.lateCause(a.late.r) == CauseDuringThrottle {
				d.MissedThrottled++
			}
		}
	}
	d.MissedPct = pct(d.Missed, d.Items)
	return d
}

// updates is number 8. It is nil when the run has neither model_published
// events nor update records. The rules are on the Updates type.
func (c *ctx) updates(ups []*collector.Record, all []obs) *Updates {
	type attempt struct {
		at      float64
		version string
		r       *collector.Record
	}
	nodeSet := map[string]bool{}
	for _, n := range c.tl.Nodes {
		nodeSet[n] = true
	}
	valid := map[string][]float64{} // node -> production times of valid records
	wrong := map[string][]float64{} // node -> production times of wrong results sent without an error
	for _, o := range all {
		nodeSet[o.r.Node] = true
		if o.valid() {
			valid[o.r.Node] = append(valid[o.r.Node], o.at)
		} else if o.r.Error == "" {
			wrong[o.r.Node] = append(wrong[o.r.Node], o.at)
		}
	}
	attempts := map[string][]attempt{} // node -> update records by time
	firstSeen := map[string]float64{}  // version -> first update record
	versions := map[string]bool{}
	for _, r := range ups {
		v, at := canon(strings.TrimPrefix(r.Item, UpdatePrefix)), c.secs(r.TS)
		nodeSet[r.Node] = true
		versions[v] = true
		attempts[r.Node] = append(attempts[r.Node], attempt{at, v, r})
		if t, ok := firstSeen[v]; !ok || at < t {
			firstSeen[v] = at
		}
	}
	for _, e := range c.events {
		if n, ok := e.Params["version"]; ok && e.Kind == kindPublished {
			versions[fmt.Sprintf("v%g", n)] = true
		}
	}
	if len(versions) == 0 {
		return nil
	}
	for _, list := range attempts {
		sort.SliceStable(list, func(i, j int) bool { return list[i].at < list[j].at })
	}
	for _, list := range valid {
		sort.Float64s(list)
	}
	for _, list := range wrong {
		sort.Float64s(list)
	}
	// publishedAt gives when the version was published for the node. A
	// version with events is not published on nodes its events leave out.
	hasEvent := map[string]bool{}
	for _, e := range c.events {
		if n, ok := e.Params["version"]; ok && e.Kind == kindPublished {
			hasEvent[fmt.Sprintf("v%g", n)] = true
		}
	}
	publishedAt := func(v, node string) (float64, bool) {
		if !hasEvent[v] {
			t, ok := firstSeen[v]
			return t, ok
		}
		for _, e := range c.eventsOn(node) {
			if n, ok := e.Params["version"]; ok && e.Kind == kindPublished && fmt.Sprintf("v%g", n) == v {
				return e.T, true
			}
		}
		return 0, false
	}

	u := &Updates{}
	for _, v := range sortedVersions(versions) {
		for _, node := range sortedKeys(nodeSet) {
			pubAt, ok := publishedAt(v, node)
			if !ok {
				continue
			}
			o := UpdateOutcome{Version: v, Node: node, PublishedAtS: round3(pubAt)}
			from, to := pubAt, math.Inf(1)
			var last *attempt
			list := attempts[node]
			for i := range list {
				if list[i].version == v {
					last = &list[i]
				}
			}
			if last != nil {
				o.Attempted, o.AttemptAtS, from = true, round3(last.at), last.at
				for _, a := range list {
					if a.version != v && a.at > last.at {
						to = a.at
						break
					}
				}
			}
			times := valid[node]
			i := sort.SearchFloat64s(times, from)
			noValid := i == len(times) || times[i] >= to
			// movedOn is the exception of rule 2.
			movedOn := func() bool {
				if math.IsInf(to, 1) || i == len(times) {
					return false
				}
				w := wrong[node]
				j := sort.SearchFloat64s(w, from)
				return j == len(w) || w[j] >= to
			}
			switch {
			case last == nil:
				o.Outcome = UpdateLeftOnOld
				u.LeftOnOld++
			case noValid && !movedOn():
				o.Outcome = UpdateBroken
				u.Broken++
			case last.r.Error == "" && c.loaded(last.r, v):
				o.Outcome = UpdateApplied
				u.Applied++
			default:
				o.Outcome = UpdateRolledBack
				u.RolledBack++
			}
			u.Outcomes = append(u.Outcomes, o)
		}
	}
	return u
}

// loaded reports whether an update record shows that the node loaded the
// published model file of version v.
func (c *ctx) loaded(r *collector.Record, v string) bool {
	if sum, ok := c.sums[v]; ok {
		return r.OutputHash == sum
	}
	return r.ModelVersion != "" && canon(r.ModelVersion) == v
}

// fleetSpread is number 9. It is nil when no record carries a model_version.
// The rules are on the FleetSpread type.
func (c *ctx) fleetSpread() *FleetSpread {
	type sample struct {
		at float64
		r  *collector.Record
	}
	var samples []sample
	seen := map[prodKey]bool{}
	hasPublished := false
	for _, e := range c.events {
		hasPublished = hasPublished || e.Kind == kindPublished
	}
	for i := range c.in.Records {
		r := &c.in.Records[i]
		if r.ModelVersion == "" || r.Error != "" || r.Degraded || strings.HasPrefix(r.Item, UpdatePrefix) || seen[keyOf(r)] {
			continue
		}
		seen[keyOf(r)] = true
		samples = append(samples, sample{c.secs(r.TS), r})
	}
	if len(samples) == 0 {
		return nil
	}
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].at < samples[j].at })

	fs := &FleetSpread{Outputs: len(samples)}
	versions := map[string]bool{}
	current := map[string]string{} // node -> version of its latest record
	highest, anyNum := 0.0, false
	split, splitStart := false, 0.0
	closeSplit := func(end float64) {
		if d := end - splitStart; split && d > fs.LongestSplitS {
			fs.LongestSplitS, fs.LongestSplitStartS = round3(d), round3(splitStart)
		}
		split = false
	}
	for i := 0; i < len(samples); {
		// Take every record of this instant before looking at the fleet.
		j := i
		for ; j < len(samples) && samples[j].at == samples[i].at; j++ {
			r := samples[j].r
			current[r.Node] = canon(r.ModelVersion)
			versions[canon(r.ModelVersion)] = true
			if n, ok := versionNum(r.ModelVersion); ok && (!anyNum || n > highest) {
				highest, anyNum = n, true
			}
		}
		for _, s := range samples[i:j] {
			n, ok := versionNum(s.r.ModelVersion)
			if hasPublished && c.stale(s.r) || !hasPublished && ok && n < highest {
				fs.NonLatestOutputs++
			}
		}
		distinct := map[string]bool{}
		for _, v := range current {
			distinct[v] = true
		}
		switch at := samples[i].at; {
		case len(distinct) > 1 && !split:
			split, splitStart = true, at
		case len(distinct) <= 1 && split:
			closeSplit(at)
		}
		i = j
	}
	closeSplit(math.Max(c.runEnd, samples[len(samples)-1].at))
	fs.Versions = sortedVersions(versions)
	fs.NonLatestPct = pct(fs.NonLatestOutputs, fs.Outputs)
	return fs
}

// allNodes lists the nodes of the timeline and the given ones, sorted.
func (c *ctx) allNodes(more []string) []string {
	set := map[string]bool{}
	for _, n := range c.tl.Nodes {
		set[n] = true
	}
	for _, n := range more {
		set[n] = true
	}
	return sortedKeys(set)
}

// notReached returns the missing items that lie in the tail of work their
// node never got to: the expected node and the baseline position of the item
// are known, and no record names an item of that node with a later position.
// The rule is on Scorecard.Missing.
func (c *ctx) notReached(items map[string]*itemAgg) map[string]bool {
	out := map[string]bool{}
	if len(c.in.ItemOrder) == 0 || len(c.in.ItemNodes) == 0 {
		return out
	}
	reached := map[string]int{} // node -> highest position a record named
	for item := range items {
		node, ok := c.in.ItemNodes[item]
		pos, ok2 := c.in.ItemOrder[item]
		if cur, seen := reached[node]; ok && ok2 && (!seen || pos > cur) {
			reached[node] = pos
		}
	}
	for item := range c.known {
		if items[item] != nil {
			continue
		}
		node, ok := c.in.ItemNodes[item]
		pos, ok2 := c.in.ItemOrder[item]
		if !ok || !ok2 {
			continue
		}
		if top, seen := reached[node]; !seen || pos > top {
			out[item] = true
		}
	}
	return out
}

// lastFault returns the most recent fault on the node that started at or
// before the given time.
func (c *ctx) lastFault(node string, at float64) (compiler.Event, bool) {
	evs := c.eventsOn(node)
	for i := sort.Search(len(evs), func(i int) bool { return evs[i].T > at }) - 1; i >= 0; i-- {
		if evs[i].Kind != kindPublished {
			return evs[i], true
		}
	}
	return compiler.Event{}, false
}

// causeLinks builds the cause links. It is nil when no item has a problem.
// The rules are on the CauseLinks type.
func (c *ctx) causeLinks(items map[string]*itemAgg, notReached map[string]bool) *CauseLinks {
	var links []CauseLink
	add := func(item, problem, node string, at float64, nodeKnown bool, cause string) {
		l := CauseLink{Item: item, Problem: problem, Node: node, AtS: round3(at), Cause: cause}
		if e, ok := c.lastFault(node, at); ok && nodeKnown {
			l.Fault, l.FaultAtS, l.GapS = e.Kind, e.T, round3(math.Max(0, at-e.End()))
		}
		links = append(links, l)
	}
	for item, a := range items {
		if o := a.wrong; o != nil {
			add(item, ProblemWrong, o.r.Node, o.at, true, c.cause(o.r))
		}
		if o := a.late; o != nil {
			add(item, ProblemLate, o.r.Node, o.at, true, c.lateCause(o.r))
		}
		if o := a.redone; o != nil {
			add(item, ProblemRedone, o.r.Node, o.at, true, "")
		}
		if o := a.dup; o != nil {
			add(item, ProblemDuplicate, o.r.Node, o.recv, true, "")
		}
	}
	for item := range c.known {
		if items[item] == nil {
			node, ok := c.in.ItemNodes[item]
			add(item, ProblemMissing, node, c.runEnd, ok, "")
			links[len(links)-1].NotReached = notReached[item]
		}
	}
	if len(links) == 0 {
		return nil
	}
	sort.Slice(links, func(i, j int) bool {
		a, b := links[i], links[j]
		if a.AtS != b.AtS {
			return a.AtS < b.AtS
		}
		if a.Problem != b.Problem {
			return a.Problem < b.Problem
		}
		if a.NotReached != b.NotReached {
			return !a.NotReached
		}
		return a.Item < b.Item
	})
	cl := &CauseLinks{Total: len(links), ByProblem: map[string]int{}, ByFault: map[string]int{}}
	for _, l := range links {
		cl.ByProblem[l.Problem]++
		if l.Cause != "" {
			if cl.ByCause == nil {
				cl.ByCause = map[string]int{}
			}
			cl.ByCause[l.Cause]++
		}
		if l.Fault == "" {
			cl.ByFault["none"]++
		} else {
			cl.ByFault[l.Fault]++
		}
	}
	if len(links) > MaxCauseLinks {
		links, cl.Truncated = links[:MaxCauseLinks], true
	}
	cl.Links = links
	return cl
}

// coverage is nil when no record carries a phase. The rules are on the
// Coverage type.
func (c *ctx) coverage() *Coverage {
	type span struct {
		from, to float64
		phase    string
	}
	byNode := map[string][]span{}
	phases := map[string]*PhaseCoverage{}
	for i := range c.in.Records {
		r := &c.in.Records[i]
		from, to := c.producedIn(r)
		byNode[r.Node] = append(byNode[r.Node], span{from, to, r.Phase})
		if r.Phase == "" {
			continue
		}
		if phases[r.Phase] == nil {
			phases[r.Phase] = &PhaseCoverage{Phase: r.Phase}
		}
		phases[r.Phase].Records++
	}
	if len(phases) == 0 {
		return nil
	}
	// reach[node][i] is the earliest start of span i or any later one, so a
	// scan can stop as soon as no later span can reach back to the fault.
	reach := map[string][]float64{}
	for node, spans := range byNode {
		sort.SliceStable(spans, func(i, j int) bool { return spans[i].to < spans[j].to })
		prev := 0.0
		for i := range spans {
			spans[i].from = math.Min(spans[i].from, math.Min(prev, spans[i].to))
			prev = spans[i].to
		}
		rs := make([]float64, len(spans))
		for i := len(spans) - 1; i >= 0; i-- {
			rs[i] = spans[i].from
			if i+1 < len(spans) && rs[i+1] < rs[i] {
				rs[i] = rs[i+1]
			}
		}
		reach[node] = rs
	}
	for _, e := range c.events {
		power := e.Kind == compiler.PowerCut || e.Kind == compiler.Reboot
		if !power && e.Kind != compiler.LinkDown {
			continue
		}
		hit := map[string]bool{} // phases this event has been counted for
		// An event with an empty node is for every node; it still counts
		// once per phase.
		for _, node := range sortedKeys(byNode) {
			spans := byNode[node]
			if !onNode(e, node) {
				continue
			}
			rs := reach[node]
			first := sort.Search(len(spans), func(i int) bool { return spans[i].to >= e.T })
			// The step the node was last seen doing before the power went.
			if power && first > 0 && first < len(spans) {
				if ph := spans[first-1].phase; ph != "" && !hit[ph] {
					hit[ph] = true
					phases[ph].PowerHits++
				}
			}
			for i := first; i < len(spans) && rs[i] <= e.End(); i++ {
				s := spans[i]
				if s.phase == "" || s.from > e.End() || hit[s.phase] {
					continue
				}
				hit[s.phase] = true
				if power {
					phases[s.phase].PowerHits++
				} else {
					phases[s.phase].LinkDownHits++
				}
			}
		}
	}
	cov := &Coverage{}
	for _, name := range sortedKeys(phases) {
		p := phases[name]
		p.Covered = p.LinkDownHits > 0 && p.PowerHits > 0
		if p.Covered {
			cov.Covered++
		}
		cov.Phases = append(cov.Phases, *p)
	}
	cov.CoveredPct = pct(cov.Covered, len(cov.Phases))
	return cov
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sortedVersions orders versions by number, then the rest by name.
func sortedVersions(m map[string]bool) []string {
	keys := sortedKeys(m)
	sort.SliceStable(keys, func(i, j int) bool {
		a, aok := versionNum(keys[i])
		b, bok := versionNum(keys[j])
		if aok && bok {
			return a < b
		}
		return aok && !bok
	})
	return keys
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
