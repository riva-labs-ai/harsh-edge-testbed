package compiler

import (
	"math"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/rng"
)

// Model updates.
//
// A profile with a model section publishes a new model version
// updates_per_day times per day of environment time. Publishing is one moment
// for the whole fleet: every node gets a model_published event at the same
// time, with the version number 1, 2, 3 and so on. The first one falls at a
// seeded point of the first period, the rest follow at even spacing, so a run
// shorter than one period may hold no update at all.
//
// Each node then downloads the model over its own link. The download needs
//
//	download_s = size_mb * 8000 / (link.up.effective_kbps or, if unset, link.up.bandwidth_kbps)
//
// seconds with the link up, and makes no progress while the node's link is
// down. Only link_down pauses it: power cuts and reboots are left out, since
// whether a download survives those is what the workload is tested on.
//
// Time scaling. A real download moves real bytes over a real shaped link, so
// it runs at real speed and time_scale cannot compress it. download_s is
// therefore in run-clock seconds whatever the scale. The fault schedule is
// compressed, so on the run clock the link outages come time_scale times
// closer together while the download takes as long as ever: at 10x one
// download is exposed to ten times as many faults as at 1x. The compiler works
// in environment seconds, where the same download covers
// download_s * time_scale seconds, and every time it reports is divided by
// time_scale again, like all event times. The reported window is the one the
// download has on the run clock.
//
// Params of a model_published event (all times in run-clock seconds):
const (
	// ParamVersion is the model version, counted from 1 in publishing order.
	ParamVersion = "version"
	// ParamDownloadS is the link-up time the download needs. It is the same
	// for every event of a timeline and is not divided by time_scale.
	ParamDownloadS = "download_s"
	// ParamDownloadEndS is the time on the run clock, from the start of the
	// run, at which this node's download is computed to finish: the publish
	// time plus download_s plus the node's link_down time in between. When the
	// download cannot finish within the run it is the run duration.
	ParamDownloadEndS = "download_end_s"
	// ParamDownloadCompletes is 1 when the computed download finishes within
	// the run and 0 when the run ends first.
	ParamDownloadCompletes = "download_completes"
	// ParamAtRiskFraction is set on every model_published event when
	// model.update_at_risk is true. It is the fraction of the download, from
	// 0.2 to 0.8, at which a fault should hit it. A controller that watches
	// real download progress uses it to trigger the at-risk fault at the right
	// moment, because the real download will not take exactly download_s.
	ParamAtRiskFraction = "at_risk_fraction"
	// ParamAtRisk is 1 on the one model_published event (one version on one
	// node) that carries the at-risk guarantee of the run. It is also 1 on the
	// power_cut or link_down event that the compiler added to keep that
	// guarantee; a fault from the ordinary schedule never has it.
	ParamAtRisk = "at_risk"
	// ParamAtRiskPowerCut is set next to at_risk on a model_published event:
	// 1 when the fault that hits the download is a power_cut, 0 when it is a
	// link_down.
	ParamAtRiskPowerCut = "at_risk_power_cut"
	// ParamAtRiskDownS is set next to at_risk on a model_published event: the
	// length of that fault.
	ParamAtRiskDownS = "at_risk_down_s"
	// ParamAtRiskAtS is set next to at_risk on a model_published event: the
	// planned start of that fault, which is the t_s of the power_cut or
	// link_down event it names.
	ParamAtRiskAtS = "at_risk_at_s"
)

// The at-risk fault lands at a seeded fraction of the download between
// atRiskFracMin and atRiskFracMin+atRiskFracSpan: late enough that there is
// partial data to lose, early enough that the download is not nearly done.
const (
	atRiskFracMin  = 0.2
	atRiskFracSpan = 0.6
	// fallbackDownS is the outage length, in environment seconds, used for an
	// added at-risk fault when the profile gives no length of its own.
	fallbackDownS = 60
)

type powerCut struct {
	t, downS float64
	atRisk   bool
}

// nodePlan holds what the model plan needs to know about one node, and what
// it decides. Times are environment seconds.
type nodePlan struct {
	node    string
	down    []interval // merged link outages, sorted
	cuts    []powerCut
	reboots []interval
	// riskDownAt is the start of the link_down the compiler added, or -1.
	riskDownAt float64
	downloads  []*download
}

