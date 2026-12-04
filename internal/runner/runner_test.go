package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

// fakeClock only moves when someone sleeps on it or a command costs time.
type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) {
	if ctx.Err() == nil && d > 0 {
		c.t = c.t.Add(d)
	}
}

type call struct {
	at   float64 // seconds since the fake clock's epoch
	line string
}

// fakeCluster answers the kubectl and docker commands the runner issues and
// keeps a list of them. Its fields describe a healthy three-node cluster;
// a test changes them to break one thing.
type fakeCluster struct {
	t     *testing.T
	clock *fakeClock
	epoch time.Time
	calls []call

	nodes       []string
	allow       map[string]string // namespace -> value of the allow label
	inject      map[string]string // namespace -> value of the inject annotation
	pinned      map[string]bool
	cpuLimit    string
	cpuRequest  string
	farNode     string
	ctrlNode    string
	daemonNodes []string
	annotations bool
	modelPath   string    // value of the model path annotation
	podStart    time.Time // status.startTime of every workload pod
	sharedCIDR  bool      // w2 reports the pod CIDR of w1

	chaos    map[string]bool   // NetworkChaos objects that exist
	down     map[string]bool   // nodes that are off
	limits   map[string]string // pod -> last resized limit
	progress func(node string, at float64) string
	cpuUsec  func(node string, at float64) float64
	fail     func(line string) error
	// after makes a command fail although it took effect, as when the CLI is
	// interrupted or times out after the server acted.
	after   func(line string) error
	onCall  func(line string)
	cost    map[string]time.Duration // command prefix -> time it takes
	records string
}

func newFake(t *testing.T) *fakeCluster {
	clock := &fakeClock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	return &fakeCluster{
		t: t, clock: clock, epoch: clock.t,
		nodes:    []string{"w1", "w2", "w3"},
		allow:    map[string]string{"site": "true", "far": "true"},
		inject:   map[string]string{"site": "enabled", "far": "enabled"},
		pinned:   map[string]bool{"w1": true, "w2": true, "w3": true},
		cpuLimit: "500m", cpuRequest: "50m", farNode: "cp", ctrlNode: "cp", daemonNodes: []string{"cp", "w1", "w2", "w3"},
		annotations: true, modelPath: "/var/lib/harshedge/m/*.bin", podStart: clock.t.Add(-10 * time.Minute),
		chaos: map[string]bool{}, down: map[string]bool{}, limits: map[string]string{}, cost: map[string]time.Duration{},
	}
}

var nameLine = regexp.MustCompile(`(?m)^  name: '([^']+)'$`)

func (f *fakeCluster) Run(ctx context.Context, stdin, name string, args ...string) (string, error) {
	out, err := f.run(ctx, stdin, name, args...)
	if err == nil && f.after != nil {
		line := name + " " + strings.Join(args, " ")
		if aerr := f.after(line); aerr != nil {
			return "", aerr
		}
	}
	return out, err
}

func (f *fakeCluster) run(ctx context.Context, stdin, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	if name == "kubectl" && len(args) >= 2 && args[0] == "--context" {
		if args[1] != "ctx" {
			f.t.Errorf("kubectl used context %q", args[1])
		}
		line = "kubectl " + strings.Join(args[2:], " ")
		args = args[2:]
	}
	f.calls = append(f.calls, call{f.clock.t.Sub(f.epoch).Seconds(), line})
	if f.onCall != nil {
		f.onCall(line)
	}
	for prefix, d := range f.cost {
		if strings.HasPrefix(line, prefix) {
			f.clock.t = f.clock.t.Add(d)
		}
	}
	if f.fail != nil {
		if err := f.fail(line); err != nil {
			return "", err
		}
	}
	at := f.clock.t.Sub(f.epoch).Seconds()
	has := func(s string) bool { return strings.Contains(line, s) }
	switch {
	case name == "docker" && args[0] == "inspect":
		return fmt.Sprintf("%v\n", !f.down[args[len(args)-1]]), nil
	case name == "docker" && args[0] == "kill":
		f.down[args[1]] = true
	case name == "docker" && args[0] == "start":
		delete(f.down, args[1])
	case name == "docker" && args[0] == "exec" && args[2] == "cat":
		if f.down[args[1]] {
			return "", errors.New("container is not running")
		}
		if f.progress != nil {
			return f.progress(args[1], at), nil
		}
		return "{}", nil
	case name == "docker" && args[0] == "exec":
		if f.down[args[1]] {
			return "", errors.New("container is not running")
		}
		return "/var/lib/harshedge/m/model.bin 3000000 1234 7 5\n", nil
	case has("get namespace"):
		ns := args[2]
		return fmt.Sprintf(`{"metadata":{"name":%q,"labels":{%q:%q},"annotations":{"chaos-mesh.org/inject":%q}}}`, ns, AllowLabel, f.allow[ns], f.inject[ns]), nil
	case has("get nodes"):
		var items []string
		for i, n := range append([]string{"cp"}, f.nodes...) {
			labels := ""
			if n == "cp" {
				labels = `,"labels":{"node-role.kubernetes.io/control-plane":""}`
			}
			if n == "w2" && f.sharedCIDR {
				i = 1
			}
			items = append(items, fmt.Sprintf(`{"metadata":{"name":%q%s},"spec":{"podCIDR":"10.244.%d.0/24"}}`, n, labels, i))
		}
		return `{"items":[` + strings.Join(items, ",") + `]}`, nil
	case has("-n site get pods"):
		var items []string
		for _, n := range f.nodes {
			sel := ""
			if f.pinned[n] {
				sel = fmt.Sprintf(`"nodeSelector":{"kubernetes.io/hostname":%q},`, n)
			}
			ann := ""
			if f.annotations {
				ann = fmt.Sprintf(`,"annotations":{%q:%q,%q:"/var/lib/harshedge/m/progress.json"}`, ModelPathAnnotation, f.modelPath, ProgressPathAnnotation)
			}
			res := `"resources":{"limits":{},"requests":{}}`
			if f.cpuLimit != "" {
				res = fmt.Sprintf(`"resources":{"limits":{"cpu":%q},"requests":{"cpu":%q}}`, f.cpuLimit, f.cpuRequest)
			}
			items = append(items, fmt.Sprintf(`{"metadata":{"name":"wl-%s-0"%s},"spec":{"nodeName":%q,%s"containers":[{"name":"workload",%s}]},"status":{"phase":"Running","podIP":"10.0.0.9","startTime":%q}}`, n, ann, n, sel, res, f.podStart.Format(time.RFC3339)))
		}
		return `{"items":[` + strings.Join(items, ",") + `]}`, nil
	case has("-n far get pods"):
		return fmt.Sprintf(`{"items":[{"metadata":{"name":"collector-1"},"spec":{"nodeName":%q},"status":{"phase":"Running"}}]}`, f.farNode), nil
	case has("-n chaos-mesh get pods"):
		items := []string{fmt.Sprintf(`{"metadata":{"name":"ctrl","labels":{"app.kubernetes.io/component":"controller-manager"}},"spec":{"nodeName":%q},"status":{"phase":"Running"}}`, f.ctrlNode)}
		for _, n := range f.daemonNodes {
			items = append(items, fmt.Sprintf(`{"metadata":{"name":"d-%s","labels":{"app.kubernetes.io/component":"chaos-daemon"}},"spec":{"nodeName":%q},"status":{"phase":"Running"}}`, n, n))
		}
		return `{"items":[` + strings.Join(items, ",") + `]}`, nil
	case has("get --raw") && has("healthz"):
		return "ok\n", nil
	case has("get --raw") && has("v1/records"):
		return f.records, nil
	case has("apply -f -"):
		m := nameLine.FindStringSubmatch(stdin)
		if m == nil {
			f.t.Errorf("apply without an object name:\n%s", stdin)
			break
		}
		if !strings.Contains(stdin, "externalTargets") || !strings.Contains(stdin, "namespace: 'far'") {
			f.t.Errorf("chaos object %s is not a far-side object aimed at a site CIDR:\n%s", m[1], stdin)
		}
		f.chaos[m[1]] = true
	case has("delete networkchaos -l"):
		f.chaos = map[string]bool{}
	case has("delete networkchaos"):
		delete(f.chaos, args[4])
	case has("get networkchaos"):
		var items []string
		for n := range f.chaos {
			items = append(items, fmt.Sprintf(`{"metadata":{"name":%q},"status":{"conditions":[{"type":"AllInjected","status":"True"}]}}`, n))
		}
		return `{"items":[` + strings.Join(items, ",") + `]}`, nil
	case has("patch pod"):
		f.limits[args[4]] = args[len(args)-1]
	case has("cpu.stat"):
		node := strings.TrimSuffix(strings.TrimPrefix(args[3], "wl-"), "-0")
		if f.down[node] {
			return "", errors.New("pod not reachable")
		}
		if f.cpuUsec != nil {
			return fmt.Sprintf("usage_usec %.0f\nuser_usec 1\n", f.cpuUsec(node, at)), nil
		}
	case has("exec") && has("ping"):
		return "3 packets transmitted, 3 packets received, 0% packet loss\nround-trip min/avg/max = 40.1/41.5/43.0 ms\n", nil
	case has("jsonpath={.status.podIP}"):
		return "10.0.0.9", nil
	}
	return "", nil
}

