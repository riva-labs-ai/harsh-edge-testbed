package compiler

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

// quiet is a profile with no faults at all and a 100 s model download,
// published once per hour of environment time.
func quiet(seed uint64) *profile.Profile {
	return &profile.Profile{
		Name: "quiet", TimeScale: 1, Seed: seed,
		Link:  profile.Link{Mode: "none", Up: profile.LinkQuality{BandwidthKbps: 8000}},
		Power: profile.Power{NormalBudgetPct: 100},
		Model: &profile.Model{SizeMB: 100, UpdatesPerDay: 24, Endpoint: profile.EndpointLocal},
	}
}

func kind(tl *Timeline, kinds ...string) []Event {
	var out []Event
	for _, e := range tl.Events {
		for _, k := range kinds {
			if e.Kind == k {
				out = append(out, e)
			}
		}
	}
	return out
}

func near(a, b float64) bool { return math.Abs(a-b) <= 0.0021 }

func TestIsInstant(t *testing.T) {
	want := map[string]bool{BitFlip: true, ModelFileFlip: true, ModelPublished: true,
		LinkDown: false, PowerLow: false, PowerCut: false, Reboot: false, "other": false}
	for k, w := range want {
		if IsInstant(k) != w {
			t.Errorf("IsInstant(%q) = %v", k, !w)
		}
	}
}

func TestProgress(t *testing.T) {
	down := []interval{{10, 20}, {30, 35}, {90, 200}}
	cases := []struct {
		start, work, d float64
		end            float64
		done           bool
	}{
		{0, 5, 100, 5, true},      // done before the first outage
		{0, 10, 100, 10, true},    // done exactly as the outage starts
		{0, 11, 100, 21, true},    // paused once
		{0, 25, 100, 40, true},    // paused twice
		{15, 5, 100, 25, true},    // published while the link is down
		{20, 10, 100, 30, true},   // published as the link comes back
		{40, 50, 100, 90, true},   // done exactly as the last outage starts
		{40, 51, 100, 100, false}, // the last outage runs past the end
		{40, 51, 300, 201, true},
		{50, 60, 100, 100, false}, // not enough link-up time left
		{50, 50, 100, 100, false},
		{250, 50, 300, 300, true}, // done exactly at the end of the run
		{250, 51, 300, 300, false},
	}
	for _, c := range cases {
		end, done := progress(down, c.start, c.work, c.d)
		if end != c.end || done != c.done {
			t.Errorf("progress(start %v, work %v, d %v) = %v, %v; want %v, %v", c.start, c.work, c.d, end, done, c.end, c.done)
		}
	}
	if end, done := progress(nil, 3, 4, 10); end != 7 || !done {
		t.Errorf("no outages: got %v, %v", end, done)
	}
}

func TestModelPublishedSchedule(t *testing.T) {
	p := quiet(3)
	tl := compile(t, p, 3, 5*3600)
	if tl.Model == nil || *tl.Model != *p.Model || tl.Model == p.Model {
		t.Fatalf("timeline model %+v", tl.Model)
	}
	if tl.ModelDownloadS != 100 {
		t.Fatalf("model_download_s %v", tl.ModelDownloadS)
	}
	pubs := kind(tl, ModelPublished)
	if len(pubs) != 15 || len(pubs) != len(tl.Events) {
		t.Fatalf("want 5 versions on 3 nodes and nothing else, got %d of %d events", len(pubs), len(tl.Events))
	}
	first := pubs[0].T
	if first < 0 || first >= 3600 {
		t.Fatalf("first publish at %v", first)
	}
	for i, e := range pubs {
		version, node := i/3+1, tl.Nodes[i%3]
		want := map[string]float64{
			ParamVersion: float64(version), ParamDownloadS: 100,
			ParamDownloadEndS: e.T + 100, ParamDownloadCompletes: 1,
		}
		if e.Node != node || e.Dur != 0 || !near(e.T, first+float64(version-1)*3600) {
			t.Errorf("event %d: %+v", i, e)
		}
		if len(e.Params) != len(want) {
			t.Errorf("event %d: params %v", i, e.Params)
		}
		for k, w := range want {
			if !near(e.Params[k], w) {
				t.Errorf("event %d: %s = %v, want %v", i, k, e.Params[k], w)
			}
		}
	}
}

