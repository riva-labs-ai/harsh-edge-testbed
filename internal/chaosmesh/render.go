// Package chaosmesh renders the link part of a timeline as Chaos Mesh
// manifests. Field names follow Chaos Mesh 2.8; the output was applied on kind
// (Kubernetes v1.37) with Chaos Mesh 2.8.9.
//
// What "link" means here: reachability between a site (the workload pods on
// one node) and the far side (collector, model file server). Site-local
// traffic, DNS and kubelet probes are never touched.
//
// Every fault is enforced in the far-side pods and matches the site by its
// node's pod CIDR (externalTargets). The far pods are never restarted by the
// harness, so the fault still holds after a site pod is recreated or its node
// is power-cut. Consequences of that form:
//
//   - Both namespaces must carry the annotation chaos-mesh.org/inject=enabled
//     when Chaos Mesh runs with enableFilterNamespace. Without it the objects
//     are accepted and do nothing.
//   - Far pods carry the label harshedge.io/role=far and must not run on a
//     site node: a far pod inside a site CIDR is cut off too.
//   - The node that hosts the far pods needs a chaos-daemon. The stock chart
//     does not schedule one on a tainted control-plane node.
//   - Link quality is shaped on far-pod egress only (Chaos Mesh shapes egress,
//     and there is no site-side object). Delay, loss and rate apply to
//     far-to-site packets: a download is rate limited, an upload is not, and
//     the round trip grows by one delay_ms, not two.
//   - All sites share the far pods, and Chaos Mesh re-applies a far pod's
//     whole rule set when any object on it starts or ends. A site whose link
//     is up was seen to lose a single packet at some of those moments.
//   - A connection the far side opens to a site Service ClusterIP is not cut.
//     Connections across the link must be site-initiated, or far-to-site by
//     pod IP or headless name.
//
// Two outputs are offered. RenderWorkflow gives one Workflow for the whole
// run; its timing has one-second resolution and depends on the controller.
// Partition and LinkQuality give standalone NetworkChaos objects that a
// client-side runner applies and deletes itself at exact times.
package chaosmesh

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/profile"
)

const (
	// InjectAnnotation must be set to InjectEnabled on the site and the far
	// namespace.
	InjectAnnotation = "chaos-mesh.org/inject"
	InjectEnabled    = "enabled"
	// FarRoleLabel and FarRoleValue select the far-side pods.
	FarRoleLabel = "harshedge.io/role"
	FarRoleValue = "far"
	// DefaultDeadlineSlackS is added to the entry deadline of a Workflow so a
	// late start does not cut the last outage short.
	DefaultDeadlineSlackS = 60
	// MinOutageS is the shortest outage rendered. Chaos Mesh works in whole
	// seconds and did not inject outages under about 0.7s.
	MinOutageS = 1
)

const maxNameLen = 63

var (
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	nodeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
)

// Options says where the manifests go and which pods they act on.
type Options struct {
	// Name is the Workflow name and the run id that prefixes every standalone
	// object. Use a new one per run: Chaos Mesh keeps events and workflow
	// nodes of earlier runs under the same name. At most 40 characters.
	Name string
	// SiteNamespace holds the workload pods. No object is created in it and
	// no selector names it (the site is matched by CIDR); it is validated and
	// written to the header so the prerequisites are in one place.
	SiteNamespace string
	// FarNamespace holds the far-side pods and every object rendered here.
	FarNamespace string
	// NodeCIDRs maps a site node to its pod CIDR
	// (kubectl get node <n> -o jsonpath={.spec.podCIDR}).
	NodeCIDRs map[string]string
	// DeadlineSlackS is the slack on the Workflow entry deadline. Zero means
	// DefaultDeadlineSlackS.
	DeadlineSlackS int
}

// Outage is one link outage on whole-second boundaries, in seconds from the
// start of the run.
type Outage struct {
	Node   string `json:"node"`
	StartS int    `json:"start_s"`
	EndS   int    `json:"end_s"`
}

