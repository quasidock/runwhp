//go:build windows

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerfmt"
)

const statsUsage = `Usage: runwhp stats [--no-stream] [--no-trunc] [--format FORMAT] [CONTAINER...]

Show what running containers use, every second until Ctrl+C: of their
processors and of their memory, as Docker's stats does. Without CONTAINER,
every running container.

      --no-stream      print once and exit
      --no-trunc       print whole IDs
      --format FORMAT  table, json (an object per container and sample, a
                       line each) or a Go template, as Docker's; runwhp
                       adds .HostMem, the memory the container's runwhp
                       holds of this machine's, and .Runwhp, every number
                       runwhp has, as {{json .Runwhp}} prints them
`

// statsSample is one container's statistics at one moment.
type statsSample struct {
	c     *container.Container
	stats *container.Stats
	err   error
}

func cmdStats(args []string, stdout io.Writer) int {
	fs := newFlags("stats", statsUsage)
	var noStream, noTrunc bool
	var format string
	fs.BoolVar(&noStream, "no-stream", false, "")
	fs.BoolVar(&noTrunc, "no-trunc", false, "")
	fs.StringVar(&format, "format", "", "")
	if fs.Parse(args) != nil {
		return 2
	}
	format = dockerfmt.Or(format, dockerfmt.StatsTable)
	store, ok := openContainers()
	if !ok {
		return 1
	}
	var cs []*container.Container
	given := map[string]string{} // a container's ID to the name stats was given for it
	if fs.NArg() == 0 {
		all, err := store.List()
		if err != nil {
			errorf("%v", err)
			return 1
		}
		for _, c := range all {
			if c.State.Status == container.Running {
				cs = append(cs, c)
			}
		}
	} else {
		for _, ref := range fs.Args() {
			c, err := store.Resolve(ref)
			if err != nil {
				errorf("%v", err)
				return 1
			}
			if c.State.Status != container.Running {
				errorf("container %s is not running", c.Short())
				return 1
			}
			cs = append(cs, c)
			given[c.ID] = ref
		}
	}
	root, _ := storeRoot()
	console := dockerfmt.IsTable(format) && !noStream && enableVT(os.Stdout)

	prev := sampleAll(root, cs)
	if noStream {
		time.Sleep(500 * time.Millisecond)
	} else {
		time.Sleep(time.Second)
	}
	for {
		cur := sampleAll(root, cs)
		rows := statsRows(prev, cur)
		if console {
			fmt.Fprint(stdout, "\x1b[H\x1b[2J")
		}
		if err := writeStats(stdout, format, rows, given, !noTrunc); err != nil {
			errorf("%v", err)
			return 1
		}
		if dockerfmt.IsTable(format) && !console && !noStream {
			fmt.Fprintln(stdout)
		}
		if noStream {
			return 0
		}
		prev = cur
		time.Sleep(time.Second)
	}
}

// sampleAll asks each container's runwhp for its statistics, all at once.
func sampleAll(root string, cs []*container.Container) []statsSample {
	out := make([]statsSample, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			rep, err := container.Ask(ctx, root, c.ID, container.Request{Op: container.OpStats})
			switch {
			case errors.Is(err, container.ErrNoRunwhp):
				err = fmt.Errorf("container %s is not running", c.Short())
			case err == nil && !rep.OK:
				err = errors.New(rep.Error)
			case err == nil && rep.Stats == nil:
				err = fmt.Errorf("container %s's runwhp is too old to report statistics", c.Short())
			}
			out[i] = statsSample{c: c, stats: rep.Stats, err: err}
		})
	}
	wg.Wait()
	return out
}

// statsRow is one line of runwhp stats, and its JSON form.
type statsRow struct {
	ID             string  `json:"id"`
	Name           string  `json:"name,omitempty"`
	CPUPercent     float64 `json:"cpuPercent"`
	CPUs           int     `json:"cpus"`
	MemUsage       uint64  `json:"memUsage,omitempty"`
	MemLimit       uint64  `json:"memLimit"`
	MemPercent     float64 `json:"memPercent,omitempty"`
	HostCommit     uint64  `json:"hostCommit"`
	HostWorkingSet uint64  `json:"hostWorkingSet"`
	// Committed is the guest RAM Windows holds for the guest, and MemFree
	// and Cached what the guest has free and caches of it: together with
	// HostCommit, they tell where a container's memory goes.
	Committed uint64 `json:"committed"`
	// VMMemory is the RAM a guest that grows has now.
	VMMemory   uint64 `json:"vmMemory,omitempty"`
	MemFree    uint64 `json:"memFree,omitempty"`
	Cached     uint64 `json:"cached,omitempty"`
	NetRx      uint64 `json:"netRx"`
	NetTx      uint64 `json:"netTx"`
	BlockRead  uint64 `json:"blockRead"`
	BlockWrite uint64 `json:"blockWrite"`
	PIDs       int    `json:"pids,omitempty"`
	Error      string `json:"error,omitempty"`

	c     *container.Container
	guest bool // whether init answered, so the guest's numbers are known
}

