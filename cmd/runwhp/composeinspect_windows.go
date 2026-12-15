//go:build windows && compose

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/docker/go-units"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerapi"
	"github.com/quasidock/runwhp/internal/volume"
)

// parseInterspersed parses args with fs, taking flags wherever they come,
// as Docker Compose's commands do, and returns the other arguments. What
// follows "--" is taken as it is.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			return append(pos, rest...), nil
		}
		pos, args = append(pos, rest[0]), rest[1:]
	}
}

// listed says whether a container shows in docker ps without -a: running,
// paused or restarting.
func listed(ct *container.Container) bool {
	switch stateWord(ct.State) {
	case "running", "paused", "restarting":
		return true
	}
	return false
}

// specified is a service's container as Docker Compose's commands pick
// one: number index, or with index 0 the first by number, one-offs last
// and only if oneoff; running, paused or restarting unless all.
func (c *composeCtx) specified(service string, index int, oneoff, all bool) (*container.Container, error) {
	cs, err := c.serviceContainers([]string{service}, oneoff)
	if err != nil {
		return nil, err
	}
	return pickSpecified(cs, service, index, all)
}

// pickSpecified is specified's choice among the service's containers cs.
func pickSpecified(cs []*container.Container, service string, index int, all bool) (*container.Container, error) {
	var found []*container.Container
	for _, ct := range cs {
		if (all || listed(ct)) && (index == 0 || numberOf(ct) == index && !isOneoff(ct)) {
			found = append(found, ct)
		}
	}
	if len(found) == 0 {
		if index > 0 {
			return nil, fmt.Errorf("service %q is not running container #%d", service, index)
		}
		return nil, fmt.Errorf("service %q is not running", service)
	}
	slices.SortStableFunc(found, func(a, b *container.Container) int {
		if oa, ob := isOneoff(a), isOneoff(b); oa != ob {
			if ob {
				return -1
			}
			return 1
		}
		return cmp.Compare(numberOf(a), numberOf(b))
	})
	return found[0], nil
}

func isOneoff(ct *container.Container) bool { return ct.Config.Labels[compose.LabelOneoff] == "True" }

