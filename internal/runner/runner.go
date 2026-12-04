package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/chaosmesh"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/model"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/rng"
)

// DefaultPublishCmd publishes a model version the way the model-update
// example does: publish.py inside its model server pod. Placeholders:
// {context}, {far} (the far namespace), {version}, {size} (bytes), {seed}.
const DefaultPublishCmd = "kubectl --context {context} -n {far} exec deploy/modelserver -c modelserver -- python /app/publish.py --version {version} --size {size} --seed {seed}"

// Config describes one run.
type Config struct {
	RunID         string // also the prefix and label of every chaos object; a DNS label of at most 40 characters
	Context       string // kubectl context; required, the current context is never used silently
	SiteNamespace string
	FarNamespace  string
	// ChaosNamespace is where Chaos Mesh itself runs. Default "chaos-mesh".
	ChaosNamespace string
	// Timeline is the compiled plan. Its node names must be the cluster's
	// node names.
	Timeline *compiler.Timeline
	// NoFaults plays only the model_published events: the baseline run.
	NoFaults bool
	// DryRun makes Run print what it would do and change nothing.
	DryRun bool
	// Selector narrows the workload pods in the site namespace (a label selector).
	Selector string
	// PublishCmd is the command that publishes a model version, split on
	// spaces after the placeholders are filled. Default DefaultPublishCmd.
	PublishCmd string
	// CollectorService is "<service>:<port>" of the collector in the far
	// namespace. Default "collector:8080". The runner reaches it through the
	// API server proxy.
	CollectorService string
	// NoHeat turns the heat model off even when the profile has one.
	NoHeat bool
	// Tick is how often the runner polls (download progress). Default 1s.
	Tick time.Duration
	// HeatEvery is how often CPU use is sampled for the heat model. Default 5s.
	HeatEvery time.Duration
	// Drain is how long the runner waits after the last fault is removed
	// before it fetches the records, so a workload can deliver what it kept
	// back during an outage. Zero means no wait; the CLI passes DefaultDrain
	// unless -drain says otherwise.
	Drain time.Duration
}

// DefaultDrain is the wait the CLI uses before it fetches the records.
const DefaultDrain = 30 * time.Second

func (c *Config) defaults() {
	if c.ChaosNamespace == "" {
		c.ChaosNamespace = "chaos-mesh"
	}
	if c.PublishCmd == "" {
		c.PublishCmd = DefaultPublishCmd
	}
	if c.CollectorService == "" {
		c.CollectorService = "collector:8080"
	}
	if c.Tick <= 0 {
		c.Tick = time.Second
	}
	if c.HeatEvery <= 0 {
		c.HeatEvery = 5 * time.Second
	}
	if c.Drain < 0 {
		c.Drain = 0
	}
}

func (c *Config) check() error {
	switch {
	case c.Timeline == nil || len(c.Timeline.Nodes) == 0:
		return errors.New("a timeline with at least one node is required")
	case c.Context == "":
		return errors.New("a kubectl context is required (-context): the runner never falls back to the current one")
	case c.SiteNamespace == "" || c.FarNamespace == "":
		return errors.New("both a site namespace and a far namespace are required")
	case len(strings.Fields(c.PublishCmd)) == 0:
		return errors.New("the publish command is empty (-publish-cmd)")
	}
	// The same rules the chaos renderer applies, checked before anything is touched.
	_, _, err := chaosmesh.Partition(chaosmesh.Options{Name: c.RunID, SiteNamespace: c.SiteNamespace, FarNamespace: c.FarNamespace,
		NodeCIDRs: map[string]string{"n": "10.0.0.0/24"}}, "n", 0, 0)
	return err
}

func (c *Config) kubectl(args ...string) []string {
	return append([]string{"--context", c.Context}, args...)
}

func (c *Config) collectorPath(p string) string {
	return "/api/v1/namespaces/" + c.FarNamespace + "/services/http:" + c.CollectorService + "/proxy/" + p
}

func (c *Config) linkShaped() bool {
	q := c.Timeline.LinkUp
	return q.DelayMs > 0 || q.JitterMs > 0 || q.LossPct > 0 || q.BandwidthKbps > 0
}

func (c *Config) heatOn() bool { return !c.NoHeat && c.Timeline.Heat.ThrottleAtC != 0 }

// Result is what a run produced.
type Result struct {
	Applied *Applied
	Env     *Env
	// Records are the records the collector holds for the run, produced no
	// later than the end of the run. LateRecords counts those left out
	// because the workload produced them after the run had ended, and
	// EarlyRecords those kept although they were produced before it started.
	Records      []collector.Record
	LateRecords  int
	EarlyRecords int
	// Plan is the list of actions, filled in a dry run.
	Plan []string
}

// Safety margins on the chaos objects' own duration. The runner deletes each
// object at the right time; the duration only matters if the runner dies.
const (
	partitionSafetyS = 60
	qualitySafetyS   = 300
	// injectGraceS is how long a link fault may take to report AllInjected
	// before the runner writes it down as a problem.
	injectGraceS = 15
	// networkBackS is how long after power-on the runner waits before it
	// checks the link again: the pod network follows the node by about 10 s.
	networkBackS = 20
	// partitionRetryS is how long the runner waits before it tries again to
	// delete a partition whose deletion failed.
	partitionRetryS = 2
	// rttFactor is the share of the configured one-way delay that a ping
	// from the far side must show for the link shaping to count as in effect.
	rttFactor = 0.7
)

type task struct {
	at  float64
	seq int
	fn  func(ctx context.Context)
}

type trigger struct {
	node     string
	version  float64
	fraction float64
	powerCut bool
	downS    float64
	planned  compiler.Event // the planned fault it replaces
	armed    bool
	done     bool
	maxSeen  float64
}

type nodeState struct {
	site     *Site
	offCount int
	budgets  []float64 // budget percent of each active power_low
	heat     *model.Node
	capMilli map[int]int // container index -> limit applied now
	// capTouched is set once a resize was attempted, whether or not kubectl
	// reported success: from then on cleanup restores the limits whatever
	// capMilli says. A capMilli value of capUnknown means a resize failed and
	// the limit on the pod is not known.
	capTouched bool
	throttle   int // index of the open throttle event, -1 when none
	cpuUsec    float64
	cpuAt      float64
	hasCPU     bool
	flips      *rng.Source
	lqName     string
}