// find returns the calls whose line contains every given part, in order.
func (f *fakeCluster) find(parts ...string) []call {
	var out []call
next:
	for _, c := range f.calls {
		for _, p := range parts {
			if !strings.Contains(c.line, p) {
				continue next
			}
		}
		out = append(out, c)
	}
	return out
}

// mutations are the calls that change the cluster.
func (f *fakeCluster) mutations() []string {
	var out []string
	for _, c := range f.calls {
		for _, verb := range []string{" apply ", " delete ", " patch ", "docker kill", "docker start", "docker exec", " exec deploy/"} {
			if strings.Contains(c.line, verb) && !strings.Contains(c.line, "progress.json") {
				out = append(out, c.line)
				break
			}
		}
	}
	return out
}

func testTimeline(events ...compiler.Event) *compiler.Timeline {
	sort.SliceStable(events, func(i, j int) bool { return events[i].T < events[j].T })
	return &compiler.Timeline{
		Profile: "test", Seed: 7, TimeScale: 1, EnvDurationS: 120, RunDurationS: 120,
		Nodes: []string{"w1", "w2", "w3"}, NormalBudgetPct: 100,
		Model:  &profile.Model{SizeMB: 3, UpdatesPerDay: 100, Endpoint: profile.EndpointLocal},
		Events: events,
	}
}

func testConfig(tl *compiler.Timeline) Config {
	return Config{RunID: "t-run", Context: "ctx", SiteNamespace: "site", FarNamespace: "far", Timeline: tl, Drain: 10 * time.Second}
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s: got %.3f, want %.3f (+/- %.3f)", what, got, want, tol)
	}
}

func eventsOf(a *Applied, kind, node string) []compiler.Event {
	var out []compiler.Event
	for _, e := range a.Events {
		if e.Kind == kind && (node == "" || e.Node == node) {
			out = append(out, e)
		}
	}
	return out
}

func TestCapMilli(t *testing.T) {
	for _, c := range []struct {
		base int
		pct  float64
		want int
	}{
		{500, 100, 500}, {500, 50, 250}, {500, 40, 200}, {500, 33, 170}, {1000, 0.5, 10}, {1000, 0, 10},
		{250, 50, 130}, {500, 150, 500}, {505, 100, 505}, {300, 60, 180},
	} {
		if got := capMilli(c.base, c.pct); got != c.want {
			t.Errorf("capMilli(%d, %g) = %d, want %d", c.base, c.pct, got, c.want)
		}
	}
}

