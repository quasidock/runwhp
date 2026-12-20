//go:build windows

package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestStatsRows(t *testing.T) {
	web := &container.Container{ID: strings.Repeat("ab", 32), Name: "web"}
	db := &container.Container{ID: strings.Repeat("cd", 32)}
	t0 := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	guest := &guestspec.GuestStats{MemTotal: 8 << 30, MemFree: 5 << 30, MemAvailable: 6 << 30, Cached: 1 << 30, Tasks: 7}
	prev := []statsSample{
		{c: db, err: errors.New("container cdcdcdcdcdcd is not running")},
		{c: web, stats: &container.Stats{Time: t0, CPUs: 4, CPUTime: 10 * time.Second}},
	}
	cur := []statsSample{
		{c: db, err: errors.New("container cdcdcdcdcdcd is not running")},
		{c: web, stats: &container.Stats{Time: t0.Add(time.Second), CPUs: 4, CPUTime: 11500 * time.Millisecond,
			MemLimit: 8 << 30, Committed: 280 << 20, HostCommit: 300 << 20, NetRx: 1500, NetTx: 2_500_000, BlockRead: 4 << 20, BlockWrite: 0, Guest: guest}},
	}
	rows := statsRows(prev, cur)
	if len(rows) != 2 || rows[0].Name != "web" || rows[1].Error == "" {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.CPUPercent != 150 || r.MemUsage != 2<<30 || r.MemPercent != 25 || r.PIDs != 7 || !r.guest ||
		r.Committed != 280<<20 || r.MemFree != 5<<30 || r.Cached != 1<<30 {
		t.Errorf("row %+v", r)
	}

	// One that is not running shows nothing used, as Docker's -a does; one
	// first sampled now has no CPU % yet.
	stopped := &container.Container{ID: strings.Repeat("ef", 32), Name: "old"}
	late := statsRows(nil, []statsSample{{c: stopped}, cur[1]})
	var zero bytes.Buffer
	writeStats(&zero, dockerfmt.StatsTable, late, nil, true)
	if want := "efefefefefef   old       0.00%     0B / 0B             0.00%     0B / 0B         0B / 0B       0\n"; !strings.HasSuffix(zero.String(), want) ||
		late[0].CPUPercent != 0 || late[0].MemUsage != 2<<30 {
		t.Errorf("stopped and late:\n%s\n%+v", zero.String(), late)
	}

	var out bytes.Buffer
	writeStats(&out, dockerfmt.StatsTable, rows, map[string]string{web.ID: "web"}, true)
	want := `CONTAINER ID   NAME      CPU %     MEM USAGE / LIMIT   MEM %     NET I/O         BLOCK I/O     PIDS
abababababab   web       150.00%   2GiB / 8GiB         25.00%    1.5kB / 2.5MB   4.19MB / 0B   7
cdcdcdcdcdcd   --        --        -- / --             --        --              --            --
`
	if out.String() != want {
		t.Errorf("table:\n%s\nwant:\n%s", out.String(), want)
	}

	// JSON as Docker's; runwhp's own numbers by template.
	out.Reset()
	writeStats(&out, "json", rows[:1], map[string]string{web.ID: "web"}, true)
	if want := `{"BlockIO":"4.19MB / 0B","CPUPerc":"150.00%","Container":"web","ID":"abababababab","MemPerc":"25.00%","MemUsage":"2GiB / 8GiB","Name":"web","NetIO":"1.5kB / 2.5MB","PIDs":"7"}` + "\n"; out.String() != want {
		t.Errorf("json:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	writeStats(&out, "{{.Container}} {{.HostMem}} {{.Runwhp.Committed}} {{json .Runwhp.CPUs}}", rows, nil, false)
	if want := web.ID + " 300MiB 293601280 4\n" + db.ID + " -- 0 0\n"; out.String() != want {
		t.Errorf("template:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestSizes(t *testing.T) {
	for n, want := range map[uint64]string{0: "0B", 1023: "1023B", 1536: "1.5KiB", 300 << 20: "300MiB", 7852 << 20: "7.67GiB"} {
		if got := binarySize(n); got != want {
			t.Errorf("binarySize(%d) = %s, want %s", n, got, want)
		}
	}
	for n, want := range map[uint64]string{999: "999B", 1500: "1.5kB", 2_500_000: "2.5MB", 123_456_789_012: "123GB"} {
		if got := decimalSize(n); got != want {
			t.Errorf("decimalSize(%d) = %s, want %s", n, got, want)
		}
	}
}