// The schedule is compressed by time_scale, the download is not: it needs
// the same number of run-clock seconds at any scale.
func TestDownloadIsNotCompressedByTimeScale(t *testing.T) {
	p := quiet(3)
	base := kind(compile(t, p, 1, 5*3600), ModelPublished)
	p.TimeScale = 10
	tl := compile(t, p, 1, 5*3600)
	pubs := kind(tl, ModelPublished)
	if len(pubs) != len(base) || tl.ModelDownloadS != 100 {
		t.Fatalf("got %d events, model_download_s %v", len(pubs), tl.ModelDownloadS)
	}
	for i, e := range pubs {
		if !near(e.T, base[i].T/10) {
			t.Errorf("version %d published at %v, want %v", i+1, e.T, base[i].T/10)
		}
		if e.Params[ParamDownloadS] != 100 || !near(e.Params[ParamDownloadEndS], e.T+100) {
			t.Errorf("version %d: params %v", i+1, e.Params)
		}
	}
	// At 100x the 1800 s run is too short for a download published in its
	// last 100 s, and long enough for one published before that.
	p.TimeScale = 100
	tl = compile(t, p, 1, 50*3600)
	for _, e := range kind(tl, ModelPublished) {
		completes := e.T+100 <= tl.RunDurationS
		if (e.Params[ParamDownloadCompletes] == 1) != completes {
			t.Errorf("published at %v of %v: params %v", e.T, tl.RunDurationS, e.Params)
		}
		if !completes && e.Params[ParamDownloadEndS] != tl.RunDurationS {
			t.Errorf("unfinished download ends at %v", e.Params[ParamDownloadEndS])
		}
	}
}

func TestEffectiveKbpsSetsDownloadTime(t *testing.T) {
	p := quiet(3)
	p.Link.Up.EffectiveKbps = 800
	tl := compile(t, p, 1, 5*3600)
	if tl.ModelDownloadS != 1000 || tl.LinkUp.EffectiveKbps != 800 {
		t.Fatalf("model_download_s %v, link_up %+v", tl.ModelDownloadS, tl.LinkUp)
	}
	for _, e := range kind(tl, ModelPublished) {
		if e.Params[ParamDownloadS] != 1000 || !near(e.Params[ParamDownloadEndS], e.T+1000) {
			t.Errorf("params %v at %v", e.Params, e.T)
		}
	}
}

// upTime adds up the time in [from, to] during which the node's link is up,
// from the link_down events of the timeline.
func upTime(tl *Timeline, node string, from, to float64) (up float64, outages int) {
	up = to - from
	for _, e := range tl.Events {
		if e.Kind != LinkDown || e.Node != node {
			continue
		}
		if lo, hi := math.Max(e.T, from), math.Min(e.End(), to); hi > lo {
			up -= hi - lo
			outages++
		}
	}
	return up, outages
}

// The download window of every model_published event holds exactly download_s
// of link-up time, counted from the link_down events of the same timeline.
func TestDownloadPausedDuringLinkDown(t *testing.T) {
	var complete, incomplete, paused int
	for _, name := range profile.Builtin() {
		for _, scale := range []float64{1, 10} {
			for _, atRisk := range []bool{false, true} {
				for seed := uint64(1); seed <= 8; seed++ {
					p := load(t, name)
					p.Seed, p.TimeScale = seed, scale
					p.Model.UpdatesPerDay, p.Model.UpdateAtRisk = 12, atRisk
					tl := compile(t, p, 3, 48*3600)
					for _, e := range kind(tl, ModelPublished) {
						end := e.Params[ParamDownloadEndS]
						up, outages := upTime(tl, e.Node, e.T, end)
						tol := 0.003 * float64(outages+1)
						if e.Params[ParamDownloadCompletes] == 1 {
							complete++
							if outages > 0 {
								paused++
							}
							if math.Abs(up-tl.ModelDownloadS) > tol {
								t.Fatalf("%s seed %d %gx: version %v on %s has %v s of link-up time in its window, want %v",
									name, seed, scale, e.Params[ParamVersion], e.Node, up, tl.ModelDownloadS)
							}
							continue
						}
						incomplete++
						if end != tl.RunDurationS || up > tl.ModelDownloadS+tol {
							t.Fatalf("%s seed %d %gx: unfinished version %v on %s: end %v, link-up time %v",
								name, seed, scale, e.Params[ParamVersion], e.Node, end, up)
						}
					}
				}
			}
		}
	}
	if complete == 0 || incomplete == 0 || paused == 0 {
		t.Fatalf("test did not cover all cases: %d complete, %d unfinished, %d paused", complete, incomplete, paused)
	}
}