// capUnknown marks a container whose CPU limit is not known: a resize was
// sent and kubectl returned an error, which does not say whether the API
// server applied it.
const capUnknown = -1

type run struct {
	cfg   *Config
	ex    Exec
	clock Clock
	log   io.Writer
	env   *Env
	opts  chaosmesh.Options

	start     time.Time
	agenda    []task
	seq       int
	partSeq   int
	nodes     map[string]*nodeState
	applied   *Applied
	open      map[int]bool       // indexes of applied events that are still active
	pending   map[string]float64 // chaos object -> time applied, waiting for AllInjected
	parts     map[string]bool    // partition objects that exist now
	triggers  []*trigger
	replaced  map[int]bool // planned events replaced by a trigger
	started   map[string]bool
	usesPower bool // the plan holds a power cut or reboot: cleanup checks every node
	cleaned   bool
	farPing   string
	nextHeat  float64
	nextChk   float64
}

// Run plays the timeline. It returns an error when preflight fails or the
// run could not be started; faults that fail to apply during the run are
// written to the applied log as skipped or as problems and do not stop it.
// Whatever happens, including a cancelled ctx (Ctrl-C), every chaos object of
// the run is deleted, nodes that were switched off are started and CPU limits
// are restored before Run returns.
func Run(ctx context.Context, cfg Config, ex Exec, clock Clock, log io.Writer) (*Result, error) {
	cfg.defaults()
	if log == nil {
		log = io.Discard
	}
	env, err := Preflight(ctx, ex, &cfg)
	for _, l := range env.Lines {
		fmt.Fprintln(log, "preflight:", l)
	}
	if err != nil {
		return &Result{Env: env}, err
	}
	tl := cfg.Timeline
	r := &run{
		cfg: &cfg, ex: ex, clock: clock, log: log, env: env,
		nodes: map[string]*nodeState{}, open: map[int]bool{}, pending: map[string]float64{},
		parts: map[string]bool{}, replaced: map[int]bool{}, started: map[string]bool{},
		applied: &Applied{RunID: cfg.RunID, Profile: tl.Profile, Seed: tl.Seed, PlannedDurationS: tl.RunDurationS,
			NoFaults: cfg.NoFaults, HeatSource: "off", Events: []compiler.Event{}, Skipped: []Skipped{}},
	}
	r.opts = chaosmesh.Options{Name: cfg.RunID, SiteNamespace: cfg.SiteNamespace, FarNamespace: cfg.FarNamespace, NodeCIDRs: map[string]string{}}
	for _, name := range tl.Nodes {
		s := env.Sites[name]
		r.opts.NodeCIDRs[name] = s.CIDR
		ns := &nodeState{site: s, heat: model.NewNode(tl.Heat), capMilli: map[int]int{}, throttle: -1, flips: rng.New(tl.Seed, name, "runner-model-file-flip")}
		for _, c := range s.Containers {
			ns.capMilli[c.Index] = c.BaselineMilli
		}
		r.nodes[name] = ns
	}
	if cfg.heatOn() && !cfg.NoFaults {
		r.applied.HeatSource = "measured"
	}
	r.plan()
	res := &Result{Applied: r.applied, Env: env}
	if cfg.DryRun {
		res.Plan = r.describe()
		return res, nil
	}

	// From here on the cluster is changed: always clean up, also when
	// something below panics. cleanup does its work once.
	clean := context.WithoutCancel(ctx)
	defer r.cleanup(clean)
	if err := r.applyLinkQuality(ctx); err != nil {
		return res, err
	}
	r.start = clock.Now()
	r.applied.StartedAt = r.start.UTC()
	r.logf("run %s started, %gs planned, %d events", cfg.RunID, tl.RunDurationS, len(tl.Events))
	for _, name := range tl.Nodes {
		r.applyCap(ctx, name)
	}
	r.loop(ctx)
	end := r.elapsed()
	if ctx.Err() != nil {
		r.applied.Interrupted = true
		r.logf("interrupted at %.1fs: removing every fault", end)
	}
	// Close the events that were still active, then undo them.
	for i := range r.applied.Events {
		if r.open[i] {
			e := &r.applied.Events[i]
			e.Dur = round3(end - e.T)
			e.Params[ParamCut] = 1
		}
	}
	r.open = map[int]bool{}
	r.applied.DurationS = round3(end)
	r.applied.EndedAt = clock.Now().UTC()
	for _, t := range r.triggers {
		if !t.done {
			why := fmt.Sprintf("the download of version %g on %s never reached %.0f%% while the runner watched (highest fraction seen %.3f)", t.version, t.node, 100*t.fraction, t.maxSeen)
			if !t.armed {
				why = fmt.Sprintf("version %g was never published", t.version)
			}
			r.skip(t.planned, "at-risk fault not applied: "+why)
		}
	}
	r.cleanup(clean)
	if r.applied.Interrupted {
		return res, ctx.Err()
	}
	if cfg.CollectorService != "" {
		r.logf("waiting %s for the workload to deliver what it kept back", cfg.Drain)
		clock.Sleep(ctx, cfg.Drain)
		recs, err := r.fetchRecords(clean)
		if err != nil {
			return res, err
		}
		for _, rec := range recs {
			switch {
			case rec.TS.After(r.applied.EndedAt):
				res.LateRecords++
				continue
			case rec.TS.Before(r.applied.StartedAt):
				res.EarlyRecords++
			}
			res.Records = append(res.Records, rec)
		}
	}
	return res, nil
}

func (r *run) elapsed() float64 { return round3(r.clock.Now().Sub(r.start).Seconds()) }

func (r *run) logf(format string, a ...any) {
	fmt.Fprintf(r.log, "%8.1fs  %s\n", r.sinceStart(), fmt.Sprintf(format, a...))
}

func (r *run) sinceStart() float64 {
	if r.start.IsZero() {
		return 0
	}
	return r.elapsed()
}

func (r *run) problem(format string, a ...any) {
	msg := fmt.Sprintf("%.1fs: %s", r.sinceStart(), fmt.Sprintf(format, a...))
	r.applied.Problems = append(r.applied.Problems, msg)
	fmt.Fprintf(r.log, "%8.1fs  PROBLEM %s\n", r.sinceStart(), fmt.Sprintf(format, a...))
}