// download is one model version on one node.
type download struct {
	version  int
	pub, end float64 // publish time and computed end of the download
	done     bool    // the download finishes within the run
	workS    float64 // link-up time needed, run-clock seconds
	frac     float64 // at-risk fraction, 0 when update_at_risk is off
	risk     *riskFault
}

// riskFault is the fault that hits a download.
type riskFault struct {
	t, downS float64
	powerCut bool
}

func (dl *download) params(scale, d float64) map[string]float64 {
	m := map[string]float64{
		ParamVersion:           float64(dl.version),
		ParamDownloadS:         round(dl.workS),
		ParamDownloadEndS:      round(dl.end / scale),
		ParamDownloadCompletes: 0,
	}
	if dl.done {
		m[ParamDownloadCompletes] = 1
	}
	if dl.frac > 0 {
		m[ParamAtRiskFraction] = dl.frac
	}
	if f := dl.risk; f != nil {
		m[ParamAtRisk] = 1
		m[ParamAtRiskPowerCut] = 0
		if f.powerCut {
			m[ParamAtRiskPowerCut] = 1
		}
		m[ParamAtRiskDownS] = round((math.Min(f.t+f.downS, d) - f.t) / scale)
		m[ParamAtRiskAtS] = round(f.t / scale)
	}
	return m
}

// planModel schedules the model updates of every node and, when
// update_at_risk is set, makes sure one download is hit by a fault.
//
// The at-risk rule. A download is at risk when a power_cut or a link_down
// of its node hits it while there is something to lose. Such a fault
//
//   - starts strictly inside the download window, after the publish time and
//     before the computed end;
//   - starts when the computed download has had at least 20% of the link-up
//     time it needs (the lowest at_risk_fraction), so a partial file exists.
//     A fault that lands while the link has been down since the publish
//     interrupts nothing;
//   - starts while the node is running, not inside another power_cut or a
//     reboot of that node.
//
// The compiler looks at the versions in order and at the nodes in list order:
//
//  1. If the ordinary schedule already puts a download at risk, nothing is
//     added. The first such download is marked at_risk, with the kind, start
//     and length of the earliest such fault.
//  2. Otherwise one fault is added to the first version that has a node
//     whose download reaches its at_risk_fraction within the run while the
//     node is running. The node is
//     a seeded pick among those nodes. The kind is a seeded pick among the
//     kinds the profile produces by itself (power_cut when it has power cuts,
//     link_down when it has link outages; both when it has neither). The
//     fault starts at the moment the computed download reaches
//     at_risk_fraction. A power_cut lasts power.cut_down_s; a link_down lasts
//     link.fleet_outage_s, or link.mean_down_s in random mode; either falls
//     back to 60 s. The fault carries at_risk = 1, and an added link_down
//     pauses the download like any other, which moves download_end_s.
//  3. A run with no update, or with no download that gets that far, gets
//     nothing.
//
// The guarantee is about the fleet, so the added fault is the one event that
// can change on a node when other nodes are added or removed. Everything else
// about a node depends on the seed and its own name only.
func planModel(p *profile.Profile, plans []*nodePlan, d float64) {
	m := p.Model
	if m.UpdatesPerDay <= 0 {
		return
	}
	workS := p.ModelDownloadS()
	work := workS * p.TimeScale // environment seconds, see the note on time scaling
	period := 86400 / m.UpdatesPerDay
	first := rng.New(p.Seed, "fleet", "model-publish").Float64() * period
	for _, np := range plans {
		var fracs *rng.Source
		if m.UpdateAtRisk {
			fracs = rng.New(p.Seed, np.node, "model-at-risk")
		}
		for k := 0; first+float64(k)*period < d; k++ {
			dl := &download{version: k + 1, pub: first + float64(k)*period, workS: workS}
			dl.end, dl.done = progress(np.down, dl.pub, work, d)
			if fracs != nil {
				dl.frac = round(atRiskFracMin + atRiskFracSpan*fracs.Float64())
			}
			np.downloads = append(np.downloads, dl)
		}
	}
	if !m.UpdateAtRisk || len(plans[0].downloads) == 0 {
		return
	}
	versions := len(plans[0].downloads)

	// 1. A fault of the ordinary schedule inside a download window.
	for k := 0; k < versions; k++ {
		for _, np := range plans {
			dl := np.downloads[k]
			if f := firstFaultInside(np, dl, atRiskFracMin*work); f != nil {
				dl.risk = f
				return
			}
		}
	}

	// 2. Add one.
	for k := 0; k < versions; k++ {
		type candidate struct {
			np *nodePlan
			t  float64
		}
		var cands []candidate
		for _, np := range plans {
			dl := np.downloads[k]
			if t, ok := progress(np.down, dl.pub, dl.frac*work, d); ok && t < d && !np.offAt(t) {
				cands = append(cands, candidate{np, t})
			}
		}
		if len(cands) == 0 {
			continue
		}
		r := rng.New(p.Seed, "fleet", "model-at-risk")
		c := cands[int(r.Float64()*float64(len(cands)))]
		hasCuts := p.Power.CutsPerNodeHour > 0
		hasOutages := p.Link.Mode != "none" || p.Link.FleetOutagesPerHour > 0
		cut := r.Float64() < 0.5
		if hasCuts != hasOutages {
			cut = hasCuts
		}
		np, dl := c.np, c.np.downloads[k]
		if cut {
			f := &riskFault{t: c.t, downS: firstAbove0(p.Power.CutDownS, fallbackDownS), powerCut: true}
			np.cuts = append(np.cuts, powerCut{t: f.t, downS: f.downS, atRisk: true})
			dl.risk = f
			return
		}
		downS := firstAbove0(p.Link.FleetOutageS, fallbackDownS)
		if p.Link.FleetOutageS <= 0 && p.Link.Mode == "random" {
			downS = p.Link.MeanDownS
		}
		np.down = merge(append(np.down, interval{c.t, c.t + downS}))
		np.riskDownAt = c.t
		for _, other := range np.downloads {
			other.end, other.done = progress(np.down, other.pub, work, d)
		}
		// The added outage may have merged with a later one.
		for _, iv := range np.down {
			if iv.start == c.t {
				dl.risk = &riskFault{t: c.t, downS: iv.end - iv.start}
			}
		}
		return
	}
}