// model_file_share_pct relabels flips. It never adds, removes or moves one,
// and leaves every other event alone.
func TestModelFileFlipsKeepArrivalTimes(t *testing.T) {
	relabelled := func(share float64) ([]Event, int, int) {
		p := load(t, "orbit-leo")
		p.Corruption.ModelFileSharePct = share
		tl := compile(t, p, 3, 30*86400)
		var plain, model int
		for i, e := range tl.Events {
			switch e.Kind {
			case BitFlip:
				plain++
			case ModelFileFlip:
				model++
				if e.Dur != 0 || e.Params != nil {
					t.Fatalf("model_file_flip %+v", e)
				}
				tl.Events[i].Kind = BitFlip
			}
		}
		return tl.Events, plain, model
	}
	base, plain, model := relabelled(0)
	total := plain
	if model != 0 || total < 500 {
		t.Fatalf("share 0: %d bit_flip, %d model_file_flip", plain, model)
	}
	for _, share := range []float64{1, 50, 99.5, 100} {
		events, plain, model := relabelled(share)
		if !reflect.DeepEqual(events, base) {
			t.Errorf("share %v: events differ beyond the flip kind", share)
		}
		want := share / 100 * float64(total)
		if plain+model != total || math.Abs(float64(model)-want) > 4*math.Sqrt(float64(total)*0.25)+1 {
			t.Errorf("share %v: %d of %d flips hit the model file, want about %.0f", share, model, total, want)
		}
		if share == 100 && plain != 0 {
			t.Errorf("share 100: %d flips missed the model file", plain)
		}
	}
}

// The flip target stream is separate per node and per seed.
func TestModelFileFlipTargetsFollowSeedAndNode(t *testing.T) {
	p := load(t, "orbit-leo")
	a := kind(compile(t, p, 2, 10*86400), ModelFileFlip)
	b := kind(compile(t, p, 2, 10*86400), ModelFileFlip)
	if len(a) == 0 || !reflect.DeepEqual(a, b) {
		t.Fatalf("%d model_file_flip events, repeatable: %v", len(a), reflect.DeepEqual(a, b))
	}
	var one []Event
	for _, e := range a {
		if e.Node == "node-1" {
			one = append(one, e)
		}
	}
	if got := kind(compile(t, p, 1, 10*86400), ModelFileFlip); !reflect.DeepEqual(got, one) {
		t.Error("removing a node changed which flips hit the model file on node-1")
	}
}

func withoutModelEvents(tl *Timeline) []Event {
	var out []Event
	for _, e := range tl.Events {
		if e.Kind != ModelPublished {
			out = append(out, e)
		}
	}
	return out
}

func added(tl *Timeline) []Event {
	var out []Event
	for _, e := range tl.Events {
		if e.Kind != ModelPublished && e.Params[ParamAtRisk] == 1 {
			out = append(out, e)
		}
	}
	return out
}

func targets(tl *Timeline) []Event {
	var out []Event
	for _, e := range tl.Events {
		if e.Kind == ModelPublished && e.Params[ParamAtRisk] == 1 {
			out = append(out, e)
		}
	}
	return out
}

// atRiskFaults lists the faults that put the download at risk by the rule of
// planModel: a power_cut or link_down of its node that starts inside the
// window, after at least 20% of the link-up time the download needs, while
// the node is not switched off by another power_cut or a reboot.
func atRiskFaults(tl *Timeline, pub Event) []Event {
	var out []Event
	for _, e := range faultsInside(tl, pub) {
		up, n := upTime(tl, pub.Node, pub.T, e.T)
		if up < 0.2*tl.ModelDownloadS-0.003*float64(n+1) {
			continue
		}
		off := false
		for _, o := range kind(tl, PowerCut, Reboot) {
			if o.Node == pub.Node && o.T < e.T && e.T < o.End() {
				off = true
			}
		}
		if !off {
			out = append(out, e)
		}
	}
	return out
}