func (c *composeCtx) cmdTop(args []string) int {
	fs := composeFlags("top", `Usage: runwhp compose top [SERVICE...]

List the processes of the project's running containers, one-offs too, in
one table, as ps -ef shows them.
`)
	services, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	cs, err := c.serviceContainers(services, true)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	cs = slices.DeleteFunc(cs, func(ct *container.Container) bool { return !listed(ct) })
	type summary struct {
		ct     *container.Container
		titles []string
		rows   [][]string
		err    error
	}
	out := make([]summary, len(cs))
	var wg sync.WaitGroup
	for i, ct := range cs {
		wg.Go(func() {
			out[i].ct = ct
			procs, err := containerTop(context.Background(), c.root, ct)
			if err == nil {
				out[i].titles, out[i].rows, err = dockerapi.Top(procs, "", time.Local)
			}
			out[i].err = err
		})
	}
	wg.Wait()
	var header []string
	var entries []map[string]string
	for _, s := range out {
		if s.err != nil {
			errorf("%v", s.err)
			return 1
		}
		for _, row := range s.rows {
			entry := map[string]string{"SERVICE": serviceOf(s.ct), "#": numberLabel(s.ct)}
			for i, t := range s.titles {
				if !slices.Contains(header, t) {
					header = append(header, t)
				}
				entry[t] = row[i]
			}
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return 0
	}
	// CMD last, as Docker Compose has it.
	if i := slices.Index(header, "CMD"); i >= 0 {
		header = append(slices.Delete(header, i, i+1), "CMD")
	}
	header = append([]string{"SERVICE", "#"}, header...)
	tw := tabwriter.NewWriter(c.stdout, 4, 1, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, e := range entries {
		row := make([]string, len(header))
		for i, h := range header {
			if v, ok := e[h]; ok {
				row[i] = v
			} else {
				row[i] = "-"
			}
		}
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	tw.Flush()
	return 0
}

// numberLabel is a container's number as its label has it: empty for a
// one-off.
func numberLabel(ct *container.Container) string { return ct.Config.Labels[compose.LabelNumber] }

const composeStatsUsage = `Usage: runwhp compose stats [-a] [--no-stream] [--no-trunc] [--format table|json]
                          [--all-projects] [--aggregate] [SERVICE]

Show what the project's containers use, as docker stats does, refreshed
until Ctrl+C: its running ones, or all with -a.

  -a, --all          show stopped containers too, with nothing used
      --no-stream    print once and exit
      --no-trunc     print whole container IDs
      --format FMT   table (the default), or json: an object a line
      --all-projects the containers of every project, with their project
      --aggregate    a line for each project, adding up its containers
`

// composeStats is one container's usage, as Docker Compose shows it.
type composeStats struct {
	ct                 *container.Container
	project            string
	running, valid     bool
	cpu, memPct        float64
	mem, memLimit      uint64
	netRx, netTx, blkR uint64
	blkW               uint64
	pids               int
}

func (c *composeCtx) cmdStats(args []string) int {
	fs := composeFlags("stats", composeStatsUsage)
	all := fs.Bool("a", false, "")
	fs.BoolVar(all, "all", false, "")
	noStream := fs.Bool("no-stream", false, "")
	noTrunc := fs.Bool("no-trunc", false, "")
	format := fs.String("format", "", "")
	allProjects := fs.Bool("all-projects", false, "")
	aggregate := fs.Bool("aggregate", false, "")
	services, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(services) > 1 {
		errorf("accepts at most 1 arg(s), received %d", len(services))
		return 1
	}
	byProject := *allProjects || *aggregate
	if byProject {
		if len(services) > 0 {
			var flags []string
			if *allProjects {
				flags = append(flags, "--all-projects")
			}
			if *aggregate {
				flags = append(flags, "--aggregate")
			}
			errorf("%s report on whole projects and cannot be used with a SERVICE", strings.Join(flags, " and "))
			return 1
		}
		if *allProjects && c.load.Name != "" {
			errorf("--all-projects reports on all projects and cannot be used with --project-name")
			return 1
		}
	}
	switch strings.ToLower(*format) {
	case "", "table", "json":
	default:
		errorf("stats: --format %q: runwhp takes table or json, not templates", *format)
		return 1
	}
	json := strings.EqualFold(*format, "json")
	if !*allProjects {
		if err := c.open(context.Background(), false); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	pick := func() ([]*container.Container, error) {
		var cs []*container.Container
		var err error
		if *allProjects {
			all, lerr := c.store.List()
			for _, ct := range all {
				if ct.Config.Labels[compose.LabelProject] != "" {
					cs = append(cs, ct)
				}
			}
			err = lerr
		} else {
			cs, err = c.serviceContainers(services, true)
		}
		return slices.DeleteFunc(cs, func(ct *container.Container) bool { return !*all && !listed(ct) }), err
	}
	console := !*noStream && enableVT(os.Stdout)
	interval := time.Second
	if byProject {
		interval = 2 * time.Second
	}
	prev := map[string]statsSample{}
	for first := true; ; first = false {
		cs, err := pick()
		if err != nil {
			errorf("%v", err)
			return 1
		}
		// CPU % is what was used between two samples: the first round
		// takes two, half a second apart.
		cur := c.sampleStats(cs)
		if first {
			for _, s := range cur {
				prev[s.c.ID] = s
			}
			time.Sleep(500 * time.Millisecond)
			cur = c.sampleStats(cs)
		}
		rows := make([]composeStats, len(cs))
		for i, s := range cur {
			p, ok := prev[s.c.ID]
			if !ok {
				p = statsSample{c: s.c}
			}
			rows[i] = composeStatsOf(p, s)
		}
		prev = map[string]statsSample{}
		for _, s := range cur {
			prev[s.c.ID] = s
		}
		if console {
			if byProject {
				fmt.Fprint(c.stdout, "\x1b[H\x1b[J")
			} else {
				fmt.Fprint(c.stdout, "\x1b[2J\x1b[H")
			}
		}
		switch {
		case *aggregate:
			printAggregateStats(c.stdout, rows, json)
		case *allProjects:
			printProjectContainerStats(c.stdout, rows, json)
		default:
			printComposeStats(c.stdout, rows, json, *noTrunc)
		}
		if *noStream {
			return 0
		}
		time.Sleep(interval)
	}
}

// sampleStats samples the running containers among cs; the others get a
// sample with neither statistics nor an error.
func (c *composeCtx) sampleStats(cs []*container.Container) []statsSample {
	var running []*container.Container
	for _, ct := range cs {
		if ct.State.Status == container.Running {
			running = append(running, ct)
		}
	}
	got := map[string]statsSample{}
	for _, s := range sampleAll(c.root, running) {
		got[s.c.ID] = s
	}
	out := make([]statsSample, len(cs))
	for i, ct := range cs {
		if s, ok := got[ct.ID]; ok {
			out[i] = s
		} else {
			out[i] = statsSample{c: ct}
		}
	}
	return out
}

func composeStatsOf(prev, cur statsSample) composeStats {
	r := composeStats{ct: cur.c, project: cur.c.Config.Labels[compose.LabelProject], valid: true}
	if cur.stats == nil {
		// Stopped, or it could not say: Docker shows nothing used for a
		// stopped container, and dashes for one that failed.
		r.valid = cur.err == nil
		return r
	}
	rows := statsRows([]statsSample{prev}, []statsSample{cur})
	row := rows[0]
	r.running = true
	r.cpu, r.mem, r.memLimit, r.memPct = row.CPUPercent, row.MemUsage, row.MemLimit, row.MemPercent
	r.netRx, r.netTx, r.blkR, r.blkW, r.pids = row.NetRx, row.NetTx, row.BlockRead, row.BlockWrite, row.PIDs
	return r
}

func ioSize(a, b uint64) string {
	return units.HumanSizeWithPrecision(float64(a), 3) + " / " + units.HumanSizeWithPrecision(float64(b), 3)
}

// printComposeStats prints rows as the docker CLI's stats does.
func printComposeStats(w io.Writer, rows []composeStats, asJSON, noTrunc bool) {
	type view struct{ id, name, cpu, mem, memPct, net, block, pids string }
	views := make([]view, len(rows))
	for i, r := range rows {
		id := r.ct.ID
		if !noTrunc {
			id = r.ct.Short()
		}
		v := view{id: id, name: r.ct.Name}
		if !r.valid {
			v.cpu, v.mem, v.memPct, v.net, v.block, v.pids = "--", "-- / --", "--", "--", "--", "--"
		} else {
			v.cpu = fmt.Sprintf("%.2f%%", r.cpu)
			v.mem = units.BytesSize(float64(r.mem)) + " / " + units.BytesSize(float64(r.memLimit))
			v.memPct = fmt.Sprintf("%.2f%%", r.memPct)
			v.net, v.block, v.pids = ioSize(r.netRx, r.netTx), ioSize(r.blkR, r.blkW), fmt.Sprint(r.pids)
		}
		views[i] = v
	}
	if asJSON {
		for i, v := range views {
			data, _ := json.Marshal(map[string]string{"BlockIO": v.block, "CPUPerc": v.cpu, "Container": rows[i].ct.ID, "ID": v.id,
				"MemPerc": v.memPct, "MemUsage": v.mem, "Name": v.name, "NetIO": v.net, "PIDs": v.pids})
			fmt.Fprintln(w, string(data))
		}
		return
	}
	tw := tabwriter.NewWriter(w, 10, 1, 3, ' ', 0)
	fmt.Fprintln(tw, "CONTAINER ID\tNAME\tCPU %\tMEM USAGE / LIMIT\tMEM %\tNET I/O\tBLOCK I/O\tPIDS")
	for _, v := range views {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.id, v.name, v.cpu, v.mem, v.memPct, v.net, v.block, v.pids)
	}
	tw.Flush()
}

// byProjectAndName sorts rows as Docker Compose's --all-projects and
// --aggregate do.
func byProjectAndName(rows []composeStats) []composeStats {
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b composeStats) int {
		return cmp.Or(strings.Compare(a.project, b.project), strings.Compare(a.ct.Name, b.ct.Name))
	})
	return rows
}

func printProjectContainerStats(w io.Writer, rows []composeStats, asJSON bool) {
	rows = byProjectAndName(rows)
	tw := tabwriter.NewWriter(w, 20, 1, 3, ' ', 0)
	if !asJSON {
		fmt.Fprintln(tw, "PROJECT\tNAME\tCPU %\tMEM USAGE / LIMIT\tMEM %\tNET I/O\tBLOCK I/O\tPIDS")
	}
	for _, r := range rows {
		memPct := 0.0
		if r.memLimit > 0 {
			memPct = float64(r.mem) / float64(r.memLimit) * 100
		}
		v := struct {
			Project, Name, CPUPerc, MemUsage, MemPerc, NetIO, BlockIO string
			PIDs                                                      int
		}{r.project, r.ct.Name, fmt.Sprintf("%.2f%%", r.cpu), units.BytesSize(float64(r.mem)) + " / " + units.BytesSize(float64(r.memLimit)),
			fmt.Sprintf("%.2f%%", memPct), ioSize(r.netRx, r.netTx), ioSize(r.blkR, r.blkW), r.pids}
		if asJSON {
			data, _ := json.Marshal(v)
			fmt.Fprintln(w, string(data))
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\n", v.Project, v.Name, v.CPUPerc, v.MemUsage, v.MemPerc, v.NetIO, v.BlockIO, v.PIDs)
	}
	tw.Flush()
}

func printAggregateStats(w io.Writer, rows []composeStats, asJSON bool) {
	rows = byProjectAndName(rows)
	type sum struct {
		project                 string
		containers, pids        int
		cpu                     float64
		mem, rx, tx, blkR, blkW uint64
	}
	var sums []sum
	for _, r := range rows {
		if len(sums) == 0 || sums[len(sums)-1].project != r.project {
			sums = append(sums, sum{project: r.project})
		}
		s := &sums[len(sums)-1]
		s.containers++
		s.cpu += r.cpu
		s.mem += r.mem
		s.rx += r.netRx
		s.tx += r.netTx
		s.blkR += r.blkR
		s.blkW += r.blkW
		s.pids += r.pids
	}
	tw := tabwriter.NewWriter(w, 20, 1, 3, ' ', 0)
	if !asJSON {
		fmt.Fprintln(tw, "PROJECT\tCONTAINERS\tCPU %\tMEM USAGE\tNET I/O\tBLOCK I/O\tPIDS")
	}
	for _, s := range sums {
		v := struct {
			Project    string
			Containers int
			CPUPerc    string
			MemUsage   string
			NetIO      string
			BlockIO    string
			PIDs       int
		}{s.project, s.containers, fmt.Sprintf("%.2f%%", s.cpu), units.BytesSize(float64(s.mem)), ioSize(s.rx, s.tx), ioSize(s.blkR, s.blkW), s.pids}
		if asJSON {
			data, _ := json.Marshal(v)
			fmt.Fprintln(w, string(data))
			continue
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%d\n", v.Project, v.Containers, v.CPUPerc, v.MemUsage, v.NetIO, v.BlockIO, v.PIDs)
	}
	tw.Flush()
}

const composeVolumesUsage = `Usage: runwhp compose volumes [-q] [--format table|json] [SERVICE...]

List the project's volumes, or those the services' running containers
mount.

  -q, --quiet        print the volume names alone
      --format FMT   table (the default), or json: an object a line
`

func (c *composeCtx) cmdVolumes(args []string) int {
	fs := composeFlags("volumes", composeVolumesUsage)
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	format := fs.String("format", "table", "")
	services, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	switch strings.ToLower(*format) {
	case "table", "json":
	default:
		errorf("volumes: --format %q: runwhp takes table or json, not templates", *format)
		return 1
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(services); err != nil {
		errorf("%v", err)
		return 1
	}
	all, err := volume.Open(c.root).List()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	var used map[string]bool
	if len(services) > 0 {
		cs, err := c.serviceContainers(services, true)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		used = map[string]bool{}
		for _, ct := range cs {
			if listed(ct) {
				for _, v := range ct.Config.Volumes {
					used[v.Name] = true
				}
			}
		}
	}
	var vs []*volume.Volume
	for _, v := range all {
		if v.Labels[compose.LabelProject] == c.name && (used == nil || used[v.Name]) {
			vs = append(vs, v)
		}
	}
	slices.SortFunc(vs, func(a, b *volume.Volume) int { return cmp.Compare(a.Name, b.Name) })
	if *quiet {
		for _, v := range vs {
			fmt.Fprintln(c.stdout, v.Name)
		}
		return 0
	}
	printComposeVolumes(c.stdout, vs, strings.EqualFold(*format, "json"))
	return 0
}

// printComposeVolumes writes volumes as the docker CLI's volume formatter
// writes them, which Docker Compose uses: a DRIVER and VOLUME NAME table,
// or an object a line with what runwhp does not know as "N/A".
func printComposeVolumes(w io.Writer, vs []*volume.Volume, asJSON bool) {
	if asJSON {
		for _, v := range vs {
			var labels []string
			for _, k := range slices.Sorted(maps.Keys(v.Labels)) {
				labels = append(labels, k+"="+v.Labels[k])
			}
			data, _ := json.Marshal(map[string]string{
				"Availability": "N/A", "Driver": "local", "Group": "N/A",
				"Labels": strings.Join(labels, ","), "Links": "N/A",
				"Mountpoint": v.Disk(), "Name": v.Name, "Scope": "local",
				"Size": "N/A", "Status": "N/A",
			})
			fmt.Fprintln(w, string(data))
		}
		return
	}
	tw := tabwriter.NewWriter(w, 10, 1, 3, ' ', 0)
	fmt.Fprintln(tw, "DRIVER\tVOLUME NAME")
	for _, v := range vs {
		fmt.Fprintf(tw, "local\t%s\n", v.Name)
	}
	tw.Flush()
}