func TestParseMilli(t *testing.T) {
	for q, want := range map[string]int{"500m": 500, "1": 1000, "0.5": 500, "2": 2000, "10m": 10} {
		if got, err := parseMilli(q); err != nil || got != want {
			t.Errorf("parseMilli(%q) = %d, %v; want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"", "abc", "xm"} {
		if _, err := parseMilli(q); err == nil {
			t.Errorf("parseMilli(%q) did not fail", q)
		}
	}
}

func TestParsers(t *testing.T) {
	if v, ok := pingAvgMs("rtt min/avg/max/mdev = 100.2/101.5/103.0/1.1 ms"); !ok || v != 101.5 {
		t.Errorf("iputils ping: %v %v", v, ok)
	}
	if v, ok := pingAvgMs("round-trip min/avg/max = 0.1/0.2/0.3 ms"); !ok || v != 0.2 {
		t.Errorf("busybox ping: %v %v", v, ok)
	}
	if _, ok := pingAvgMs("3 packets transmitted, 0 packets received, 100% packet loss"); ok {
		t.Error("no reply must not parse")
	}
	if v, ok := usageUsec("usage_usec 1234567\nuser_usec 5\n"); !ok || v != 1234567 {
		t.Errorf("cpu.stat: %v %v", v, ok)
	}
	if _, ok := usageUsec("garbage"); ok {
		t.Error("garbage must not parse")
	}
}

// TestPreflightRefusals: each broken precondition stops the run before any
// command that changes the cluster.
func TestPreflightRefusals(t *testing.T) {
	full := testTimeline(
		compiler.Event{T: 5, Dur: 5, Node: "w1", Kind: compiler.LinkDown},
		compiler.Event{T: 10, Dur: 5, Node: "w2", Kind: compiler.PowerCut},
		compiler.Event{T: 20, Dur: 10, Node: "w3", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
	)
	cases := []struct {
		name  string
		brk   func(f *fakeCluster, cfg *Config)
		wants string
	}{
		{"site namespace not allowed", func(f *fakeCluster, _ *Config) { f.allow["site"] = "" }, "namespace site does not carry the label harshedge.io/allow=true"},
		{"far namespace not allowed", func(f *fakeCluster, _ *Config) { f.allow["far"] = "false" }, "namespace far does not carry the label"},
		{"no chaos annotation", func(f *fakeCluster, _ *Config) { f.inject["far"] = "" }, "lacks the annotation chaos-mesh.org/inject=enabled"},
		{"pod not pinned", func(f *fakeCluster, _ *Config) { f.pinned["w2"] = false }, "wl-w2-0 is not pinned to w2"},
		{"no CPU limit", func(f *fakeCluster, _ *Config) { f.cpuLimit = "" }, "declares no CPU limit"},
		{"request above the lowest cap", func(f *fakeCluster, _ *Config) { f.cpuRequest = "300m" }, "requests 300m CPU, above the lowest cap of this run (250m"},
		{"far pod on a site node", func(f *fakeCluster, _ *Config) { f.farNode = "w1" }, "far-side pod collector-1 runs on site node w1"},
		{"controller on a site node", func(f *fakeCluster, _ *Config) { f.ctrlNode = "w3" }, "Chaos Mesh controller ctrl runs on site node w3"},
		{"no daemon on the far node", func(f *fakeCluster, _ *Config) { f.daemonNodes = []string{"w1", "w2", "w3"} }, "no running chaos-daemon on far node cp"},
		{"unknown node", func(_ *fakeCluster, cfg *Config) { cfg.Timeline.Nodes = []string{"w1", "w2", "node-3"} }, `timeline node "node-3" is not a node of the cluster`},
		{"missing pod", func(f *fakeCluster, _ *Config) { f.nodes = []string{"w1", "w2"} }, `timeline node "w3" is not a node of the cluster`},
		{"no context", func(_ *fakeCluster, cfg *Config) { cfg.Context = "" }, "a kubectl context is required"},
		{"same namespaces", func(_ *fakeCluster, cfg *Config) { cfg.FarNamespace = "site" }, "must differ"},
		{"bad run id", func(_ *fakeCluster, cfg *Config) { cfg.RunID = "Has_Caps" }, "DNS label"},
		{"run id used before", func(f *fakeCluster, _ *Config) {
			f.records = `{"run":"t-run","item":"old","output_hash":"x","ts":"2026-12-01T10:00:00Z"}` + "\n"
		}, "run id t-run was used before: the collector already holds 1 records"},
		{"empty publish command", func(_ *fakeCluster, cfg *Config) { cfg.PublishCmd = "  " }, "the publish command is empty"},
		{"model path outside the state directory", func(f *fakeCluster, _ *Config) { f.modelPath = "/usr/bin/*" }, `harshedge.io/model-path="/usr/bin/*" is refused: it is not a path below /var/lib/harshedge/`},
		{"control-plane node as a site node", func(_ *fakeCluster, cfg *Config) { cfg.Timeline.Nodes = []string{"w1", "w2", "cp"} }, "node cp is a control-plane node"},
		{"two nodes on one pod CIDR", func(f *fakeCluster, _ *Config) { f.sharedCIDR = true }, `nodes "w1" and "w2" have overlapping pod CIDRs`},
		{"collector down", func(f *fakeCluster, _ *Config) {
			f.fail = func(line string) error {
				if strings.Contains(line, "healthz") {
					return errors.New("service unavailable")
				}
				return nil
			}
		}, "collector collector:8080 in far is not reachable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			tl := *full
			cfg := testConfig(&tl)
			c.brk(f, &cfg)
			res, err := Run(context.Background(), cfg, f, f.clock, nil)
			if err == nil || !strings.Contains(err.Error(), c.wants) {
				t.Fatalf("error %v does not mention %q", err, c.wants)
			}
			if m := f.mutations(); len(m) > 0 {
				t.Errorf("the cluster was changed although preflight failed: %v", m)
			}
			if res.Applied != nil && !res.Applied.StartedAt.IsZero() {
				t.Error("the run started although preflight failed")
			}
		})
	}
}

func TestPreflightChecksOnlyWhatTheRunNeeds(t *testing.T) {
	// A baseline run applies no link fault, so a missing Chaos Mesh
	// annotation is a warning, and Chaos Mesh itself is not looked at.
	f := newFake(t)
	f.inject["site"], f.daemonNodes, f.ctrlNode = "", nil, "w1"
	cfg := testConfig(testTimeline(compiler.Event{T: 5, Dur: 5, Node: "w1", Kind: compiler.LinkDown}))
	cfg.NoFaults = true
	if _, err := Run(context.Background(), cfg, f, f.clock, nil); err != nil {
		t.Fatalf("baseline run refused: %v", err)
	}
	if n := len(f.find("-n chaos-mesh get pods")); n != 0 {
		t.Errorf("Chaos Mesh was inspected %d times in a run without link faults", n)
	}
}

// TestScheduleAndAppliedLog plays one event of each timed kind and checks
// when each command was issued, what the applied log says, and that the
// cluster is left clean.
func TestScheduleAndAppliedLog(t *testing.T) {
	f := newFake(t)
	f.cost["docker kill"] = 200 * time.Millisecond
	f.records = `{"run":"t-run","item":"early","output_hash":"x","ts":"2026-12-03T09:59:59Z"}
{"run":"t-run","item":"in","output_hash":"x","ts":"2026-12-03T10:01:00Z"}
{"run":"t-run","item":"late","output_hash":"x","ts":"2026-12-03T10:02:05Z"}
`
	tl := testTimeline(
		compiler.Event{T: 10.4, Dur: 20, Node: "w1", Kind: compiler.LinkDown},
		compiler.Event{T: 30, Dur: 25, Node: "w2", Kind: compiler.PowerCut},
		compiler.Event{T: 40, Dur: 30, Node: "w3", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
		compiler.Event{T: 50, Node: "w1", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
		compiler.Event{T: 50, Node: "w2", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
		compiler.Event{T: 50, Node: "w3", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
		compiler.Event{T: 60, Node: "w1", Kind: compiler.ModelFileFlip},
		compiler.Event{T: 45, Node: "w2", Kind: compiler.ModelFileFlip}, // w2 is off then
		compiler.Event{T: 70, Node: "w3", Kind: compiler.BitFlip},
		compiler.Event{T: 110, Dur: 10, Node: "w3", Kind: compiler.Reboot}, // still off at the end
	)
	tl.LinkUp = profile.LinkQuality{DelayMs: 40, LossPct: 0.2, BandwidthKbps: 1000}
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := res.Applied

	// Link quality: one netem object per node before the run starts, held.
	if lq := f.find("apply -f -"); len(lq) < 3 || lq[2].at != 0 {
		t.Errorf("link quality objects must be applied before the run starts: %v", lq)
	}
	if n := len(f.find("exec", "ping")); n < 3 {
		t.Errorf("round trip checked %d times before start, want 3", n)
	}

	// link_down: partition applied at 10.4, deleted 20 s later.
	ld := eventsOf(a, compiler.LinkDown, "w1")
	if len(ld) != 1 {
		t.Fatalf("link_down events: %+v", ld)
	}
	near(t, "link_down start", ld[0].T, 10.4, 0.001)
	near(t, "link_down duration", ld[0].Dur, 20, 0.001)
	if ld[0].Params[ParamPlannedT] != 10.4 || ld[0].Params[ParamPlannedDur] != 20 {
		t.Errorf("planned times not kept: %v", ld[0].Params)
	}
	del := f.find("delete networkchaos t-run-part-w1-0001")
	if len(del) != 1 {
		t.Fatalf("partition deletes: %v", del)
	}
	near(t, "partition delete time", del[0].at, 30.4, 0.001)

	// power_cut: docker kill at 30 (returns at 30.2), docker start 25 s later.
	pc := eventsOf(a, compiler.PowerCut, "w2")
	if len(pc) != 1 {
		t.Fatalf("power_cut events: %+v", pc)
	}
	near(t, "power_cut start", pc[0].T, 30.2, 0.001)
	near(t, "power_cut cmd_s", pc[0].Params[ParamCmdS], 0.2, 0.001)
	near(t, "power_cut duration", pc[0].Dur, 25, 0.001)
	if k := f.find("docker kill w2"); len(k) != 1 || k[0].at != 30 {
		t.Errorf("docker kill: %v", k)
	}
	if s := f.find("docker start w2"); len(s) != 1 || math.Abs(s[0].at-55.2) > 0.001 {
		t.Errorf("docker start: %v", s)
	}
	// The link is checked again once the pod network is back.
	if p := f.find("exec", "ping"); len(p) != 4 || math.Abs(p[3].at-(55.2+networkBackS)) > 1.01 {
		t.Errorf("round trip re-check after power-on: %v", p)
	}

	// power_low: resize to 50% of 500m at 40, back to 500m at 70, and once
	// more at cleanup, which does not trust what the runner remembers.
	pl := f.find("patch pod wl-w3-0", "--subresource resize", "--type json")
	if len(pl) != 3 || pl[0].at != 40 || pl[1].at != 70 || pl[2].at < 120 || !strings.Contains(pl[0].line, `"value":"250m"`) || !strings.Contains(pl[1].line, `"value":"500m"`) || !strings.Contains(pl[2].line, `"value":"500m"`) {
		t.Errorf("resize calls: %v", pl)
	}
	if e := eventsOf(a, compiler.PowerLow, "w3"); len(e) != 1 || e[0].Dur != 30 || e[0].Params["budget_pct"] != 50 {
		t.Errorf("power_low events: %+v", e)
	}

	// model_published: one command, one event per node.
	pub := f.find("publish.py --version 1 --size 3000000 --seed 8")
	if len(pub) != 1 || pub[0].at != 50 {
		t.Errorf("publish calls: %v", pub)
	}
	if e := eventsOf(a, compiler.ModelPublished, ""); len(e) != 3 || e[0].T != 50 || e[0].Params["version"] != 1 {
		t.Errorf("model_published events: %+v", e)
	}

	// model_file_flip: applied on w1, skipped on w2 (off), bit_flip skipped.
	if e := eventsOf(a, compiler.ModelFileFlip, ""); len(e) != 1 || e[0].Node != "w1" || e[0].T != 60 || e[0].Params["byte_offset"] != 1234 {
		t.Errorf("model_file_flip events: %+v", e)
	}
	if fl := f.find("docker exec w1 sh -c", "/var/lib/harshedge/m/*.bin"); len(fl) != 1 {
		t.Errorf("flip command: %v", fl)
	}
	reasons := map[string]string{}
	for _, s := range a.Skipped {
		reasons[s.Event.Kind+"@"+s.Event.Node] = s.Reason
	}
	if !strings.Contains(reasons["model_file_flip@w2"], "node is off") || !strings.Contains(reasons["bit_flip@w3"], "no target") || len(a.Skipped) != 2 {
		t.Errorf("skipped: %+v", a.Skipped)
	}

	// The reboot at 110 is cut by the end of the run at 120; the node is
	// started in cleanup.
	rb := eventsOf(a, compiler.Reboot, "w3")
	if len(rb) != 1 || rb[0].T != 110.2 || rb[0].Dur != 9.8 || rb[0].Params[ParamCut] != 1 {
		t.Errorf("reboot at the end: %+v", rb)
	}
	if len(f.down) != 0 {
		t.Errorf("nodes left off: %v", f.down)
	}
	if len(f.chaos) != 0 {
		t.Errorf("chaos objects left: %v", f.chaos)
	}
	if n := len(f.find("delete networkchaos -l harshedge.io/run=t-run")); n != 1 {
		t.Errorf("cleanup by label ran %d times", n)
	}
	if f.limits["wl-w3-0"] == "" || !strings.Contains(f.limits["wl-w3-0"], "500m") {
		t.Errorf("CPU limit not restored: %v", f.limits)
	}
	near(t, "run duration", a.DurationS, 120, 0.001)
	if a.Interrupted || len(a.Problems) != 0 {
		t.Errorf("interrupted=%v problems=%v", a.Interrupted, a.Problems)
	}

	// Every partition was seen AllInjected; link quality round trips passed.
	var injected, rtt int
	for _, c := range a.Checks {
		if !c.OK {
			t.Errorf("failed check: %+v", c)
		}
		if c.What == "all_injected" {
			injected++
		} else {
			rtt++
		}
	}
	if injected != 1 || rtt != 4 {
		t.Errorf("checks: %d all_injected, %d rtt: %+v", injected, rtt, a.Checks)
	}

	// Records: looked at in preflight, fetched after the drain, the one
	// produced after the end left out.
	if rec := f.find("get --raw", "v1/records?run=t-run"); len(rec) != 2 || rec[0].at != 0 || rec[1].at < 130 {
		t.Errorf("records fetch: %v", rec)
	}
	if len(res.Records) != 2 || res.LateRecords != 1 || res.EarlyRecords != 1 {
		t.Errorf("records %d, late %d, early %d", len(res.Records), res.LateRecords, res.EarlyRecords)
	}

	// Drift: all timed events are on time except the 0.2 s docker kill.
	s := Summarize(Drift(a))
	near(t, "largest start drift", s.StartMaxAbsS, 0.2, 0.001)
	near(t, "largest duration drift", s.DurMaxAbsS, 0, 0.001)
	if !strings.Contains(DriftText(a), "power_cut") {
		t.Error("drift text lacks the power cut")
	}

	// The log round-trips through its file.
	path := filepath.Join(t.TempDir(), "applied.json")
	if err := WriteApplied(path, a); err != nil {
		t.Fatal(err)
	}
	back, err := ReadApplied(path)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(back)
	if string(x) != string(y) {
		t.Error("applied log changed in a write and read")
	}
}

func TestReadAppliedAcceptsBareArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.json")
	a := &Applied{}
	if err := WriteApplied(path, a); err != nil {
		t.Fatal(err)
	}
	if back, err := ReadApplied(path); err != nil || back.Events == nil || len(back.Events) != 0 {
		t.Errorf("an empty log must read back as an empty, non-nil list: %+v %v", back, err)
	}
}

func riskTimeline(powerCut float64) *compiler.Timeline {
	kind := compiler.LinkDown
	if powerCut == 1 {
		kind = compiler.PowerCut
	}
	pub := func(node string, extra map[string]float64) compiler.Event {
		p := map[string]float64{"version": 2, compiler.ParamDownloadS: 24, compiler.ParamDownloadEndS: 44, compiler.ParamAtRiskFraction: 0.4}
		for k, v := range extra {
			p[k] = v
		}
		return compiler.Event{T: 20, Node: node, Kind: compiler.ModelPublished, Params: p}
	}
	return testTimeline(
		pub("w1", nil), pub("w3", nil),
		pub("w2", map[string]float64{compiler.ParamAtRisk: 1, compiler.ParamAtRiskPowerCut: powerCut, compiler.ParamAtRiskDownS: 15}),
		compiler.Event{T: 29.6, Dur: 15, Node: "w2", Kind: kind, Params: map[string]float64{compiler.ParamAtRisk: 1}},
		compiler.Event{T: 90, Dur: 5, Node: "w2", Kind: kind},
	)
}

// TestAtRiskTriggerFollowsProgress: the at-risk fault is applied when the
// reported download reaches the planned fraction, not at its planned time.
func TestAtRiskTriggerFollowsProgress(t *testing.T) {
	for _, powerCut := range []float64{1, 0} {
		f := newFake(t)
		// The real download is slower than planned: it starts at 25 s and
		// gains 2% a second, so 40% is reached at 45 s, not at 29.6 s.
		f.progress = func(node string, at float64) string {
			if node != "w2" || at < 25 {
				return `{"version":"v1","fraction":1}` // the previous version, complete
			}
			return fmt.Sprintf(`{"version":"v2","fraction":%.3f}`, math.Min(1, (at-25)*0.02))
		}
		res, err := Run(context.Background(), testConfig(riskTimeline(powerCut)), f, f.clock, nil)
		if err != nil {
			t.Fatal(err)
		}
		kind := compiler.LinkDown
		if powerCut == 1 {
			kind = compiler.PowerCut
		}
		ev := eventsOf(res.Applied, kind, "w2")
		if len(ev) != 2 {
			t.Fatalf("%s events: %+v (skipped %+v)", kind, ev, res.Applied.Skipped)
		}
		e := ev[0]
		near(t, kind+" trigger time", e.T, 45, 1.001)
		near(t, kind+" observed fraction", e.Params[ParamFraction], 0.4, 0.021)
		if e.Dur != 15 || e.Params[compiler.ParamAtRisk] != 1 || e.Params[ParamPlannedT] != 29.6 {
			t.Errorf("triggered event: %+v", e)
		}
		// Nothing was applied at the planned time of the replaced event.
		for _, c := range f.calls {
			if c.at > 26 && c.at < 44 && (strings.Contains(c.line, "docker kill") || strings.Contains(c.line, "apply -f")) {
				t.Errorf("fault applied at the planned time: %+v", c)
			}
		}
		// The ordinary fault later on the same node is still applied by time.
		near(t, "later "+kind, ev[1].T, 90, 0.001)
		rows := Drift(res.Applied)
		var triggered int
		for _, r := range rows {
			if r.Triggered {
				triggered++
			}
		}
		if triggered != 1 {
			t.Errorf("drift rows marked triggered: %d", triggered)
		}
		if len(res.Applied.Skipped) != 0 {
			t.Errorf("skipped: %+v", res.Applied.Skipped)
		}
	}
}

func TestAtRiskTriggerThatCannotFire(t *testing.T) {
	// Download complete before the runner sees it reach the fraction.
	f := newFake(t)
	f.progress = func(node string, at float64) string { return `{"version":"v2","fraction":1}` }
	res, err := Run(context.Background(), testConfig(riskTimeline(1)), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied.Skipped) != 1 || !strings.Contains(res.Applied.Skipped[0].Reason, "was complete before") {
		t.Errorf("skipped: %+v", res.Applied.Skipped)
	}
	if n := len(eventsOf(res.Applied, compiler.PowerCut, "w2")); n != 1 {
		t.Errorf("power cuts applied: %d, want only the ordinary one", n)
	}

	// Download that never gets there.
	f = newFake(t)
	f.progress = func(node string, at float64) string { return `{"version":"v2","fraction":0.1}` }
	if res, err = Run(context.Background(), testConfig(riskTimeline(1)), f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	if len(res.Applied.Skipped) != 1 || !strings.Contains(res.Applied.Skipped[0].Reason, "never reached 40%") || !strings.Contains(res.Applied.Skipped[0].Reason, "0.100") {
		t.Errorf("skipped: %+v", res.Applied.Skipped)
	}

	// No progress annotation: the fault falls back to its planned time and
	// the log says so.
	f = newFake(t)
	f.annotations = false
	if res, err = Run(context.Background(), testConfig(riskTimeline(1)), f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	ev := eventsOf(res.Applied, compiler.PowerCut, "w2")
	if len(ev) != 2 || ev[0].T != 29.6 {
		t.Errorf("fallback to the planned time: %+v", ev)
	}
	if len(res.Applied.Problems) != 1 || !strings.Contains(res.Applied.Problems[0], "planned time") {
		t.Errorf("problems: %v", res.Applied.Problems)
	}
}

func TestNoFaultsPlaysOnlyPublishes(t *testing.T) {
	f := newFake(t)
	tl := riskTimeline(1)
	tl.LinkUp = profile.LinkQuality{DelayMs: 40, BandwidthKbps: 1000}
	tl.Events = append(tl.Events, compiler.Event{T: 100, Dur: 5, Node: "w1", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}})
	cfg := testConfig(tl)
	cfg.NoFaults = true
	res, err := Run(context.Background(), cfg, f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range res.Applied.Events {
		if e.Kind != compiler.ModelPublished {
			t.Errorf("applied in a no-faults run: %+v", e)
		}
	}
	if len(res.Applied.Events) != 3 || !res.Applied.NoFaults {
		t.Errorf("events: %+v", res.Applied.Events)
	}
	for _, m := range f.mutations() {
		if !strings.Contains(m, "publish.py") && !strings.Contains(m, "delete networkchaos -l") {
			t.Errorf("unexpected change in a no-faults run: %s", m)
		}
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	f := newFake(t)
	tl := riskTimeline(1)
	tl.LinkUp = profile.LinkQuality{DelayMs: 40, BandwidthKbps: 1000}
	tl.Events = append(tl.Events, compiler.Event{T: 100, Dur: 5, Node: "w1", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
		compiler.Event{T: 101, Node: "w1", Kind: compiler.ModelFileFlip})
	cfg := testConfig(tl)
	cfg.DryRun = true
	res, err := Run(context.Background(), cfg, f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := f.mutations(); len(m) != 0 {
		t.Errorf("a dry run changed the cluster: %v", m)
	}
	plan := strings.Join(res.Plan, "\n")
	for _, want := range []string{"link quality: NetworkChaos netem in far for 10.244.1.0/24", "model_published v2", "at-risk trigger: power_cut (docker kill) for 15s once the download of v2 reaches 40.0%",
		"replaced by the at-risk trigger", "docker kill w2, then docker start w2", "workload 500m -> 250m", "flip one bit of /var/lib/harshedge/m/*.bin", "harshedge.io/run=t-run"} {
		if !strings.Contains(plan, want) {
			t.Errorf("dry-run plan lacks %q:\n%s", want, plan)
		}
	}
	// A dry run still refuses a namespace that is not allowed.
	f = newFake(t)
	f.allow["site"] = ""
	if _, err := Run(context.Background(), cfg, f, f.clock, nil); err == nil {
		t.Error("dry run accepted a namespace without the allow label")
	}
}

// TestInterruptCleansUp: Ctrl-C in the middle of a run with a partition up,
// a node off and a CPU cap in place leaves none of them behind.
func TestInterruptCleansUp(t *testing.T) {
	f := newFake(t)
	tl := testTimeline(
		compiler.Event{T: 10, Dur: 100, Node: "w1", Kind: compiler.LinkDown},
		compiler.Event{T: 20, Dur: 100, Node: "w2", Kind: compiler.PowerCut},
		compiler.Event{T: 30, Dur: 80, Node: "w3", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
	)
	tl.LinkUp = profile.LinkQuality{DelayMs: 40, BandwidthKbps: 1000}
	ctx, cancel := context.WithCancel(context.Background())
	f.onCall = func(line string) {
		if strings.Contains(line, "patch pod wl-w3-0") && f.clock.t.Sub(f.epoch).Seconds() < 35 {
			f.clock.t = f.clock.t.Add(5 * time.Second)
			cancel() // Ctrl-C at about 35 s
		}
	}
	res, err := Run(ctx, testConfig(tl), f, f.clock, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error: %v", err)
	}
	a := res.Applied
	if !a.Interrupted || a.DurationS > 40 {
		t.Errorf("interrupted=%v duration=%g", a.Interrupted, a.DurationS)
	}
	if len(f.chaos) != 0 {
		t.Errorf("chaos objects left after Ctrl-C: %v", f.chaos)
	}
	if len(f.down) != 0 {
		t.Errorf("nodes left off after Ctrl-C: %v", f.down)
	}
	if !strings.Contains(f.limits["wl-w3-0"], "500m") {
		t.Errorf("CPU limit left capped after Ctrl-C: %v", f.limits)
	}
	if n := len(f.find("wait --for=condition=Ready node/w2")); n != 1 {
		t.Errorf("node readiness awaited %d times", n)
	}
	// The log still says what had been applied, cut at the interruption.
	for _, kind := range []string{compiler.LinkDown, compiler.PowerCut, compiler.PowerLow} {
		e := eventsOf(a, kind, "")
		if len(e) != 1 || e[0].Params[ParamCut] != 1 || e[0].T+e[0].Dur > a.DurationS+0.001 {
			t.Errorf("%s in the interrupted log: %+v", kind, e)
		}
	}
	if rec := f.find("v1/records"); len(rec) != 1 || rec[0].at != 0 {
		t.Errorf("records fetched after an interrupt: %v", rec)
	}
}

func TestFailedCommandsAreSkippedNotFatal(t *testing.T) {
	f := newFake(t)
	f.fail = func(line string) error {
		if strings.Contains(line, "docker kill") || strings.Contains(line, "publish.py") {
			return errors.New("boom")
		}
		return nil
	}
	tl := testTimeline(
		compiler.Event{T: 10, Dur: 10, Node: "w2", Kind: compiler.PowerCut},
		compiler.Event{T: 20, Node: "w1", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
		compiler.Event{T: 30, Dur: 10, Node: "w1", Kind: compiler.LinkDown},
	)
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied.Skipped) != 2 || len(eventsOf(res.Applied, compiler.LinkDown, "w1")) != 1 || len(res.Applied.Events) != 1 {
		t.Errorf("skipped %+v, events %+v", res.Applied.Skipped, res.Applied.Events)
	}
	if n := len(f.find("docker start")); n != 0 {
		t.Errorf("a node that was never stopped was started %d times", n)
	}
}

func TestOverlappingPowerCutsKeepTheNodeOff(t *testing.T) {
	f := newFake(t)
	tl := testTimeline(
		compiler.Event{T: 10, Dur: 20, Node: "w1", Kind: compiler.PowerCut},
		compiler.Event{T: 20, Dur: 30, Node: "w1", Kind: compiler.Reboot},
	)
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, s := f.find("docker kill w1"), f.find("docker start w1"); len(k) != 1 || len(s) != 1 || s[0].at != 50 {
		t.Errorf("kill %v start %v", k, s)
	}
	if len(res.Applied.Events) != 2 || res.Applied.Events[0].Dur != 20 || res.Applied.Events[1].Dur != 30 {
		t.Errorf("events: %+v", res.Applied.Events)
	}
}

// TestHeatThrottleFromMeasuredCPU: a pod that uses its whole CPU limit heats
// the node until it is throttled; the cap lifts once it has cooled.
func TestHeatThrottleFromMeasuredCPU(t *testing.T) {
	f := newFake(t)
	// w1 burns a full 500m until 60 s, then idles. The others idle.
	f.cpuUsec = func(node string, at float64) float64 {
		if node != "w1" {
			return 0
		}
		return math.Min(at, 60) * 0.5 * 1e6
	}
	tl := testTimeline()
	tl.Heat = profile.Heat{AmbientC: 20, RiseCPerS: 2, CoolPerS: 0.05, ThrottleAtC: 50, ResumeAtC: 40, ThrottleCapPct: 40}
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := res.Applied
	if a.HeatSource != "measured" {
		t.Errorf("heat source %q", a.HeatSource)
	}
	th := eventsOf(a, Throttle, "")
	if len(th) != 1 || th[0].Node != "w1" || th[0].Params[ParamCapPct] != 40 {
		t.Fatalf("throttle events: %+v", th)
	}
	// At full use the node tends to 20 + 2/0.05 = 60 C and passes 50 C after
	// 27.7 s; the first 5 s sample after that is at 30 s.
	if th[0].T != 30 {
		t.Errorf("throttle started at %gs", th[0].T)
	}
	// It ends after the load stops at 60 s and the node cools to 40 C.
	if end := th[0].T + th[0].Dur; end < 60 || end > 100 || th[0].Params[ParamCut] == 1 {
		t.Errorf("throttle ended at %gs: %+v", end, th[0])
	}
	p := f.find("patch pod wl-w1-0", "--subresource resize")
	if len(p) != 3 || !strings.Contains(p[0].line, `"200m"`) || !strings.Contains(p[1].line, `"500m"`) || !strings.Contains(p[2].line, `"500m"`) || p[2].at < 120 {
		t.Errorf("resize calls: %v", p)
	}
	if n := len(f.find("patch pod wl-w2-0")); n != 0 {
		t.Errorf("an idle node was throttled")
	}

	// With -no-heat nothing is sampled.
	f = newFake(t)
	cfg := testConfig(tl)
	cfg.NoHeat = true
	if res, err = Run(context.Background(), cfg, f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.find("cpu.stat")) != 0 || res.Applied.HeatSource != "off" {
		t.Error("heat model ran although it was turned off")
	}
}

func TestPowerLowAndHeatCombine(t *testing.T) {
	// While both apply, the lower cap wins; each end restores the other.
	f := newFake(t)
	f.cpuUsec = func(node string, at float64) float64 {
		if node != "w1" {
			return 0
		}
		return math.Min(at, 40) * 0.5 * 1e6
	}
	tl := testTimeline(compiler.Event{T: 2, Dur: 100, Node: "w1", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 60}})
	tl.Heat = profile.Heat{AmbientC: 20, RiseCPerS: 2, CoolPerS: 0.05, ThrottleAtC: 50, ResumeAtC: 40, ThrottleCapPct: 40}
	if _, err := Run(context.Background(), testConfig(tl), f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, c := range f.find("patch pod wl-w1-0") {
		values = append(values, c.line[strings.Index(c.line, `"value":`)+9:strings.LastIndex(c.line, `"`)])
	}
	if got := strings.Join(values, " "); got != "300m 200m 300m 500m 500m" { // the last one is cleanup's
		t.Errorf("limits applied: %s", got)
	}
}

func TestLinkQualityThatIsNotInjectedStopsTheRun(t *testing.T) {
	f := newFake(t)
	f.fail = func(line string) error {
		if strings.Contains(line, "get networkchaos") {
			return errors.New("not yet")
		}
		return nil
	}
	tl := testTimeline(compiler.Event{T: 10, Dur: 5, Node: "w1", Kind: compiler.LinkDown})
	tl.LinkUp = profile.LinkQuality{DelayMs: 40}
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err == nil || !strings.Contains(err.Error(), "did not reach AllInjected") {
		t.Fatalf("error: %v", err)
	}
	if len(f.chaos) != 0 {
		t.Errorf("chaos objects left after a failed start: %v", f.chaos)
	}
	if !res.Applied.StartedAt.IsZero() {
		t.Error("the run started")
	}
}

func TestLowRoundTripIsAProblem(t *testing.T) {
	f := newFake(t)
	tl := testTimeline()
	tl.LinkUp = profile.LinkQuality{DelayMs: 200}
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The fake answers 41.5 ms; 200 ms was configured.
	if len(res.Applied.Problems) != 3 || !strings.Contains(res.Applied.Problems[0], "not in effect") {
		t.Errorf("problems: %v", res.Applied.Problems)
	}
}

func TestCheckStatePath(t *testing.T) {
	for _, p := range []string{"/var/lib/harshedge/m/model.bin", "/var/lib/harshedge/model-update/slot-*.bin", "/var/lib/harshedge/a/b/v[0-9]?.bin"} {
		if err := checkStatePath(p, true); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{
		"/usr/bin/*", "/var/lib/kubelet/pods/x", "/var/lib/harshedge", "/var/lib/harshedge/", "/var/lib/harshedge/../kubelet/x",
		"/var/lib/harshedge/m/../../etc/passwd", "/var/lib/harshedge/m/ x", "/var/lib/harshedge/m/a b", "/var/lib/harshedge//m", "/var/lib/harshedge/m/",
		"-rf", "/var/lib/harshedge/-rf", "/var/lib/harshedge/m/$(reboot)", "/var/lib/harshedge/m/a;b", "relative/path", "",
	} {
		if err := checkStatePath(p, true); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
	// A progress path is one file, not a glob.
	if err := checkStatePath("/var/lib/harshedge/m/*.json", false); err == nil {
		t.Error("a glob was accepted as a progress path")
	}
	if !strings.Contains(flipScript, "ls -t -- $1") {
		t.Error("the flip script must end ls's options before the path")
	}
}

// A docker kill that stops the node but returns an error (interrupted or
// timed out CLI) must not leave the node off: the runner asks docker, counts
// the node as switched off, and starts it again.
func TestKillThatFailsAfterTakingEffect(t *testing.T) {
	f := newFake(t)
	f.after = func(line string) error {
		if strings.Contains(line, "docker kill") {
			return errors.New("signal: interrupt")
		}
		return nil
	}
	tl := testTimeline(compiler.Event{T: 10, Dur: 10, Node: "w2", Kind: compiler.PowerCut})
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ev := eventsOf(res.Applied, compiler.PowerCut, "w2"); len(ev) != 1 || ev[0].T != 10 || ev[0].Dur != 10 || len(res.Applied.Skipped) != 0 {
		t.Errorf("events %+v, skipped %+v", ev, res.Applied.Skipped)
	}
	if s := f.find("docker start w2"); len(s) != 1 || s[0].at != 20 {
		t.Errorf("docker start calls: %v", s)
	}
	if len(f.down) != 0 {
		t.Errorf("nodes left off: %v", f.down)
	}
	if len(res.Applied.Problems) != 1 || !strings.Contains(res.Applied.Problems[0], "returned an error but the node is not running") {
		t.Errorf("problems: %v", res.Applied.Problems)
	}

	// The same when docker cannot say whether the node runs: the event is
	// skipped, and cleanup still finds the node off and starts it.
	f = newFake(t)
	f.after = func(line string) error {
		if strings.Contains(line, "docker kill") {
			return errors.New("signal: interrupt")
		}
		return nil
	}
	f.fail = func(line string) error {
		if strings.Contains(line, "docker inspect") && f.clock.t.Sub(f.epoch).Seconds() > 5 && f.clock.t.Sub(f.epoch).Seconds() < 15 {
			return errors.New("docker daemon busy")
		}
		return nil
	}
	res, err = Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied.Skipped) != 1 || len(res.Applied.Events) != 0 {
		t.Errorf("events %+v, skipped %+v", res.Applied.Events, res.Applied.Skipped)
	}
	if s := f.find("docker start w2"); len(s) != 1 || s[0].at < 120 || len(f.down) != 0 {
		t.Errorf("docker start calls: %v, nodes off: %v", s, f.down)
	}
	if n := len(f.find("wait --for=condition=Ready node/w2")); n != 1 {
		t.Errorf("node readiness awaited %d times", n)
	}
	found := false
	for _, p := range res.Applied.Problems {
		found = found || strings.Contains(p, "node w2 is not running although the runner did not record switching it off")
	}
	if !found {
		t.Errorf("problems: %v", res.Applied.Problems)
	}
}

// A resize that reached the API server but came back as an error must not
// leave the pod capped: the limit is put back at once and again at cleanup.
func TestResizeThatFailsAfterTakingEffect(t *testing.T) {
	f := newFake(t)
	failed := 0
	f.after = func(line string) error {
		if strings.Contains(line, "patch pod wl-w3-0") && strings.Contains(line, `"250m"`) {
			failed++
			return errors.New("context deadline exceeded")
		}
		return nil
	}
	tl := testTimeline(compiler.Event{T: 40, Dur: 30, Node: "w3", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}})
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if failed != 1 || len(res.Applied.Skipped) != 1 || len(res.Applied.Events) != 0 {
		t.Errorf("failed %d, skipped %+v, events %+v", failed, res.Applied.Skipped, res.Applied.Events)
	}
	p := f.find("patch pod wl-w3-0")
	if len(p) != 3 || p[1].at != 40 || !strings.Contains(p[1].line, `"500m"`) || p[2].at < 120 || !strings.Contains(p[2].line, `"500m"`) {
		t.Errorf("resize calls: %v", p)
	}
	if !strings.Contains(f.limits["wl-w3-0"], "500m") {
		t.Errorf("limit left at %v", f.limits)
	}

	// Even when every resize during the run fails, cleanup restores the limit.
	f = newFake(t)
	f.after = func(line string) error {
		if strings.Contains(line, "patch pod") && f.clock.t.Sub(f.epoch).Seconds() < 100 {
			return errors.New("context deadline exceeded")
		}
		return nil
	}
	res, err = Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.limits["wl-w3-0"], "500m") {
		t.Errorf("limit left at %v", f.limits)
	}
	if len(res.Applied.Problems) != 1 || !strings.Contains(res.Applied.Problems[0], "is not known after a failed resize") {
		t.Errorf("problems: %v", res.Applied.Problems)
	}
}

// A partition that cannot be deleted stays in force. The link_down event
// stays open until the delete succeeds and gets its real length.
func TestPartitionDeleteIsRetried(t *testing.T) {
	f := newFake(t)
	f.fail = func(line string) error {
		if strings.Contains(line, "delete networkchaos t-run-part") && f.clock.t.Sub(f.epoch).Seconds() < 27 {
			return errors.New("the server is currently unable to handle the request")
		}
		return nil
	}
	tl := testTimeline(compiler.Event{T: 10, Dur: 10, Node: "w1", Kind: compiler.LinkDown})
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	ev := eventsOf(res.Applied, compiler.LinkDown, "w1")
	if len(ev) != 1 || ev[0].T != 10 || ev[0].Dur < 17 || ev[0].Dur > 19 || ev[0].Params[ParamCut] == 1 || ev[0].Params[ParamPlannedDur] != 10 {
		t.Fatalf("link_down: %+v", ev)
	}
	del := f.find("delete networkchaos t-run-part")
	if len(del) < 4 || del[0].at != 20 || del[len(del)-1].at != ev[0].T+ev[0].Dur {
		t.Errorf("delete calls: %v", del)
	}
	if len(res.Applied.Problems) != 1 || !strings.Contains(res.Applied.Problems[0], "could not be deleted, the link of w1 stays down") {
		t.Errorf("problems: %v", res.Applied.Problems)
	}

	// Never deleted during the run: the event is closed at the end of the run
	// and marked as cut there.
	f = newFake(t)
	f.fail = func(line string) error {
		if strings.Contains(line, "delete networkchaos t-run-part") {
			return errors.New("the server is currently unable to handle the request")
		}
		return nil
	}
	if res, err = Run(context.Background(), testConfig(tl), f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	if ev = eventsOf(res.Applied, compiler.LinkDown, "w1"); len(ev) != 1 || ev[0].Dur < 109 || ev[0].Params[ParamCut] != 1 {
		t.Errorf("link_down never lifted: %+v", ev)
	}
	if len(f.chaos) != 0 {
		t.Errorf("chaos objects left: %v", f.chaos)
	}
}

// A panic in the middle of a run still removes every fault.
func TestPanicCleansUp(t *testing.T) {
	f := newFake(t)
	f.onCall = func(line string) {
		if strings.Contains(line, "publish.py") {
			panic("boom")
		}
	}
	tl := testTimeline(
		compiler.Event{T: 10, Dur: 100, Node: "w1", Kind: compiler.LinkDown},
		compiler.Event{T: 20, Dur: 100, Node: "w2", Kind: compiler.PowerCut},
		compiler.Event{T: 30, Dur: 80, Node: "w3", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
		compiler.Event{T: 50, Node: "w1", Kind: compiler.ModelPublished, Params: map[string]float64{"version": 1}},
	)
	tl.LinkUp = profile.LinkQuality{DelayMs: 40, BandwidthKbps: 1000}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_, _ = Run(context.Background(), testConfig(tl), f, f.clock, nil)
	}()
	if len(f.chaos) != 0 || len(f.down) != 0 || !strings.Contains(f.limits["wl-w3-0"], "500m") {
		t.Errorf("left behind after a panic: chaos %v, nodes off %v, limits %v", f.chaos, f.down, f.limits)
	}
}

// A dry run of a timeline with an event on a node that is not in its node
// list lists the event as skipped; it does not crash.
func TestDryRunWithEventOnUnknownNode(t *testing.T) {
	f := newFake(t)
	tl := testTimeline(
		compiler.Event{T: 10, Dur: 5, Node: "w9", Kind: compiler.PowerLow, Params: map[string]float64{"budget_pct": 50}},
		compiler.Event{T: 20, Node: "w9", Kind: compiler.ModelFileFlip},
		compiler.Event{T: 30, Dur: 5, Node: "", Kind: compiler.PowerCut},
	)
	cfg := testConfig(tl)
	cfg.DryRun = true
	res, err := Run(context.Background(), cfg, f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(res.Plan, "\n")
	for _, want := range []string{"w9                   power_low: skipped, the event has no node of this run", "model_file_flip: skipped, the event has no node of this run", "(no node)            power_cut: skipped"} {
		if !strings.Contains(plan, want) {
			t.Errorf("dry-run plan lacks %q:\n%s", want, plan)
		}
	}
	if len(res.Applied.Skipped) != 3 {
		t.Errorf("skipped: %+v", res.Applied.Skipped)
	}
}

// A drain of zero is a choice, not "unset": the records are fetched as soon
// as cleanup is done.
func TestDrainZero(t *testing.T) {
	f := newFake(t)
	cfg := testConfig(testTimeline(compiler.Event{T: 10, Dur: 10, Node: "w1", Kind: compiler.LinkDown}))
	cfg.Drain = 0
	if _, err := Run(context.Background(), cfg, f, f.clock, nil); err != nil {
		t.Fatal(err)
	}
	rec := f.find("get --raw", "v1/records")
	if len(rec) != 2 || rec[1].at != 120 {
		t.Errorf("records fetch: %v", rec)
	}
}

// The at-risk fault the trigger replaces is the one the compiler named by
// its start time, not the first fault of that kind in the download window.
func TestAtRiskTriggerReplacesTheNamedFault(t *testing.T) {
	f := newFake(t)
	f.progress = func(node string, at float64) string {
		if node != "w2" || at < 25 {
			return `{"version":"v1","fraction":1}`
		}
		return fmt.Sprintf(`{"version":"v2","fraction":%.3f}`, math.Min(1, (at-25)*0.02))
	}
	tl := riskTimeline(1)
	// An earlier power cut in the window that does not count as the at-risk
	// fault (the compiler found no bytes received yet), and the named one.
	tl.Events = append(tl.Events, compiler.Event{T: 22, Dur: 1, Node: "w2", Kind: compiler.PowerCut})
	sort.SliceStable(tl.Events, func(i, j int) bool { return tl.Events[i].T < tl.Events[j].T })
	for i, e := range tl.Events {
		if e.Kind == compiler.ModelPublished && e.Params[compiler.ParamAtRisk] == 1 {
			tl.Events[i].Params[compiler.ParamAtRiskAtS] = 29.6
		}
	}
	res, err := Run(context.Background(), testConfig(tl), f, f.clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	ev := eventsOf(res.Applied, compiler.PowerCut, "w2")
	if len(ev) != 3 || ev[0].T != 22 || ev[0].Params[compiler.ParamAtRisk] == 1 || ev[1].Params[compiler.ParamAtRisk] != 1 || ev[1].Params[ParamPlannedT] != 29.6 {
		t.Fatalf("power cuts: %+v (skipped %+v)", ev, res.Applied.Skipped)
	}
	near(t, "trigger time", ev[1].T, 45, 1.001)
}
