package chaosmesh

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

func testOptions() Options {
	return Options{
		Name:          "run-42",
		SiteNamespace: "edge-site",
		FarNamespace:  "edge-far",
		NodeCIDRs:     map[string]string{"w1": "10.244.4.0/24", "w2": "10.244.3.0/24"},
	}
}

func down(node string, from, to float64) compiler.Event {
	return compiler.Event{T: from, Dur: to - from, Node: node, Kind: compiler.LinkDown}
}

func testTimeline() *compiler.Timeline {
	return &compiler.Timeline{
		Profile: "remote-site", Seed: 42, RunDurationS: 300, Nodes: []string{"w1", "w2"},
		LinkUp: profile.LinkQuality{DelayMs: 600, JitterMs: 80, LossPct: 1, BandwidthKbps: 2000, EffectiveKbps: 650},
		Events: []compiler.Event{
			down("w1", 20.4, 40.6), // rounds to 20..41
			down("w1", 90, 120),    // merged with the next one
			down("w1", 120.3, 135), // touches after rounding
			down("w1", 200, 200.3), // sub-second: rounded up to 1s
			down("w2", 0, 10),      // starts at 0: no leading wait
			down("w2", 250.5, 299.7),
			{T: 100, Node: "w1", Kind: compiler.BitFlip},
			{T: 150, Dur: 30, Node: "w2", Kind: compiler.PowerCut},
		},
	}
}

// template is one entry of spec.templates, cut out of the manifest text.
type template struct {
	name, kind, body string
}

func templates(t *testing.T, manifest string) []template {
	t.Helper()
	parts := strings.Split(manifest, "\n    - name: ")
	var out []template
	for _, p := range parts[1:] {
		name, body, _ := strings.Cut(p, "\n")
		m := regexp.MustCompile(`templateType: (\w+)`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("template %s has no templateType", name)
		}
		out = append(out, template{name, m[1], body})
	}
	return out
}

func find(t *testing.T, ts []template, name string) template {
	t.Helper()
	for _, x := range ts {
		if x.name == name {
			return x
		}
	}
	t.Fatalf("no template named %s", name)
	return template{}
}

func deadline(t *testing.T, x template) int {
	t.Helper()
	m := regexp.MustCompile(`\n      deadline: (\d+)s(\n|$)`).FindStringSubmatch("\n" + x.body)
	if m == nil {
		t.Fatalf("template %s has no whole-second deadline:\n%s", x.name, x.body)
	}
	var n int
	fmt.Sscan(m[1], &n)
	return n
}

func children(x template) []string {
	var out []string
	_, list, _ := strings.Cut(x.body, "children:\n")
	for _, l := range strings.Split(list, "\n") {
		if c, ok := strings.CutPrefix(l, "        - "); ok {
			out = append(out, c)
		} else {
			break
		}
	}
	return out
}

