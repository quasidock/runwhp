//go:build windows

package e2e

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Host networking (--network host), as Docker Desktop gives it: the ports
// the container listens on are the host's loopback's, its localhost
// reaches the host's services, and host-network containers reach each
// other through it.

// readFrom dials addr and reads what its server says, until it closes.
func readFrom(addr string) (string, error) {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	return string(b), err
}

// waitRead reads from addr until its server says want: a port is
// published once the container listens, a moment later.
func waitRead(t *testing.T, addr, want string) {
	t.Helper()
	var got string
	var err error
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got, err = readFrom(addr); err == nil && got == want {
			return
		}
	}
	t.Errorf("%s: read %q, %v; want %q", addr, got, err, want)
}

// waitRefused dials addr until the host refuses it: the port has gone.
func waitRefused(t *testing.T, addr string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return
		}
		c.Close()
	}
	t.Errorf("%s is still served", addr)
}

// hostServer6 serves body at / on the host's ::1 alone.
func hostServer6(t *testing.T, body string) (port string) {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// hostUDPEcho answers each datagram on the host's 127.0.0.1 upper-cased.
func hostUDPEcho(t *testing.T) (port string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, a, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			pc.WriteTo([]byte(strings.ToUpper(string(buf[:n]))), a)
		}
	}()
	return strconv.Itoa(pc.LocalAddr().(*net.UDPAddr).Port)
}

// listenScript waits until the container listens on port, as /proc/net
// shows it, before it goes on: a connect to localhost before then would
// reach the host's.
func listenScript(port string) string {
	p, _ := strconv.Atoi(port)
	return fmt.Sprintf(`until grep -qE ":%04X [0-9A-F]+:0000 0A" /proc/net/tcp /proc/net/tcp6; do sleep 0.05; done`, p)
}

// hostNetServers is a container's servers, on the ports its arguments
// give: TCP on 0.0.0.0, on 127.0.0.1 alone, and on [::] for both
// families; a UDP echo; and a TCP server that answers once, then closes.
const hostNetServers = `
import socket, sys, threading
wide, loop, six, udp, once = map(int, sys.argv[1:])
def serve(fam, addr, tag, count=0):
    s = socket.socket(fam, socket.SOCK_STREAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if fam == socket.AF_INET6:
        s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    s.bind(addr)
    s.listen(16)
    n = 0
    while not count or n < count:
        c, _ = s.accept()
        c.sendall(tag)
        c.close()
        n += 1
    s.close()
def echo(port):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind(("0.0.0.0", port))
    while True:
        d, a = s.recvfrom(65535)
        s.sendto(d.upper(), a)
for args in [(socket.AF_INET, ("0.0.0.0", wide), b"wide\n"), (socket.AF_INET, ("127.0.0.1", loop), b"loop\n"),
             (socket.AF_INET6, ("::", six), b"six\n"), (socket.AF_INET, ("0.0.0.0", once), b"once\n", 1)]:
    threading.Thread(target=serve, args=args, daemon=True).start()
threading.Thread(target=echo, args=(udp,), daemon=True).start()
threading.Event().wait()
`

// TestHostNetworkPublish reaches a host-network container's servers on
// the host's loopback with no -p: on any address, on 127.0.0.1 alone, and
// on [::], at 127.0.0.1 and [::1]; a UDP server bound to its port; and a
// port that goes once its server closes. -p is discarded with Docker's
// warning, and port lists nothing.
func TestHostNetworkPublish(t *testing.T) {
	parallel(t)
	runwhp(t)
	wide, loop, six, once := freePort(t), freePort(t), freePort(t), freePort(t)
	udp := freeUDPPort(t)
	name := newName(t)
	r := cli(t, append([]string{"run", "-d"}, withFlags([]string{"--name", name, "--network", "host", "-p", "8080:80",
		"python:3.12-slim", "python3", "-c", hostNetServers, wide, loop, six, udp, once})...)...)
	if r.code != 0 || !strings.Contains(r.stderr, "WARNING: Published ports are discarded when using host network mode") {
		t.Fatalf("run -d: %+v", r)
	}
	addrs := []string{"127.0.0.1"}
	if hostIPv6() {
		addrs = append(addrs, "::1")
	}
	for _, a := range addrs {
		for _, s := range []struct{ port, want string }{{wide, "wide\n"}, {loop, "loop\n"}, {six, "six\n"}} {
			waitRead(t, net.JoinHostPort(a, s.port), s.want)
		}
	}
	if got := askUDP(t, "127.0.0.1:"+udp, "hello"); got != "HELLO" {
		t.Errorf("UDP: %q", got)
	}
	waitRead(t, "127.0.0.1:"+once, "once\n")
	waitRefused(t, "127.0.0.1:"+once)
	if r := cli(t, "port", name); r.code != 0 || r.stdout != "" {
		t.Errorf("port: %+v", r)
	}
}

