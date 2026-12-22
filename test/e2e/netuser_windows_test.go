//go:build windows

package e2e

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// newNetwork makes a network of the test's own, removed when the test
// ends, after its containers.
func newNetwork(t *testing.T) string {
	t.Helper()
	var b [4]byte
	rand.Read(b[:])
	name := "e2e-net-" + hex.EncodeToString(b[:])
	if r := cli(t, "network", "create", name); r.code != 0 {
		t.Fatalf("network create: %+v", r)
	}
	t.Cleanup(func() {
		if r := cli(t, "network", "rm", name); r.code != 0 {
			t.Errorf("removing network %s after the test: %+v", name, r)
		}
	})
	return name
}

// serving runs a container in the background on the networks given in
// args, answering each TCP connection on port 5000 with its name, and
// returns that name.
func serving(t *testing.T, args ...string) string {
	t.Helper()
	name := newName(t)
	detached(t, append(append([]string{"--name", name}, args...), alpine, "sh", "-c", "nc -lk -p 5000 -e echo "+name)...)
	return name
}

// waitServing waits until a client on network net can reach name's port
// 5000, as a container in the background may not listen yet.
func waitServing(t *testing.T, net, name string) {
	t.Helper()
	r := run(t, "--network", net, alpine, "sh", "-c",
		"for i in $(seq 50); do r=$(nc -w 1 "+name+" 5000 </dev/null) && [ -n \"$r\" ] && exit 0; sleep 0.2; done; exit 1")
	if r.code != 0 {
		t.Fatalf("%s never answered on %s: %+v", name, net, r)
	}
}

type networkStateJSON struct {
	NetworkMode string `json:"networkMode"`
	Networks    map[string]struct {
		IPAddress  string   `json:"ipAddress"`
		MacAddress string   `json:"macAddress"`
		Gateway    string   `json:"gateway"`
		DNSNames   []string `json:"dnsNames"`
	} `json:"networks"`
}

func networksOf(t *testing.T, ref string) networkStateJSON {
	t.Helper()
	r := cli(t, "state", ref)
	var s networkStateJSON
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &s) != nil {
		t.Fatalf("state %s: %+v", ref, r)
	}
	return s
}

