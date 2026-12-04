package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/chaosmesh"
	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

// Labels and annotations the runner looks for.
const (
	// AllowLabel must be "true" on both namespaces of a run. The runner
	// refuses to act on any namespace without it.
	AllowLabel = "harshedge.io/allow"
	// ModelPathAnnotation, on a workload pod, is the model file on the node's
	// file system that a model_file_flip hits. It may be a shell glob; the
	// most recently modified match is the file. It must lie below StateRoot.
	ModelPathAnnotation = "harshedge.io/model-path"
	// ProgressPathAnnotation, on a workload pod, is a JSON file on the node's
	// file system in which the workload reports its model download: at least
	// "version" (such as "v2") and "fraction" (0 to 1, bytes received / size).
	// The at-risk fault is triggered from it. It must lie below StateRoot.
	ProgressPathAnnotation = "harshedge.io/progress-path"
	hostnameLabel          = "kubernetes.io/hostname"
	controlPlaneLabel      = "node-role.kubernetes.io/control-plane"
	// StateRoot is the directory on a node under which a workload keeps its
	// state (hostPath). The runner writes to a node's file system only below
	// it: the two annotations above must name paths inside it.
	StateRoot = "/var/lib/harshedge/"
)

// The characters a path from a pod annotation may hold. The model path may
// be a glob; neither may hold white space or anything else a shell acts on.
var (
	plainPath = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	globPath  = regexp.MustCompile(`^[A-Za-z0-9._/*?\[\]-]+$`)
)

// checkStatePath says why a path from a pod annotation must not be used on
// the node, or returns nil. The runner flips a bit in the model file as root
// on the node, so the path has to stay inside StateRoot.
func checkStatePath(p string, glob bool) error {
	ok := plainPath
	if glob {
		ok = globPath
	}
	switch {
	case !ok.MatchString(p):
		return errors.New("it holds characters other than letters, digits, . _ - / (and * ? [ ] in a model path)")
	case !strings.HasPrefix(p, StateRoot) || len(p) == len(StateRoot):
		return fmt.Errorf("it is not a path below %s", StateRoot)
	case path.Clean(p) != p:
		return errors.New("it is not a clean path (no .., no doubled or trailing slash)")
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, "-") {
			return errors.New("a part of it starts with -")
		}
	}
	return nil
}

// Container is one container of a workload pod that declares a CPU limit.
type Container struct {
	Index         int    `json:"index"`
	Name          string `json:"name"`
	BaselineMilli int    `json:"baseline_cpu_milli"` // limits.cpu in the manifest
	RequestMilli  int    `json:"request_cpu_milli"`
}

// Site is one simulated node: a cluster node and the workload pod pinned to it.
type Site struct {
	Node         string      `json:"node"`
	CIDR         string      `json:"pod_cidr"`
	Pod          string      `json:"pod"`
	Containers   []Container `json:"containers"`
	ModelPath    string      `json:"model_path,omitempty"`
	ProgressPath string      `json:"progress_path,omitempty"`
}

// FarPod is a far-side pod: link faults are enforced on it.
type FarPod struct {
	Name string `json:"name"`
	Node string `json:"node"`
}

// Env is what preflight learned about the cluster.
type Env struct {
	Sites   map[string]*Site `json:"sites"`
	FarPods []FarPod         `json:"far_pods"`
	// Lines is the preflight report, one line per check.
	Lines []string `json:"-"`
}

// needs says which mechanisms the timeline uses, so preflight checks only
// what the run depends on.
type needs struct {
	link, power, cpu, flip, risk, publish bool
	minCapPct                             float64
}

func needsOf(cfg *Config) needs {
	tl := cfg.Timeline
	n := needs{minCapPct: 100}
	for _, e := range tl.Events {
		switch e.Kind {
		case compiler.ModelPublished:
			n.publish = true
			if e.Params[compiler.ParamAtRisk] == 1 && !cfg.NoFaults {
				n.risk = true
				if e.Params[compiler.ParamAtRiskPowerCut] == 1 {
					n.power = true
				} else {
					n.link = true
				}
			}
		}
		if cfg.NoFaults {
			continue
		}
		switch e.Kind {
		case compiler.LinkDown:
			n.link = true
		case compiler.PowerCut, compiler.Reboot:
			n.power = true
		case compiler.PowerLow:
			n.cpu = true
			n.minCapPct = math.Min(n.minCapPct, e.Params[ParamBudgetPct])
		case compiler.ModelFileFlip:
			n.flip = true
		}
	}
	if !cfg.NoFaults {
		if cfg.linkShaped() {
			n.link = true
		}
		if cfg.heatOn() {
			n.cpu = true
			n.minCapPct = math.Min(n.minCapPct, tl.Heat.ThrottleCapPct)
		}
	}
	return n
}