// hostNetClient is a container's client of the host's servers: an HTTP one
// at localhost and 127.0.0.1, the peer its socket names, a UDP echo and
// whence its answer came, a server on ::1 alone, and last its own server
// on the HTTP server's port, which wins over the host's.
const hostNetClient = `
import socket, sys, urllib.request
port, uport, v6port = sys.argv[1:]
get = lambda url: urllib.request.urlopen(url, timeout=10).read().decode()
print(get(f"http://localhost:{port}/"), end="")
print(get(f"http://127.0.0.1:{port}/"), end="")
c = socket.create_connection(("127.0.0.1", int(port)), timeout=10)
print(c.getpeername()[0])
c.close()
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
u.settimeout(5)
u.sendto(b"ping", ("127.0.0.1", int(uport)))
d, a = u.recvfrom(100)
print(d.decode(), a[0], a[1] == int(uport))
if v6port != "-":
    print(get(f"http://[::1]:{v6port}/"), end="")
    print(get(f"http://localhost:{v6port}/"), end="")
s = socket.socket()
s.bind(("127.0.0.1", int(port)))
s.listen(1)
c = socket.create_connection(("127.0.0.1", int(port)), timeout=10)
a, _ = s.accept()
a.sendall(b"mine\n")
a.close()
print(c.recv(10).decode(), end="")
`

// TestHostNetworkLocalhost reaches the host's servers at the container's
// localhost: on 127.0.0.1, on ::1 alone, and a UDP echo, whose answer, as
// the connection's peer, comes from the loopback asked. The container's
// own server on a port wins over the host's.
func TestHostNetworkLocalhost(t *testing.T) {
	parallel(t)
	runwhp(t)
	port := hostServer(t, []byte("host\n"))
	uport := hostUDPEcho(t)
	v6port, want := "-", "host\nhost\n127.0.0.1\nPING 127.0.0.1 True\n"
	if hostIPv6() {
		v6port = hostServer6(t, "host6\n")
		want += "host6\nhost6\n"
	}
	r := run(t, "--network", "host", "python:3.12-slim", "python3", "-c", hostNetClient, port, uport, v6port)
	expect(t, r, want+"mine\n", 0)
}

// manyConnections connects to the container's own server on 127.0.0.1
// 5000 times, each connection closed at once, as a busy client of it would
// in a minute: each stays in conntrack for two minutes after it closes,
// where init's nat chains have conntrack follow the guest's connections.
const manyConnections = `
import socket, time
socket.setdefaulttimeout(5)
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(128)
port = s.getsockname()[1]
time.sleep(0.5)
for i in range(5000):
    try:
        c = socket.create_connection(("127.0.0.1", port))
    except Exception as e:
        print("connect", i, e)
        break
    a, _ = s.accept()
    a.close()
    c.close()
else:
    print("5000 connects")
`

// TestConntrackRoom makes 5000 connections in a guest whose nat chains
// have conntrack follow them: on a user-defined network, for the embedded
// DNS, and on the host network, for a server on 127.0.0.1 alone, whose
// listen adds one. The table the kernel sizes for a small guest's memory
// held 2048, and dropped connections past them.
func TestConntrackRoom(t *testing.T) {
	parallel(t)
	runwhp(t)
	for _, net := range []string{newNetwork(t), "host"} {
		r := run(t, "--network", net, "python:3.12-slim", "python3", "-c", manyConnections)
		if r.code != 0 || r.stdout != "5000 connects\n" {
			t.Errorf("on %s: %+v", net, r)
		}
	}
}

// TestHostNetworkBetween reaches one host-network container's server from
// another's localhost, through the host.
func TestHostNetworkBetween(t *testing.T) {
	parallel(t)
	runwhp(t)
	port := freePort(t)
	detached(t, "--name", newName(t), "--network", "host", alpine, "nc", "-lk", "-p", port, "-e", "echo", "from-a")
	waitRead(t, "127.0.0.1:"+port, "from-a\n")
	r := run(t, "--network", "host", alpine, "nc", "-w", "5", "localhost", port)
	expect(t, r, "from-a\n", 0)
}