func TestUserNetworkCommands(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	id := strings.TrimSpace(s.ok("network", "create", "front").stdout)
	if len(id) != 64 {
		t.Fatalf("create printed %q", id)
	}
	for args, want := range map[string]string{
		"network create front":             "network with name front already exists",
		"network create bridge":            "operation is not permitted on predefined bridge network",
		"network create -d macvlan back":   "network driver macvlan is not supported",
		"network create --ipv4=false back": "IPv4 or IPv6 must be enabled",
		"network rm user":                  "operation is not permitted on predefined user network",
		"network rm nosuch":                "network nosuch not found",
		"network inspect nosuch":           "network nosuch not found",
	} {
		if r := s.cli("", strings.Fields(args)...); r.code != 1 || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: %+v, want %q", args, r, want)
		}
	}
	ls := s.ok("network", "ls").stdout
	// Docker's table: by name, columns at least 10 wide.
	if want := "NETWORK ID     NAME      DRIVER    SCOPE\n" + id[:12] + "   front     bridge    local\n"; !strings.HasPrefix(ls, want) ||
		!strings.Contains(ls, "   none      null      local\n") || !strings.Contains(ls, "   user      user      local\n") ||
		!strings.Contains(ls, "   host      host      local\n") {
		t.Errorf("ls:\n%s", ls)
	}
	if q := s.ok("network", "ls", "-q", "--no-trunc").stdout; !strings.HasPrefix(q, id+"\n") || strings.Count(q, "\n") != 4 {
		t.Errorf("ls -q --no-trunc:\n%s", q)
	}

	// A running container shows in inspect, and keeps the network from
	// being removed; once it has stopped, it does not.
	name := "web"
	s.ok(append([]string{"run", "-d", "--name", name, "--network", "front"}, withFlags([]string{mirrored(t, alpine), "sleep", "300"})...)...)
	var nets []struct {
		Name, Id, Driver string
		IPAM             struct {
			Config []struct{ Subnet, Gateway string }
		}
		Containers map[string]struct{ Name, MacAddress, IPv4Address string }
	}
	r := s.ok("network", "inspect", "front")
	if err := json.Unmarshal([]byte(r.stdout), &nets); err != nil || len(nets) != 1 {
		t.Fatalf("inspect: %v\n%s", err, r.stdout)
	}
	n := nets[0]
	if n.Name != "front" || n.Id != id || n.Driver != "bridge" || len(n.IPAM.Config) != 1 || !strings.HasSuffix(n.IPAM.Config[0].Subnet, ".0.0/16") || len(n.Containers) != 1 {
		t.Errorf("inspect: %+v", n)
	}
	for _, c := range n.Containers {
		if c.Name != name || !strings.HasSuffix(c.IPv4Address, ".0.2/16") || !strings.HasPrefix(c.MacAddress, "02:42:") {
			t.Errorf("container in inspect: %+v", c)
		}
	}
	if r := s.cli("", "network", "rm", "front"); r.code != 1 || !strings.Contains(r.stderr, `network front has active endpoints (name:"web"`) {
		t.Errorf("rm with a running member: %+v", r)
	}
	if r := s.cli("y\n", "network", "prune"); !strings.Contains(r.stderr, "remove all custom networks not used by at least one container") || r.stdout != "" {
		t.Errorf("prune with a running member: %+v", r)
	}
	s.ok("stop", "-t", "0", name)
	if r := s.ok("network", "prune", "-f"); r.stdout != "Deleted Networks:\nfront\n\n" {
		t.Errorf("prune: %q", r.stdout)
	}
	// The stopped container keeps the network's name, and fails to start
	// without it, as with Docker.
	if r := s.cli("", "start", name); r.code == 0 || !strings.Contains(r.stderr, "network front not found") {
		t.Errorf("start without its network: %+v", r)
	}
}

func TestUserNetworkByName(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	server := serving(t, "--network", net, "--network-alias", "srv", "--hostname", "srvhost")
	waitServing(t, net, server)
	short := stateOf(t, server).ID[:12]
	ip := networksOf(t, server).Networks[net].IPAddress
	if want := subnetAddr(t, net, 2); ip != want {
		t.Errorf("first address %q, want %s", ip, want)
	}

	// By name, in any case, alias, short ID, hostname, NAME.NETWORK and
	// address; and ping, which only containers on a network answer.
	script := ""
	for _, n := range []string{server, strings.ToUpper(server), "srv", short, "srvhost", server + "." + net, ip} {
		script += "echo $(nc -w 2 " + n + " 5000 </dev/null); "
	}
	script += "ping -c 2 -W 2 srv >/dev/null && echo pinged; nslookup " + ip + " | grep -o 'name = .*'; grep -c . /etc/hosts; cat /etc/resolv.conf"
	r := run(t, "--network", net, alpine, "sh", "-c", script)
	want := strings.Repeat(server+"\n", 7) + "pinged\nname = " + server + "." + net + "\n7\nnameserver 127.0.0.11\noptions ndots:0\n"
	expect(t, r, want, 0)

	// 20 MB each way, and a UDP datagram.
	data := make([]byte, 20<<20)
	rand.Read(data)
	sum := sha256.Sum256(data)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "data"), data, 0o644)
	sink := newName(t)
	detached(t, "--name", sink, "--network", net, alpine, "sh", "-c",
		"nc -lu -p 6001 > /tmp/udp & nc -lk -p 6002 -e sh -c 'cat /tmp/sum /tmp/udp' & nc -l -p 6000 | sha256sum > /tmp/sum; wait")
	r = run(t, "--network", net, "-v", dir+":/data:ro", alpine, "sh", "-c",
		"for i in $(seq 50); do nc -w 1 -z "+sink+" 6002 && break; sleep 0.2; done; nc -w 3 "+sink+" 6000 < /data/data; echo datagram | nc -u -w 1 "+sink+" 6001; "+
			"for i in $(seq 25); do out=$(nc -w 2 "+sink+" 6002 </dev/null 2>/dev/null); case \"$out\" in *datagram*) echo \"$out\"; exit 0;; esac; sleep 0.2; done; echo \"$out\"")
	expect(t, r, hex.EncodeToString(sum[:])+"  -\ndatagram\n", 0)
	r = run(t, "--network", net, alpine, "sh", "-c", "nc -w 5 "+sink+" 7000 </dev/null; echo $?")
	if !strings.HasSuffix(r.stdout, "1\n") {
		t.Errorf("a closed port: %+v", r)
	}
}