// The parts of kubectl's JSON output that preflight reads.
type kMeta struct {
	Name        string            `json:"name"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

type kNamespace struct {
	Metadata kMeta `json:"metadata"`
}

type kNodeList struct {
	Items []struct {
		Metadata kMeta `json:"metadata"`
		Spec     struct {
			PodCIDR string `json:"podCIDR"`
		} `json:"spec"`
	} `json:"items"`
}

type kPod struct {
	Metadata kMeta `json:"metadata"`
	Spec     struct {
		NodeName     string            `json:"nodeName"`
		NodeSelector map[string]string `json:"nodeSelector"`
		Tolerations  []struct {
			Key      string `json:"key"`
			Operator string `json:"operator"`
		} `json:"tolerations"`
		Containers []struct {
			Name      string `json:"name"`
			Resources struct {
				Limits   map[string]string `json:"limits"`
				Requests map[string]string `json:"requests"`
			} `json:"resources"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase     string    `json:"phase"`
		PodIP     string    `json:"podIP"`
		StartTime time.Time `json:"startTime"`
	} `json:"status"`
}

type kPodList struct {
	Items []kPod `json:"items"`
}

// Preflight checks that the run can be played safely and returns what it
// found. It only reads; nothing on the cluster is changed. Every failed check
// is reported, not just the first, and any failure is an error: the runner
// then does nothing.
func Preflight(ctx context.Context, ex Exec, cfg *Config) (*Env, error) {
	env := &Env{Sites: map[string]*Site{}}
	var fails []string
	ok := func(format string, a ...any) { env.Lines = append(env.Lines, "ok    "+fmt.Sprintf(format, a...)) }
	warn := func(format string, a ...any) { env.Lines = append(env.Lines, "warn  "+fmt.Sprintf(format, a...)) }
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		env.Lines = append(env.Lines, "FAIL  "+msg)
		fails = append(fails, msg)
	}
	done := func() (*Env, error) {
		if len(fails) > 0 {
			return env, fmt.Errorf("preflight failed, nothing was changed:\n  - %s", strings.Join(fails, "\n  - "))
		}
		return env, nil
	}
	if err := cfg.check(); err != nil {
		fail("%v", err)
		return done()
	}
	need := needsOf(cfg)
	k := func(args ...string) (string, error) { return ex.Run(ctx, "", "kubectl", cfg.kubectl(args...)...) }

	// Tools.
	if _, err := ex.Run(ctx, "", "kubectl", "version", "--client"); err != nil {
		fail("kubectl is not usable: %v", err)
		return done()
	}
	ok("kubectl found")
	if need.power || need.flip || need.risk {
		if _, err := ex.Run(ctx, "", "docker", "version", "--format", "{{.Server.Version}}"); err != nil {
			fail("docker is not usable (needed for power cuts, reboots, model file flips and download progress on kind): %v", err)
		} else {
			ok("docker found")
		}
	}

	// Namespaces: the runner acts only where it was explicitly allowed.
	for _, ns := range []string{cfg.SiteNamespace, cfg.FarNamespace} {
		out, err := k("get", "namespace", ns, "-o", "json")
		if err != nil {
			fail("namespace %s (context %s): %v", ns, cfg.Context, err)
			continue
		}
		var n kNamespace
		if err := json.Unmarshal([]byte(out), &n); err != nil {
			fail("namespace %s: cannot read kubectl output: %v", ns, err)
			continue
		}
		if n.Metadata.Labels[AllowLabel] != "true" {
			fail("namespace %s does not carry the label %s=true: refusing to act on it", ns, AllowLabel)
		} else {
			ok("namespace %s is labelled %s=true", ns, AllowLabel)
		}
		if n.Metadata.Annotations[chaosmesh.InjectAnnotation] != chaosmesh.InjectEnabled {
			if need.link {
				fail("namespace %s lacks the annotation %s=%s: Chaos Mesh would accept link faults and apply none", ns, chaosmesh.InjectAnnotation, chaosmesh.InjectEnabled)
			} else {
				warn("namespace %s lacks the annotation %s=%s (not needed by this run)", ns, chaosmesh.InjectAnnotation, chaosmesh.InjectEnabled)
			}
		} else {
			ok("namespace %s is annotated for Chaos Mesh", ns)
		}
	}
	if len(fails) > 0 {
		return done()
	}

	// Nodes and their pod CIDRs.
	cidrs := map[string]string{}
	out, err := k("get", "nodes", "-o", "json")
	if err != nil {
		fail("cannot list nodes: %v", err)
		return done()
	}
	var nodes kNodeList
	if err := json.Unmarshal([]byte(out), &nodes); err != nil {
		fail("cannot read the node list: %v", err)
		return done()
	}
	controlPlane := map[string]bool{}
	for _, n := range nodes.Items {
		cidrs[n.Metadata.Name] = n.Spec.PodCIDR
		_, controlPlane[n.Metadata.Name] = n.Metadata.Labels[controlPlaneLabel]
	}
	isSite := map[string]bool{}
	for _, node := range cfg.Timeline.Nodes {
		isSite[node] = true
		cidr, found := cidrs[node]
		switch {
		case !found:
			fail("timeline node %q is not a node of the cluster (use -node-names with the cluster's node names)", node)
		case cidr == "" && need.link:
			fail("node %s has no pod CIDR (spec.podCIDR): link faults cannot be aimed at it", node)
		case controlPlane[node] && need.power:
			fail("node %s is a control-plane node (label %s) and the run holds power cuts or reboots: switching it off stops the API server, and with it every fault the runner applies or removes. Use worker nodes as site nodes", node, controlPlaneLabel)
		default:
			env.Sites[node] = &Site{Node: node, CIDR: cidr}
		}
	}

	// Two site nodes must not share a pod CIDR: link faults match a site by it.
	if need.link && len(fails) == 0 {
		if err := (chaosmesh.Options{Name: cfg.RunID, SiteNamespace: cfg.SiteNamespace, FarNamespace: cfg.FarNamespace, NodeCIDRs: cidrs}).CheckNodes(cfg.Timeline.Nodes); err != nil {
			fail("%v", err)
		}
	}

	// Workload pods: one per site node, pinned, with a CPU limit.
	args := []string{"-n", cfg.SiteNamespace, "get", "pods", "-o", "json"}
	if cfg.Selector != "" {
		args = append(args, "-l", cfg.Selector)
	}
	var pods kPodList
	if out, err = k(args...); err != nil {
		fail("cannot list pods in %s: %v", cfg.SiteNamespace, err)
	} else if err := json.Unmarshal([]byte(out), &pods); err != nil {
		fail("cannot read the pod list of %s: %v", cfg.SiteNamespace, err)
	}
	var podsSince time.Time // start of the oldest workload pod
	byNode := map[string][]kPod{}
	for _, p := range pods.Items {
		byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], p)
	}
	for _, node := range cfg.Timeline.Nodes {
		site := env.Sites[node]
		if site == nil {
			continue
		}
		ps := byNode[node]
		if len(ps) != 1 {
			fail("node %s: found %d workload pods in %s, need exactly one (narrow it with -selector)", node, len(ps), cfg.SiteNamespace)
			continue
		}
		p := ps[0]
		site.Pod = p.Metadata.Name
		site.ModelPath = p.Metadata.Annotations[ModelPathAnnotation]
		site.ProgressPath = p.Metadata.Annotations[ProgressPathAnnotation]
		if site.ModelPath != "" {
			if err := checkStatePath(site.ModelPath, true); err != nil {
				fail("pod %s: annotation %s=%q is refused: %v. The runner changes files on the node only below %s", p.Metadata.Name, ModelPathAnnotation, site.ModelPath, err, StateRoot)
			}
		}
		if site.ProgressPath != "" {
			if err := checkStatePath(site.ProgressPath, false); err != nil {
				fail("pod %s: annotation %s=%q is refused: %v. The runner reads files on the node only below %s", p.Metadata.Name, ProgressPathAnnotation, site.ProgressPath, err, StateRoot)
			}
		}
		if t := p.Status.StartTime; !t.IsZero() && (podsSince.IsZero() || t.Before(podsSince)) {
			podsSince = t
		}
		if p.Status.Phase != "Running" {
			fail("pod %s on %s is %s, not Running", p.Metadata.Name, node, p.Status.Phase)
		}
		if p.Spec.NodeSelector[hostnameLabel] != node {
			fail("pod %s is not pinned to %s with nodeSelector %s: after a power cut it could come back on another node", p.Metadata.Name, node, hostnameLabel)
		}
		for _, t := range p.Spec.Tolerations {
			if t.Key == "" && t.Operator == "Exists" {
				fail("pod %s tolerates every taint (operator Exists with no key): not allowed for a workload under test", p.Metadata.Name)
			}
		}
		for i, c := range p.Spec.Containers {
			lim, lerr := parseMilli(c.Resources.Limits["cpu"])
			req, _ := parseMilli(c.Resources.Requests["cpu"])
			if lerr != nil || lim <= 0 {
				fail("pod %s container %s declares no CPU limit: the power budget is a percent of that limit", p.Metadata.Name, c.Name)
				continue
			}
			if req <= 0 {
				fail("pod %s container %s declares no CPU request: a pod without one cannot be resized in place", p.Metadata.Name, c.Name)
				continue
			}
			if low := capMilli(lim, need.minCapPct); need.cpu && req > low {
				fail("pod %s container %s requests %dm CPU, above the lowest cap of this run (%dm = %g%% of %dm): lower the request", p.Metadata.Name, c.Name, req, low, need.minCapPct, lim)
			}
			site.Containers = append(site.Containers, Container{Index: i, Name: c.Name, BaselineMilli: lim, RequestMilli: req})
		}
		if need.flip && site.ModelPath == "" {
			warn("pod %s has no %s annotation: model file flips on %s will be skipped", p.Metadata.Name, ModelPathAnnotation, node)
		}
		if need.risk && site.ProgressPath == "" {
			warn("pod %s has no %s annotation: an at-risk fault on %s cannot be triggered and will be skipped", p.Metadata.Name, ProgressPathAnnotation, node)
		}
	}
	if len(fails) == 0 {
		ok("%d workload pods in %s: one per node, pinned, CPU limit and request declared", len(env.Sites), cfg.SiteNamespace)
	}

	// Far-side pods must exist and must not sit on a node that gets cut.
	var far kPodList
	if out, err = k("-n", cfg.FarNamespace, "get", "pods", "-l", chaosmesh.FarRoleLabel+"="+chaosmesh.FarRoleValue, "-o", "json"); err != nil {
		fail("cannot list far-side pods in %s: %v", cfg.FarNamespace, err)
	} else if err := json.Unmarshal([]byte(out), &far); err != nil {
		fail("cannot read the pod list of %s: %v", cfg.FarNamespace, err)
	}
	farNodes := map[string]bool{}
	for _, p := range far.Items {
		if p.Status.Phase != "Running" {
			fail("far-side pod %s is %s, not Running", p.Metadata.Name, p.Status.Phase)
			continue
		}
		if isSite[p.Spec.NodeName] {
			fail("far-side pod %s runs on site node %s: it would restart at a power cut, and its link to that node cannot be cut", p.Metadata.Name, p.Spec.NodeName)
		}
		farNodes[p.Spec.NodeName] = true
		env.FarPods = append(env.FarPods, FarPod{Name: p.Metadata.Name, Node: p.Spec.NodeName})
	}
	sort.Slice(env.FarPods, func(i, j int) bool { return env.FarPods[i].Name < env.FarPods[j].Name })
	if len(far.Items) == 0 {
		fail("no pod labelled %s=%s in %s: link faults are enforced on the far-side pods", chaosmesh.FarRoleLabel, chaosmesh.FarRoleValue, cfg.FarNamespace)
	} else if len(fails) == 0 {
		ok("%d far-side pods in %s, none on a site node", len(env.FarPods), cfg.FarNamespace)
	}

	// Chaos Mesh: a daemon on every far node, the controller off the site nodes.
	if need.link {
		var cm kPodList
		if out, err = k("-n", cfg.ChaosNamespace, "get", "pods", "-o", "json"); err != nil {
			fail("cannot list Chaos Mesh pods in %s: %v", cfg.ChaosNamespace, err)
		} else if err := json.Unmarshal([]byte(out), &cm); err != nil {
			fail("cannot read the pod list of %s: %v", cfg.ChaosNamespace, err)
		}
		daemonOn := map[string]bool{}
		controllers := 0
		for _, p := range cm.Items {
			if p.Status.Phase != "Running" {
				continue
			}
			switch p.Metadata.Labels["app.kubernetes.io/component"] {
			case "chaos-daemon":
				daemonOn[p.Spec.NodeName] = true
			case "controller-manager":
				controllers++
				if isSite[p.Spec.NodeName] && need.power {
					fail("the Chaos Mesh controller %s runs on site node %s: a power cut of that node would stop link faults from being applied or removed (see deploy/chaos-mesh-values.yaml)", p.Metadata.Name, p.Spec.NodeName)
				}
			}
		}
		if controllers == 0 {
			fail("no running Chaos Mesh controller in namespace %s", cfg.ChaosNamespace)
		}
		for node := range farNodes {
			if !daemonOn[node] {
				fail("no running chaos-daemon on far node %s: link faults there fail with \"cannot find daemonIP\" (see deploy/chaos-mesh-values.yaml)", node)
			}
		}
		if len(fails) == 0 {
			ok("Chaos Mesh controller running, chaos-daemon on every far node")
		}
	}

	// kind node containers.
	if need.power || need.flip || need.risk {
		for _, node := range cfg.Timeline.Nodes {
			out, err := ex.Run(ctx, "", "docker", "inspect", "-f", "{{.State.Running}}", node)
			if err != nil {
				fail("node %s is not a docker container on this machine (power cuts, model file flips and download progress work on kind only): %v", node, err)
			} else if strings.TrimSpace(out) != "true" {
				fail("node container %s is not running", node)
			}
		}
		if len(fails) == 0 {
			ok("%d node containers running", len(cfg.Timeline.Nodes))
		}
	}

	// Collector.
	if cfg.CollectorService != "" {
		if _, err := k("get", "--raw", cfg.collectorPath("healthz")); err != nil {
			fail("collector %s in %s is not reachable through the API server: %v", cfg.CollectorService, cfg.FarNamespace, err)
		} else {
			ok("collector %s reachable", cfg.CollectorService)
			// A run id used before would mix that run's records into this
			// one. Records older than every workload pod cannot be from the
			// pods of this run.
			out, err := k("get", "--raw", cfg.collectorPath("v1/records?run="+cfg.RunID))
			recs, perr := ParseRecords(out)
			old := 0
			for _, r := range recs {
				if !podsSince.IsZero() && r.TS.Before(podsSince) {
					old++
				}
			}
			switch {
			case err != nil || perr != nil:
				fail("the records of run %s could not be read from the collector: %v", cfg.RunID, errors.Join(err, perr))
			case old > 0:
				fail("run id %s was used before: the collector already holds %d records of it that were produced before the oldest workload pod started (%s). They would be scored as part of this run. Choose another -run-id, or restart the collector to drop its records", cfg.RunID, old, podsSince.UTC().Format(time.RFC3339))
			default:
				ok("the collector holds no records of an earlier run %s (%d from the pods now running)", cfg.RunID, len(recs))
			}
		}
	}
	return done()
}

// parseMilli reads a Kubernetes CPU quantity ("500m", "1", "0.5") as millicores.
func parseMilli(q string) (int, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, fmt.Errorf("empty CPU quantity")
	}
	if strings.HasSuffix(q, "m") {
		n, err := strconv.Atoi(strings.TrimSuffix(q, "m"))
		return n, err
	}
	f, err := strconv.ParseFloat(q, 64)
	if err != nil {
		return 0, err
	}
	return int(math.Round(f * 1000)), nil
}

// capMilli is the CPU limit for a percent of the baseline: rounded up to a
// multiple of 10m (the kernel quota has that step), never below 10m and never
// above the baseline.
func capMilli(baseline int, pct float64) int {
	v := int(math.Ceil(float64(baseline)*pct/100/10-1e-9)) * 10
	if v < 10 {
		v = 10
	}
	if v > baseline {
		v = baseline
	}
	return v
}
