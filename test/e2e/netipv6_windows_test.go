//go:build windows

package e2e

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// testSubnet6 is the prefix of a /64 of fd5e:2e::/32 of the test's own,
// "fd5e:2e:XXXX::", with four hex digits, so that runwhp prints it as
// given; runwhp's own ULA prefix, chosen at random, is unlikely to be
// there.
func testSubnet6() string {
	var b [2]byte
	rand.Read(b[:])
	return fmt.Sprintf("fd5e:2e:%x::", 0x1000+binary.BigEndian.Uint16(b[:])%0xf000)
}

// endpoint6 is a container's place on a network, as runwhp state gives
// it.
type endpoint6 struct {
	IPAddress, Gateway, IPv6Gateway, GlobalIPv6Address, MacAddress string
	IPPrefixLen, GlobalIPv6PrefixLen                               int
}

func endpointOf(t *testing.T, ref, net string) endpoint6 {
	t.Helper()
	r := cli(t, "state", ref)
	var s struct {
		Networks map[string]endpoint6 `json:"networks"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &s) != nil {
		t.Fatalf("state %s: %+v", ref, r)
	}
	return s.Networks[net]
}

type network6JSON struct {
	EnableIPv4, EnableIPv6 bool
	IPAM                   struct {
		Config []struct{ Subnet, IPRange, Gateway string }
	}
	Containers map[string]struct{ Name, IPv4Address, IPv6Address string }
}

func inspectNet6(t *testing.T, name string) network6JSON {
	t.Helper()
	var nets []network6JSON
	r := cli(t, "network", "inspect", name)
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &nets) != nil || len(nets) != 1 {
		t.Fatalf("network inspect %s: %+v", name, r)
	}
	return nets[0]
}

// linkLocal is the link-local address Linux gives an interface with MAC
// mac: EUI-64's.
func linkLocal(t *testing.T, mac string) string {
	t.Helper()
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		t.Fatalf("MAC %q: %v", mac, err)
	}
	return netip.AddrFrom16([16]byte{0: 0xfe, 1: 0x80, 8: hw[0] ^ 2, 9: hw[1], 10: hw[2], 11: 0xff, 12: 0xfe, 13: hw[3], 14: hw[4], 15: hw[5]}).String()
}

// globalAddr is a shell snippet that sets a to eth0's global IPv6 address.
const globalAddr = `a=$(ip -6 -o addr show eth0 scope global | awk '{split($4,x,"/"); print x[1]}'); `

// TestIPv6Network makes dual-stack networks, with a subnet chosen and one
// given, and has containers on one reach each other over IPv6, by name,
// by address and by link-local address, as Docker's do.
func TestIPv6Network(t *testing.T) {
	parallel(t)
	nw := newNetworkWith(t, "--ipv6")
	j := inspectNet6(t, nw)
	if !j.EnableIPv4 || !j.EnableIPv6 || len(j.IPAM.Config) != 2 || !strings.HasPrefix(j.IPAM.Config[1].Subnet, "fd") ||
		!strings.HasSuffix(j.IPAM.Config[1].Subnet, "::/64") || j.IPAM.Config[1].Gateway != strings.TrimSuffix(j.IPAM.Config[1].Subnet, "/64")+"1" {
		t.Fatalf("inspect: %+v", j)
	}
	gw6 := j.IPAM.Config[1].Gateway
	x, y := serving(t, "--network", nw), serving(t, "--network", nw)
	waitServing(t, nw, x)
	waitServing(t, nw, y)
	ex, ey := endpointOf(t, x, nw), endpointOf(t, y, nw)
	if ex.GlobalIPv6Address == "" || ex.GlobalIPv6PrefixLen != 64 || ex.IPv6Gateway != gw6 || ex.IPAddress == "" ||
		!strings.HasSuffix(j.IPAM.Config[0].Subnet, fmt.Sprint("/", ex.IPPrefixLen)) {
		t.Fatalf("x on %s: %+v", nw, ex)
	}
	found := false
	for _, c := range inspectNet6(t, nw).Containers {
		found = found || c.Name == x && c.IPv6Address == ex.GlobalIPv6Address+"/64" && c.IPv4Address == fmt.Sprint(ex.IPAddress, "/", ex.IPPrefixLen)
	}
	if !found {
		t.Errorf("network inspect lists no %s at %s: %+v", x, ex.GlobalIPv6Address, inspectNet6(t, nw).Containers)
	}

	probe := strings.Join([]string{
		"ping -6 -c1 -W3 " + x + " >/dev/null && echo ping name",
		"ping -6 -c1 -W3 " + ex.GlobalIPv6Address + " >/dev/null && echo ping address",
		"nc -w2 " + ex.GlobalIPv6Address + " 5000 </dev/null",
		"nslookup -type=AAAA " + x + " 127.0.0.11 | grep -o 'Address: fd.*'",
		"nslookup " + ex.GlobalIPv6Address + " 127.0.0.11 | grep -o 'name = .*'",
		"ip -6 route | grep -o 'default via [^ ]*'",
		globalAddr + `grep -c "^$a[[:space:]]$(hostname)$" /etc/hosts`,
		"cat /proc/sys/net/ipv6/conf/eth0/disable_ipv6",
		// Link-local addresses are the kernels' to check for duplicates
		// first, as with Docker, which takes them two seconds; until then
		// neither end takes them.
		"for i in $(seq 10); do ping -6 -c1 -W1 " + linkLocal(t, ex.MacAddress) + "%eth0 >/dev/null && echo link-local && break; done",
	}, "; ")
	r := run(t, "--network", nw, alpine, "sh", "-c", probe)
	expect(t, r, "ping name\nping address\n"+x+"\nAddress: "+ex.GlobalIPv6Address+"\nname = "+x+"."+nw+"\ndefault via "+gw6+"\n1\n0\nlink-local\n", 0)
	// The other way: from one server to the other.
	if r := cli(t, "exec", x, "sh", "-c", "nc -w2 "+ey.GlobalIPv6Address+" 5000 </dev/null"); r.code != 0 || r.stdout != y+"\n" {
		t.Errorf("%s to %s over IPv6: %+v", x, y, r)
	}

	// A subnet and gateway given, the IPv6 one first, which inspect lists
	// first; --ip6 in it, and outside it refused in Docker's words.
	sub := testSubnet6()
	given := newNetworkWith(t, "--ipv6", "--subnet", sub+"/64", "--subnet", testSubnet()+"0/24", "--gateway", sub+"fe")
	if j := inspectNet6(t, given); len(j.IPAM.Config) != 2 || j.IPAM.Config[0].Subnet != sub+"/64" || j.IPAM.Config[0].Gateway != sub+"fe" ||
		!strings.HasPrefix(j.IPAM.Config[1].Subnet, "10.142.") {
		t.Errorf("inspect of %s: %+v", given, j)
	}
	r = run(t, "--network", given, "--ip6", sub+"9", alpine, "sh", "-c", "ip -6 -o addr show eth0 scope global | awk '{print $4}'; ip -6 route | grep -o 'default via [^ ]*'")
	expect(t, r, sub+"9/64\ndefault via "+sub+"fe\n", 0)
	r = run(t, "--network", given, "--ip6", "fd5f::9", alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "no configured subnet contains IP address fd5f::9") {
		t.Errorf("--ip6 outside the subnet: %+v", r)
	}
	// An IPv6 subnet without --ipv6 is dropped, as Docker drops it.
	v4 := newNetworkWith(t, "--subnet", testSubnet6()+"/64")
	if j := inspectNet6(t, v4); j.EnableIPv6 || len(j.IPAM.Config) != 1 || !strings.Contains(j.IPAM.Config[0].Subnet, ".") {
		t.Errorf("an IPv6 subnet without --ipv6: %+v", j)
	}
}

// TestIPv6Only makes a network with --ipv4=false: its containers have no
// IPv4 address, and names answer AAAA questions alone, as with Docker.
func TestIPv6Only(t *testing.T) {
	parallel(t)
	nw := newNetworkWith(t, "--ipv6", "--ipv4=false")
	j := inspectNet6(t, nw)
	if j.EnableIPv4 || !j.EnableIPv6 || len(j.IPAM.Config) != 1 || !strings.HasSuffix(j.IPAM.Config[0].Subnet, "::/64") {
		t.Fatalf("inspect: %+v", j)
	}
	x := serving(t, "--network", nw)
	waitServing(t, nw, x)
	ex := endpointOf(t, x, nw)
	if ex.IPAddress != "" || ex.Gateway != "" || ex.IPPrefixLen != 0 || ex.GlobalIPv6Address == "" || ex.IPv6Gateway != j.IPAM.Config[0].Gateway {
		t.Errorf("x on %s: %+v", nw, ex)
	}
	r := run(t, "--network", nw, alpine, "sh", "-c", "ip -4 addr show eth0 | grep -c inet; nslookup -type=A "+x+" 127.0.0.11 | grep -cE '^Address: [0-9.]+$'; "+
		"nc -w2 "+x+" 5000 </dev/null; getent hosts "+x+" | awk '{print $1}'; head -1 /etc/resolv.conf")
	expect(t, r, "0\n0\n"+x+"\n"+ex.GlobalIPv6Address+"\nnameserver 127.0.0.11\n", 0)
}

// TestIPv6Connect connects a running container to an IPv6 network and
// disconnects it: its address, default route and hosts line come and go;
// an interface on a network without IPv6 has IPv6 off, as Docker's has.
func TestIPv6Connect(t *testing.T) {
	parallel(t)
	v4, v6 := newNetwork(t), newNetworkWith(t, "--ipv6", "--ipv4=false")
	j := inspectNet6(t, v6)
	gw6, sub := j.IPAM.Config[0].Gateway, strings.TrimSuffix(j.IPAM.Config[0].Subnet, "/64")
	name := newName(t)
	detached(t, "--name", name, "--network", v4, alpine, "sleep", "600")
	probe := "cat /proc/sys/net/ipv6/conf/eth0/disable_ipv6; ip -6 -o addr show scope global | awk '{print $2, $4}'; " +
		"ip -6 route | grep -o 'default via [^ ]* dev [^ ]*'; grep -c '^fd' /etc/hosts"
	exec := func(want string) {
		t.Helper()
		if r := cli(t, "exec", name, "sh", "-c", probe); r.stdout != want {
			t.Errorf("in %s: %+v, want %q", name, r, want)
		}
	}
	exec("1\n0\n")
	if r := cli(t, "network", "connect", "--ip6", sub+"77", v6, name); r.code != 0 {
		t.Fatalf("connect: %+v", r)
	}
	exec("1\neth1 " + sub + "77/64\ndefault via " + gw6 + " dev eth1\n1\n")
	if e := endpointOf(t, name, v6); e.GlobalIPv6Address != sub+"77" || e.IPAddress != "" {
		t.Errorf("state after connect: %+v", e)
	}
	if r := cli(t, "network", "disconnect", v6, name); r.code != 0 {
		t.Fatalf("disconnect: %+v", r)
	}
	exec("1\n0\n")
}

// TestIPv6Publish reaches published ports from [::1]: a container's IPv6
// address when it listens there, its IPv4 address when it listens there
// alone, and an IPv6-only container's; and a UDP port.
func TestIPv6Publish(t *testing.T) {
	parallel(t)
	if !hostIPv6() {
		runwhp(t)
		t.Skip("the host has no IPv6 loopback")
	}
	nw, only := newNetworkWith(t, "--ipv6"), newNetworkWith(t, "--ipv6", "--ipv4=false")
	six, four, onlySix, udp := newName(t), newName(t), newName(t), newName(t)
	p6, p4, po := freePort(t), freePort(t), freePort(t)
	detached(t, "--name", six, "--network", nw, "-p", p6+":5000", alpine, "sh", "-c", globalAddr+"exec nc -lk -s $a -p 5000 -e echo six")
	detached(t, "--name", four, "--network", nw, "-p", p4+":5000", alpine, "sh", "-c", "exec nc -lk -s 0.0.0.0 -p 5000 -e echo four")
	detached(t, "--name", onlySix, "--network", only, "-p", po+":5000", alpine, "sh", "-c", "exec nc -lk -p 5000 -e echo only")
	// A free port of runwhp's choosing: one free for TCP may be held for
	// UDP.
	detached(t, "--name", udp, "--network", nw, "-p", "9000/udp", alpine, "sh", "-c",
		globalAddr+"while true; do nc -lu -s $a -p 9000 -w1 -e echo pong6; done")
	_, pu, _ := net.SplitHostPort(firstAddr(cli(t, "port", udp, "9000/udp").stdout))
	for addr, want := range map[string]string{
		"[::1]:" + p6: "six\n", "[::1]:" + p4: "four\n", "127.0.0.1:" + p4: "four\n", "[::1]:" + po: "only\n",
	} {
		if got := tcpBody(t, addr); got != want {
			t.Errorf("%s served %q, want %q", addr, got, want)
		}
	}
	// One listening on its IPv6 address alone takes no IPv4 client.
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+p6, 2*time.Second); err == nil {
		c.SetDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 16)
		if n, _ := c.Read(b); n > 0 {
			t.Errorf("127.0.0.1:%s served %q from a server on IPv6 alone", p6, b[:n])
		}
		c.Close()
	}

	c, err := net.Dial("udp6", "[::1]:"+pu)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := ""
	for deadline := time.Now().Add(20 * time.Second); got == "" && time.Now().Before(deadline); {
		c.Write([]byte("ping\n"))
		c.SetReadDeadline(time.Now().Add(time.Second))
		b := make([]byte, 64)
		if n, err := c.Read(b); err == nil {
			got = string(b[:n])
		}
	}
	if got != "pong6\n" {
		t.Errorf("UDP at [::1]:%s answered %q", pu, got)
	}
}

// hostDNS6 is a DNS server of the test's own on the host's ::1, which
// answers as startHostDNS's does.
var hostDNS6 struct {
	once sync.Once
	err  error
}

func startHostDNS6(t *testing.T) string {
	t.Helper()
	hostDNS6.once.Do(func() {
		pc, err := net.ListenPacket("udp6", "[::1]:53")
		if err != nil {
			hostDNS6.err = err
			return
		}
		go answerFixture(pc)
	})
	if hostDNS6.err != nil {
		t.Skipf("no DNS server of the test's own on the host's ::1: %v", hostDNS6.err)
	}
	return "::1"
}

// TestIPv6HostGateway reaches a host server on ::1 at the IPv6 gateway,
// with host-gateway, and not without; the gateway answers pings, and an
// address beyond the host that it has no route to fails at once. --dns
// takes IPv6 servers: ::1, and the gateway with host-gateway, both the
// host's own; on the default network they are written as given.
func TestIPv6HostGateway(t *testing.T) {
	parallel(t)
	runwhp(t)
	r := run(t, "--dns", "2001:db8::53", alpine, "cat", "/etc/resolv.conf")
	expect(t, r, "nameserver 2001:db8::53\n", 0)
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("the host has no IPv6 loopback")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("six\n")) }))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	nw := newNetworkWith(t, "--ipv6", "--ipv4=false")
	gw6 := inspectNet6(t, nw).IPAM.Config[0].Gateway
	url := "http://[" + gw6 + "]:" + port + "/"
	r = run(t, "--network", nw, "--add-host", hostGateway, alpine, "sh", "-c",
		"wget -q -T 5 -O- "+url+"; ping -6 -c1 -W3 "+gw6+" >/dev/null && echo gateway answers; "+
			"ping -6 -c1 -W3 2001:db8::1 >/dev/null || echo unreachable")
	expect(t, r, "six\ngateway answers\nunreachable\n", 0)
	r = run(t, "--network", nw, alpine, "sh", "-c", "wget -q -T 3 -O- "+url+" 2>/dev/null || echo closed")
	expect(t, r, "closed\n", 0)

	server := startHostDNS6(t)
	r = run(t, "--network", nw, "--dns", server, alpine, "sh", "-c", "getent hosts fixture.test | awk '{print $1}'; head -1 /etc/resolv.conf")
	expect(t, r, "192.0.2.7\nnameserver 127.0.0.11\n", 0)
	r = run(t, "--network", nw, "--dns", gw6, "--add-host", hostGateway, alpine, "sh", "-c", "getent hosts fixture.test | awk '{print $1}'")
	expect(t, r, "192.0.2.7\n", 0)
}

// TestIPv6Isolation keeps containers apart over IPv6 as over IPv4: with
// enable_icc=false they reach no peer; on an internal network they reach
// their peers, but no gateway and nothing beyond.
func TestIPv6Isolation(t *testing.T) {
	parallel(t)
	apart := newNetworkWith(t, "--ipv6", "-o", "com.docker.network.bridge.enable_icc=false")
	y := serving(t, "--network", apart)
	ey := endpointOf(t, y, apart)
	r := run(t, "--network", apart, alpine, "sh", "-c",
		"for i in $(seq 50); do nslookup -type=AAAA "+y+" 127.0.0.11 >/dev/null 2>&1 && break; sleep 0.2; done && echo named; "+
			"nc -w 2 "+ey.GlobalIPv6Address+" 5000 </dev/null || echo no connection; ping -6 -c1 -W2 "+ey.GlobalIPv6Address+" >/dev/null || echo no ping; "+
			"ping -6 -c1 -W2 "+linkLocal(t, ey.MacAddress)+"%eth0 >/dev/null || echo no link-local")
	expect(t, r, "named\nno connection\nno ping\nno link-local\n", 0)

	in := newNetworkWith(t, "--ipv6", "--internal")
	gw6 := inspectNet6(t, in).IPAM.Config[1].Gateway
	x := serving(t, "--network", in)
	waitServing(t, in, x)
	ex := endpointOf(t, x, in)
	if ex.IPv6Gateway != "" || ex.GlobalIPv6Address == "" {
		t.Errorf("x on the internal network: %+v", ex)
	}
	port := hostServer(t, []byte("host\n"))
	r = run(t, "--network", in, "--add-host", hostGateway, alpine, "sh", "-c",
		"nc -w 2 "+ex.GlobalIPv6Address+" 5000 </dev/null; ip -6 route | grep -q default || echo no route; "+
			"wget -q -T 3 -O- http://["+gw6+"]:"+port+"/ 2>/dev/null || echo no host")
	expect(t, r, x+"\nno route\nno host\n", 0)
}

// TestIPv6Throughput moves 200 MB between two containers over IPv6, as
// TestUserNetworkThroughput does over IPv4.
func TestIPv6Throughput(t *testing.T) {
	nw := newNetworkWith(t, "--ipv6")
	sink := newName(t)
	detached(t, "--name", sink, "--network", nw, alpine, "sh", "-c", "while true; do nc -l -p 6000 >/dev/null; done")
	a := endpointOf(t, sink, nw).GlobalIPv6Address
	r := run(t, "--network", nw, alpine, "sh", "-c",
		"for i in $(seq 50); do nc -w 1 -z "+a+" 6000 && break; sleep 0.2; done; "+
			"s=$(cut -d' ' -f1 /proc/uptime); dd if=/dev/zero bs=1M count=200 2>/dev/null | nc -w 3 "+a+" 6000; e=$(cut -d' ' -f1 /proc/uptime); echo $s $e")
	var s, e float64
	if _, err := fmt.Sscan(r.stdout, &s, &e); err != nil || r.code != 0 {
		t.Fatalf("%+v", r)
	}
	t.Logf("200 MB to another container over IPv6 in %.2f s", e-s)
	if e-s > 10 {
		t.Errorf("200 MB took %.2f s", e-s)
	}
}

// TestIPv6DockerCLI makes IPv6 networks and endpoints with the docker CLI,
// through the Engine API, and reads them back as Docker gives them.
func TestIPv6DockerCLI(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	sub := testSubnet6()
	d.dok("network", "create", "--ipv6", "--subnet", sub+"/64", "v6net")
	d.dok("network", "create", "--ipv6", "--ipv4=false", "v6only")
	if out := d.dok("network", "inspect", "-f", "{{.EnableIPv4}} {{.EnableIPv6}} {{range .IPAM.Config}}{{.Subnet}} {{.Gateway}} {{end}}", "v6net"); !strings.HasPrefix(out, "true true "+sub+"/64 "+sub+"1 ") {
		t.Errorf("inspect v6net: %q", out)
	}
	if out := d.dok("network", "inspect", "-f", "{{.EnableIPv4}} {{.EnableIPv6}} {{len .IPAM.Config}}", "v6only"); out != "false true 1\n" {
		t.Errorf("inspect v6only: %q", out)
	}
	d.dok("run", "-d", "--name", "web6", "--network", "v6net", "--ip6", sub+"9", img, "sh", "-c", "exec nc -lk -p 5000 -e echo web6")
	n := "{{with .NetworkSettings.Networks.v6net}}"
	if out := d.dok("inspect", "-f", n+"{{.GlobalIPv6Address}} {{.GlobalIPv6PrefixLen}} {{.IPv6Gateway}} {{.IPAMConfig.IPv6Address}}{{end}}", "web6"); out != sub+"9 64 "+sub+"1 "+sub+"9\n" {
		t.Errorf("inspect web6: %q", out)
	}
	if out := d.dok("run", "--rm", "--network", "v6net", img, "sh", "-c",
		"for i in $(seq 50); do r=$(nc -w1 "+sub+"9 5000 </dev/null) && [ -n \"$r\" ] && break; sleep 0.2; done; echo $r; ping -6 -c1 -W3 web6 >/dev/null && echo ping"); out != "web6\nping\n" {
		t.Errorf("web6 over IPv6: %q", out)
	}
	only := strings.TrimSuffix(d.dok("network", "inspect", "-f", "{{range .IPAM.Config}}{{.Subnet}}{{end}}", "v6only"), "/64\n")
	d.dok("network", "connect", "--ip6", only+"7", "v6only", "web6")
	if out := d.dok("exec", "web6", "sh", "-c", "ip -6 -o addr show eth1 scope global | awk '{print $4}'"); out != only+"7/64\n" {
		t.Errorf("web6 after connect: %q", out)
	}
	if out := d.dok("network", "inspect", "-f", "{{range .Containers}}{{.IPv6Address}}{{end}}", "v6only"); out != only+"7/64\n" {
		t.Errorf("inspect v6only's containers: %q", out)
	}
	if r := d.docker1("run", "--rm", "--network", "v6net", "--ip6", "fd5f::9", img, "true"); r.code == 0 || !strings.Contains(r.stderr, "no configured subnet contains IP address fd5f::9") {
		t.Errorf("--ip6 outside the subnet: %+v", r)
	}
}

// ipv6Compose is a compose project with a dual-stack network and an
// IPv6-only one, and a service at an address given.
func ipv6Compose(image, sub string) string {
	return `services:
  srv:
    image: ` + image + `
    command: ["sh", "-c", "exec nc -lk -p 5000 -e echo srv"]
    networks: {n6: {ipv6_address: "` + sub + `9"}}
  cli:
    image: ` + image + `
    command: ["sleep", "600"]
    networks: [n6, only]
networks:
  n6:
    enable_ipv6: true
    ipam: {config: [{subnet: "` + sub + `/64"}]}
  only:
    enable_ipv6: true
    enable_ipv4: false
`
}

// ipv6ComposeProbe reaches srv over IPv6 from cli, and counts cli's global
// IPv6 addresses, one a network.
func ipv6ComposeProbe(sub string) string {
	return "for i in $(seq 50); do r=$(nc -w1 " + sub + "9 5000 </dev/null) && [ -n \"$r\" ] && break; sleep 0.2; done; echo $r; " +
		"nslookup -type=AAAA srv 127.0.0.11 | grep -o 'Address: fd.*'; ip -6 -o addr show scope global | wc -l"
}

// TestIPv6Compose runs a project with enable_ipv6, enable_ipv4: false and
// ipv6_address through runwhp compose and, where it is given, Docker
// Compose.
func TestIPv6Compose(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	sub := testSubnet6()
	p := newComposeProject(t, s, map[string]string{"compose.yaml": ipv6Compose(mirrored(t, alpine), sub)})
	p.ok("up", "-d")
	if got := p.ok("exec", "-T", "cli", "sh", "-c", ipv6ComposeProbe(sub)).stdout; got != "srv\nAddress: "+sub+"9\n2\n" {
		t.Errorf("runwhp compose: %q", got)
	}
	p.ok("down", "-t", "0")

	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		return
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	sub = testSubnet6()
	dir := buildDir(t, map[string]string{"compose.yaml": ipv6Compose(alpine, sub)})
	compose := func(args ...string) result {
		t.Helper()
		r := d.run(dir, nil, d.docker, append([]string{"compose", "-p", "rw6"}, args...)...)
		if r.code != 0 {
			t.Fatalf("docker compose %s: %+v", strings.Join(args, " "), r)
		}
		return r
	}
	compose("up", "-d")
	if got := compose("exec", "-T", "cli", "sh", "-c", ipv6ComposeProbe(sub)).stdout; got != "srv\nAddress: "+sub+"9\n2\n" {
		t.Errorf("Docker Compose: %q", got)
	}
	compose("down", "-t", "0")
}