// dnsOverTCP asks a DNS server over TCP for argv[2]'s address, and prints
// it, as Python has no resolver that would.
const dnsOverTCP = `
import socket, struct, sys
server, name = sys.argv[1], sys.argv[2]
q = struct.pack('>HHHHHH', 0x1234, 0x0100, 1, 0, 0, 0)
q += b''.join(bytes([len(p)]) + p.encode() for p in name.split('.')) + b'\0' + struct.pack('>HH', 1, 1)
s = socket.create_connection((server, 53), 5)
s.sendall(struct.pack('>H', len(q)) + q)
def read(n):
    b = b''
    while len(b) < n:
        b += s.recv(n - len(b))
    return b
m = read(struct.unpack('>H', read(2))[0])
print(socket.inet_ntoa(m[-4:]) if struct.unpack('>H', m[6:8])[0] else 'no answer')
`

// TestEmbeddedDNS asks 127.0.0.11, as nginx's resolver and Docker's own
// containers on a user-defined network do, over UDP and TCP, from a
// container that serves port 53 itself: the kernel sends only what is for
// 127.0.0.11 to init's server.
func TestEmbeddedDNS(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	server := serving(t, "--network", net)
	waitServing(t, net, server)
	ip := networksOf(t, server).Networks[net].IPAddress

	r := run(t, "--network", net, alpine, "sh", "-c",
		"nc -lu -s 0.0.0.0 -p 53 >/dev/null & nc -lk -s 0.0.0.0 -p 53 >/dev/null & "+
			"for i in $(seq 50); do [ $(netstat -ln | grep -c '0.0.0.0:53 ') = 2 ] && break; sleep 0.1; done; "+
			"netstat -ln | grep -c '0.0.0.0:53 '; nslookup -type=a "+server+" 127.0.0.11 | grep -x -F 'Address: "+ip+"'")
	expect(t, r, "2\nAddress: "+ip+"\n", 0)

	r = run(t, "--network", net, "python:3.12-slim", "python3", "-c", dnsOverTCP, "127.0.0.11", server)
	expect(t, r, ip+"\n", 0)
}

func TestUserNetworkIsolation(t *testing.T) {
	parallel(t)
	a, b := newNetwork(t), newNetwork(t)
	// Name them so that a sorts first: it is the primary network.
	if a > b {
		a, b = b, a
	}
	x := serving(t, "--network", a)
	y := serving(t, "--network", b)
	waitServing(t, a, x)
	waitServing(t, b, y)
	yIP := networksOf(t, y).Networks[b].IPAddress

	// On both: reaches both, its default route through a's gateway.
	r := run(t, "--network", b, "--network", a, alpine, "sh", "-c",
		"nc -w 2 "+x+" 5000 </dev/null; nc -w 2 "+y+" 5000 </dev/null; ip route | grep default; ls /sys/class/net")
	aGW := strings.TrimSuffix(networksOf(t, x).Networks[a].IPAddress, ".2") + ".1"
	expect(t, r, x+"\n"+y+"\n"+"default via "+aGW+" dev eth0 \neth0\neth1\nlo\n", 0)

	// On a alone: y's name and address are out of reach, the outside and
	// the host are not.
	port := hostServer(t, []byte("host\n"))
	r = run(t, "--network", a, "--add-host", hostGateway, alpine, "sh", "-c",
		"nslookup "+y+" >/dev/null 2>&1 || echo no name; ping -c 1 -W 1 "+yIP+" >/dev/null || echo no route; nc -w 2 "+yIP+" 5000 </dev/null || echo no connection; "+
			"wget -q -O- http://host.docker.internal:"+port+"/")
	expect(t, r, "no name\nno route\nno connection\nhost\n", 0)
}