// faultsInside lists the power_cut and link_down events of the download's
// node that start strictly inside its window.
func faultsInside(tl *Timeline, pub Event) []Event {
	var out []Event
	for _, e := range kind(tl, PowerCut, LinkDown) {
		if e.Node == pub.Node && e.T > pub.T && e.T < pub.Params[ParamDownloadEndS] {
			out = append(out, e)
		}
	}
	return out
}

// With update_at_risk, a run that has an update has one download that a
// power_cut or link_down hits. The compiler adds at most one fault for that,
// and none when the ordinary schedule already does it.
func TestUpdateAtRiskGuarantee(t *testing.T) {
	var natural, addedCut, addedLink, noUpdate int
	for _, name := range profile.Builtin() {
		for _, scale := range []float64{1, 20} {
			for seed := uint64(1); seed <= 40; seed++ {
				mk := func(atRisk bool) *Timeline {
					p := load(t, name)
					p.Seed, p.TimeScale = seed, scale
					p.Model.UpdatesPerDay, p.Model.UpdateAtRisk = 1, atRisk
					// The download time comes from bandwidth_kbps here, so
					// that every built-in has a download that gets to its
					// at-risk point within 30 h, also at 20x.
					p.Link.Up.EffectiveKbps = 0
					return compile(t, p, 3, 30*3600)
				}
				on, off := mk(true), mk(false)
				where := func() string { return name + " seed " + string(rune('0'+seed/10)) + string(rune('0'+seed%10)) }
				pubs := kind(on, ModelPublished)
				if len(pubs) != len(kind(off, ModelPublished)) {
					t.Fatalf("%s: update_at_risk changed the number of updates", where())
				}
				for _, e := range pubs {
					if f := e.Params[ParamAtRiskFraction]; f < 0.2 || f > 0.8 {
						t.Fatalf("%s: at_risk_fraction %v", where(), f)
					}
				}
				for _, e := range kind(off, ModelPublished) {
					for _, k := range []string{ParamAtRiskFraction, ParamAtRisk, ParamAtRiskPowerCut, ParamAtRiskDownS, ParamAtRiskAtS} {
						if _, ok := e.Params[k]; ok {
							t.Fatalf("%s: %s set without update_at_risk", where(), k)
						}
					}
				}
				if len(added(off)) != 0 {
					t.Fatalf("%s: at_risk fault without update_at_risk", where())
				}
				extra, tg := added(on), targets(on)
				if len(pubs) == 0 {
					noUpdate++
					if len(extra) != 0 || !reflect.DeepEqual(on.Events, off.Events) {
						t.Fatalf("%s: no update in the run, but update_at_risk changed the timeline", where())
					}
					continue
				}
				// Every built-in has enough link-up time in 30 h for this.
				if len(tg) != 1 || len(extra) > 1 {
					t.Fatalf("%s: %d at-risk downloads, %d added faults", where(), len(tg), len(extra))
				}
				target := tg[0]
				wantKind := LinkDown
				if target.Params[ParamAtRiskPowerCut] == 1 {
					wantKind = PowerCut
				}
				var hit *Event
				// The fault named by the at-risk download is one that hits it
				// while there is a partial file and the node is running.
				for _, e := range atRiskFaults(on, target) {
					if e.Kind == wantKind && e.T == target.Params[ParamAtRiskAtS] && near(e.Dur, target.Params[ParamAtRiskDownS]) {
						e := e
						hit = &e
						break
					}
				}
				if hit == nil {
					t.Fatalf("%s: no %s of %v s at %v s that puts the at-risk download %+v at risk", where(), wantKind, target.Params[ParamAtRiskDownS], target.Params[ParamAtRiskAtS], target)
				}
				if up, _ := upTime(on, hit.Node, target.T, hit.T); up <= 0 {
					t.Fatalf("%s: the at-risk fault at %v s hits a download with no link-up time since the publish at %v s", where(), hit.T, target.T)
				}
				if len(extra) == 0 {
					natural++
					if !reflect.DeepEqual(withoutModelEvents(on), withoutModelEvents(off)) {
						t.Fatalf("%s: faults changed although none was added", where())
					}
					continue
				}
				// A fault was added: without it no download was at risk.
				for _, e := range kind(off, ModelPublished) {
					if len(atRiskFaults(off, e)) != 0 {
						t.Fatalf("%s: a fault was added although version %v on %s was already at risk", where(), e.Params[ParamVersion], e.Node)
					}
				}
				x := extra[0]
				if x.Node != target.Node || x.Kind != wantKind || !reflect.DeepEqual(x, *hit) {
					t.Fatalf("%s: added fault %+v does not match the at-risk download %+v", where(), x, target)
				}
				// It starts when the download reaches at_risk_fraction.
				if up, n := upTime(on, x.Node, target.T, x.T); math.Abs(up-target.Params[ParamAtRiskFraction]*on.ModelDownloadS) > 0.003*float64(n+1) {
					t.Fatalf("%s: added fault after %v s of download, want %v of %v s", where(), up, target.Params[ParamAtRiskFraction], on.ModelDownloadS)
				}
				if x.Kind == PowerCut {
					addedCut++
					var rest []Event
					for _, e := range withoutModelEvents(on) {
						if !reflect.DeepEqual(e, x) {
							rest = append(rest, e)
						}
					}
					if !reflect.DeepEqual(rest, withoutModelEvents(off)) {
						t.Fatalf("%s: more than the added power_cut changed", where())
					}
				} else {
					addedLink++
					strip := func(tl *Timeline) []Event {
						var out []Event
						for _, e := range withoutModelEvents(tl) {
							if e.Node != x.Node || e.Kind != LinkDown {
								out = append(out, e)
							}
						}
						return out
					}
					if !reflect.DeepEqual(strip(on), strip(off)) {
						t.Fatalf("%s: more than the link_down events of %s changed", where(), x.Node)
					}
				}
			}
		}
	}
	if natural == 0 || addedCut == 0 || addedLink == 0 || noUpdate != 0 {
		t.Fatalf("test did not cover all cases: %d natural, %d added power_cut, %d added link_down, %d runs without update", natural, addedCut, addedLink, noUpdate)
	}
}

