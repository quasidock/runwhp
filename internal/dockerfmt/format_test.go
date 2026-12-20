package dockerfmt

import (
	"bytes"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dcontainer "github.com/moby/moby/api/types/container"
	dimage "github.com/moby/moby/api/types/image"
	dnetwork "github.com/moby/moby/api/types/network"
	dvolume "github.com/moby/moby/api/types/volume"
)

// golden is what Docker 29.10.2 printed for the command cmd, as S1 of
// iteration 54 captured it in file.
func golden(t *testing.T, file, cmd string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "runwhp", "testdata", "docker29", file))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, after, ok := strings.Cut(s, "$ "+cmd+"\n")
	if !ok {
		t.Fatalf("%s has no %q", file, cmd)
	}
	out, _, _ := strings.Cut(after, "[exit ")
	return out
}

func write(t *testing.T, format string, h Header, rows ...any) string {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, format, h, rows); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func check(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
	}
}

var plus7 = time.FixedZone("+07", 7*3600)

func TestStats(t *testing.T) {
	limit := 7.426 * (1 << 30)
	db := &StatsContext{S: StatsEntry{Container: "i54db", Name: "/i54db", ID: "8d5fc5f355ed", Memory: 352 << 10, MemoryLimit: limit, NetworkRx: 2520, NetworkTx: 308, PidsCurrent: 1}, Trunc: true}
	app := &StatsContext{S: StatsEntry{Container: "i54app", Name: "i54app", ID: "c6c7c6b82eef", Memory: 540 << 10, MemoryLimit: limit, MemoryPercentage: 0.01, NetworkRx: 2250, NetworkTx: 126, BlockRead: 221e3, PidsCurrent: 1}, Trunc: true}
	check(t, "table", write(t, StatsTable, StatsHeader, db, app), golden(t, "b-stats.txt", "docker stats --no-stream i54db i54app"))
	check(t, "json", write(t, "json", StatsHeader, db), golden(t, "b-stats.txt", "docker stats --no-stream --format json i54db"))
	check(t, "template", write(t, `table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}\t{{.BlockIO}}\t{{.PIDs}}\t{{.ID}}\t{{.Container}}`, StatsHeader, db),
		golden(t, "b-stats.txt", `docker stats --no-stream --format table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}\t{{.BlockIO}}\t{{.PIDs}}\t{{.ID}}\t{{.Container}} i54db`))
}

func TestDiskUsage(t *testing.T) {
	rows := []any{
		&DiskUsageContext{Kind: "Images", Total: 8, ActiveCount: 6, Bytes: 3.303e9, ReclaimableBytes: 892.1e6},
		&DiskUsageContext{Kind: "Containers", Total: 18, ActiveCount: 10, Bytes: 337e6, ReclaimableBytes: 337e6},
		&DiskUsageContext{Kind: "Local Volumes", Total: 29, ActiveCount: 7, Bytes: 7.315e9, ReclaimableBytes: 7.262e9},
		&DiskUsageContext{Kind: "Build Cache", Total: 8, Bytes: 1.935e9, NoPercent: true},
	}
	check(t, "table", write(t, DiskUsageTable, DiskUsageHeader, rows...), golden(t, "b-stats.txt", "docker system df"))
	check(t, "json", write(t, "json", DiskUsageHeader, rows...), golden(t, "b-stats.txt", "docker system df --format json"))
	check(t, "template", write(t, "{{.Type}} {{.TotalCount}} {{.Active}} {{.Size}} {{.Reclaimable}}", DiskUsageHeader, rows...),
		golden(t, "b-stats.txt", "docker system df --format {{.Type}} {{.TotalCount}} {{.Active}} {{.Size}} {{.Reclaimable}}"))
}

func TestNetworks(t *testing.T) {
	n1 := &NetworkContext{N: dnetwork.Summary{Network: dnetwork.Network{Name: "i54n1", ID: "1181a2f1a585e98d7ad8e5a5a5907ca89367d19ddd93f5458c7bf2decb67e904", Driver: "bridge", Scope: "local",
		EnableIPv4: true, Labels: map[string]string{"i54": "1", "tier": "a"}, Created: time.Date(2026, 12, 18, 19, 31, 38, 807554994, plus7)}}, Trunc: true}
	n2 := &NetworkContext{N: dnetwork.Summary{Network: dnetwork.Network{Name: "i54n2", ID: "c8fed261a47f0734d818e23171cc97386caac4b56cdb388a8936ca3e89874a26", Driver: "bridge", Scope: "local",
		EnableIPv4: true, Labels: map[string]string{"i54": "1"}, Created: time.Date(2026, 12, 18, 19, 31, 40, 893193922, plus7)}}, Trunc: true}
	check(t, "table", write(t, NetworkTable, NetworkHeader, n1, n2), golden(t, "a-nprune.txt", "docker network ls --filter label=i54"))
	check(t, "json", write(t, "json", NetworkHeader, n1, n2), golden(t, "a-nprune.txt", "docker network ls --filter label=i54 --format json"))
	n1.Trunc, n2.Trunc = false, false
	check(t, "--no-trunc", write(t, NetworkTable, NetworkHeader, n1, n2), golden(t, "a-nprune.txt", "docker network ls --filter label=i54 --no-trunc"))
}