func TestUserNetworkIP(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	addr := subnetAddr(t, net, 7<<8+7)
	server := serving(t, "--network", net, "--ip", addr)
	waitServing(t, net, server)
	if ip := networksOf(t, server).Networks[net].IPAddress; ip != addr {
		t.Errorf("address %q", ip)
	}
	r := run(t, "--network", net, "--ip", addr, alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "already in use") {
		t.Errorf("the same --ip: %+v", r)
	}
	r = run(t, "--network", net, "--ip", "10.99.0.5", alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "no configured subnet contains IP address 10.99.0.5") {
		t.Errorf("--ip outside the subnet: %+v", r)
	}
}

func networkSubnet(t *testing.T, net string) string {
	t.Helper()
	var nets []struct {
		IPAM struct{ Config []struct{ Subnet string } }
	}
	r := cli(t, "network", "inspect", net)
	if json.Unmarshal([]byte(r.stdout), &nets) != nil || len(nets) != 1 || len(nets[0].IPAM.Config) != 1 {
		t.Fatalf("inspect %s: %+v", net, r)
	}
	return nets[0].IPAM.Config[0].Subnet
}

// subnetAddr is the n'th address of net's subnet: a /16, or a /20 of
// 192.168.0.0/16 once other tests' networks have all of those.
func subnetAddr(t *testing.T, net string, n uint32) string {
	t.Helper()
	p, err := netip.ParsePrefix(networkSubnet(t, net))
	if err != nil || !p.Addr().Is4() || n >= 1<<(32-p.Bits()) {
		t.Fatalf("address %d of %s: %v", n, p, err)
	}
	a := p.Addr().As4()
	binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])+n)
	return netip.AddrFrom4(a).String()
}

