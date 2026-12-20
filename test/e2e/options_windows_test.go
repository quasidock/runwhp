//go:build windows

package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestLink links containers on a user-defined network: the alias resolves
// in the linking container alone, as Docker 29's links on such networks
// do; runwhp's default network refuses links, and --network none ignores
// them.
func TestLink(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	db := serving(t, "--network", net)
	waitServing(t, net, db)
	ip := networksOf(t, db).Networks[net].IPAddress

	resolves := func(r result, name string) {
		t.Helper()
		if f := strings.Fields(r.stdout); r.code != 0 || len(f) < 2 || f[0] != ip || f[1] != name {
			t.Errorf("getent hosts %s: want %s: %+v", name, ip, r)
		}
	}
	resolves(run(t, "--network", net, "--link", db+":dbal", alpine, "getent", "hosts", "dbal"), "dbal")
	resolves(run(t, "--network", net, "--link", db, alpine, "getent", "hosts", db), db)
	resolves(run(t, "--network", "name="+net+",link="+db+":viaopt", alpine, "getent", "hosts", "viaopt"), "viaopt")
	if r := run(t, "--network", net, alpine, "getent", "hosts", "dbal"); r.code != 2 {
		t.Errorf("dbal resolved without the link: %+v", r)
	}
	// Nothing checks the target, as with Docker.
	if r := run(t, "--network", net, "--link", "nosuch:x", alpine, "true"); r.code != 0 {
		t.Errorf("--link nosuch:x: %+v", r)
	}

	linker := newName(t)
	detached(t, "--name", linker, "--network", net, "--link", db+":dbal", alpine, "sleep", "60")
	resolves(cli(t, "exec", linker, "getent", "hosts", "dbal"), "dbal")
	format := `{{json .HostConfig.Links}} {{json (index .NetworkSettings.Networks "` + net + `").Links}}`
	if r := cli(t, "inspect", "-f", format, linker); r.code != 0 || r.stdout != `null ["`+db+`:dbal"]`+"\n" {
		t.Errorf("inspect: %+v", r)
	}
	if r := cli(t, "rm", "--link", linker+"/dbal"); r.code != 1 || !strings.Contains(r.stderr, "No such container: "+linker+"/dbal") {
		t.Errorf("rm --link: %+v", r)
	}

	if r := run(t, "--link", db+":dbal", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "network create") {
		t.Errorf("--link on the default network: %+v", r)
	}
	if r := run(t, "--network", "none", "--link", db+":dbal", alpine, "true"); r.code != 0 {
		t.Errorf("--link with --network none: %+v", r)
	}

	// The docker CLI, through runwhp's API.
	d := newDockerAPI(t)
	d.image(alpine)
	d.dok("network", "create", "n")
	d.dok("run", "-d", "--name", "db", "--network", "n", alpine, "sleep", "60")
	if f := strings.Fields(d.dok("run", "--rm", "--network", "n", "--link", "db:dbal", alpine, "getent", "hosts", "dbal")); len(f) < 2 || f[1] != "dbal" {
		t.Errorf("docker run --link: %q", f)
	}
}