// TestHostNetworkConflict runs a server on a port the host holds: the
// container's own clients reach it, the host's port stays the host's, and
// runwhp says why it was not published.
func TestHostNetworkConflict(t *testing.T) {
	parallel(t)
	runwhp(t)
	port := hostServer(t, []byte("host\n"))
	r := run(t, "--network", "host", alpine, "sh", "-c",
		"nc -lk -p "+port+" -e echo mine & "+listenScript(port)+"; nc -w 5 127.0.0.1 "+port+"; sleep 1")
	if r.code != 0 || r.stdout != "mine\n" || !strings.Contains(r.stderr, "host network: port "+port+"/tcp stays the container's own") {
		t.Errorf("%+v", r)
	}
	resp, err := http.Get("http://127.0.0.1:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "host\n" {
		t.Errorf("the host's port served %q", b)
	}
}

// TestHostNetworkFiles checks a host-network container's files, the
// refusals Docker gives, and how state and the network commands show it.
func TestHostNetworkFiles(t *testing.T) {
	parallel(t)
	runwhp(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	r := run(t, "--network", "host", "--add-host", "extra:10.9.8.7", alpine, "sh", "-c", "hostname; cat /etc/hostname /etc/hosts /etc/resolv.conf")
	if r.code != 0 || !strings.HasPrefix(r.stdout, host+"\n"+host+"\n") {
		t.Errorf("hostname: %+v", r)
	}
	for _, line := range []string{"127.0.0.1\tlocalhost\n", "10.9.8.7\textra\n", "127.0.1.1\t" + host + "\n", "nameserver "} {
		if !strings.Contains(r.stdout, line) {
			t.Errorf("no %q in\n%s", line, r.stdout)
		}
	}
	r = run(t, "--network", "host", "--hostname", "mine", alpine, "sh", "-c", "hostname; grep 127.0.1.1 /etc/hosts")
	expect(t, r, "mine\n127.0.1.1\tmine\n", 0)

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--network", "none"}, "conflicting options: cannot attach both user-defined and non-user-defined network-modes"},
		{[]string{"--network-alias", "x"}, "network-scoped aliases are only supported for user-defined networks"},
		{[]string{"--ip", "10.0.2.20"}, "user-specified IP address is supported on user-defined networks only"},
		{[]string{"--sysctl", "net.ipv4.ip_forward=1"}, `sysctl "net.ipv4.ip_forward" not allowed in host network namespace`},
	} {
		r := run(t, append(append([]string{"--network", "host"}, c.args...), alpine, "true")...)
		if r.code != 125 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%q: %+v; want %q", c.args, r, c.want)
		}
	}

	name := newName(t)
	detached(t, "--name", name, "--network", "host", alpine, "sleep", "600")
	if s := stateOf(t, name); s.NetworkMode != "host" || len(s.Ports) != 0 {
		t.Errorf("state: %+v", s)
	}
	if r := cli(t, "port", name); r.code != 0 || r.stdout != "" {
		t.Errorf("port: %+v", r)
	}
	if r := cli(t, "network", "ls"); !slices.ContainsFunc(lines(r.stdout), func(l string) bool {
		f := strings.Fields(l)
		return len(f) == 4 && f[1] == "host" && f[2] == "host" && f[3] == "local"
	}) {
		t.Errorf("network ls:\n%s", r.stdout)
	}
	if r := cli(t, "network", "inspect", "host"); r.code != 0 || !strings.Contains(r.stdout, `"Name": "`+name+`"`) || !strings.Contains(r.stdout, `"Driver": "host"`) {
		t.Errorf("network inspect host: %+v", r)
	}
	if r := cli(t, "network", "connect", newNetwork(t), name); r.code == 0 || !strings.Contains(r.stderr, "container sharing network namespace with another container or host cannot be connected to any other network") {
		t.Errorf("network connect: %+v", r)
	}
	if r := cli(t, "network", "disconnect", "host", name); r.code == 0 || !strings.Contains(r.stderr, "cannot disconnect container from host network - container was created in host network mode") {
		t.Errorf("network disconnect: %+v", r)
	}
	other := newName(t)
	detached(t, "--name", other, alpine, "sleep", "600")
	if r := cli(t, "network", "connect", "host", other); r.code == 0 || !strings.Contains(r.stderr, "cannot connect container to host network - container must be created in host network mode") {
		t.Errorf("network connect host: %+v", r)
	}
}