func TestUserNetworkConnect(t *testing.T) {
	parallel(t)
	a, b := newNetwork(t), newNetwork(t)
	if a > b {
		a, b = b, a
	}
	// Created: connected, it boots again, and starts on both.
	c := newName(t)
	created(t, "--name", c, "--network", a, alpine, "sh", "-c", "ls /sys/class/net; nc -lk -p 5000 -e echo "+c)
	if r := cli(t, "network", "connect", "--alias", "cc", b, c); r.code != 0 {
		t.Fatalf("connect a created container: %+v\nstate: %s%s", r, cli(t, "state", c).stdout, diagLog(t, c))
	}
	if r := cli(t, "network", "connect", b, c); r.code != 1 || !strings.Contains(r.stderr, "already exists in network "+b) {
		t.Errorf("connect twice: %+v", r)
	}
	if r := cli(t, "start", c); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	waitServing(t, b, "cc")
	waitLog(t, c, "eth0\neth1\nlo\n")

	// Running: changed at once, as with Docker. A third network gets the
	// lowest eth free, its alias answers, and the hosts file names the
	// container there too.
	x := newNetwork(t)
	if r := cli(t, "network", "connect", "--alias", "xx", x, c); r.code != 0 {
		t.Fatalf("connect a running container: %+v%s", r, diagLog(t, c))
	}
	waitServing(t, x, "xx")
	ifaces := "ls /sys/class/net | tr '\\n' ' '; grep -c \"$(hostname)\" /etc/hosts"
	expect(t, execIn(t, c, "sh", "-c", ifaces), "eth0 eth1 eth2 lo 3\n", 0)
	if s := networksOf(t, c); len(s.Networks) != 3 || s.Networks[x].IPAddress == "" {
		t.Errorf("inspect after a live connect: %+v", s)
	}
	if r := cli(t, "network", "connect", x, c); r.code != 1 || !strings.Contains(r.stderr, "already exists in network "+x) {
		t.Errorf("connect a running container twice: %+v", r)
	}
	if r := cli(t, "network", "disconnect", x, c); r.code != 0 {
		t.Fatalf("disconnect a running container: %+v%s", r, diagLog(t, c))
	}
	expect(t, execIn(t, c, "sh", "-c", ifaces), "eth0 eth1 lo 2\n", 0)
	expect(t, run(t, "--network", x, alpine, "sh", "-c", "nslookup xx >/dev/null 2>&1 && echo found || echo gone"), "gone\n", 0)
	if r := cli(t, "network", "disconnect", x, c); r.code != 1 || !strings.Contains(r.stderr, "is not connected to network "+x) {
		t.Errorf("disconnect a running container twice: %+v", r)
	}
	// Paused: changed at once too, as with Docker.
	if r := cli(t, "pause", c); r.code != 0 {
		t.Fatalf("pause: %+v", r)
	}
	if r := cli(t, "network", "connect", x, c); r.code != 0 {
		t.Fatalf("connect a paused container: %+v%s", r, diagLog(t, c))
	}
	if r := cli(t, "unpause", c); r.code != 0 {
		t.Fatalf("unpause: %+v", r)
	}
	expect(t, execIn(t, c, "sh", "-c", ifaces), "eth0 eth1 eth2 lo 3\n", 0)
	if r := cli(t, "network", "disconnect", x, c); r.code != 0 {
		t.Fatalf("disconnect after a paused connect: %+v", r)
	}
	// Stopped: changed for the next start.
	cli(t, "stop", "-t", "0", c)
	if r := cli(t, "network", "disconnect", a, c); r.code != 0 {
		t.Fatalf("disconnect a stopped container: %+v", r)
	}
	if r := cli(t, "network", "disconnect", a, c); r.code != 1 || !strings.Contains(r.stderr, "is not connected to network "+a) {
		t.Errorf("disconnect twice: %+v", r)
	}
	if s := networksOf(t, c); s.NetworkMode != a || len(s.Networks) != 1 {
		t.Errorf("after disconnect: %+v", s)
	}
	// Off its last network, it has loopback alone.
	cli(t, "network", "disconnect", b, c)
	if r := cli(t, "start", c); r.code != 0 {
		t.Fatalf("start off every network: %+v", r)
	}
	waitLog(t, c, "eth0\neth1\nlo\nlo\n")
	none := newName(t)
	created(t, "--name", none, "--network", "none", alpine, "true")
	if r := cli(t, "network", "connect", a, none); r.code != 1 || !strings.Contains(r.stderr, "private (none) mode") {
		t.Errorf("connect --network none: %+v", r)
	}
}