func (r *run) skip(e compiler.Event, reason string) {
	r.applied.Skipped = append(r.applied.Skipped, Skipped{Event: e, Reason: reason})
	r.logf("skipped %s on %s planned at %gs: %s", e.Kind, e.Node, e.T, reason)
}

func (r *run) k(ctx context.Context, stdin string, args ...string) (string, error) {
	return r.ex.Run(ctx, stdin, "kubectl", r.cfg.kubectl(args...)...)
}

func (r *run) schedule(at float64, fn func(ctx context.Context)) {
	r.seq++
	t := task{at: at, seq: r.seq, fn: fn}
	i := sort.Search(len(r.agenda), func(i int) bool {
		a := r.agenda[i]
		return a.at > t.at || (a.at == t.at && a.seq > t.seq)
	})
	r.agenda = append(r.agenda, task{})
	copy(r.agenda[i+1:], r.agenda[i:])
	r.agenda[i] = t
}

// begin writes an applied event that starts now. planned is the event of the
// plan it carries out, or nil for one the runner adds by itself.
func (r *run) begin(kind, node string, dur float64, planned *compiler.Event, params map[string]float64) int {
	if params == nil {
		params = map[string]float64{}
	}
	if planned != nil {
		for k, v := range planned.Params {
			if _, set := params[k]; !set {
				params[k] = v
			}
		}
		params[ParamPlannedT] = planned.T
		params[ParamPlannedDur] = planned.Dur
	}
	r.applied.Events = append(r.applied.Events, compiler.Event{T: r.elapsed(), Dur: dur, Node: node, Kind: kind, Params: params})
	i := len(r.applied.Events) - 1
	if !compiler.IsInstant(kind) {
		r.open[i] = true
	}
	return i
}

func (r *run) finish(i int) {
	if !r.open[i] {
		return
	}
	delete(r.open, i)
	e := &r.applied.Events[i]
	e.Dur = round3(r.elapsed() - e.T)
}

// plan turns the timeline into the agenda. The at-risk fault of a model
// download is taken out of the timed schedule and handed to a trigger that
// follows the real download.
func (r *run) plan() {
	tl, cfg := r.cfg.Timeline, r.cfg
	if !cfg.NoFaults {
		for _, e := range tl.Events {
			if e.Kind != compiler.ModelPublished || e.Params[compiler.ParamAtRisk] != 1 {
				continue
			}
			site := r.env.Sites[e.Node]
			if site == nil || site.ProgressPath == "" {
				r.applied.Problems = append(r.applied.Problems, fmt.Sprintf("the at-risk fault of version %g on %s is applied at its planned time, not from download progress: the pod has no %s annotation", e.Params[compiler.ParamVersion], e.Node, ProgressPathAnnotation))
				continue
			}
			t := &trigger{node: e.Node, version: e.Params[compiler.ParamVersion], fraction: e.Params[compiler.ParamAtRiskFraction],
				powerCut: e.Params[compiler.ParamAtRiskPowerCut] == 1, downS: e.Params[compiler.ParamAtRiskDownS]}
			kind := compiler.LinkDown
			if t.powerCut {
				kind = compiler.PowerCut
			}
			// The planned fault is the one the compiler named.
			t.planned = compiler.Event{T: e.T, Dur: t.downS, Node: e.Node, Kind: kind, Params: map[string]float64{compiler.ParamAtRisk: 1}}
			// A timeline that names the fault's start is matched on it; an
			// older one on the first fault of the kind in the window.
			atS, exact := e.Params[compiler.ParamAtRiskAtS]
			for i, f := range tl.Events {
				if f.Node != e.Node || f.Kind != kind || r.replaced[i] {
					continue
				}
				if (exact && f.T == atS) || (!exact && f.T > e.T && f.T < e.Params[compiler.ParamDownloadEndS]) {
					r.replaced[i] = true
					t.planned = f
					if t.downS <= 0 {
						t.downS = f.Dur
					}
					break
				}
			}
			r.triggers = append(r.triggers, t)
			r.usesPower = r.usesPower || t.powerCut
		}
	}
	published := map[float64]bool{}
	for i, e := range tl.Events {
		e := e
		switch {
		case e.Kind == compiler.ModelPublished:
			v := e.Params[compiler.ParamVersion]
			if published[v] {
				continue
			}
			published[v] = true
			r.schedule(e.T, func(ctx context.Context) { r.publish(ctx, v) })
		case cfg.NoFaults || r.replaced[i]:
			continue
		case r.env.Sites[e.Node] == nil:
			r.skip(e, "the event has no node of this run")
		case e.Kind == compiler.LinkDown:
			r.schedule(e.T, func(ctx context.Context) { r.linkDown(ctx, e.Node, e.Dur, &e, nil) })
		case e.Kind == compiler.PowerCut || e.Kind == compiler.Reboot:
			r.usesPower = true
			r.schedule(e.T, func(ctx context.Context) { r.powerOff(ctx, e.Kind, e.Node, e.Dur, &e, nil) })
		case e.Kind == compiler.PowerLow:
			r.schedule(e.T, func(ctx context.Context) { r.powerLow(ctx, e) })
		case e.Kind == compiler.ModelFileFlip:
			r.schedule(e.T, func(ctx context.Context) { r.flip(ctx, e) })
		case e.Kind == compiler.BitFlip:
			r.skip(e, "a bit_flip has no target on a cluster: only model_file_flip is applied")
		default:
			r.skip(e, "unknown event kind")
		}
	}
}

