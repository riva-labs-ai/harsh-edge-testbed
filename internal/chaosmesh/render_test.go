package chaosmesh

import (
	"strings"
	"testing"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/compiler"
)

func TestRender(t *testing.T) {
	tl := &compiler.Timeline{Profile: "orbit-leo", Seed: 42, RunDurationS: 720, Nodes: []string{"kind-worker", "kind-worker2"}, Events: []compiler.Event{
		{T: 0, Dur: 31.2, Node: "kind-worker", Kind: compiler.LinkDown},
		{T: 79, Dur: 500, Node: "kind-worker2", Kind: compiler.LinkDown},
		{T: 100, Dur: 0, Node: "kind-worker", Kind: compiler.BitFlip},
		{T: 200, Dur: 50, Node: "kind-worker", Kind: compiler.PowerLow},
	}}
	out, err := Render(tl, "orbit-run", "harshedge-demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"kind: Workflow", "entry: all-outages", "templateType: Parallel", "deadline: 721s",
		"- outage-001\n", "- outage-002\n",
		"name: outage-001\n      templateType: Serial\n      children:\n        - outage-001-partition",
		"name: outage-002-wait\n      templateType: Suspend\n      deadline: 79s",
		"children:\n        - outage-002-wait\n        - outage-002-partition",
		"deadline: 31s\n      networkChaos:\n        action: partition",
		"nodes:\n            - kind-worker2",
		"namespaces:\n            - harshedge-demo",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("manifest is missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "outage-003") || strings.Contains(out, "outage-001-wait") {
		t.Errorf("unexpected template in\n%s", out)
	}
	if strings.Contains(out, "\t") {
		t.Error("manifest contains tabs")
	}
}

func TestRenderErrors(t *testing.T) {
	tl := &compiler.Timeline{Nodes: []string{"n1"}, RunDurationS: 10}
	if _, err := Render(tl, "ok", "ns"); err == nil {
		t.Error("want error when there are no outages")
	}
	if _, err := Render(tl, "Bad_Name", "ns"); err == nil {
		t.Error("want error for a bad name")
	}
}