// On a profile with no faults of its own the added fault is the only one, so
// its place and length can be checked exactly.
func TestAddedAtRiskFault(t *testing.T) {
	kinds := map[string]int{}
	for seed := uint64(1); seed <= 30; seed++ {
		for _, scale := range []float64{1, 10} {
			p := quiet(seed)
			p.TimeScale = scale
			p.Model.UpdateAtRisk = true
			tl := compile(t, p, 4, 5*3600)
			faults, tg := withoutModelEvents(tl), targets(tl)
			if len(faults) != 1 || len(tg) != 1 {
				t.Fatalf("seed %d: %d faults, %d at-risk downloads", seed, len(faults), len(tg))
			}
			x, target := faults[0], tg[0]
			kinds[x.Kind]++
			frac := target.Params[ParamAtRiskFraction]
			// The first version, at the fraction, for 60 environment seconds.
			if target.Params[ParamVersion] != 1 || x.Node != target.Node || x.Params[ParamAtRisk] != 1 ||
				!near(x.T, target.T+frac*100) || !near(x.Dur, 60/scale) || !near(target.Params[ParamAtRiskDownS], 60/scale) {
				t.Fatalf("seed %d %gx: fault %+v for download %+v", seed, scale, x, target)
			}
			wantEnd := target.T + 100
			if x.Kind == LinkDown {
				wantEnd += 60 / scale // the added outage pauses the download
			} else if x.Kind != PowerCut {
				t.Fatalf("seed %d: added a %s", seed, x.Kind)
			}
			if (x.Kind == PowerCut) != (target.Params[ParamAtRiskPowerCut] == 1) || !near(target.Params[ParamDownloadEndS], wantEnd) {
				t.Fatalf("seed %d %gx: %s, download params %v, want end %v", seed, scale, x.Kind, target.Params, wantEnd)
			}
			// Only the one download is marked.
			for _, e := range kind(tl, ModelPublished) {
				if _, ok := e.Params[ParamAtRiskFraction]; !ok {
					t.Fatalf("seed %d: no at_risk_fraction on %+v", seed, e)
				}
			}
		}
	}
	if kinds[PowerCut] == 0 || kinds[LinkDown] == 0 {
		t.Fatalf("the seed never picked both kinds: %v", kinds)
	}
}

