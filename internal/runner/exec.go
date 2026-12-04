// Package runner plays a compiled fault timeline against a Kubernetes cluster
// from the command line. It is the controller of harshedge 0.2: there is no
// in-cluster component. It shells out to kubectl and docker, schedules every
// fault from its own clock and writes down what it really applied and when.
//
// How each fault is applied:
//
//   - Link quality while up: one NetworkChaos (netem with delay, loss and
//     rate) per site node, enforced on the far-side pods and matched to the
//     site by the node's pod CIDR. Held for the whole run.
//   - link_down: one NetworkChaos partition per outage, same selector, created
//     at the start of the outage and deleted at its end.
//   - power_cut, reboot: docker kill of the kind node container, wait, docker
//     start. This works on kind only.
//   - power_low and the heat throttle: in-place resize of the pod's CPU limit
//     through the pods/resize subresource. Percent means percent of the limit
//     the manifest declares.
//   - model_published: the publish command of the workload under test.
//   - model_file_flip: one bit of the model file flipped on the node.
//   - The at-risk fault of a model download is triggered from the download
//     progress the workload reports, not from the planned time.
//
// Killing a kind node container stops every process on the node at once, but
// data already handed to write() is never lost, because the kernel is shared.
// A missing fsync cannot be detected this way.
package runner

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Exec runs external commands. The runner uses nothing else to reach the
// cluster, so a test can replace it.
type Exec interface {
	// Run starts name with args, feeds it stdin and returns its standard
	// output. A failed command returns an error that includes its standard
	// error text.
	Run(ctx context.Context, stdin string, name string, args ...string) (string, error)
}

// Clock is the runner's source of time.
type Clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx is done.
	Sleep(ctx context.Context, d time.Duration)
}

// OSExec runs real commands. Timeout bounds each command; zero means 30s.
type OSExec struct{ Timeout time.Duration }

// Run implements Exec.
func (e OSExec) Run(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	timeout := e.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	if d, ok := ctx.Value(timeoutKey{}).(time.Duration); ok {
		timeout = d
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	ownGroup(cmd)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		if ctx.Err() == context.DeadlineExceeded {
			msg = fmt.Sprintf("timed out after %s: %s", timeout, msg)
		}
		return out.String(), fmt.Errorf("%s %s: %v: %s", name, strings.Join(shorten(args), " "), err, msg)
	}
	return out.String(), nil
}

type timeoutKey struct{}

// withTimeout asks OSExec for a longer or shorter limit on one command.
func withTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, timeoutKey{}, d)
}

// shorten keeps an error message readable when an argument is a script.
func shorten(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if len(a) > 80 {
			a = a[:77] + "..."
		}
		out[i] = a
	}
	return out
}

// SystemClock is the real clock.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now() }

// Sleep implements Clock.
func (SystemClock) Sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