// TestHostNetworkMember runs a member of a host-network container's
// network: its server is published, and its localhost reaches the host.
func TestHostNetworkMember(t *testing.T) {
	parallel(t)
	runwhp(t)
	name := newName(t)
	detached(t, "--name", name, "--network", "host", alpine, "sleep", "600")
	port := freePort(t)
	detached(t, "--name", newName(t), "--network", "container:"+name, alpine, "nc", "-lk", "-p", port, "-e", "echo", "member")
	waitRead(t, "127.0.0.1:"+port, "member\n")
	hport := hostServer(t, []byte("host\n"))
	r := run(t, "--network", "container:"+name, alpine, "wget", "-qO-", "http://localhost:"+hport+"/")
	expect(t, r, "host\n", 0)
}

// TestHostNetworkDockerCLI runs host-network containers with the docker
// CLI and docker-py, builds with the classic builder's --network host,
// and checks inspect's shapes.
func TestHostNetworkDockerCLI(t *testing.T) {
	parallel(t)
	d := clientsAPI(t)
	port := hostServer(t, []byte("host\n"))
	if got := d.dok("run", "--rm", "--network", "host", alpine, "wget", "-qO-", "http://localhost:"+port+"/"); got != "host\n" {
		t.Errorf("run: %q", got)
	}
	sport := freePort(t)
	r := d.docker1("run", "-d", "--name", "hn", "--network", "host", "-p", "8080:80", alpine, "nc", "-lk", "-p", sport, "-e", "echo", "cli")
	if r.code != 0 || !strings.Contains(r.stderr, "WARNING: Published ports are discarded when using host network mode") {
		t.Fatalf("run -d: %+v", r)
	}
	waitRead(t, "127.0.0.1:"+sport, "cli\n")
	got := d.dok("inspect", "-f", `{{.HostConfig.NetworkMode}} {{json .NetworkSettings.Ports}} {{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}`, "hn")
	if got != "host {} host \n" {
		t.Errorf("inspect: %q", got)
	}
	if got := d.dok("port", "hn"); got != "" {
		t.Errorf("port: %q", got)
	}

	// The classic builder: buildx is not installed.
	dir := buildDir(t, map[string]string{"Dockerfile": "FROM " + alpine + "\nRUN wget -qO /got http://127.0.0.1:" + port + "/\n"})
	d.dok("build", "--network", "host", "-t", "hn-build:1", dir)
	if got := d.dok("run", "--rm", "hn-build:1", "cat", "/got"); got != "host\n" {
		t.Errorf("built: %q", got)
	}

	python := os.Getenv("RUNWHP_E2E_PYTHON")
	if python == "" {
		return
	}
	script := fmt.Sprintf(`import docker, sys
out = docker.from_env().containers.run("alpine:3.20", ["wget", "-qO-", "http://localhost:%s/"], network_mode="host", remove=True)
sys.stdout.buffer.write(out)`, port)
	if r := d.run(t.TempDir(), nil, python, "-I", "-c", script); r.code != 0 || r.stdout != "host\n" {
		t.Errorf("docker-py: %+v", r)
	}
}

// TestHostNetworkCompose runs a network_mode: host service with runwhp's
// compose: its ports: are discarded with Docker Compose's warning, and the
// port it listens on is the host's.
func TestHostNetworkCompose(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	port := freePort(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `
services:
  web:
    image: %ALPINE%
    network_mode: host
    ports: ["8080:80"]
    command: [nc, -lk, -p, "`+port+`", -e, echo, compose]
`)})
	r := p.ok("up", "-d")
	if !strings.Contains(r.stderr, `service "web": Published ports are discarded when using host network mode`) {
		t.Errorf("up -d: %+v", r)
	}
	waitRead(t, "127.0.0.1:"+port, "compose\n")
	p.ok("down", "-t", "0")
	waitRefused(t, "127.0.0.1:"+port)
}

// TestHostNetworkDockerCompose runs a network_mode: host service with
// Docker Compose through the API.
func TestHostNetworkDockerCompose(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	port := freePort(t)
	dir := buildDir(t, map[string]string{"compose.yaml": "services:\n  web:\n    image: alpine:3.20\n    network_mode: host\n" +
		"    command: [nc, -lk, -p, \"" + port + "\", -e, echo, plugin]\n"})
	if r := d.run(dir, nil, d.docker, "compose", "-p", "hn", "up", "-d"); r.code != 0 {
		t.Fatalf("up -d: %+v", r)
	}
	waitRead(t, "127.0.0.1:"+port, "plugin\n")
	if r := d.run(dir, nil, d.docker, "compose", "-p", "hn", "down", "-t", "0"); r.code != 0 {
		t.Errorf("down: %+v", r)
	}
}