// describe lists what the run would do, for a dry run.
func (r *run) describe() []string {
	tl, cfg := r.cfg.Timeline, r.cfg
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	if cfg.NoFaults {
		add("no faults: only model_published events are played")
	}
	if cfg.linkShaped() && !cfg.NoFaults {
		q := tl.LinkUp
		for _, n := range tl.Nodes {
			add("before start      %-20s link quality: NetworkChaos netem in %s for %s (delay %gms, jitter %gms, loss %g%%, rate %gkbit), held for the run", n, cfg.FarNamespace, r.opts.NodeCIDRs[n], q.DelayMs, q.JitterMs, q.LossPct, q.BandwidthKbps)
		}
	}
	published := map[float64]bool{}
	for i, e := range tl.Events {
		at := fmt.Sprintf("t=%-9.3f for %-8.3f", e.T, e.Dur)
		switch {
		case e.Kind == compiler.ModelPublished:
			v := e.Params[compiler.ParamVersion]
			if !published[v] {
				published[v] = true
				add("%s %-20s model_published v%g: %s", at, "(all nodes)", v, strings.Join(r.publishArgs(v), " "))
			}
			if e.Params[compiler.ParamAtRisk] == 1 && !cfg.NoFaults {
				for _, t := range r.triggers {
					if t.node == e.Node && t.version == v {
						kind := "link_down (partition)"
						if t.powerCut {
							kind = "power_cut (docker kill)"
						}
						add("%s %-20s at-risk trigger: %s for %gs once the download of v%g reaches %.1f%% in %s", at, e.Node, kind, t.downS, v, 100*t.fraction, r.env.Sites[e.Node].ProgressPath)
					}
				}
			}
		case cfg.NoFaults:
		case r.replaced[i]:
			add("%s %-20s %s: not applied by time, replaced by the at-risk trigger", at, e.Node, e.Kind)
		case r.env.Sites[e.Node] == nil:
			add("%s %-20s %s: skipped, the event has no node of this run", at, orNone(e.Node), e.Kind)
		case e.Kind == compiler.LinkDown:
			add("%s %-20s link_down: NetworkChaos partition in %s for %s, deleted at the end", at, e.Node, cfg.FarNamespace, r.opts.NodeCIDRs[e.Node])
		case e.Kind == compiler.PowerCut || e.Kind == compiler.Reboot:
			add("%s %-20s %s: docker kill %s, then docker start %s", at, e.Node, e.Kind, e.Node, e.Node)
		case e.Kind == compiler.PowerLow:
			s := r.env.Sites[e.Node]
			var caps []string
			for _, c := range s.Containers {
				caps = append(caps, fmt.Sprintf("%s %dm -> %dm", c.Name, c.BaselineMilli, capMilli(c.BaselineMilli, e.Params[ParamBudgetPct])))
			}
			add("%s %-20s power_low %g%%: resize pod %s (%s), restored at the end", at, e.Node, e.Params[ParamBudgetPct], s.Pod, strings.Join(caps, ", "))
		case e.Kind == compiler.ModelFileFlip:
			if p := r.env.Sites[e.Node].ModelPath; p != "" {
				add("%s %-20s model_file_flip: flip one bit of %s on the node", at, e.Node, p)
			} else {
				add("%s %-20s model_file_flip: skipped, the pod has no %s annotation", at, e.Node, ModelPathAnnotation)
			}
		default:
			add("%s %-20s %s: skipped, not applied on a cluster", at, e.Node, e.Kind)
		}
	}
	if cfg.heatOn() && !cfg.NoFaults {
		add("every %s: read each pod's CPU use, step the heat model, and cap the CPU at %g%% while a node is throttled", cfg.HeatEvery, tl.Heat.ThrottleCapPct)
	}
	add("at t=%g: delete every chaos object labelled harshedge.io/run=%s, start nodes that are off, restore CPU limits, wait %s, fetch records", tl.RunDurationS, cfg.RunID, cfg.Drain)
	return out
}

func orNone(node string) string {
	if node == "" {
		return "(no node)"
	}
	return node
}

func (r *run) loop(ctx context.Context) {
	dur := r.cfg.Timeline.RunDurationS
	tick := r.cfg.Tick.Seconds()
	nextTick := 0.0
	for ctx.Err() == nil {
		now := r.elapsed()
		for len(r.agenda) > 0 && r.agenda[0].at <= now && r.agenda[0].at < dur && ctx.Err() == nil {
			t := r.agenda[0]
			r.agenda = r.agenda[1:]
			t.fn(ctx)
			now = r.elapsed()
		}
		if now >= dur {
			return
		}
		if now >= nextTick {
			r.tick(ctx)
			nextTick = now + tick
			now = r.elapsed()
		}
		wake := math.Min(dur, nextTick)
		if len(r.agenda) > 0 {
			wake = math.Min(wake, r.agenda[0].at)
		}
		if wake > now {
			// Whole milliseconds, rounded up: never wake before the time.
			r.clock.Sleep(ctx, time.Duration(math.Ceil((wake-now)*1000-1e-6))*time.Millisecond)
		}
	}
}

func (r *run) tick(ctx context.Context) {
	now := r.elapsed()
	r.pollTriggers(ctx)
	// A new link fault is looked at on every tick until it reports
	// AllInjected; the long-lived link quality objects every 5 s.
	if len(r.pending) > 0 || (now >= r.nextChk && r.hasQuality()) {
		r.checkChaos(ctx)
		r.nextChk = now + 5
	}
	if r.applied.HeatSource == "measured" && now >= r.nextHeat {
		r.stepHeat(ctx)
		r.nextHeat = now + r.cfg.HeatEvery.Seconds()
	}
}

func (r *run) hasQuality() bool {
	for _, ns := range r.nodes {
		if ns.lqName != "" {
			return true
		}
	}
	return false
}

// ---- link

func (r *run) applyLinkQuality(ctx context.Context) error {
	cfg, tl := r.cfg, r.cfg.Timeline
	if cfg.NoFaults || !cfg.linkShaped() {
		return nil
	}
	hold := time.Duration(tl.RunDurationS+cfg.Drain.Seconds()+qualitySafetyS) * time.Second
	for _, n := range tl.Nodes {
		name, manifest, err := chaosmesh.LinkQuality(r.opts, n, tl.LinkUp, hold)
		if err != nil {
			return err
		}
		if _, err := r.k(ctx, manifest, "apply", "-f", "-"); err != nil {
			return fmt.Errorf("link quality for %s: %w", n, err)
		}
		r.nodes[n].lqName = name
	}
	// All of them must report AllInjected before the run starts.
	for try := 0; ; try++ {
		st, err := r.chaosStatus(ctx)
		missing := ""
		for _, n := range tl.Nodes {
			if !st[r.nodes[n].lqName] {
				missing = r.nodes[n].lqName
			}
		}
		if err == nil && missing == "" {
			break
		}
		if try >= 30 || ctx.Err() != nil {
			return fmt.Errorf("link quality object %s did not reach AllInjected within 30s (%v)", missing, err)
		}
		r.clock.Sleep(ctx, time.Second)
	}
	fmt.Fprintf(r.log, "link quality applied for %d nodes (AllInjected)\n", len(tl.Nodes))
	for _, n := range tl.Nodes {
		r.verifyRTT(ctx, n, false)
	}
	return nil
}