// Outages returns the link_down events of the timeline as they are rendered:
// per node, sorted, on whole-second boundaries rounded from the absolute start
// and end (so rounding does not accumulate), at least MinOutageS long, and
// merged when they touch or overlap after rounding. Nodes come in timeline
// order. A runner can compare this list with what was applied.
func Outages(tl *compiler.Timeline) []Outage {
	byNode := map[string][]Outage{}
	for _, e := range tl.Events {
		if e.Kind != compiler.LinkDown {
			continue
		}
		a := int(math.Round(e.T))
		b := int(math.Round(e.T + e.Dur))
		if a < 0 {
			a = 0
		}
		if b < a+MinOutageS {
			b = a + MinOutageS
		}
		byNode[e.Node] = append(byNode[e.Node], Outage{Node: e.Node, StartS: a, EndS: b})
	}
	var out []Outage
	for _, n := range nodeOrder(tl, byNode) {
		list := byNode[n]
		sort.SliceStable(list, func(i, j int) bool { return list[i].StartS < list[j].StartS })
		first := len(out)
		for _, o := range list {
			if last := len(out) - 1; last >= first && o.StartS <= out[last].EndS {
				if o.EndS > out[last].EndS {
					out[last].EndS = o.EndS
				}
				continue
			}
			out = append(out, o)
		}
	}
	return out
}