// TestHostNetworkBuild builds with runwhp's builder: RUN --network=host
// needs --allow network.host, as with BuildKit, and reaches the host's
// localhost; build --network host runs every step there; a default step's
// 127.0.0.1 stays its own.
func TestHostNetworkBuild(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)
	port := hostServer(t, []byte("host\n"))
	flagged := buildDir(t, map[string]string{"Dockerfile": "FROM " + base + "\nRUN --network=host wget -qO /got http://localhost:" + port + "/\n"})
	if r := s.cli("", "build", flagged); r.code != 1 || !strings.Contains(r.stderr, "network.host is not allowed") {
		t.Errorf("not granted: %+v", r)
	}
	s.ok("build", "--allow", "network.host", "-t", "hn:1", flagged)
	if got := s.ok("run", "--rm", "hn:1", "cat", "/got").stdout; got != "host\n" {
		t.Errorf("RUN --network=host fetched %q", got)
	}
	plain := buildDir(t, map[string]string{"Dockerfile": "FROM " + base + "\nRUN wget -T 5 -qO /got http://127.0.0.1:" + port + "/\n"})
	if r := s.cli("", "build", plain); r.code != 1 {
		t.Errorf("a default step reached the host's loopback: %+v", r)
	}
	s.ok("build", "--network", "host", "-t", "hn:2", plain)
	if got := s.ok("run", "--rm", "hn:2", "cat", "/got").stdout; got != "host\n" {
		t.Errorf("build --network host fetched %q", got)
	}
}

// TestHostNetworkBuildx builds with BuildKit, through buildx: network=host
// steps, granted as Docker grants them, reach the host's localhost; the
// others' 127.0.0.1 stays the builder's.
func TestHostNetworkBuildx(t *testing.T) {
	parallel(t)
	d := buildxAPI(t)
	port := hostServer(t, []byte("host\n"))
	flagged := buildDir(t, map[string]string{"Dockerfile": "FROM alpine:3.20\nRUN --network=host wget -qO /got http://localhost:" + port + "/\n"})
	if r := d.docker1("buildx", "build", flagged); r.code == 0 || !strings.Contains(r.stderr, "network.host is not allowed") {
		t.Errorf("not granted: %+v", r)
	}
	d.dok("buildx", "build", "--allow", "network.host", "-t", "hnx:1", flagged)
	if got := d.dok("run", "--rm", "hnx:1", "cat", "/got"); got != "host\n" {
		t.Errorf("RUN --network=host fetched %q", got)
	}
	plain := buildDir(t, map[string]string{"Dockerfile": "FROM alpine:3.20\nRUN wget -T 5 -qO /got http://127.0.0.1:" + port + "/\n"})
	if r := d.docker1("buildx", "build", plain); r.code == 0 {
		t.Errorf("a default step reached the host's loopback: %+v", r)
	}
	d.dok("buildx", "build", "--network", "host", "-t", "hnx:2", plain)
	if got := d.dok("run", "--rm", "hnx:2", "cat", "/got"); got != "host\n" {
		t.Errorf("build --network host fetched %q", got)
	}
}

// TestNerdctlHostNetwork runs nerdctl's containers on the host's network
// through io.runwhp.network=host: the host's name, its localhost, the
// ports it listens on; -p is refused.
func TestNerdctlHostNetwork(t *testing.T) {
	e := newNerdctl(t)
	img := e.pull(alpine)
	host, _ := os.Hostname()
	port := hostServer(t, []byte("host\n"))
	r := e.run("", "--rm", "--annotation", "io.runwhp.network=host", img, "sh", "-c", "hostname; wget -qO- http://localhost:"+port+"/")
	if r.code != 0 || r.stdout != host+"\nhost\n" {
		t.Errorf("run: %+v", r)
	}
	sport := freePort(t)
	e.ok(append(append([]string{"run", "-d", "--name", "hn"}, nerdctlRun...), "--annotation", "io.runwhp.network=host", img,
		"nc", "-lk", "-p", sport, "-e", "echo", "nerdctl")...)
	waitRead(t, "127.0.0.1:"+sport, "nerdctl\n")
	if r := e.run("", "--rm", "-p", "127.0.0.1:"+freePort(t)+":80", "--annotation", "io.runwhp.network=host", img, "true"); r.code == 0 ||
		!strings.Contains(r.stderr, "io.runwhp.network=host cannot be combined with -p") {
		t.Errorf("-p: %+v", r)
	}
}