// The added fault is of a kind the profile produces, with the profile's length.
func TestAddedAtRiskFaultFollowsProfile(t *testing.T) {
	cases := []struct {
		name  string
		set   func(*profile.Profile)
		kind  string
		downS float64
	}{
		{"power cuts only", func(p *profile.Profile) {
			p.Power.CutsPerNodeHour, p.Power.CutDownS = 1e-9, 300
		}, PowerCut, 300},
		{"random link", func(p *profile.Profile) {
			p.Link.Mode, p.Link.MeanUpS, p.Link.MeanDownS = "random", 1e12, 45
		}, LinkDown, 45},
		{"fleet outages", func(p *profile.Profile) {
			p.Link.FleetOutagesPerHour, p.Link.FleetOutageS = 1e-9, 90
		}, LinkDown, 90},
		{"random link with fleet outages", func(p *profile.Profile) {
			p.Link.Mode, p.Link.MeanUpS, p.Link.MeanDownS = "random", 1e12, 45
			p.Link.FleetOutagesPerHour, p.Link.FleetOutageS = 1e-9, 90
		}, LinkDown, 90},
	}
	for _, c := range cases {
		for seed := uint64(1); seed <= 10; seed++ {
			p := quiet(seed)
			p.Model.UpdateAtRisk = true
			c.set(p)
			faults := withoutModelEvents(compile(t, p, 2, 5*3600))
			if len(faults) != 1 || faults[0].Kind != c.kind || !near(faults[0].Dur, c.downS) || faults[0].Params[ParamAtRisk] != 1 {
				t.Errorf("%s, seed %d: got %+v", c.name, seed, faults)
			}
		}
	}
}

func TestNoUpdateNoAtRiskFault(t *testing.T) {
	// Never updated.
	p := quiet(1)
	p.Model.UpdatesPerDay = 0
	if tl := compile(t, p, 2, 86400); len(tl.Events) != 0 || tl.Model == nil {
		t.Errorf("updates_per_day 0: %d events", len(tl.Events))
	}
	// Run too short for the first update.
	for seed := uint64(1); seed <= 10; seed++ {
		p := quiet(seed)
		p.Model.UpdatesPerDay, p.Model.UpdateAtRisk = 0.001, true
		if tl := compile(t, p, 2, 600); len(tl.Events) != 0 {
			t.Errorf("seed %d: short run has %+v", seed, tl.Events)
		}
	}
	// An update so late that its download never reaches the at-risk fraction.
	found := false
	for seed := uint64(1); seed <= 200 && !found; seed++ {
		p := quiet(seed)
		p.Model.UpdateAtRisk = true
		tl := compile(t, p, 1, 3600)
		pubs := kind(tl, ModelPublished)
		if len(pubs) != 1 {
			t.Fatalf("seed %d: %d updates in one period", seed, len(pubs))
		}
		if pubs[0].T+pubs[0].Params[ParamAtRiskFraction]*100 < 3600 {
			continue
		}
		found = true
		if len(tl.Events) != 1 || pubs[0].Params[ParamAtRisk] != 0 || pubs[0].Params[ParamDownloadCompletes] != 0 {
			t.Errorf("seed %d: %+v", seed, tl.Events)
		}
	}
	if !found {
		t.Error("no seed published late enough to test")
	}
}