func TestVolumes(t *testing.T) {
	v1 := &VolumeContext{V: dvolume.Volume{Name: "i54v1", Driver: "local", Scope: "local", Mountpoint: "/var/lib/docker/volumes/i54v1/_data", Labels: map[string]string{"i54": "1", "tier": "a"}}}
	v2 := &VolumeContext{V: dvolume.Volume{Name: "i54v2", Driver: "local", Scope: "local", Mountpoint: "/var/lib/docker/volumes/i54v2/_data", Labels: map[string]string{"i54": "1"}}}
	check(t, "table", write(t, VolumeTable, VolumeHeader, v1, v2), golden(t, "a-vprune.txt", "docker volume ls --filter label=i54"))
	check(t, "json", write(t, "json", VolumeHeader, v1, v2), golden(t, "a-vprune.txt", "docker volume ls --filter label=i54 --format json"))
}

func TestImages(t *testing.T) {
	saved := time.Local
	time.Local = plus7
	defer func() { time.Local = saved }()
	created := time.Date(2026, 12, 18, 19, 31, 42, 0, plus7)
	s := dimage.Summary{ID: "sha256:a4484b1bbd17a8bc6f310ef35413cd2dd146460eadbeb939170202a861c2cdb4", RepoTags: []string{"i54img:lab", "i54img:new"},
		Created: created.Unix(), Size: 7.81e6, SharedSize: -1, Containers: 0}
	var b bytes.Buffer
	if err := WriteImageTree(&b, []dimage.Summary{s}); err != nil {
		t.Fatal(err)
	}
	check(t, "tree", b.String(), golden(t, "a-images.txt", "docker images i54img"))

	rows := func(digests, trunc bool, now time.Time) []any {
		var out []any
		for _, r := range ImageRows(s, digests) {
			r.Trunc, r.Now = trunc, now
			out = append(out, &r)
		}
		return out
	}
	// Docker's JSON lacks runwhp's Pulled and Complete.
	check(t, "json", write(t, "json", ImageHeader, rows(false, true, created)...), golden(t, "a-images.txt", "docker images --filter reference=i54img --format json"))
	later := created.Add(time.Second)
	check(t, "--digests", write(t, ImageTableDigests, ImageHeader, rows(true, true, later)...), golden(t, "a-images.txt", "docker images --digests i54img"))
	check(t, "--no-trunc", write(t, ImageTable, ImageHeader, rows(false, false, later)...), golden(t, "a-images.txt", "docker image ls --filter reference=i54img --no-trunc"))
	if got := write(t, "{{.Pulled}} {{.Complete}}", ImageHeader, &ImageContext{I: s, Whole: true}); got != " true\n" {
		t.Errorf("runwhp's fields: %q", got)
	}
	var e bytes.Buffer
	if err := Write(&e, "{{.VirtualSize}}", ImageHeader, rows(false, true, later)); err == nil || !strings.HasPrefix(err.Error(), "template parsing error: template: :1:2: executing \"\" at <.VirtualSize>: can't evaluate field VirtualSize") || e.Len() != 0 {
		t.Errorf("unknown field: %v, printed %q", err, e.String())
	}
}

