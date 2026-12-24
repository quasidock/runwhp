package container

import (
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestCheckFreeBSD(t *testing.T) {
	bsd, linux := &Config{Platform: "freebsd/amd64"}, &Config{}
	for _, c := range []struct {
		r    Resources
		want string
	}{
		{Resources{NanoCPUs: 2e9, Memory: 1 << 30, CpusetCpus: "0"}, ""},
		{Resources{PidsLimit: -1}, ""},
		{Resources{NanoCPUs: 15e8}, "fraction of a CPU"},
		{Resources{PidsLimit: 5}, "--pids-limit"},
	} {
		err := bsd.CheckFreeBSD(c.r)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.r, err, c.want)
		}
		if err := linux.CheckFreeBSD(c.r); err != nil {
			t.Errorf("a Linux container's %+v: %v", c.r, err)
		}
	}
}

// Each limit Docker names has FreeBSD's number, or is refused.
func TestFreeBSDRlimit(t *testing.T) {
	want := map[string]int{"cpu": 0, "fsize": 1, "data": 2, "stack": 3, "core": 4, "rss": 5, "memlock": 6, "nproc": 7, "nofile": 8}
	for _, name := range []string{"core", "cpu", "data", "fsize", "locks", "memlock", "msgqueue", "nice", "nofile", "nproc", "rss", "rtprio", "rttime", "sigpending", "stack"} {
		ls := Rlimits([]Ulimit{{Name: name, Soft: 1, Hard: 1}})
		if len(ls) != 1 {
			t.Fatalf("%s is no limit", name)
		}
		n, ok := guestspec.FreeBSDRlimit(ls[0].Type)
		if w, there := want[name]; ok != there || ok && n != w {
			t.Errorf("%s is %d, %v on FreeBSD, want %d, %v", name, n, ok, w, there)
		}
	}
}