// TestComposeRunLinks runs a one-off container while its service is up,
// which Docker Compose links to the service's containers, and links and
// external_links through Docker Compose and runwhp compose.
func TestComposeRunLinks(t *testing.T) {
	parallel(t)
	const project = `services:
  db:
    image: alpine:3.20
    init: true
    command: [sleep, 1d]
  app:
    image: alpine:3.20
    init: true
    command: [sleep, 1d]
    links: ["db:database"]
    external_links: ["%EXTERNAL%:outside"]
`
	resolvable := func(out string, names ...string) bool {
		for _, n := range names {
			if !strings.Contains(out, " "+n+" ") && !strings.Contains(out, " "+n+"\n") {
				return false
			}
		}
		return true
	}
	lookup := "getent hosts database outside db; true"

	// runwhp compose.
	s := newOwnStore(t)
	external := "e2e-outside"
	s.ok("network", "create", "e2erl_default")
	s.ok(append([]string{"run", "-d", "--name", external, "--network", "e2erl_default"}, withFlags([]string{mirrored(t, alpine), "sleep", "1d"})...)...)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": "name: e2erl\nnetworks: {default: {external: true, name: e2erl_default}}\n" +
		strings.NewReplacer("alpine:3.20", mirrored(t, alpine), "%EXTERNAL%", external).Replace(project)})
	p.ok("up", "-d")
	if out := p.ok("exec", "-T", "app", "sh", "-c", lookup).stdout; !resolvable(out, "database", "outside", "db") {
		t.Errorf("runwhp compose: app resolves\n%s", out)
	}
	// A link is the linking service's alone.
	if out := p.ok("exec", "-T", "db", "sh", "-c", "getent hosts database; true").stdout; out != "" {
		t.Errorf("runwhp compose: db resolves app's link: %q", out)
	}
	if out := p.ok("run", "--rm", "-T", "app", "sh", "-c", lookup).stdout; !resolvable(out, "database", "outside") {
		t.Errorf("runwhp compose run: %q", out)
	}

	// Docker Compose sends the one-off's links to the API.
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		t.Log("RUNWHP_E2E_COMPOSE_PLUGIN is not set: Docker Compose's part skipped")
		return
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	d.dok("network", "create", "rl_default")
	d.dok("run", "-d", "--name", "outside-c", "--network", "rl_default", alpine, "sleep", "1d")
	dir := buildDir(t, map[string]string{"compose.yaml": "networks: {default: {external: true, name: rl_default}}\n" + strings.ReplaceAll(project, "%EXTERNAL%", "outside-c")})
	compose := func(args ...string) result {
		t.Helper()
		return d.run(dir, nil, d.docker, append([]string{"compose", "-p", "rl"}, args...)...)
	}
	t.Cleanup(func() { compose("down", "-t", "0") })
	if r := compose("up", "-d"); r.code != 0 {
		t.Fatalf("docker compose up: %+v", r)
	}
	if r := compose("run", "--rm", "-T", "app", "sh", "-c", lookup); r.code != 0 || !resolvable(r.stdout, "database", "outside", "db") {
		t.Errorf("docker compose run while app is up: %+v", r)
	}
}