// chaosStatus returns AllInjected per NetworkChaos object of the run.
func (r *run) chaosStatus(ctx context.Context) (map[string]bool, error) {
	out, err := r.k(ctx, "", "-n", r.cfg.FarNamespace, "get", "networkchaos", "-l", "harshedge.io/run="+r.cfg.RunID, "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata kMeta `json:"metadata"`
			Status   struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, err
	}
	st := map[string]bool{}
	for _, it := range list.Items {
		st[it.Metadata.Name] = false
		for _, c := range it.Status.Conditions {
			if c.Type == "AllInjected" && c.Status == "True" {
				st[it.Metadata.Name] = true
			}
		}
	}
	return st, nil
}

// checkChaos verifies that every link fault the runner applied reached
// AllInjected, and re-arms a link quality object that lost it.
func (r *run) checkChaos(ctx context.Context) {
	st, err := r.chaosStatus(ctx)
	if err != nil {
		return // the API server may be busy; the next check tells
	}
	now := r.elapsed()
	for name, at := range r.pending {
		switch {
		case st[name]:
			r.applied.Checks = append(r.applied.Checks, Check{AtS: now, Object: name, What: "all_injected", OK: true, Detail: fmt.Sprintf("seen %.1fs after it was applied", now-at)})
			delete(r.pending, name)
		case !r.parts[name]:
			// Deleted before a check came round: too short to verify.
			r.applied.Checks = append(r.applied.Checks, Check{AtS: now, Object: name, What: "all_injected", OK: false, Detail: "removed before a status check could see it"})
			delete(r.pending, name)
		case now-at > injectGraceS:
			r.applied.Checks = append(r.applied.Checks, Check{AtS: now, Object: name, What: "all_injected", OK: false, Detail: fmt.Sprintf("not injected %.0fs after it was applied", now-at)})
			r.problem("link fault %s was applied but Chaos Mesh did not report AllInjected within %ds", name, injectGraceS)
			delete(r.pending, name)
		}
	}
	for _, n := range r.cfg.Timeline.Nodes {
		ns := r.nodes[n]
		if ns.lqName == "" || st[ns.lqName] {
			continue
		}
		r.problem("link quality object %s no longer reports AllInjected: applying it again", ns.lqName)
		r.rearmQuality(ctx, n)
	}
}

func (r *run) rearmQuality(ctx context.Context, node string) {
	ns, tl := r.nodes[node], r.cfg.Timeline
	left := tl.RunDurationS - r.elapsed() + r.cfg.Drain.Seconds() + qualitySafetyS
	_, manifest, err := chaosmesh.LinkQuality(r.opts, node, tl.LinkUp, time.Duration(left)*time.Second)
	if err != nil {
		return
	}
	_, _ = r.k(withTimeout(ctx, 60*time.Second), "", "-n", r.cfg.FarNamespace, "delete", "networkchaos", ns.lqName, "--ignore-not-found", "--wait=true", "--timeout=30s")
	if _, err := r.k(ctx, manifest, "apply", "-f", "-"); err != nil {
		r.problem("link quality for %s could not be applied again: %v", node, err)
	}
}

// verifyRTT pings the node's workload pod from a far-side pod and compares
// the round trip with the configured delay. AllInjected alone is not proof
// that the shaping is in effect. The far-side shaping delays one direction,
// so the round trip rises by one delay_ms. Rate and loss are not checked.
// It is skipped when the profile has under 5 ms of delay or no far-side pod
// has ping.
func (r *run) verifyRTT(ctx context.Context, node string, rearm bool) {
	q, ns := r.cfg.Timeline.LinkUp, r.nodes[node]
	if ns.lqName == "" || q.DelayMs < 5 || r.farPing == "-" {
		return
	}
	check := func(ok bool, detail string) {
		r.applied.Checks = append(r.applied.Checks, Check{AtS: r.sinceStart(), Object: ns.lqName, What: "rtt", OK: ok, Detail: detail})
	}
	ip, err := r.k(ctx, "", "-n", r.cfg.SiteNamespace, "get", "pod", ns.site.Pod, "-o", "jsonpath={.status.podIP}")
	if ip = strings.TrimSpace(ip); err != nil || ip == "" {
		check(false, "not checked: the workload pod has no IP")
		return
	}
	pods := r.env.FarPods
	if r.farPing != "" {
		pods = []FarPod{{Name: r.farPing}}
	}
	for _, p := range pods {
		out, err := r.k(withTimeout(ctx, 15*time.Second), "", "-n", r.cfg.FarNamespace, "exec", p.Name, "--", "ping", "-c", "3", "-W", "2", ip)
		avg, ok := pingAvgMs(out)
		if !ok {
			if err != nil && r.farPing == "" && !strings.Contains(out, "packets transmitted") {
				continue // this pod has no ping; try the next
			}
			r.farPing = p.Name
			check(false, fmt.Sprintf("not checked: no ping reply from %s (%s)", ip, node))
			return
		}
		r.farPing = p.Name
		want := rttFactor * q.DelayMs
		detail := fmt.Sprintf("round trip %.1f ms to %s, configured one-way delay %g ms", avg, node, q.DelayMs)
		check(avg >= want, detail)
		if avg < want {
			r.problem("link shaping for %s is not in effect: %s", node, detail)
			if rearm {
				r.rearmQuality(ctx, node)
			}
		}
		return
	}
	r.farPing = "-"
	fmt.Fprintln(r.log, "link quality: no far-side pod has ping, the round trip is not checked")
}

// pingAvgMs reads the average round trip from ping's summary line, in the
// busybox ("round-trip min/avg/max = a/b/c ms") or iputils form.
func pingAvgMs(out string) (float64, bool) {
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "min/avg/max") {
			continue
		}
		_, vals, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		f := strings.Split(strings.TrimSpace(vals), "/")
		if len(f) < 2 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(f[1]), 64)
		return v, err == nil
	}
	return 0, false
}