func TestModelTimelineDeterministic(t *testing.T) {
	for _, name := range profile.Builtin() {
		for _, scale := range []float64{1, 7.5} {
			for seed := uint64(0); seed < 5; seed++ {
				mk := func() []byte {
					p := load(t, name)
					p.Seed, p.TimeScale = seed, scale
					p.Model.UpdatesPerDay = 6
					tl, err := Compile(p, []string{"edge-b", "edge-a", "edge-c"}, 36*3600)
					if err != nil {
						t.Fatal(err)
					}
					if len(kind(tl, ModelPublished)) == 0 {
						t.Fatalf("%s: no model events", name)
					}
					b, _ := json.Marshal(tl)
					return b
				}
				if a, b := mk(), mk(); string(a) != string(b) {
					t.Errorf("%s seed %d %gx: two compiles differ", name, seed, scale)
				}
			}
		}
	}
}

// Without the fleet-wide at-risk guarantee, a node's model events depend on
// the seed and its own name only.
func TestModelEventsPerNodeAreIndependent(t *testing.T) {
	p := load(t, "remote-site")
	p.Model.UpdatesPerDay, p.Model.UpdateAtRisk = 6, false
	pick := func(tl *Timeline) []Event {
		var out []Event
		for _, e := range tl.Events {
			if e.Node == "node-1" {
				out = append(out, e)
			}
		}
		return out
	}
	a, b := pick(compile(t, p, 1, 72*3600)), pick(compile(t, p, 5, 72*3600))
	if len(a) == 0 || !reflect.DeepEqual(a, b) {
		t.Error("adding nodes changed the events of node-1")
	}
	p.Model.UpdateAtRisk = true
	fa, fb := kind(compile(t, p, 1, 72*3600), ModelPublished), kind(compile(t, p, 5, 72*3600), ModelPublished)
	for i, e := range fa {
		for _, o := range fb {
			if o.Node == e.Node && o.T == e.T && o.Params[ParamAtRiskFraction] != e.Params[ParamAtRiskFraction] {
				t.Errorf("update %d: at_risk_fraction of node-1 changed with the node count", i)
			}
		}
	}
}

// A fault of the ordinary schedule only satisfies the at-risk guarantee when
// it interrupts something: not when the link has been down since the publish
// (no bytes received yet) and not when the node is already switched off. The
// seeds are ones where the old rule, any fault inside the window, picked such
// a fault; over many seeds every at-risk fault must hold up.
func TestAtRiskFaultInterruptsADownloadInProgress(t *testing.T) {
	for _, name := range []string{"remote-site", "drone-fleet"} {
		empty := 0 // downloads with a fault in the window that does not count
		for seed := uint64(1); seed <= 400; seed++ {
			p := load(t, name)
			p.Seed, p.TimeScale = seed, 1
			p.Model.UpdatesPerDay, p.Model.UpdateAtRisk = 4, true
			tl := compile(t, p, 3, 48*3600)
			tg := targets(tl)
			if len(tg) != 1 {
				t.Fatalf("%s seed %d: %d at-risk downloads", name, seed, len(tg))
			}
			target := tg[0]
			var hit *Event
			for _, e := range kind(tl, PowerCut, LinkDown) {
				if e.Node == target.Node && e.T == target.Params[ParamAtRiskAtS] && (e.Kind == PowerCut) == (target.Params[ParamAtRiskPowerCut] == 1) {
					e := e
					hit = &e
				}
			}
			if hit == nil {
				t.Fatalf("%s seed %d: no fault at at_risk_at_s for %+v", name, seed, target)
			}
			up, n := upTime(tl, target.Node, target.T, hit.T)
			if up < 0.2*tl.ModelDownloadS-0.003*float64(n+1) {
				t.Fatalf("%s seed %d: at-risk fault at %v s after %v s of link-up time since the publish at %v s; the download needs %v s", name, seed, hit.T, up, target.T, tl.ModelDownloadS)
			}
			for _, o := range kind(tl, PowerCut, Reboot) {
				if o.Node == hit.Node && o.T < hit.T && hit.T < o.End() {
					t.Fatalf("%s seed %d: at-risk fault at %v s starts while the node is off (%s at %v s for %v s)", name, seed, hit.T, o.Kind, o.T, o.Dur)
				}
			}
			for _, pub := range kind(tl, ModelPublished) {
				if len(faultsInside(tl, pub)) > len(atRiskFaults(tl, pub)) {
					empty++
				}
			}
		}
		if empty == 0 {
			t.Errorf("%s: no download had a fault in its window that does not count; the test shows nothing", name)
		}
	}
}