// TestVolumesFrom gives containers another's mounts: a data container
// made with create, its binds and its anonymous volume; :ro; the
// container's own -v over them; a running source with a volume to itself
// refused; and compose's volumes_from.
func TestVolumesFrom(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("bindfile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "mine"), nil, 0o644)
	dc := newName(t)
	created(t, "--name", dc, "-v", "/data", "-v", dir+":/bind:ro", "--tmpfs", "/scratch", alpine, "true")

	r := run(t, "--volumes-from", dc, alpine, "sh", "-c", "cat /bind/f; echo x > /data/x && echo dataw; touch /bind/y 2>&1; mount | grep -c ' /scratch ' || true")
	expect(t, r, "bindfile\ndataw\ntouch: /bind/y: Read-only file system\n0\n", 0)
	expect(t, run(t, "--volumes-from", dc+":ro", alpine, "sh", "-c", "cat /data/x; touch /data/z 2>&1"), "x\ntouch: /data/z: Read-only file system\n", 1)
	expect(t, run(t, "--volumes-from", dc, "-v", other+":/data", alpine, "ls", "/data"), "mine\n", 0)
	if r := run(t, "--volumes-from", "nosuch", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "No such container: nosuch") {
		t.Errorf("--volumes-from nosuch: %+v", r)
	}
	if r := run(t, "--volumes-from", dc+":bogus", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "invalid mode: bogus") {
		t.Errorf("--volumes-from :bogus: %+v", r)
	}

	// Chained: a container made with --volumes-from passes them on.
	vf := newName(t)
	created(t, "--name", vf, "--volumes-from", dc, alpine, "true")
	if r := cli(t, "inspect", "-f", "{{json .HostConfig.VolumesFrom}}", vf); r.code != 0 || r.stdout != `["`+dc+`"]`+"\n" {
		t.Errorf("inspect: %+v", r)
	}
	expect(t, run(t, "--volumes-from", vf, alpine, "cat", "/data/x", "/bind/f"), "x\nbindfile\n", 0)

	// A running container with a volume to itself is asked to restart.
	vol := newName(t)
	t.Cleanup(func() { cli(t, "volume", "rm", vol) }) // after src goes
	src := newName(t)
	detached(t, "--name", src, "-v", vol+":/v", alpine, "sleep", "60")
	if r := run(t, "--volumes-from", src, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "restart") {
		t.Errorf("--volumes-from a running source: %+v", r)
	}

	// compose's volumes_from: a service's container, and container:NAME.
	s := newOwnStore(t)
	s.ok(append([]string{"create", "--name", "e2e-dc", "-v", "/fromc"}, withFlags([]string{mirrored(t, alpine), "true"})...)...)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2evf
services:
  data:
    image: "%ALPINE%"
    init: true
    command: [sh, -c, "echo hi > /d/f; exec sleep 1d"]
    volumes: [shared:/d]
  app:
    image: "%ALPINE%"
    init: true
    command: [sleep, 1d]
    volumes_from: [data, "container:e2e-dc:ro"]
    depends_on: [data]
volumes:
  shared: {}
`)})
	p.ok("up", "-d")
	if out := p.ok("exec", "-T", "app", "sh", "-c", "for i in $(seq 50); do [ -f /d/f ] && break; sleep 0.1; done; cat /d/f; touch /fromc/x 2>&1; true").stdout; out != "hi\ntouch: /fromc/x: Read-only file system\n" {
		t.Errorf("compose volumes_from: %q", out)
	}
}

// TestMacAddress gives containers MACs of their own: the guest's NIC has
// it, peers reach it by it through ARP, its link-local address follows it,
// the default network's NAT learns it, and inspect shows it.
func TestMacAddress(t *testing.T) {
	parallel(t)
	net := newNetworkWith(t, "--ipv6")
	const mac = "02:00:00:e2:e0:01"
	srv := serving(t, "--network", net, "--mac-address", mac)
	waitServing(t, net, srv)
	expect(t, cli(t, "exec", srv, "sh", "-c", "cat /sys/class/net/eth0/address; ip -6 addr show eth0 | grep -o 'fe80::[0-9a-f:]*'"),
		mac+"\nfe80::ff:fee2:e001\n", 0)
	if r := run(t, "--network", net, alpine, "sh", "-c", "ping -c1 -W2 "+srv+" >/dev/null && ip neigh"); r.code != 0 || !strings.Contains(r.stdout, "lladdr "+mac+" ") {
		t.Errorf("a peer's neighbour cache: %+v", r)
	}
	if r := cli(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.MacAddress}}{{end}}", srv); r.code != 0 || r.stdout != mac+"\n" {
		t.Errorf("inspect: %+v", r)
	}
	expect(t, run(t, "--network", "name="+net+",mac-address=02:00:00:e2:e0:02", alpine, "cat", "/sys/class/net/eth0/address"), "02:00:00:e2:e0:02\n", 0)
	if r := run(t, "--network", net, "--mac-address", mac, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "another container's on the network") {
		t.Errorf("a MAC another container has: %+v", r)
	}
	for bad, text := range map[string]string{"zz": "zz is not a valid mac address", "01:00:00:e2:e0:01": "multicast"} {
		if r := run(t, "--mac-address", bad, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, text) {
			t.Errorf("--mac-address %s: %+v", bad, r)
		}
	}

	// The default network: the NAT forwards a published port to it.
	pub := serving(t, "--mac-address", "02:00:00:e2:e0:03", "-p", "127.0.0.1::5000")
	expect(t, cli(t, "exec", pub, "cat", "/sys/class/net/eth0/address"), "02:00:00:e2:e0:03\n", 0)
	if got := tcpBody(t, "127.0.0.1:"+portOf(t, pub, "5000")); got != pub+"\n" {
		t.Errorf("the published port of a container with its own MAC: %q", got)
	}
}

// TestCPUSet runs containers on host CPUs of their choice: a vCPU for
// each, each vCPU's thread on the set, which update narrows and widens.
func TestCPUSet(t *testing.T) {
	parallel(t)
	if runtime.NumCPU() < 6 {
		t.Skipf("needs 6 logical processors; this machine has %d", runtime.NumCPU())
	}
	expect(t, run(t, "--cpus", "2", "--cpuset-cpus", "2,5", alpine, "sh", "-c", "nproc; grep -c ^processor /proc/cpuinfo"), "2\n2\n", 0)
	// --cpus asks fewer.
	expect(t, run(t, "--cpus", "1", "--cpuset-cpus", "2,5", alpine, "nproc"), "1\n", 0)

	name := newName(t)
	detached(t, "--name", name, "--cpus", "2", "--cpuset-cpus", "2,5", alpine, "sleep", "120")
	pid := waitStatus(t, name, "running", 10*time.Second).Pid
	pinned := func(mask uintptr) int {
		t.Helper()
		n, err := threadsWithAffinity(uint32(pid), mask)
		if err != nil {
			t.Fatalf("threads of %d: %v", pid, err)
		}
		return n
	}
	if n := pinned(1<<2 | 1<<5); n < 2 {
		t.Errorf("%d threads of the container's runwhp have CPUs 2 and 5 alone, want its 2 vCPUs'", n)
	}
	if r := cli(t, "inspect", "-f", "{{.HostConfig.CpusetCpus}}", name); r.stdout != "2,5\n" {
		t.Errorf("inspect: %+v", r)
	}

	// A narrower set: the threads move, and the guest holds the
	// container to as many vCPUs.
	if r := cli(t, "update", "--cpuset-cpus", "5", name); r.code != 0 {
		t.Fatalf("update --cpuset-cpus 5: %+v", r)
	}
	expect(t, cli(t, "exec", name, "sh", "-c", "nproc; cat /sys/fs/cgroup/cpuset.cpus"), "1\n0\n", 0)
	if n := pinned(1 << 5); n < 2 {
		t.Errorf("after update: %d threads have CPU 5 alone", n)
	}
	// And wider again.
	if r := cli(t, "update", "--cpuset-cpus", "1,2,5", name); r.code != 0 {
		t.Fatalf("update --cpuset-cpus 1,2,5: %+v", r)
	}
	expect(t, cli(t, "exec", name, "nproc"), "2\n", 0)
	if n := pinned(1<<1 | 1<<2 | 1<<5); n < 2 {
		t.Errorf("after widening: %d threads have CPUs 1, 2 and 5", n)
	}

	expect(t, run(t, "--cpuset-mems", "0", alpine, "true"), "", 0)
	for _, c := range []struct{ flag, value, text string }{
		{"--cpuset-mems", "64", "Requested memory nodes are not available - requested 64, available: "},
		{"--cpuset-cpus", "0-999", "Requested CPUs are not available - requested 0-999, available: 0-"},
		{"--cpuset-cpus", "x", "Invalid value x for cpuset cpus: invalid format: x"},
		{"--cpuset-cpus", "3-1", "Invalid value 3-1 for cpuset cpus: invalid format: 3-1"},
	} {
		if r := run(t, c.flag, c.value, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, c.text) {
			t.Errorf("%s %s: %+v", c.flag, c.value, r)
		}
	}
}

// threadsWithAffinity counts the threads of process pid whose affinity is
// mask, in processor group 0.
func threadsWithAffinity(pid uint32, mask uintptr) (int, error) {
	getAffinity := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetThreadGroupAffinity")
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(snap)
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	n := 0
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_QUERY_LIMITED_INFORMATION, false, te.ThreadID)
		if err != nil {
			continue
		}
		var ga struct {
			Mask     uintptr
			Group    uint16
			Reserved [3]uint16
		}
		if ok, _, _ := getAffinity.Call(uintptr(h), uintptr(unsafe.Pointer(&ga))); ok != 0 && ga.Group == 0 && ga.Mask == mask {
			n++
		}
		windows.CloseHandle(h)
	}
	return n, nil
}

// TestDomainname sets containers' domain names: the UTS name, hostname -f
// through /etc/hosts, on the default network and a user-defined one, in
// exec, and through the API and compose.
func TestDomainname(t *testing.T) {
	parallel(t)
	expect(t, run(t, "--hostname", "web", "--domainname", "example.com", alpine, "sh", "-c",
		"hostname; hostname -d; hostname -f; cat /proc/sys/kernel/domainname; uname -n"),
		"web\nexample.com\nweb.example.com\nexample.com\nweb\n", 0)
	net := newNetwork(t)
	if r := run(t, "--network", net, "--hostname", "web", "--domainname", "example.com", alpine, "sh", "-c", "grep -c 'web.example.com web$' /etc/hosts; hostname -f"); r.code != 0 || r.stdout != "1\nweb.example.com\n" {
		t.Errorf("on a user-defined network: %+v", r)
	}
	name := newName(t)
	detached(t, "--name", name, "--domainname", "ex.org", alpine, "sleep", "60")
	expect(t, cli(t, "exec", name, "hostname", "-d"), "ex.org\n", 0)
	if r := cli(t, "inspect", "-f", "{{.Config.Domainname}}", name); r.stdout != "ex.org\n" {
		t.Errorf("inspect: %+v", r)
	}

	d := newDockerAPI(t)
	d.image(alpine)
	if out := d.dok("run", "--rm", "--hostname", "h", "--domainname", "api.test", alpine, "hostname", "-f"); out != "h.api.test\n" {
		t.Errorf("docker run --domainname: %q", out)
	}

	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2edom
services:
  web: {image: "%ALPINE%", hostname: h, domainname: compose.test, command: [hostname, -f]}
`)})
	if out := p.ok("run", "--rm", "-T", "web").stdout; out != "h.compose.test\n" {
		t.Errorf("compose domainname: %q", out)
	}
}