func TestContainers(t *testing.T) {
	saved := time.Local
	time.Local = plus7
	defer func() { time.Local = saved }()
	now := time.Date(2026, 12, 18, 19, 31, 37, 0, plus7)
	mk := func(id, name, cmd string, ago int, state dcontainer.ContainerState, status string, labels map[string]string, ports []dcontainer.PortSummary) dcontainer.Summary {
		return dcontainer.Summary{ID: id, Names: []string{"/" + name}, Image: "alpine:3.20", ImageID: "sha256:a4484b1bbd17", Command: cmd,
			Created: now.Add(-time.Duration(ago) * time.Second).Unix(), Ports: ports, Labels: labels, State: state, Status: status,
			Health:          &dcontainer.HealthSummary{Status: "none"},
			NetworkSettings: &dcontainer.NetworkSettingsSummary{Networks: map[string]*dnetwork.EndpointSettings{"bridge": {}}}}
	}
	cs := []dcontainer.Summary{
		mk("1276bbdcfd94e07b819d628c631ec506cdb9a91dd6d8f1222dbef8ce254496b5", "i54c", "sleep 600", 1, "running", "Up 1 second", map[string]string{"i54": "1"},
			[]dcontainer.PortSummary{{IP: netip.MustParseAddr("127.0.0.1"), PrivatePort: 8080, PublicPort: 18082, Type: "tcp"}}),
		mk("2d84753b2a48f84d74a237d1a305b840cc6326f3876ac5ba781345a9143a1495", "i54b", "true", 3, "created", "Created", map[string]string{"i54": "1", "tier": "b"}, nil),
		mk("a64e793f6c2ab2f92cb06fe7a3893e6c97b2a981a48d5f8329da46f32a2ca14d", "i54a", "true", 6, "created", "Created", map[string]string{"i54": "1", "tier": "a"}, nil),
	}
	rows := func(trunc, size bool) []any {
		var out []any
		for _, c := range cs {
			if size {
				c.SizeRootFs = 7.81e6
			}
			out = append(out, &ContainerContext{C: c, Trunc: trunc, Now: now})
		}
		return out
	}
	check(t, "table", write(t, ContainerTable, ContainerHeader, rows(true, false)...), golden(t, "a-psout.txt", "docker ps -a --filter label=i54"))
	check(t, "-s", write(t, ContainerTableSize, ContainerHeader, rows(true, true)...), golden(t, "a-psout.txt", "docker ps -a -s --filter label=i54"))
	check(t, "--no-trunc", write(t, ContainerTable, ContainerHeader, rows(false, false)...), golden(t, "a-psout.txt", "docker ps -a --no-trunc --filter label=i54"))
	check(t, "json", write(t, "json", ContainerHeader, rows(true, false)...), golden(t, "a-psout.txt", "docker ps -a --filter label=i54 --format json"))
	check(t, "label", write(t, `table {{.Names}}\t{{.Status}}\t{{.Label "tier"}}`, ContainerHeader, rows(true, false)...),
		golden(t, "a-psout.txt", `docker ps -a --filter label=i54 --format table {{.Names}}\t{{.Status}}\t{{.Label "tier"}}`))
	check(t, "functions", write(t, `{{json .Labels}} {{.Networks}} {{.Mounts}} {{.LocalVolumes}} {{.Size}} {{.RunningFor}} {{.CreatedAt}} {{.State}}`, ContainerHeader, rows(true, true)...),
		golden(t, "a-psout.txt", `docker ps -a --filter label=i54 --format {{json .Labels}} {{.Networks}} {{.Mounts}} {{.LocalVolumes}} {{.Size}} {{.RunningFor}} {{.CreatedAt}} {{.State}}`))
}

func TestDisplayablePorts(t *testing.T) {
	ip := netip.MustParseAddr("0.0.0.0")
	ports := []dcontainer.PortSummary{
		{PrivatePort: 81, Type: "tcp"}, {PrivatePort: 80, Type: "tcp"}, {PrivatePort: 82, Type: "tcp"}, {PrivatePort: 53, Type: "udp"},
		{IP: ip, PrivatePort: 9000, PublicPort: 9000, Type: "tcp"}, {IP: ip, PrivatePort: 9001, PublicPort: 9001, Type: "tcp"},
		{IP: netip.MustParseAddr("::1"), PrivatePort: 443, PublicPort: 8443, Type: "tcp"},
	}
	if got, want := DisplayablePorts(ports), "53/udp, 80-82/tcp, 0.0.0.0:9000-9001->9000-9001/tcp, [::1]:8443->443/tcp"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

func TestNaturalLess(t *testing.T) {
	sorted := []string{"1", "01", "2", "10", "a", "a1", "a2", "a02", "a10", "ab", "b"}
	for i := range sorted {
		for j := range sorted {
			if got := NaturalLess(sorted[i], sorted[j]); got != (i < j) {
				t.Errorf("NaturalLess(%q, %q) = %v", sorted[i], sorted[j], got)
			}
		}
	}
}

func TestWriteObjects(t *testing.T) {
	type obj struct {
		ID   string `json:"Id"`
		Name string
	}
	var b bytes.Buffer
	// A template the object fails runs on its JSON, where a key it lacks
	// is an error, as in Docker's inspect.
	if err := WriteObjects(&b, "{{.Id}}", []any{obj{"x", "n"}}); err != nil || b.String() != "x\n" {
		t.Errorf("the JSON's form: %q %v", b.String(), err)
	}
	b.Reset()
	if err := WriteObjects(&b, "{{.ID}} {{.Id}}", []any{obj{"x", "n"}}); err == nil || !strings.Contains(err.Error(), `map has no entry for key "ID"`) {
		t.Errorf("both forms: %q %v", b.String(), err)
	}
	b.Reset()
	if err := WriteObjects(&b, "{{.ID}}/{{.Name}}", []any{obj{"x", "n"}, obj{"y", "m"}}); err != nil || b.String() != "x/n\ny/m\n" {
		t.Errorf("typed: %q %v", b.String(), err)
	}
	b.Reset()
	if err := WriteObjects(&b, "{{.Id}}", []any{obj{"x", "n"}}); err != nil || b.String() != "x\n" {
		t.Errorf("as JSON: %q %v", b.String(), err)
	}
	b.Reset()
	if err := WriteObjects(&b, "", []any{obj{"x", "n"}}); err != nil || b.String() != "[\n    {\n        \"Id\": \"x\",\n        \"Name\": \"n\"\n    }\n]\n" {
		t.Errorf("JSON: %q %v", b.String(), err)
	}
}