// A running container's default route and published ports follow its
// first network, by name, that is not internal, as networks are joined and
// left, as Docker's do; off every such network it has neither, and gets
// them back as it joins one again.
func TestUserNetworkConnectGateway(t *testing.T) {
	parallel(t)
	first, second := newNetwork(t), newNetwork(t)
	if first > second {
		first, second = second, first
	}
	internal := newNetworkWith(t, "--internal")
	name := newName(t)
	detached(t, "--name", name, "--network", second, "-p", "127.0.0.1::5000", alpine, "sh", "-c", "nc -lk -p 5000 -e echo "+name)
	port := func() string {
		r := cli(t, "port", name, "5000")
		if r.code != 0 {
			return ""
		}
		return firstAddr(r.stdout)
	}
	addr := port()
	if addr == "" {
		t.Fatalf("no port: %+v", cli(t, "port", name))
	}
	answers := func(addr string) bool {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			c, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				continue
			}
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			b := make([]byte, 64)
			n, _ := c.Read(b)
			c.Close()
			if strings.TrimSpace(string(b[:n])) == name {
				return true
			}
		}
		return false
	}
	route := func() string {
		r := execIn(t, name, "sh", "-c", "ip route | grep ^default")
		if f := strings.Fields(r.stdout); len(f) >= 5 {
			return f[4] // default via GATEWAY dev IFACE
		}
		return r.stdout
	}
	step := func(what string, args ...string) {
		t.Helper()
		start := time.Now()
		if r := cli(t, append([]string{"network"}, args...)...); r.code != 0 {
			t.Fatalf("%s: %+v%s", what, r, diagLog(t, name))
		}
		t.Logf("%s in %v", what, time.Since(start).Round(time.Millisecond))
	}
	if !answers(addr) || route() != "eth0" {
		t.Fatalf("at the start: port %s, route via %q", addr, route())
	}
	step("connect the first", "connect", first, name)
	if got := route(); got != "eth1" || !answers(addr) {
		t.Errorf("on the first: route via %q, port %s", got, addr)
	}
	step("connect an internal one", "connect", internal, name)
	if got := route(); got != "eth1" {
		t.Errorf("an internal network moved the route to %q", got)
	}
	step("disconnect the first", "disconnect", first, name)
	if got := route(); got != "eth0" || !answers(addr) {
		t.Errorf("back on the second: route via %q, port %s", got, addr)
	}
	step("disconnect the second", "disconnect", second, name)
	if got := execIn(t, name, "sh", "-c", "ip route | grep ^default"); got.stdout != "" {
		t.Errorf("on the internal network alone: %+v", got)
	}
	if got := port(); got != "" {
		t.Errorf("on the internal network alone, port %q", got)
	}
	step("connect the second again", "connect", second, name)
	if got := route(); got != "eth0" {
		t.Errorf("on the second again: route via %q", got)
	}
	if addr = port(); addr == "" || !answers(addr) {
		t.Errorf("on the second again: port %q", addr)
	}
	// Restarted, it boots on its networks in their order, by name.
	if r := cli(t, "restart", "-t", "0", name); r.code != 0 {
		t.Fatalf("restart: %+v", r)
	}
	if got := route(); got != map[bool]string{true: "eth1", false: "eth0"}[internal < second] {
		t.Errorf("after a restart: route via %q", got)
	}
}

func TestUserNetworkRestart(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	name := newName(t)
	cmd := command(t, append([]string{"run", "-d", "--name", name, "--network", net, "--restart", "always"},
		withFlags([]string{alpine, "sh", "-c", bootCounter("timeout 2 nc -lk -p 5000 -e sh -c 'cat /boots'")})...)...)
	cmd.Env = append(cmd.Env, "RUNWHP_RESTART_BACKOFF=10ms")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run -d: %v %s", err, out)
	}
	waitState(t, name, time.Minute, "restarted", func(s stateJSON) bool { return s.RestartCount >= 2 })
	r := run(t, "--network", net, alpine, "sh", "-c",
		"for i in $(seq 50); do r=$(nc -w 1 "+name+" 5000 </dev/null) && [ -n \"$r\" ] && echo up && exit 0; sleep 0.2; done; exit 1")
	expect(t, r, "up\n", 0)
}

func TestUserNetworkPeerKilled(t *testing.T) {
	parallel(t)
	net := newNetwork(t)
	victim := serving(t, "--network", net)
	waitServing(t, net, victim)
	ip := networksOf(t, victim).Networks[net].IPAddress
	if err := exec.Command("taskkill", "/F", "/PID", fmt.Sprint(stateOf(t, victim).Pid)).Run(); err != nil {
		t.Fatal(err)
	}
	// Its address is free at once, and goes to the next container.
	next := serving(t, "--network", net)
	waitServing(t, net, next)
	if got := networksOf(t, next).Networks[net].IPAddress; got != ip {
		t.Errorf("the next container got %s, not the killed one's %s", got, ip)
	}
	start := time.Now()
	r := run(t, "--network", net, alpine, "sh", "-c", "nc -w 2 "+ip+" 5000 </dev/null")
	if r.stdout != next+"\n" || time.Since(start) > 10*time.Second {
		t.Errorf("the address now: %+v in %v", r, time.Since(start))
	}
}