func (r *run) linkDown(ctx context.Context, node string, dur float64, planned *compiler.Event, params map[string]float64) {
	r.partSeq++
	name, manifest, err := chaosmesh.Partition(r.opts, node, r.partSeq, time.Duration((dur+partitionSafetyS)*float64(time.Second)))
	if err != nil {
		r.skip(*planned, err.Error())
		return
	}
	t0 := r.elapsed()
	if _, err := r.k(ctx, manifest, "apply", "-f", "-"); err != nil {
		r.skip(*planned, "partition could not be applied: "+err.Error())
		return
	}
	if params == nil {
		params = map[string]float64{}
	}
	params[ParamCmdS] = round3(r.elapsed() - t0)
	i := r.begin(compiler.LinkDown, node, dur, planned, params)
	r.parts[name] = true
	r.pending[name] = r.elapsed()
	r.logf("link_down %s for %gs (%s)", node, dur, name)
	// The outage ends when the partition is really gone. A failed delete
	// leaves it in force, so the event stays open and the delete is tried
	// again; an event still open at the end of the run is closed there.
	tries := 0
	var lift func(ctx context.Context)
	lift = func(ctx context.Context) {
		tries++
		if err := r.deletePartition(ctx, name); err != nil {
			if tries == 1 {
				r.problem("partition %s could not be deleted, the link of %s stays down; trying again every %ds: %v", name, node, partitionRetryS, err)
			}
			r.schedule(r.elapsed()+partitionRetryS, lift)
			return
		}
		r.finish(i)
		if tries > 1 {
			r.logf("link up %s (%s), deleted at try %d, %.1fs later than planned", node, name, tries, r.applied.Events[i].Dur-dur)
			return
		}
		r.logf("link up %s (%s)", node, name)
	}
	r.schedule(r.applied.Events[i].T+dur, lift)
}

func (r *run) deletePartition(ctx context.Context, name string) error {
	if !r.parts[name] {
		return nil
	}
	if _, err := r.k(ctx, "", "-n", r.cfg.FarNamespace, "delete", "networkchaos", name, "--ignore-not-found", "--wait=false"); err != nil {
		return err
	}
	delete(r.parts, name)
	return nil
}

// ---- power

func (r *run) powerOff(ctx context.Context, kind, node string, dur float64, planned *compiler.Event, params map[string]float64) {
	ns := r.nodes[node]
	if params == nil {
		params = map[string]float64{}
	}
	if ns.offCount == 0 {
		t0 := r.elapsed()
		if _, err := r.ex.Run(ctx, "", "docker", "kill", node); err != nil {
			// An error does not mean the node still runs: the command may
			// have been interrupted or timed out after the kill took effect.
			running, known := r.nodeRunning(context.WithoutCancel(ctx), node)
			if running || !known {
				r.skip(*planned, "the node could not be stopped: "+err.Error())
				return
			}
			r.problem("docker kill %s returned an error but the node is not running: it counts as switched off (%v)", node, err)
		}
		params[ParamCmdS] = round3(r.elapsed() - t0)
		r.started[node] = true
	}
	ns.offCount++
	i := r.begin(kind, node, dur, planned, params)
	r.logf("%s %s for %gs (docker kill)", kind, node, dur)
	r.schedule(r.applied.Events[i].T+dur, func(ctx context.Context) {
		ns.offCount--
		if ns.offCount == 0 {
			if _, err := r.ex.Run(withTimeout(ctx, 60*time.Second), "", "docker", "start", node); err != nil {
				r.problem("node %s could not be started: %v (it is started again at the end of the run)", node, err)
				ns.offCount++ // still off
				return
			}
			r.logf("power on %s (docker start)", node)
			ns.hasCPU = false
			r.schedule(r.elapsed()+networkBackS, func(ctx context.Context) { r.verifyRTT(ctx, node, true) })
		}
		r.finish(i)
	})
}

// nodeRunning asks docker whether the node container runs. known is false
// when docker gave no answer.
func (r *run) nodeRunning(ctx context.Context, node string) (running, known bool) {
	out, err := r.ex.Run(withTimeout(ctx, 15*time.Second), "", "docker", "inspect", "-f", "{{.State.Running}}", node)
	if err != nil {
		return false, false
	}
	return strings.TrimSpace(out) == "true", true
}

// ---- CPU

func (r *run) powerLow(ctx context.Context, e compiler.Event) {
	ns := r.nodes[e.Node]
	pct := e.Params[ParamBudgetPct]
	ns.budgets = append(ns.budgets, pct)
	t0 := r.elapsed()
	if err := r.applyCap(ctx, e.Node); err != nil {
		ns.budgets = ns.budgets[:len(ns.budgets)-1]
		r.skip(e, "the CPU limit could not be resized: "+err.Error())
		// A failed resize may have been applied. Put the limit back to what
		// it should be now; cleanup does it again in any case.
		if err := r.applyCap(context.WithoutCancel(ctx), e.Node); err != nil {
			r.problem("the CPU limit of pod %s is not known after a failed resize: %v (it is restored at the end of the run)", ns.site.Pod, err)
		}
		return
	}
	i := r.begin(compiler.PowerLow, e.Node, e.Dur, &e, map[string]float64{ParamCmdS: round3(r.elapsed() - t0)})
	r.logf("power_low %s at %g%% for %gs", e.Node, pct, e.Dur)
	r.schedule(r.applied.Events[i].T+e.Dur, func(ctx context.Context) {
		for j, b := range ns.budgets {
			if b == pct {
				ns.budgets = append(ns.budgets[:j], ns.budgets[j+1:]...)
				break
			}
		}
		if err := r.applyCap(ctx, e.Node); err != nil {
			r.problem("CPU limit of %s could not be restored after power_low: %v", e.Node, err)
		}
		r.finish(i)
		r.logf("power normal %s", e.Node)
	})
}

// capPct is the cap that applies to the node now: the lowest active power
// budget, lowered further by the heat throttle.
func (r *run) capPct(node string) float64 {
	ns, tl := r.nodes[node], r.cfg.Timeline
	budget := tl.NormalBudgetPct
	if budget <= 0 {
		budget = 100
	}
	for _, b := range ns.budgets {
		budget = math.Min(budget, b)
	}
	return ns.heat.CapPct(tl.Heat, budget)
}

// applyCap resizes the pod's containers in place to the current cap. It
// does nothing when the limits are known to have that value already.
func (r *run) applyCap(ctx context.Context, node string) error {
	return r.setCap(ctx, node, r.capPct(node))
}