// firstFaultInside returns the earliest link_down or power_cut of the node
// that puts the download at risk (see planModel), or nil. minUp is the
// link-up time the download must have had when the fault starts.
func firstFaultInside(np *nodePlan, dl *download, minUp float64) *riskFault {
	hits := func(t float64) bool {
		return t > dl.pub && t < dl.end && linkUpBetween(np.down, dl.pub, t) >= minUp && !np.offAt(t)
	}
	var f *riskFault
	for _, iv := range np.down {
		if hits(iv.start) {
			f = &riskFault{t: iv.start, downS: iv.end - iv.start}
			break
		}
	}
	for _, c := range np.cuts {
		if hits(c.t) && (f == nil || c.t < f.t) {
			f = &riskFault{t: c.t, downS: c.downS, powerCut: true}
		}
	}
	return f
}

// offAt reports whether the node is switched off at time t by a power cut or
// a reboot that began before t.
func (np *nodePlan) offAt(t float64) bool {
	for _, c := range np.cuts {
		if c.t < t && t < c.t+c.downS {
			return true
		}
	}
	for _, iv := range np.reboots {
		if iv.start < t && t < iv.end {
			return true
		}
	}
	return false
}

// linkUpBetween returns the link-up time between from and to, given the merged
// outages of the node.
func linkUpBetween(down []interval, from, to float64) float64 {
	up := to - from
	for _, iv := range down {
		if lo, hi := math.Max(iv.start, from), math.Min(iv.end, to); hi > lo {
			up -= hi - lo
		}
	}
	return math.Max(up, 0)
}

// progress returns the time at which a download that starts at start and
// needs work seconds of link-up time is done, given the merged outages of its
// node. It returns (d, false) when that is after the end of the run.
func progress(down []interval, start, work, d float64) (float64, bool) {
	t := start
	for _, iv := range down {
		if iv.end <= t {
			continue
		}
		if iv.start > t {
			if t+work <= iv.start {
				break
			}
			work -= iv.start - t
		}
		t = iv.end
		if t >= d {
			return d, false
		}
	}
	if t+work > d {
		return d, false
	}
	return t + work, true
}

func firstAbove0(v, fallback float64) float64 {
	if v > 0 {
		return v
	}
	return fallback
}