func TestOutagesRoundingAndMerging(t *testing.T) {
	got := Outages(testTimeline())
	want := []Outage{
		{"w1", 20, 41}, {"w1", 90, 135}, {"w1", 200, 201},
		{"w2", 0, 10}, {"w2", 251, 300},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestOutagesDoNotAccumulateRounding(t *testing.T) {
	// 30 outages of 2.4s every 10.4s: rounding each wait and length on its
	// own would drift by many seconds; boundaries from absolute times do not.
	tl := &compiler.Timeline{RunDurationS: 400, Nodes: []string{"w1"}}
	for i := 0; i < 30; i++ {
		tl.Events = append(tl.Events, down("w1", float64(i)*10.4, float64(i)*10.4+2.4))
	}
	got := Outages(tl)
	if len(got) != 30 {
		t.Fatalf("got %d outages, want 30", len(got))
	}
	for i, o := range got {
		start := float64(i) * 10.4
		if d := float64(o.StartS) - start; d < -0.5 || d > 0.5 {
			t.Errorf("outage %d starts at %d, planned %.1f", i, o.StartS, start)
		}
		if d := float64(o.EndS) - (start + 2.4); d < -0.5 || d > 0.5 {
			t.Errorf("outage %d ends at %d, planned %.1f", i, o.EndS, start+2.4)
		}
	}
}

func TestOutagesOverlapUnsortedAndUnknownNode(t *testing.T) {
	tl := &compiler.Timeline{RunDurationS: 100, Nodes: []string{"w1"}, Events: []compiler.Event{
		down("w1", 50, 60), down("w1", 10, 30), down("w1", 20, 25), down("w1", 29.6, 40),
		down("zz", 5, 6), down("w1", 60.4, 60.5),
	}}
	want := []Outage{{"w1", 10, 40}, {"w1", 50, 61}, {"zz", 5, 6}}
	if got := Outages(tl); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestRenderWorkflowLayout(t *testing.T) {
	out, err := RenderWorkflow(testTimeline(), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\t") {
		t.Error("manifest contains tabs")
	}
	for _, want := range []string{
		"kind: Workflow\nmetadata:\n  name: 'run-42'\n  namespace: 'edge-far'\nspec:\n  entry: run\n",
		"chaos-mesh.org/inject=enabled",
		"node-01 = w1 (10.244.4.0/24), 3 outages",
		"node-02 = w2 (10.244.3.0/24), 2 outages",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("manifest is missing %q\n%s", want, out)
		}
	}
	ts := templates(t, out)
	seen := map[string]bool{}
	for _, x := range ts {
		if seen[x.name] {
			t.Errorf("template name %s is used twice", x.name)
		}
		seen[x.name] = true
		if !dnsLabel.MatchString(x.name) {
			t.Errorf("template name %q is not a DNS label", x.name)
		}
	}

	// The entry is a Parallel over one chain and one link-quality object per
	// node, with slack on the deadline.
	entry := find(t, ts, "run")
	if entry.kind != "Parallel" {
		t.Errorf("entry is %s, want Parallel", entry.kind)
	}
	if got := deadline(t, entry); got != 300+DefaultDeadlineSlackS {
		t.Errorf("entry deadline %d, want %d", got, 300+DefaultDeadlineSlackS)
	}
	wantChildren := []string{"node-01-link-quality", "node-01-outages", "node-02-link-quality", "node-02-outages"}
	if got := children(entry); !reflect.DeepEqual(got, wantChildren) {
		t.Errorf("entry children %v, want %v", got, wantChildren)
	}

	// Each chain is Serial: gap, partition, gap, partition, ... with waits and
	// lengths that add up to the absolute boundaries.
	chains := map[string][]Outage{
		"node-01": {{"w1", 20, 41}, {"w1", 90, 135}, {"w1", 200, 201}},
		"node-02": {{"w2", 0, 10}, {"w2", 251, 300}},
	}
	for prefix, want := range chains {
		chain := find(t, ts, prefix+"-outages")
		if chain.kind != "Serial" {
			t.Errorf("%s is %s, want Serial", chain.name, chain.kind)
		}
		deadline(t, chain)
		at := 0
		var got []Outage
		for _, c := range children(chain) {
			x := find(t, ts, c)
			d := deadline(t, x)
			switch x.kind {
			case "Suspend":
				if d == 0 {
					t.Errorf("%s is a zero-length wait", c)
				}
				at += d
			case "NetworkChaos":
				got = append(got, Outage{want[0].Node, at, at + d})
				at += d
			default:
				t.Errorf("%s: unexpected %s in a chain", c, x.kind)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s plays %v, want %v", prefix, got, want)
		}
	}
	if strings.Contains(out, "node-02-wait-001") {
		t.Error("an outage at t=0 must not get a leading wait")
	}
	if got := children(find(t, ts, "node-01-outages")); !reflect.DeepEqual(got, []string{
		"node-01-wait-001", "node-01-outage-001", "node-01-wait-002", "node-01-outage-002",
		"node-01-wait-003", "node-01-outage-003"}) {
		t.Errorf("node-01 chain is %v", got)
	}
}

func TestRenderWorkflowChaosTemplates(t *testing.T) {
	o := testOptions()
	out, err := RenderWorkflow(testTimeline(), o)
	if err != nil {
		t.Fatal(err)
	}
	selector := "        selector:\n          namespaces:\n            - 'edge-far'\n          labelSelectors:\n            harshedge.io/role: far\n        externalTargets:\n          - "
	n := 0
	for _, x := range templates(t, out) {
		if x.kind != "NetworkChaos" {
			if strings.Contains(x.body, "networkChaos") {
				t.Errorf("%s (%s) carries a networkChaos block", x.name, x.kind)
			}
			continue
		}
		n++
		// Server dry-run accepts a chaos template without a deadline, and it
		// would then never end.
		if deadline(t, x) < 1 {
			t.Errorf("%s has no positive deadline", x.name)
		}
		cidr := "10.244.4.0/24\n"
		if strings.HasPrefix(x.name, "node-02") {
			cidr = "10.244.3.0/24\n"
		}
		if !strings.Contains(x.body+"\n", selector+cidr) {
			t.Errorf("%s does not select the far pods against its own node's CIDR:\n%s", x.name, x.body)
		}
		if strings.Count(x.body, "externalTargets") != 1 || strings.Contains(x.body, "edge-site") || strings.Contains(x.body, "nodes:") {
			t.Errorf("%s must match the site by CIDR only:\n%s", x.name, x.body)
		}
		if strings.Contains(x.body, "duration:") {
			t.Errorf("%s: a Workflow template takes deadline, not duration", x.name)
		}
		switch {
		case strings.HasSuffix(x.name, "-link-quality"):
			if deadline(t, x) != 300 {
				t.Errorf("%s is held for %ds, want the 300s run", x.name, deadline(t, x))
			}
			for _, want := range []string{
				"action: netem\n", "direction: to\n", "mode: all\n",
				"        delay:\n          latency: 600ms\n          jitter: 80ms\n          correlation: '0'\n",
				"        loss:\n          loss: '1'\n          correlation: '0'\n",
				"        rate:\n          rate: 2000kbit",
			} {
				if !strings.Contains(x.body, want) {
					t.Errorf("%s is missing %q:\n%s", x.name, want, x.body)
				}
			}
		default:
			if !strings.Contains(x.body, "action: partition\n") || !strings.Contains(x.body, "direction: both\n") {
				t.Errorf("%s is not a two-way partition:\n%s", x.name, x.body)
			}
		}
	}
	if n != 7 {
		t.Errorf("got %d chaos templates, want 5 partitions and 2 link-quality objects", n)
	}
	for _, bad := range []string{"bandwidth", "kbps", "mbps", "action: delay", "action: loss", "650"} {
		if strings.Contains(out, bad) {
			t.Errorf("manifest must not contain %q", bad)
		}
	}
}

func TestRenderWorkflowQualityBlocks(t *testing.T) {
	cases := []struct {
		q       profile.LinkQuality
		want    []string
		without []string
	}{
		{profile.LinkQuality{BandwidthKbps: 512}, []string{"rate: 512kbit"}, []string{"delay:", "loss:"}},
		{profile.LinkQuality{DelayMs: 20}, []string{"latency: 20ms", "jitter: 0ms"}, []string{"rate:", "loss:"}},
		{profile.LinkQuality{LossPct: 0.5}, []string{"loss: '0.5'"}, []string{"rate:", "delay:"}},
		{profile.LinkQuality{DelayMs: 1.5, JitterMs: 0.25, LossPct: 12, BandwidthKbps: 0.2},
			[]string{"latency: 1500us", "jitter: 250us", "loss: '12'", "rate: 1kbit"}, nil},
	}
	for _, c := range cases {
		tl := testTimeline()
		tl.LinkUp = c.q
		out, err := RenderWorkflow(tl, testOptions())
		if err != nil {
			t.Fatal(err)
		}
		lq := find(t, templates(t, out), "node-01-link-quality")
		for _, w := range c.want {
			if !strings.Contains(lq.body, w) {
				t.Errorf("%+v: missing %q in\n%s", c.q, w, lq.body)
			}
		}
		for _, w := range c.without {
			if strings.Contains(lq.body, w) {
				t.Errorf("%+v: a block with value 0 was rendered (%q):\n%s", c.q, w, lq.body)
			}
		}
	}

	// No shaping at all: no link-quality templates, outages only.
	tl := testTimeline()
	tl.LinkUp = profile.LinkQuality{EffectiveKbps: 100}
	out, err := RenderWorkflow(tl, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "link-quality") || strings.Contains(out, "netem") {
		t.Errorf("unshaped link rendered a netem object:\n%s", out)
	}

	// Shaping but no outages: link quality only, and no empty chain.
	tl = testTimeline()
	tl.Events = nil
	out, err = RenderWorkflow(tl, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got := children(find(t, templates(t, out), "run")); !reflect.DeepEqual(got, []string{"node-01-link-quality", "node-02-link-quality"}) {
		t.Errorf("children %v", got)
	}
	if strings.Contains(out, "Serial") {
		t.Errorf("a node without outages got a chain:\n%s", out)
	}
}

func TestRenderWorkflowDeadlines(t *testing.T) {
	// An outage that ends past the run end stretches the run; the slack is
	// configurable.
	tl := &compiler.Timeline{RunDurationS: 59.2, Nodes: []string{"w1"}, Events: []compiler.Event{down("w1", 50, 70.4)},
		LinkUp: profile.LinkQuality{DelayMs: 5}}
	o := testOptions()
	o.DeadlineSlackS = 15
	out, err := RenderWorkflow(tl, o)
	if err != nil {
		t.Fatal(err)
	}
	ts := templates(t, out)
	if got := deadline(t, find(t, ts, "run")); got != 85 {
		t.Errorf("entry deadline %d, want 70+15", got)
	}
	if got := deadline(t, find(t, ts, "node-01-link-quality")); got != 70 {
		t.Errorf("link quality held %d, want 70", got)
	}
	if got := deadline(t, find(t, ts, "node-01-outage-001")); got != 20 {
		t.Errorf("outage lasts %d, want 20", got)
	}
}

func TestRenderWorkflowErrors(t *testing.T) {
	cases := map[string]func(*compiler.Timeline, *Options){
		"node without CIDR":      func(tl *compiler.Timeline, o *Options) { delete(o.NodeCIDRs, "w2") },
		"empty CIDR":             func(tl *compiler.Timeline, o *Options) { o.NodeCIDRs["w2"] = "" },
		"bad CIDR":               func(tl *compiler.Timeline, o *Options) { o.NodeCIDRs["w1"] = "10.244.4.0" },
		"match-all CIDR":         func(tl *compiler.Timeline, o *Options) { o.NodeCIDRs["w1"] = "0.0.0.0/0" },
		"same CIDR twice":        func(tl *compiler.Timeline, o *Options) { o.NodeCIDRs["w2"] = o.NodeCIDRs["w1"] },
		"overlapping CIDRs":      func(tl *compiler.Timeline, o *Options) { o.NodeCIDRs["w2"] = "10.244.0.0/16" },
		"event on unmapped node": func(tl *compiler.Timeline, o *Options) { tl.Events = append(tl.Events, down("w9", 1, 2)) },
		"bad node name":          func(tl *compiler.Timeline, o *Options) { tl.Nodes[0] = "W_1"; o.NodeCIDRs["W_1"] = "10.0.0.0/24" },
		"bad name":               func(tl *compiler.Timeline, o *Options) { o.Name = "Bad_Name" },
		"long name":              func(tl *compiler.Timeline, o *Options) { o.Name = strings.Repeat("a", 41) },
		"no far namespace":       func(tl *compiler.Timeline, o *Options) { o.FarNamespace = "" },
		"no site namespace":      func(tl *compiler.Timeline, o *Options) { o.SiteNamespace = "" },
		"same namespaces":        func(tl *compiler.Timeline, o *Options) { o.FarNamespace = o.SiteNamespace },
		"nothing to render":      func(tl *compiler.Timeline, o *Options) { tl.Events = nil; tl.LinkUp = profile.LinkQuality{} },
		"no run duration":        func(tl *compiler.Timeline, o *Options) { tl.Events = nil; tl.RunDurationS = 0 },
	}
	for name, mutate := range cases {
		tl, o := testTimeline(), testOptions()
		mutate(tl, &o)
		if out, err := RenderWorkflow(tl, o); err == nil {
			t.Errorf("%s: want an error, got\n%s", name, out)
		}
	}
	// A CIDR with host bits set is accepted and written in canonical form.
	tl, o := testTimeline(), testOptions()
	o.NodeCIDRs["w1"] = "10.244.4.7/24"
	out, err := RenderWorkflow(tl, o)
	if err != nil || strings.Contains(out, "10.244.4.7") || !strings.Contains(out, "- 10.244.4.0/24") {
		t.Errorf("CIDR was not canonicalised (err %v)", err)
	}
}

func TestPartition(t *testing.T) {
	o := testOptions()
	name, out, err := Partition(o, "w2", 7, 12300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if name != "run-42-part-w2-0007" {
		t.Errorf("name %q", name)
	}
	want := `apiVersion: chaos-mesh.org/v1alpha1
kind: NetworkChaos
metadata:
  name: 'run-42-part-w2-0007'
  namespace: 'edge-far'
  labels:
    harshedge.io/run: 'run-42'
spec:
  duration: 13s
  action: partition
  mode: all
  direction: both
  selector:
    namespaces:
      - 'edge-far'
    labelSelectors:
      harshedge.io/role: far
  externalTargets:
    - 10.244.3.0/24
`
	if !strings.HasSuffix(out, want) {
		t.Errorf("got\n%s\nwant it to end with\n%s", out, want)
	}
	if strings.Contains(out, "\t") || strings.Contains(out, "deadline") {
		t.Errorf("unexpected content in\n%s", out)
	}

	// Sub-second durations are rounded up to one second; zero means no
	// duration at all (held until deleted).
	_, out, _ = Partition(o, "w1", 1, 300*time.Millisecond)
	if !strings.Contains(out, "  duration: 1s\n") {
		t.Errorf("sub-second outage was not rounded up to 1s:\n%s", out)
	}
	_, out, _ = Partition(o, "w1", 1, 0)
	if strings.Contains(out, "duration") {
		t.Errorf("zero duration must not render a duration:\n%s", out)
	}

	for _, bad := range []func() (string, string, error){
		func() (string, string, error) { return Partition(o, "w3", 1, time.Second) },
		func() (string, string, error) { return Partition(o, "w1", -1, time.Second) },
		func() (string, string, error) { return Partition(o, "w1", 1, -time.Second) },
		func() (string, string, error) {
			return Partition(Options{Name: "x", FarNamespace: "f", SiteNamespace: "f"}, "w1", 1, 0)
		},
	} {
		if _, out, err := bad(); err == nil {
			t.Errorf("want an error, got\n%s", out)
		}
	}
}

func TestLinkQuality(t *testing.T) {
	o := testOptions()
	q := profile.LinkQuality{DelayMs: 600, JitterMs: 80, LossPct: 1, BandwidthKbps: 2000}
	name, out, err := LinkQuality(o, "w1", q, 0)
	if err != nil {
		t.Fatal(err)
	}
	if name != "run-42-lq-w1" {
		t.Errorf("name %q", name)
	}
	want := `spec:
  action: netem
  mode: all
  direction: to
  selector:
    namespaces:
      - 'edge-far'
    labelSelectors:
      harshedge.io/role: far
  externalTargets:
    - 10.244.4.0/24
  delay:
    latency: 600ms
    jitter: 80ms
    correlation: '0'
  loss:
    loss: '1'
    correlation: '0'
  rate:
    rate: 2000kbit
`
	if !strings.HasSuffix(out, want) || !strings.Contains(out, "  name: 'run-42-lq-w1'\n  namespace: 'edge-far'\n") {
		t.Errorf("got\n%s\nwant it to end with\n%s", out, want)
	}
	if strings.Count(out, "kind: NetworkChaos") != 1 || strings.Contains(out, "bandwidth") {
		t.Errorf("link quality must be one netem object:\n%s", out)
	}

	_, out, _ = LinkQuality(o, "w1", profile.LinkQuality{BandwidthKbps: 64}, 90*time.Second)
	if !strings.Contains(out, "  duration: 90s\n") || strings.Contains(out, "delay") || strings.Contains(out, "loss") {
		t.Errorf("rate-only object is wrong:\n%s", out)
	}

	if _, _, err := LinkQuality(o, "w1", profile.LinkQuality{EffectiveKbps: 5}, 0); err == nil {
		t.Error("want an error when nothing is shaped")
	}
	if _, _, err := LinkQuality(o, "nope", q, 0); err == nil {
		t.Error("want an error for a node with no CIDR")
	}
}

func TestObjectNames(t *testing.T) {
	long := strings.Repeat("n", 70)
	o := Options{Name: strings.Repeat("r", 40), SiteNamespace: "s", FarNamespace: "f", NodeCIDRs: map[string]string{
		"a.b": "10.0.1.0/24", "a-b": "10.0.2.0/24", long + "1": "10.0.3.0/24", long + "2": "10.0.4.0/24", "w1": "10.0.5.0/24",
	}}
	seen := map[string]string{}
	add := func(what, name string) {
		t.Helper()
		if !dnsLabel.MatchString(name) || len(name) > 63 {
			t.Errorf("%s: name %q is not a DNS label of at most 63 characters", what, name)
		}
		if prev, dup := seen[name]; dup {
			t.Errorf("%s and %s share the name %q", what, prev, name)
		}
		seen[name] = what
		if !strings.HasPrefix(name, o.Name+"-") {
			t.Errorf("%s: name %q does not start with the run id", what, name)
		}
	}
	for node := range o.NodeCIDRs {
		for seq := 0; seq < 3; seq++ {
			name, _, err := Partition(o, node, seq, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			add(fmt.Sprintf("partition %d on %s", seq, node), name)
		}
		name, _, err := LinkQuality(o, node, profile.LinkQuality{DelayMs: 1}, 0)
		if err != nil {
			t.Fatal(err)
		}
		add("link quality on "+node, name)
	}
	// A different run id gives different names for the same node.
	o2 := o
	o2.Name = "other"
	a, _, _ := Partition(o, "w1", 1, 0)
	b, _, _ := Partition(o2, "w1", 1, 0)
	if a == b {
		t.Error("run id is not part of the name")
	}
}

func TestRenderIsRetired(t *testing.T) {
	// The old entry point has no far namespace or CIDRs, so it must refuse
	// rather than emit a partition with no target.
	out, err := Render(testTimeline(), "orbit-run", "harshedge-demo")
	if err == nil || out != "" || !strings.Contains(err.Error(), "RenderWorkflow") {
		t.Errorf("got %q, %v", out, err)
	}
}

// Two site nodes on the same pod CIDR would share one netem and one
// partition on the far pods. The error names both nodes.
func TestOverlappingCIDRsNameBothNodes(t *testing.T) {
	o := testOptions()
	o.NodeCIDRs["w2"] = "10.244.4.128/25"
	_, err := RenderWorkflow(testTimeline(), o)
	if err == nil || !strings.Contains(err.Error(), `"w1"`) || !strings.Contains(err.Error(), `"w2"`) || !strings.Contains(err.Error(), "overlapping") {
		t.Errorf("got %v", err)
	}
	if err := testOptions().CheckNodes([]string{"w1", "w2", "w1"}); err != nil {
		t.Errorf("distinct CIDRs (and a node listed twice): %v", err)
	}
}

// A run id or namespace that is a valid DNS label can still read as a
// number, a bool or null in YAML. Every place one is written is quoted, so
// the API server gets a string.
func TestNamesThatYAMLWouldNotReadAsStrings(t *testing.T) {
	unquoted := regexp.MustCompile(`(?m)^\s*(- |[a-z./]+: )(123|1e3|true|null|20261203)$`)
	for _, name := range []string{"123", "1e3", "true", "null", "20261203"} {
		o := testOptions()
		o.Name, o.FarNamespace = name, name
		_, part, err := Partition(o, "w1", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, lq, err := LinkQuality(o, "w1", testTimeline().LinkUp, 0)
		if err != nil {
			t.Fatal(err)
		}
		wf, err := RenderWorkflow(testTimeline(), o)
		if err != nil {
			t.Fatal(err)
		}
		for what, m := range map[string]string{"partition": part, "link quality": lq, "workflow": wf} {
			if bad := unquoted.FindString(m); bad != "" {
				t.Errorf("%s with name %q: unquoted value in %q", what, name, strings.TrimSpace(bad))
			}
		}
		for _, want := range []string{"    harshedge.io/run: '" + name + "'\n", "  namespace: '" + name + "'\n", "    - '" + name + "'\n"} {
			if !strings.Contains(part, want) {
				t.Errorf("partition with name %q lacks %q:\n%s", name, want, part)
			}
		}
		if !strings.Contains(wf, "metadata:\n  name: '"+name+"'\n  namespace: '"+name+"'\n") {
			t.Errorf("workflow with name %q: metadata not quoted", name)
		}
	}
}