func (r *run) setCap(ctx context.Context, node string, pct float64) error {
	ns := r.nodes[node]
	for _, c := range ns.site.Containers {
		want := capMilli(c.BaselineMilli, pct)
		if ns.capMilli[c.Index] == want {
			continue
		}
		patch := fmt.Sprintf(`[{"op":"replace","path":"/spec/containers/%d/resources/limits/cpu","value":"%dm"}]`, c.Index, want)
		ns.capTouched = true
		if _, err := r.k(ctx, "", "-n", r.cfg.SiteNamespace, "patch", "pod", ns.site.Pod, "--subresource", "resize", "--type", "json", "-p", patch); err != nil {
			// The patch may have reached the API server all the same.
			ns.capMilli[c.Index] = capUnknown
			return err
		}
		ns.capMilli[c.Index] = want
	}
	return nil
}

// stepHeat reads each pod's CPU use from its cgroup, advances the heat model
// and applies or lifts the throttle. A node that is off, or whose pod cannot
// be reached, counts as idle.
func (r *run) stepHeat(ctx context.Context) {
	h := r.cfg.Timeline.Heat
	for _, name := range r.cfg.Timeline.Nodes {
		ns := r.nodes[name]
		if len(ns.site.Containers) == 0 {
			continue
		}
		c := ns.site.Containers[0]
		now := r.elapsed()
		util, have := 0.0, false
		if ns.offCount == 0 {
			out, err := r.k(withTimeout(ctx, 5*time.Second), "", "-n", r.cfg.SiteNamespace, "exec", ns.site.Pod, "-c", c.Name, "--", "cat", "/sys/fs/cgroup/cpu.stat")
			if usec, ok := usageUsec(out); err == nil && ok {
				// A lower counter means the container restarted.
				if ns.hasCPU && usec >= ns.cpuUsec && now > ns.cpuAt {
					util = (usec - ns.cpuUsec) / 1e6 / (now - ns.cpuAt) / (float64(c.BaselineMilli) / 1000)
					util = math.Max(0, math.Min(1, util))
				}
				have = true
				ns.cpuUsec = usec
			}
		}
		dt := now - ns.cpuAt
		ns.cpuAt, ns.hasCPU = now, have
		was := ns.heat.Throttled
		ns.heat.Step(h, util, dt)
		if ns.heat.Throttled == was {
			continue
		}
		if err := r.applyCap(ctx, name); err != nil {
			r.problem("heat throttle on %s could not be changed: %v", name, err)
			ns.heat.Throttled = was
			continue
		}
		if ns.heat.Throttled {
			ns.throttle = r.begin(Throttle, name, 0, nil, map[string]float64{ParamCapPct: h.ThrottleCapPct, "temp_c": round3(ns.heat.TempC)})
			r.logf("heat throttle on %s at %.1f C: CPU capped at %g%%", name, ns.heat.TempC, h.ThrottleCapPct)
		} else {
			r.finish(ns.throttle)
			ns.throttle = -1
			r.logf("heat throttle off %s at %.1f C", name, ns.heat.TempC)
		}
	}
}

func usageUsec(cpuStat string) (float64, bool) {
	for _, line := range strings.Split(cpuStat, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "usage_usec" {
			v, err := strconv.ParseFloat(f[1], 64)
			return v, err == nil
		}
	}
	return 0, false
}

// ---- model

func (r *run) publishArgs(version float64) []string {
	tl := r.cfg.Timeline
	size := 0
	if tl.Model != nil {
		size = int(math.Round(tl.Model.SizeMB * 1e6))
	}
	s := strings.NewReplacer("{context}", r.cfg.Context, "{far}", r.cfg.FarNamespace,
		"{version}", strconv.FormatFloat(version, 'f', -1, 64), "{size}", strconv.Itoa(size),
		"{seed}", strconv.FormatUint(tl.Seed+uint64(version), 10)).Replace(r.cfg.PublishCmd)
	return strings.Fields(s)
}

// publish runs the publish command once per version and writes one applied
// model_published event per node, all at the moment the command returned.
func (r *run) publish(ctx context.Context, version float64) {
	var events []compiler.Event
	for _, e := range r.cfg.Timeline.Events {
		if e.Kind == compiler.ModelPublished && e.Params[compiler.ParamVersion] == version {
			events = append(events, e)
		}
	}
	args := r.publishArgs(version)
	if len(args) == 0 {
		for _, e := range events {
			r.skip(e, "the publish command is empty")
		}
		return
	}
	t0 := r.elapsed()
	if _, err := r.ex.Run(withTimeout(ctx, 3*time.Minute), "", args[0], args[1:]...); err != nil {
		for _, e := range events {
			r.skip(e, "publish failed: "+err.Error())
		}
		r.problem("model version %g could not be published: %v", version, err)
		return
	}
	cmdS := round3(r.elapsed() - t0)
	for _, e := range events {
		e := e
		r.begin(compiler.ModelPublished, e.Node, 0, &e, map[string]float64{ParamCmdS: cmdS})
	}
	r.logf("model_published v%g", version)
	for _, t := range r.triggers {
		if t.version == version {
			t.armed = true
		}
	}
}

// progress is what a workload reports about its download.
type progress struct {
	Version  string  `json:"version"`
	Fraction float64 `json:"fraction"`
}

// pollTriggers reads the download progress of every armed at-risk trigger
// and applies the fault once the download has reached the planned fraction.
func (r *run) pollTriggers(ctx context.Context) {
	for _, t := range r.triggers {
		ns := r.nodes[t.node]
		if !t.armed || t.done || ns.offCount > 0 {
			continue
		}
		out, err := r.ex.Run(withTimeout(ctx, 5*time.Second), "", "docker", "exec", t.node, "cat", ns.site.ProgressPath)
		if err != nil {
			continue
		}
		var p progress
		if json.Unmarshal([]byte(out), &p) != nil {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimLeft(p.Version, "vV"), 64)
		if err != nil || v != t.version {
			continue
		}
		t.maxSeen = math.Max(t.maxSeen, p.Fraction)
		switch {
		case p.Fraction >= 1:
			t.done = true
			r.skip(t.planned, fmt.Sprintf("at-risk fault not applied: the download of version %g on %s was complete before the runner saw it reach %.0f%% (polling every %s)", t.version, t.node, 100*t.fraction, r.cfg.Tick))
		case p.Fraction >= t.fraction:
			t.done = true
			params := map[string]float64{ParamFraction: p.Fraction, compiler.ParamAtRisk: 1, compiler.ParamVersion: t.version}
			planned := t.planned
			r.logf("at-risk trigger: download of v%g on %s at %.1f%% (planned %.1f%%)", t.version, t.node, 100*p.Fraction, 100*t.fraction)
			if t.powerCut {
				r.powerOff(ctx, compiler.PowerCut, t.node, t.downS, &planned, params)
			} else {
				r.linkDown(ctx, t.node, t.downS, &planned, params)
			}
		}
	}
}