func TestUserNetworkPublish(t *testing.T) {
	parallel(t)
	a, b := newNetwork(t), newNetwork(t)
	port := freePort(t)
	name := serving(t, "--network", a, "--network", b, "-p", "127.0.0.1:"+port+":5000")
	waitServing(t, a, name)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		out, err := exec.Command("curl", "-s", "--max-time", "2", "telnet://127.0.0.1:"+port).Output()
		if err == nil || strings.TrimSpace(string(out)) == name {
			if strings.TrimSpace(string(out)) != name {
				t.Errorf("published port answered %q", out)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("published port never answered: %v", err)
		}
	}
}

func TestUserNetworkThroughput(t *testing.T) {
	net := newNetwork(t)
	sink := newName(t)
	detached(t, "--name", sink, "--network", net, alpine, "sh", "-c", "while true; do nc -l -p 6000 >/dev/null; done")
	r := run(t, "--network", net, alpine, "sh", "-c",
		"for i in $(seq 50); do nc -w 1 -z "+sink+" 6000 && break; sleep 0.2; done; "+
			"s=$(cut -d' ' -f1 /proc/uptime); dd if=/dev/zero bs=1M count=200 2>/dev/null | nc -w 3 "+sink+" 6000; e=$(cut -d' ' -f1 /proc/uptime); echo $s $e")
	var s, e float64
	if _, err := fmt.Sscan(r.stdout, &s, &e); err != nil || r.code != 0 {
		t.Fatalf("%+v", r)
	}
	t.Logf("200 MB to another container in %.2f s", e-s)
	if e-s > 10 {
		t.Errorf("200 MB took %.2f s", e-s)
	}
}

// TestUserNetworkParallelStreams moves 4 streams at once each way between
// two containers, and checks every byte: a frame between them goes through
// pooled buffers in both runwhps. The client is kept running once its nc
// have exited, since what they sent may still be in its guest's socket
// buffers, which would go with its VM.
func TestUserNetworkParallelStreams(t *testing.T) {
	net := newNetwork(t)
	sink := newName(t)
	detached(t, "--name", sink, "--network", net, alpine, "sh", "-c", `
head -c 33554432 /dev/urandom > /tmp/blob && sha256sum < /tmp/blob | cut -d" " -f1 > /tmp/blobsum
for p in 7001 7002 7003 7004; do
	(nc -l -p $p | sha256sum | cut -d" " -f1 > /tmp/part$p && mv /tmp/part$p /tmp/up$p) &
	(nc -l -p 1$p < /tmp/blob) &
done
echo ready
exec sleep 1d`)
	waitLog(t, sink, "ready\n")
	client := newName(t)
	detached(t, "--name", client, "--network", net, alpine, "sh", "-c", `
head -c 33554432 /dev/urandom > /tmp/up && sha256sum < /tmp/up | cut -d" " -f1 > /tmp/upsum
for p in 7001 7002 7003 7004; do
	nc -w 2 `+sink+` $p < /tmp/up &
	(nc -w 2 `+sink+` 1$p | sha256sum | cut -d" " -f1 > /tmp/down$p) &
done
wait
cat /tmp/upsum /tmp/down7001 /tmp/down7002 /tmp/down7003 /tmp/down7004
echo done
exec sleep 1d`)
	var lines []string
	waitFor(t, 60*time.Second, func() bool {
		lines = strings.Fields(cli(t, "logs", client).stdout)
		return len(lines) == 6
	})
	if lines[5] != "done" {
		t.Fatalf("client: %q", lines)
	}
	var sent []string
	waitFor(t, 60*time.Second, func() bool {
		sent = strings.Fields(execIn(t, sink, "sh", "-c", "cat /tmp/blobsum /tmp/up7001 /tmp/up7002 /tmp/up7003 /tmp/up7004 2>/dev/null").stdout)
		return len(sent) == 5
	})
	for i, got := range lines[1:5] {
		if got != sent[0] {
			t.Errorf("stream %d to the client: sha256 %s, want %s", i, got, sent[0])
		}
	}
	for i, got := range sent[1:] {
		if got != lines[0] {
			t.Errorf("stream %d to the sink: sha256 %s, want %s", i, got, lines[0])
		}
	}
}

