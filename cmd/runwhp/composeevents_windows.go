//go:build windows && compose

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/types/events"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/dockerapi"
)

const composeEventsUsage = `Usage: runwhp compose events [--json] [--since TIME] [--until TIME] [SERVICE...]

Print what happens to the project's containers as it happens: create,
start, die, pause, unpause, rename, health_status and destroy, as Docker
Compose prints Docker's events.

      --json         print an object a line
      --since TIME   first print what the containers' states show happened
                     since TIME: a date, Unix seconds, or a duration back
      --until TIME   stop at TIME
`

// eventsPoll is how often compose events looks at the store: often enough
// that an event shows within 300 ms, and no more, as each look reads every
// container and tries the running ones' locks. A change undone within a
// look, a pause and its unpause, is missed.
const eventsPoll = 200 * time.Millisecond

func (c *composeCtx) cmdEvents(args []string) int {
	fs := composeFlags("events", composeEventsUsage)
	asJSON := fs.Bool("json", false, "")
	sinceArg := fs.String("since", "", "")
	untilArg := fs.String("until", "", "")
	services, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	now := time.Now()
	since, err := parseLogTime(*sinceArg, now)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	until, err := parseLogTime(*untilArg, now)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, false); err != nil {
		errorf("%v", err)
		return 1
	}
	// Without --since, what the store shows now has happened already;
	// with it, an empty start replays each container's create, start and
	// die at the times its state gives them.
	var prev map[string]dockerapi.ContainerSnap
	if since.IsZero() {
		if prev, err = c.eventSnaps(nil); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	for {
		cur, err := c.eventSnaps(prev)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		now := time.Now()
		for _, m := range composeEvents(dockerapi.ContainerEvents(prev, cur, now), services) {
			t := time.Unix(0, m.TimeNano)
			if !since.IsZero() && t.Before(since) || !until.IsZero() && t.After(until) {
				continue
			}
			writeComposeEvent(c.stdout, m, *asJSON)
		}
		prev = cur
		if !until.IsZero() && !now.Before(until) {
			return 0
		}
		wait := eventsPoll
		if !until.IsZero() {
			wait = min(wait, time.Until(until))
		}
		select {
		case <-ctx.Done():
			return 130
		case <-time.After(wait):
		}
	}
}

// eventSnaps are the project's containers as the event watcher remembers
// them, having seen prev last.
func (c *composeCtx) eventSnaps(prev map[string]dockerapi.ContainerSnap) (map[string]dockerapi.ContainerSnap, error) {
	cs, err := c.projectContainers(true)
	if err != nil {
		return nil, err
	}
	cur := make(map[string]dockerapi.ContainerSnap, len(cs))
	for _, ct := range cs {
		if s, ok := watchedSnap(prev, ct); ok {
			cur[ct.ID] = s
		}
	}
	return cur, nil
}

// composeEvents keeps the events Docker Compose shows: not one-offs', and
// only the services' if any are named.
func composeEvents(ms []events.Message, services []string) []events.Message {
	var out []events.Message
	for _, m := range ms {
		a := m.Actor.Attributes
		if a[compose.LabelOneoff] == "True" {
			continue
		}
		if len(services) > 0 && !slices.Contains(services, a[compose.LabelService]) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// writeComposeEvent writes an event as Docker Compose does, without its
// com.docker.compose labels: a line and an empty one, the attributes in
// order, or an object with the service.
func writeComposeEvent(w io.Writer, m events.Message, asJSON bool) {
	attrs := map[string]string{}
	for k, v := range m.Actor.Attributes {
		if !strings.HasPrefix(k, "com.docker.compose.") {
			attrs[k] = v
		}
	}
	t := time.Unix(0, m.TimeNano)
	if asJSON {
		data, _ := json.Marshal(map[string]any{
			"time": t, "type": "container", "service": m.Actor.Attributes[compose.LabelService],
			"id": m.Actor.ID, "action": string(m.Action), "attributes": attrs,
		})
		fmt.Fprintln(w, string(data))
		return
	}
	var kv []string
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		kv = append(kv, k+"="+attrs[k])
	}
	fmt.Fprintf(w, "%s container %s %s (%s)\n\n", t.Format("2006-01-02 15:04:05.000000"), m.Action, m.Actor.ID, strings.Join(kv, ", "))
}