// flipScript flips one bit of the newest file matching the glob in $1. $2
// picks the byte (parts per thousand million of the file size) and $3 the bit.
// $1 is left unquoted on purpose, so the shell expands the glob; preflight
// only lets through paths under StateRoot made of plain path and glob
// characters, so the expansion cannot leave that directory or split.
const flipScript = `set -e
f=$(ls -t -- $1 2>/dev/null | head -n 1)
[ -n "$f" ] || { echo "no file matches $1" >&2; exit 3; }
size=$(stat -c %s "$f")
[ "$size" -gt 0 ] || { echo "$f is empty" >&2; exit 4; }
off=$(( size * $2 / 1000000000 ))
old=$(dd if="$f" bs=1 skip="$off" count=1 2>/dev/null | od -An -tu1 | tr -d ' ')
new=$(( old ^ (1 << $3) ))
printf "$(printf '\\%03o' "$new")" | dd of="$f" bs=1 seek="$off" count=1 conv=notrunc 2>/dev/null
echo "$f $size $off $old $new"`

func (r *run) flip(ctx context.Context, e compiler.Event) {
	ns := r.nodes[e.Node]
	switch {
	case ns.site.ModelPath == "":
		r.skip(e, "the pod has no "+ModelPathAnnotation+" annotation")
		return
	case ns.offCount > 0:
		r.skip(e, "the node is off")
		return
	}
	ppb := int64(ns.flips.Float64() * 1e9)
	bit := int(ns.flips.Float64() * 8)
	out, err := r.ex.Run(ctx, "", "docker", "exec", e.Node, "sh", "-c", flipScript, "flip", ns.site.ModelPath, strconv.FormatInt(ppb, 10), strconv.Itoa(bit))
	if err != nil {
		r.skip(e, "the model file could not be changed: "+err.Error())
		return
	}
	f := strings.Fields(out)
	params := map[string]float64{"bit": float64(bit)}
	if len(f) == 5 {
		params["file_size"], _ = strconv.ParseFloat(f[1], 64)
		params["byte_offset"], _ = strconv.ParseFloat(f[2], 64)
	}
	r.begin(compiler.ModelFileFlip, e.Node, 0, &e, params)
	r.logf("model_file_flip %s: %s", e.Node, strings.TrimSpace(out))
}

// ---- end of run

// cleanup removes everything the run put on the cluster. It is safe to call
// after a partial start; a second call does nothing. It does not trust what
// the runner believes about the cluster: a command that returned an error may
// still have taken effect. So when the plan held power faults it asks docker
// about every node container and starts those that are not running, and it
// restores the CPU limits of every pod it ever tried to resize.
func (r *run) cleanup(ctx context.Context) {
	if r.cleaned {
		return
	}
	r.cleaned = true
	cfg := r.cfg
	if _, err := r.k(withTimeout(ctx, 2*time.Minute), "", "-n", cfg.FarNamespace, "delete", "networkchaos", "-l", "harshedge.io/run="+cfg.RunID, "--ignore-not-found", "--wait=true", "--timeout=90s"); err != nil {
		r.problem("cleanup: chaos objects of the run could not be deleted, delete them by hand (kubectl -n %s delete networkchaos -l harshedge.io/run=%s): %v", cfg.FarNamespace, cfg.RunID, err)
	}
	r.parts = map[string]bool{}
	for _, name := range cfg.Timeline.Nodes {
		ns := r.nodes[name]
		ns.lqName = ""
		off := ns.offCount > 0
		if !off && r.usesPower {
			if running, known := r.nodeRunning(ctx, name); !running {
				off = true
				if known {
					r.problem("cleanup: node %s is not running although the runner did not record switching it off: starting it", name)
				}
			}
		}
		if off {
			if _, err := r.ex.Run(withTimeout(ctx, 60*time.Second), "", "docker", "start", name); err != nil {
				r.problem("cleanup: node %s is still off, start it by hand (docker start %s): %v", name, name, err)
			} else {
				ns.offCount = 0
				r.started[name] = true
			}
		}
	}
	for _, name := range cfg.Timeline.Nodes {
		if !r.started[name] {
			continue
		}
		if _, err := r.k(withTimeout(ctx, 3*time.Minute), "", "wait", "--for=condition=Ready", "node/"+name, "--timeout=150s"); err != nil {
			r.problem("cleanup: node %s did not become Ready: %v", name, err)
		}
	}
	for _, name := range cfg.Timeline.Nodes {
		ns := r.nodes[name]
		ns.budgets, ns.heat.Throttled = nil, false
		if ns.capTouched {
			// Patch whatever the cache says: it may be wrong.
			for i := range ns.capMilli {
				ns.capMilli[i] = capUnknown
			}
		}
		if err := r.setCap(ctx, name, 100); err != nil {
			r.problem("cleanup: the CPU limit of pod %s could not be restored: %v", ns.site.Pod, err)
		}
	}
	fmt.Fprintln(r.log, "cleanup done: chaos objects deleted, nodes started, CPU limits restored")
}

func (r *run) fetchRecords(ctx context.Context) ([]collector.Record, error) {
	out, err := r.k(withTimeout(ctx, 2*time.Minute), "", "get", "--raw", r.cfg.collectorPath("v1/records?run="+r.cfg.RunID))
	if err != nil {
		return nil, fmt.Errorf("the records could not be fetched from the collector: %w", err)
	}
	return ParseRecords(out)
}

// ParseRecords reads records from JSON Lines text.
func ParseRecords(text string) ([]collector.Record, error) {
	var recs []collector.Record
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var rec collector.Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return nil, fmt.Errorf("record line %d: %w", n, err)
		}
		recs = append(recs, rec)
	}
	return recs, sc.Err()
}
