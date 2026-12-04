package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/rivabridge"
)

// cmdRivaBridge forwards the spans Riva has stored to the collector as
// records. It runs next to an agent and its Riva, usually as a container in
// the same pod.
func cmdRivaBridge(args []string) error {
	fs := flag.NewFlagSet("riva-bridge", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: harshedge riva-bridge [flags]

Reads the OTLP spans an agent pushed to Riva (GET /api/events) and posts one
record per span to the collector, so an agent that only emits traces can be
scored. A span must carry the attributes harshedge.run, harshedge.item and
harshedge.action (harshedge.node and harshedge.error are optional); the
record's output_hash is the hash of harshedge.action. Delivery is at least
once: the cursor is stored after the collector accepted a batch.

`)
		fs.PrintDefaults()
	}
	riva := fs.String("riva", "http://127.0.0.1:8585", "base URL of Riva's web server")
	coll := fs.String("collector", "http://127.0.0.1:8080", "base URL of the collector")
	run := fs.String("run", "", "run id: only spans with this harshedge.run are forwarded (required)")
	state := fs.String("state", "", "file that keeps the cursor across restarts (default: in memory)")
	interval := fs.Duration("interval", 2*time.Second, "how often Riva is polled")
	hours := fs.Float64("hours", 24, "how far back Riva is asked for events; must cover the run")
	once := fs.Bool("once", false, "forward what is there and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := rivabridge.New(rivabridge.Config{
		RivaURL: *riva, CollectorURL: *coll, Run: *run, StatePath: *state, Hours: *hours,
		Logf: func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) },
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *once {
		n, err := b.Step(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "riva-bridge: sent %d records, cursor %d\n", n, b.Cursor())
		return nil
	}
	fmt.Fprintf(os.Stderr, "riva-bridge: %s -> %s, run %s, cursor %d\n", *riva, *coll, *run, b.Cursor())
	b.Run(ctx, *interval)
	return nil
}