// nodeOrder lists the timeline's nodes, then any node that only appears in an
// event, sorted.
func nodeOrder(tl *compiler.Timeline, byNode map[string][]Outage) []string {
	order := append([]string(nil), tl.Nodes...)
	seen := map[string]bool{}
	for _, n := range order {
		seen[n] = true
	}
	var extra []string
	for n := range byNode {
		if !seen[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	return append(order, extra...)
}

// RenderWorkflow returns one Workflow, created in the far namespace, that
// plays every link_down event of the timeline and holds the link quality of
// tl.LinkUp for the run.
//
// Layout: the entry is a Parallel over, for each site node, one Serial chain
// (Suspend gap, partition, Suspend gap, ...) and, when the profile shapes the
// link, one netem NetworkChaos held for the run. The number of parallel
// branches is therefore at most twice the node count, whatever the number of
// outages. Power, heat and corruption events are not rendered.
//
// The Workflow ends when the link-quality objects and the chains end, at
// about the run duration; the slack on the entry deadline only matters when
// the controller starts late.
func RenderWorkflow(tl *compiler.Timeline, o Options) (string, error) {
	if err := o.check(); err != nil {
		return "", err
	}
	outages := Outages(tl)
	nodes := nodeOrder(tl, groupByNode(outages))
	if err := o.CheckNodes(nodes); err != nil {
		return "", err
	}
	runS := int(math.Ceil(tl.RunDurationS))
	for _, x := range outages {
		if x.EndS > runS {
			runS = x.EndS
		}
	}
	if runS < 1 {
		return "", errors.New("the timeline has no run duration")
	}
	shaped := qualityBlocks(tl.LinkUp, "        ") != ""
	if len(outages) == 0 && !shaped {
		return "", errors.New("the timeline has no link_down events and no link quality to render")
	}
	slack := o.DeadlineSlackS
	if slack <= 0 {
		slack = DefaultDeadlineSlackS
	}

	var children, templates, legend []string
	byNode := groupByNode(outages)
	for i, n := range nodes {
		cidr, _ := o.cidr(n)
		prefix := fmt.Sprintf("node-%02d", i+1)
		legend = append(legend, fmt.Sprintf("#   %s = %s (%s), %d outages", prefix, n, cidr, len(byNode[n])))
		if shaped {
			name := prefix + "-link-quality"
			children = append(children, name)
			templates = append(templates, fmt.Sprintf(`    - name: %s
      templateType: NetworkChaos
      deadline: %ds
      networkChaos:
%s`, name, runS, o.qualitySpec(tl.LinkUp, cidr, "        ")))
		}
		if len(byNode[n]) == 0 {
			continue
		}
		var steps []string
		at := 0
		for j, x := range byNode[n] {
			if x.StartS > at {
				name := fmt.Sprintf("%s-wait-%03d", prefix, j+1)
				steps = append(steps, name)
				templates = append(templates, fmt.Sprintf(`    - name: %s
      templateType: Suspend
      deadline: %ds`, name, x.StartS-at))
			}
			name := fmt.Sprintf("%s-outage-%03d", prefix, j+1)
			steps = append(steps, name)
			templates = append(templates, fmt.Sprintf(`    # %s link down %ds to %ds
    - name: %s
      templateType: NetworkChaos
      deadline: %ds
      networkChaos:
%s`, n, x.StartS, x.EndS, name, x.EndS-x.StartS, o.partitionSpec(cidr, "        ")))
			at = x.EndS
		}
		chain := prefix + "-outages"
		children = append(children, chain)
		templates = append(templates, fmt.Sprintf(`    - name: %s
      templateType: Serial
      deadline: %ds
      children:
        - %s`, chain, runS+slack, strings.Join(steps, "\n        - ")))
	}

	return fmt.Sprintf(`# Generated by harshedge from profile %q, seed %d.
# Link outages and link quality between site namespace %q and far namespace
# %q, enforced in the far-side pods (label %s=%s).
# Before applying:
#   - both namespaces need the annotation %s=%s
#   - the far pods must not run on a site node, and their node needs a
#     chaos-daemon
# Times have one-second resolution; score against what was applied, not this
# plan.
%s
apiVersion: chaos-mesh.org/v1alpha1
kind: Workflow
metadata:
  name: '%s'
  namespace: '%s'
spec:
  entry: run
  templates:
    - name: run
      templateType: Parallel
      deadline: %ds
      children:
        - %s
%s
`, tl.Profile, tl.Seed, o.SiteNamespace, o.FarNamespace, FarRoleLabel, FarRoleValue,
		InjectAnnotation, InjectEnabled, strings.Join(legend, "\n"),
		o.Name, o.FarNamespace, runS+slack,
		strings.Join(children, "\n        - "), strings.Join(templates, "\n")), nil
}

func groupByNode(outages []Outage) map[string][]Outage {
	m := map[string][]Outage{}
	for _, x := range outages {
		m[x.Node] = append(m[x.Node], x)
	}
	return m
}

// Partition returns a standalone NetworkChaos that cuts the link between the
// far pods and one site node, and the object's name. seq numbers the outage
// within the run and makes the name unique. A duration above zero is rounded
// up to whole seconds (at least MinOutageS) and makes Chaos Mesh recover the
// link by itself; with zero the cut holds until the object is deleted. A
// runner that deletes at exact times should still pass a duration a little
// longer than planned, as a safety net in case it dies.
func Partition(o Options, node string, seq int, duration time.Duration) (name, manifest string, err error) {
	if err := o.check(); err != nil {
		return "", "", err
	}
	cidr, err := o.cidr(node)
	if err != nil {
		return "", "", err
	}
	if seq < 0 {
		return "", "", fmt.Errorf("outage number %d is negative", seq)
	}
	if duration < 0 {
		return "", "", fmt.Errorf("duration %s is negative", duration)
	}
	name = objectName(o.Name, "part", node, fmt.Sprintf("-%04d", seq))
	return name, o.standalone(name, node, cidr, duration, o.partitionSpec(cidr, "  ")), nil
}

// LinkQuality returns a standalone NetworkChaos that shapes the far pods'
// traffic towards one site node with the delay, jitter, loss and rate of q in
// a single netem qdisc, and the object's name. One object per site node:
// objects for different CIDRs on the same far pod do not interfere, while two
// objects for the same CIDR do (only one takes effect). The duration works as
// in Partition; zero holds until the object is deleted. It is an error when q
// shapes nothing.
func LinkQuality(o Options, node string, q profile.LinkQuality, duration time.Duration) (name, manifest string, err error) {
	if err := o.check(); err != nil {
		return "", "", err
	}
	cidr, err := o.cidr(node)
	if err != nil {
		return "", "", err
	}
	if duration < 0 {
		return "", "", fmt.Errorf("duration %s is negative", duration)
	}
	if qualityBlocks(q, "  ") == "" {
		return "", "", errors.New("the link quality has no delay, loss or bandwidth to apply")
	}
	name = objectName(o.Name, "lq", node, "")
	return name, o.standalone(name, node, cidr, duration, o.qualitySpec(q, cidr, "  ")), nil
}

// standalone wraps a spec body in a NetworkChaos object. Names, namespaces
// and label values are quoted: a DNS label such as 20261203, 1e3, true or
// null is a valid run id or namespace, and unquoted YAML reads it as a number,
// a bool or nothing, which the API server rejects for a string field.
func (o Options) standalone(name, node, cidr string, duration time.Duration, spec string) string {
	dur := ""
	if duration > 0 {
		s := int(math.Ceil(duration.Seconds()))
		if s < MinOutageS {
			s = MinOutageS
		}
		dur = fmt.Sprintf("  duration: %ds\n", s)
	}
	return fmt.Sprintf(`# Site node %s (%s). Namespace %s needs the annotation %s=%s.
apiVersion: chaos-mesh.org/v1alpha1
kind: NetworkChaos
metadata:
  name: '%s'
  namespace: '%s'
  labels:
    harshedge.io/run: '%s'
spec:
%s%s
`, node, cidr, o.FarNamespace, InjectAnnotation, InjectEnabled, name, o.FarNamespace, o.Name, dur, spec)
}

// partitionSpec is the body of a far-side partition against one site CIDR.
// It never renders a partition without externalTargets: that form unplugs the
// pod (site-local traffic, DNS and kubelet probes included).
func (o Options) partitionSpec(cidr, indent string) string {
	return indentLines(indent, fmt.Sprintf(`action: partition
mode: all
direction: both
%s`, o.selector(cidr)))
}

// qualitySpec is the body of the single netem object for one site CIDR.
func (o Options) qualitySpec(q profile.LinkQuality, cidr, indent string) string {
	return indentLines(indent, fmt.Sprintf(`action: netem
mode: all
direction: to
%s
%s`, o.selector(cidr), qualityBlocks(q, "")))
}

func (o Options) selector(cidr string) string {
	return fmt.Sprintf(`selector:
  namespaces:
    - '%s'
  labelSelectors:
    %s: %s
externalTargets:
  - %s`, o.FarNamespace, FarRoleLabel, FarRoleValue, cidr)
}

// qualityBlocks renders the delay, loss and rate blocks, leaving out a block
// whose value is 0. The rate goes in netem's own rate field in kbit (tc reads
// "kbps" as kilobytes per second), never in a bandwidth block: Chaos Mesh
// ignores bandwidth next to netem without an error. It returns "" when
// nothing is shaped.
func qualityBlocks(q profile.LinkQuality, indent string) string {
	var b []string
	if q.DelayMs > 0 || q.JitterMs > 0 {
		b = append(b, fmt.Sprintf("delay:\n  latency: %s\n  jitter: %s\n  correlation: '0'", millis(q.DelayMs), millis(q.JitterMs)))
	}
	if q.LossPct > 0 {
		b = append(b, fmt.Sprintf("loss:\n  loss: '%s'\n  correlation: '0'", trimFloat(q.LossPct)))
	}
	if q.BandwidthKbps > 0 {
		kbit := int(math.Round(q.BandwidthKbps))
		if kbit < 1 {
			kbit = 1
		}
		b = append(b, fmt.Sprintf("rate:\n  rate: %dkbit", kbit))
	}
	if len(b) == 0 {
		return ""
	}
	return indentLines(indent, strings.Join(b, "\n"))
}

// millis formats a delay for netem, in whole microseconds when it is not a
// whole number of milliseconds.
func millis(ms float64) string {
	if ms <= 0 {
		return "0ms"
	}
	us := int(math.Round(ms * 1000))
	if us < 1 {
		us = 1
	}
	if us%1000 == 0 {
		return fmt.Sprintf("%dms", us/1000)
	}
	return fmt.Sprintf("%dus", us)
}

func trimFloat(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", v), "0"), ".")
}

func indentLines(indent, s string) string {
	if indent == "" {
		return s
	}
	return indent + strings.ReplaceAll(s, "\n", "\n"+indent)
}

// check validates the names.
func (o Options) check() error {
	if !dnsLabel.MatchString(o.Name) || len(o.Name) > 40 {
		return fmt.Errorf("name %q must be a lower-case DNS label of at most 40 characters", o.Name)
	}
	for _, ns := range []string{o.SiteNamespace, o.FarNamespace} {
		if !dnsLabel.MatchString(ns) || len(ns) > maxNameLen {
			return fmt.Errorf("namespace %q must be a lower-case DNS label", ns)
		}
	}
	if o.SiteNamespace == o.FarNamespace {
		return errors.New("the site and far namespaces must differ")
	}
	return nil
}

// CheckNodes checks that every given site node has a usable pod CIDR and that
// no two of them share or overlap one. Link faults match a site by its CIDR
// on the far pods: two nodes with the same CIDR would get two netem objects
// of which only one takes effect, and an outage of either would cut both,
// while every object still reports AllInjected.
func (o Options) CheckNodes(nodes []string) error {
	prefixes := make([]netip.Prefix, len(nodes))
	for i, n := range nodes {
		c, err := o.cidr(n)
		if err != nil {
			return err
		}
		prefixes[i] = netip.MustParsePrefix(c)
		for j := 0; j < i; j++ {
			if nodes[j] != n && prefixes[j].Overlaps(prefixes[i]) {
				return fmt.Errorf("nodes %q and %q have overlapping pod CIDRs (%s and %s): a link fault for one would also hit the other", nodes[j], n, prefixes[j], prefixes[i])
			}
		}
	}
	return nil
}

// cidr returns the pod CIDR of a site node in canonical form.
func (o Options) cidr(node string) (string, error) {
	if !nodeName.MatchString(node) {
		return "", fmt.Errorf("node name %q is not a valid Kubernetes node name", node)
	}
	raw, ok := o.NodeCIDRs[node]
	if !ok || raw == "" {
		return "", fmt.Errorf("node %q has no pod CIDR: without it the link fault cannot be aimed at the site", node)
	}
	p, err := netip.ParsePrefix(raw)
	if err != nil {
		return "", fmt.Errorf("node %q: pod CIDR %q: %v", node, raw, err)
	}
	if p.Bits() == 0 {
		return "", fmt.Errorf("node %q: pod CIDR %q matches every address", node, raw)
	}
	return p.Masked().String(), nil
}

// objectName builds "<run>-<kind>-<node><suffix>" as a DNS label. A node name
// that does not fit, or that had dots replaced, gets a short hash of the real
// name so two nodes never share an object name.
func objectName(run, kind, node, suffix string) string {
	slug := strings.ReplaceAll(node, ".", "-")
	head := run + "-" + kind + "-"
	room := maxNameLen - len(head) - len(suffix)
	if slug != node || len(slug) > room {
		h := fnv.New32a()
		h.Write([]byte(node))
		tag := fmt.Sprintf("-%08x", h.Sum32())
		if keep := room - len(tag); len(slug) > keep {
			slug = strings.TrimRight(slug[:keep], "-")
		}
		slug += tag
	}
	return head + slug + suffix
}

// Render is the old entry point, kept so existing callers compile. It cannot
// produce a correct manifest: it is given neither the far namespace nor the
// site pod CIDRs, and the partition it used to emit (no target) also cut
// site-local traffic, DNS and kubelet probes, which restarted the workload.
// It always returns an error that points at RenderWorkflow.
func Render(tl *compiler.Timeline, name, namespace string) (string, error) {
	return "", fmt.Errorf("a Chaos Mesh Workflow for %q in namespace %q needs the far namespace and each site node's pod CIDR: use chaosmesh.RenderWorkflow", name, namespace)
}