// statsRows turns two samples of the same containers into rows: CPU % is
// the processor time used between them.
func statsRows(prev, cur []statsSample) []statsRow {
	var rows []statsRow
	for i, s := range cur {
		r := statsRow{ID: s.c.Short(), Name: s.c.Name, c: s.c}
		if s.err != nil {
			r.Error = s.err.Error()
			rows = append(rows, r)
			continue
		}
		st := s.stats
		r.CPUs, r.MemLimit = st.CPUs, st.MemLimit
		r.HostCommit, r.HostWorkingSet, r.Committed, r.VMMemory = st.HostCommit, st.HostWorkingSet, st.Committed, st.VMMemory
		r.NetRx, r.NetTx, r.BlockRead, r.BlockWrite = st.NetRx, st.NetTx, st.BlockRead, st.BlockWrite
		if p := prev[i].stats; p != nil && st.Time.After(p.Time) && st.CPUTime >= p.CPUTime {
			r.CPUPercent = 100 * float64(st.CPUTime-p.CPUTime) / float64(st.Time.Sub(p.Time))
		}
		if st.Guest != nil {
			r.guest = true
			r.MemUsage = st.Guest.MemTotal - min(st.Guest.MemAvailable, st.Guest.MemTotal)
			if r.MemLimit > 0 {
				r.MemPercent = 100 * float64(r.MemUsage) / float64(r.MemLimit)
			}
			r.PIDs = st.Guest.Tasks
			r.MemFree, r.Cached = st.Guest.MemFree, st.Guest.Cached
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}

// statsView is a row of stats as Docker's, with runwhp's own fields.
type statsView struct {
	dockerfmt.StatsContext
	row statsRow
}

// HostMem is the memory the container's runwhp holds of this machine's.
func (v *statsView) HostMem() string {
	if v.row.Error != "" {
		return "--"
	}
	return binarySize(v.row.HostCommit)
}

// Runwhp is every number runwhp has for the container.
func (v *statsView) Runwhp() statsRow { return v.row }

var statsHeader = func() dockerfmt.Header {
	h := maps.Clone(dockerfmt.StatsHeader)
	h["HostMem"], h["Runwhp"] = "HOST MEM", "RUNWHP"
	return h
}()

// writeStats prints rows as Docker's stats does. given maps a container's
// ID to the name or ID stats was given for it, which .Container shows; it
// is the ID for the rest.
func writeStats(w io.Writer, format string, rows []statsRow, given map[string]string, trunc bool) error {
	var views []any
	for _, r := range rows {
		e := dockerfmt.StatsEntry{Container: cmp.Or(given[r.c.ID], r.c.ID), Name: r.Name, ID: r.c.ID, IsInvalid: r.Error != ""}
		if !e.IsInvalid {
			e.CPUPercentage, e.Memory, e.MemoryLimit, e.MemoryPercentage = r.CPUPercent, float64(r.MemUsage), float64(r.MemLimit), r.MemPercent
			e.NetworkRx, e.NetworkTx, e.BlockRead, e.BlockWrite = float64(r.NetRx), float64(r.NetTx), float64(r.BlockRead), float64(r.BlockWrite)
			e.PidsCurrent = uint64(r.PIDs)
		}
		views = append(views, &statsView{dockerfmt.StatsContext{S: e, Trunc: trunc}, r})
	}
	return dockerfmt.Write(w, format, statsHeader, views)
}

// binarySize writes memory sizes as Docker does: 1.5GiB, 512MiB.
func binarySize(n uint64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f, u := float64(n), 0
	for f >= 1024 && u < len(units)-1 {
		f /= 1024
		u++
	}
	return trimSize(f, units[u])
}

// decimalSize writes I/O as Docker does: 1.2MB, 340kB.
func decimalSize(n uint64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	f, u := float64(n), 0
	for f >= 1000 && u < len(units)-1 {
		f /= 1000
		u++
	}
	return trimSize(f, units[u])
}

func trimSize(f float64, unit string) string {
	s := fmt.Sprintf("%.3g", f)
	if strings.Contains(s, "e") {
		s = fmt.Sprintf("%.0f", f)
	}
	return s + unit
}

// enableVT turns on VT sequences for f, if it is a console, and reports
// whether it is one.
func enableVT(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	return true
}