func TestUserNetworkSystemPrune(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	s.ok("network", "create", "kept")
	s.ok("network", "create", "gone")
	s.ok(append([]string{"run", "-d", "--name", "busy", "--network", "kept"}, withFlags([]string{mirrored(t, alpine), "sleep", "300"})...)...)
	r := s.ok("system", "prune", "-f")
	if !strings.Contains(r.stdout, "Deleted Networks:\ngone\n\n") || strings.Contains(r.stdout, "kept") {
		t.Errorf("system prune:\n%s", r.stdout)
	}
	if r := s.cli("", "system", "prune"); !strings.Contains(r.stderr, "  - all networks not used by at least one container\n") {
		t.Errorf("warning: %q", r.stderr)
	}
	if ls := s.ok("network", "ls", "-q").stdout; strings.Count(ls, "\n") != 4 {
		t.Errorf("left:\n%s", ls)
	}
}

// hostDNS is a DNS server on the host's 127.0.0.77, answering
// fixture.test. with 192.0.2.7 and nothing else, as a server of the user's
// own would; one for every test that asks.
var hostDNS struct {
	once sync.Once
	err  error
}

func startHostDNS(t *testing.T) string {
	t.Helper()
	hostDNS.once.Do(func() {
		pc, err := net.ListenPacket("udp", "127.0.0.77:53")
		if err != nil {
			hostDNS.err = err
			return
		}
		go answerFixture(pc)
	})
	if hostDNS.err != nil {
		t.Skipf("no DNS server of the test's own on the host: %v", hostDNS.err)
	}
	return "127.0.0.77"
}

// answerFixture answers DNS questions on pc: fixture.test's A record is
// 192.0.2.7, and other names are not found.
func answerFixture(pc net.PacketConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
			continue
		}
		q := m.Questions[0]
		m.Header.Response, m.Header.RecursionAvailable = true, true
		switch {
		case q.Name.String() == "fixture.test." && q.Type == dnsmessage.TypeA:
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 7}},
			}}
		case q.Name.String() != "fixture.test.":
			m.Header.RCode = dnsmessage.RCodeNameError
		}
		if reply, err := m.Pack(); err == nil {
			pc.WriteTo(reply, from)
		}
	}
}

// TestDNSForward gives a container on a user-defined network a DNS server
// of its own, as --dns does with Docker: resolv.conf still names the
// embedded server, which answers the containers' names itself and asks the
// server, from the host, for others; a loopback address being the host's.
func TestDNSForward(t *testing.T) {
	parallel(t)
	server := startHostDNS(t)
	net := newNetwork(t)
	peer := serving(t, "--network", net)
	waitServing(t, net, peer)
	ip := networksOf(t, peer).Networks[net].IPAddress
	// musl's resolver, as getent uses it, tries the name as given, then
	// with the search domain; busybox's nslookup tries only the latter.
	r := run(t, "--network", net, "--dns", server, "--dns-search", "corp.test", alpine, "sh", "-c",
		"cat /etc/resolv.conf; getent hosts fixture.test | awk '{print $1}'; getent hosts "+peer+" | awk '{print $1}'; "+
			"getent hosts missing.test >/dev/null || echo missing")
	expect(t, r, "nameserver 127.0.0.11\nsearch corp.test\noptions ndots:0\n192.0.2.7\n"+ip+"\nmissing\n", 0)
}
