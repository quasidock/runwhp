//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	dcontainer "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	dnetwork "github.com/moby/moby/api/types/network"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/network"
)

// createRun is what docker run alpine:3.20 true sends, as the server
// read it.
func createRun(t *testing.T) dcontainer.CreateRequest {
	t.Helper()
	data, err := os.ReadFile("testdata/dockerapi/create-run.json")
	if err != nil {
		t.Fatal(err)
	}
	var req dcontainer.CreateRequest
	if err := json.Unmarshal(data, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestSpecFromCreateDefaults(t *testing.T) {
	req := createRun(t)
	s, warnings, err := specFromCreate(req)
	if err != nil {
		t.Fatalf("docker run's own request refused: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings for docker run's own request: %q", warnings)
	}
	if s.image != "alpine:3.20" || len(s.command) != 1 || s.command[0] != "true" || s.entrypointSet || !s.rm {
		t.Errorf("spec %+v", s)
	}
	if len(s.network.attach) != 0 || len(s.network.publish) != 0 || s.lookupEnv != nil {
		t.Errorf("network %+v, lookupEnv set %v", s.network, s.lookupEnv != nil)
	}
}

func TestSpecFromCreate(t *testing.T) {
	req := createRun(t)
	req.Config.Entrypoint = []string{""}
	req.Config.Env = []string{"A=1", "BARE"}
	req.Config.Healthcheck = &dcontainer.HealthConfig{Test: []string{"CMD", "true"}, Interval: 2 * time.Second, Retries: 2}
	req.Config.Volumes = map[string]struct{}{"/anon": {}, "/data": {}}
	stop := 3
	req.Config.StopTimeout = &stop
	req.Config.StopSignal = "SIGINT"
	hc := req.HostConfig
	hc.AutoRemove = false
	hc.Binds = []string{`C:\src:/src:ro`, "vol:/data"}
	hc.Mounts = []mount.Mount{{Type: mount.TypeTmpfs, Target: "/scratch", TmpfsOptions: &mount.TmpfsOptions{SizeBytes: 1 << 20}}}
	hc.PortBindings = dnetwork.PortMap{
		dnetwork.MustParsePort("80/tcp"): {{HostPort: "8080"}},
		dnetwork.MustParsePort("443"):    {{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: "8443"}},
		// Random host ports, as Docker Compose and testcontainers-go ask.
		dnetwork.MustParsePort("5432/tcp"): {{}},
		dnetwork.MustParsePort("6379/tcp"): {{HostPort: "0"}},
		dnetwork.MustParsePort("5353/udp"): {{HostPort: "53"}},
		// No bindings: only exposed.
		dnetwork.MustParsePort("9000/tcp"): {},
	}
	req.Config.ExposedPorts = dnetwork.PortSet{dnetwork.MustParsePort("53/udp"): {}, dnetwork.MustParsePort("7000/tcp"): {}}
	hc.PublishAllPorts = true
	hc.NetworkMode = "app"
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"app": {Aliases: []string{"web"}, IPAMConfig: &dnetwork.EndpointIPAMConfig{
			IPv4Address: netip.MustParseAddr("172.30.0.9"), IPv6Address: netip.MustParseAddr("fd51:7::9")}},
		"other": {},
	}}
	hc.NanoCPUs = 1_500_000_000
	hc.Memory = 512 << 20
	hc.RestartPolicy = dcontainer.RestartPolicy{Name: "on-failure", MaximumRetryCount: 3}
	hc.ExtraHosts = []string{"host.docker.internal:host-gateway"}
	hc.DNS = []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2606:4700::1111")}
	hc.LogConfig = dcontainer.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "1m"}}
	hc.Init = new(bool)
	*hc.Init = true

	s, warnings, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	if !s.entrypointSet || s.entrypoint != nil {
		t.Errorf("entrypoint %q set %v: want it reset", s.entrypoint, s.entrypointSet)
	}
	if s.nanoCPUs != 15e8 || s.memory != 512<<20 || s.restart.String() != "on-failure:3" {
		t.Errorf("cpus %d, memory %d, restart %v", s.nanoCPUs, s.memory, s.restart)
	}
	if s.stopSignal != "SIGINT" || s.stopTimeout == nil || *s.stopTimeout != 3 {
		t.Errorf("stop %q %v", s.stopSignal, s.stopTimeout)
	}
	if s.health.retries != 2 || s.health.interval != 2*time.Second {
		t.Errorf("health %+v", s.health)
	}
	if len(s.network.attach) != 2 || s.network.attach[0].name != "app" || s.network.attach[0].ip != "172.30.0.9" ||
		s.network.attach[0].ip6 != "fd51:7::9" || len(s.network.attach[0].aliases) != 1 || s.network.attach[1].name != "other" {
		t.Errorf("networks %+v", s.network.attach)
	}
	if fmt.Sprint(s.network.dns.servers) != "[192.0.2.53 2606:4700::1111]" {
		t.Errorf("dns %v", s.network.dns.servers)
	}
	ports := map[string]bool{}
	for _, p := range publishOn(s.network.publish, []netip.Addr{netip.MustParseAddr("127.0.0.1")}) {
		ports[p.String()] = true
	}
	if !ports["127.0.0.1:8080->80/tcp"] || !ports["0.0.0.0:8443->443/tcp"] || !ports["127.0.0.1:0->5432/tcp"] ||
		!ports["127.0.0.1:0->6379/tcp"] || !ports["127.0.0.1:53->5353/udp"] || len(ports) != 5 || !s.network.hostGateway {
		t.Errorf("ports %v, host gateway %v", s.network.publish, s.network.hostGateway)
	}
	exposed := exposedPorts(nil, s.network.expose, nil)
	if want := []string{"53/udp", "80/tcp", "443/tcp", "5353/udp", "5432/tcp", "6379/tcp", "7000/tcp", "9000/tcp"}; !reflect.DeepEqual(exposed, want) || !s.network.publishAll {
		t.Errorf("exposed %q, publish all %v; want %q", exposed, s.network.publishAll, want)
	}
	kinds := map[string]string{}
	for _, m := range s.mounts {
		kinds[m.target] = m.kind + ":" + m.source
	}
	want := map[string]string{"/src": guestspec.MountBind + `:C:\src`, "/data": guestspec.MountVolume + ":vol",
		"/scratch": guestspec.MountTmpfs + ":", "/anon": guestspec.MountVolume + ":"}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("mount %s: %q, want %q", k, kinds[k], v)
		}
	}
	if len(s.mounts) != 4 {
		t.Errorf("mounts %+v", s.mounts)
	}
	if s.logs.driver != "json-file" || s.logs.maxSize != 1<<20 {
		t.Errorf("logs %+v", s.logs)
	}
	if !s.init || len(warnings) != 0 {
		t.Errorf("--init: %v, warnings %q", s.init, warnings)
	}
}

func TestSpecFromCreateBridgeAliases(t *testing.T) {
	req := createRun(t)
	req.HostConfig.NetworkMode = "bridge"
	s, _, err := specFromCreate(req)
	if err != nil || len(s.network.attach) != 0 {
		t.Fatalf("bridge: %+v, %v", s.network.attach, err)
	}
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"bridge": {IPAMConfig: &dnetwork.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.0.2.20")}}}}
	s, _, err = specFromCreate(req)
	if err != nil || len(s.network.attach) != 1 || s.network.attach[0].name != network.User {
		t.Fatalf("bridge with an address: %+v, %v", s.network.attach, err)
	}
	// The docker CLI puts --ip6 given no --network on the endpoint
	// "default", which planNetwork refuses, as Docker does.
	req.HostConfig.NetworkMode = "default"
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"default": {IPAMConfig: &dnetwork.EndpointIPAMConfig{IPv6Address: netip.MustParseAddr("fd5e::9")}}}}
	s, _, err = specFromCreate(req)
	if err != nil || len(s.network.attach) != 1 || s.network.attach[0].name != network.User || s.network.attach[0].ip6 != "fd5e::9" {
		t.Fatalf("default with an address: %+v, %v", s.network.attach, err)
	}
	if _, err := planNetwork(t.TempDir(), s.network); err == nil || !strings.Contains(err.Error(), "user-specified IP address is supported on user-defined networks only") {
		t.Errorf("default with an address planned: %v", err)
	}
}

// Docker's socket, as Testcontainers' Ryuk, Docker Compose's
// use_api_socket and Dev Containers' docker-outside-of-docker bind it, and
// named pipes, are sockets.
func TestSpecFromCreateSockets(t *testing.T) {
	req := createRun(t)
	req.HostConfig.Binds = []string{"//./pipe/runwhp_engine-e2e-1:/var/run/docker.sock", "/var/run/docker.sock:/run/d.sock:rw"}
	req.HostConfig.Mounts = []mount.Mount{
		{Type: mount.TypeBind, Source: "/var/run/docker.sock", Target: "/var/run/docker-host.sock"},
		{Type: mount.TypeNamedPipe, Source: `\\.\pipe\openssh-ssh-agent`, Target: "/run/ssh.sock", ReadOnly: true},
	}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range s.mounts {
		if m.kind == guestspec.MountSocket {
			got = append(got, m.source+" "+m.pipe+" "+m.target)
		}
	}
	want := []string{
		`//./pipe/runwhp_engine-e2e-1 \\.\pipe\runwhp_engine-e2e-1 /var/run/docker.sock`,
		`/var/run/docker.sock  /run/d.sock`,
		`/var/run/docker.sock  /var/run/docker-host.sock`,
		`\\.\pipe\openssh-ssh-agent \\.\pipe\openssh-ssh-agent /run/ssh.sock`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("sockets\n got %q\nwant %q", got, want)
	}
	req.HostConfig.Binds, req.HostConfig.Mounts = nil, []mount.Mount{{Type: mount.TypeNamedPipe, Source: `C:\x`, Target: "/x"}}
	if _, _, err := specFromCreate(req); err == nil || !strings.Contains(err.Error(), "not a named pipe") {
		t.Errorf("npipe of a file: %v", err)
	}
	// What docker-outside-of-docker asks besides: SELinux labels, which
	// change nothing.
	req.HostConfig.Mounts, req.HostConfig.SecurityOpt = nil, []string{"label=disable", "label:type:x"}
	if _, _, err := specFromCreate(req); err != nil {
		t.Errorf("label options: %v", err)
	}
}

// /lib/modules, as kind binds it for its nodes, is the guest kernel's;
// other Linux paths stay refused.
// TestSpecFromCreateCgroup checks K3sContainer's bind of the host's
// /sys/fs/cgroup, which gives the container's own cgroup.
func TestSpecFromCreateCgroup(t *testing.T) {
	req := createRun(t)
	req.HostConfig.Binds = []string{"/sys/fs/cgroup:/sys/fs/cgroup:rw"}
	req.HostConfig.Mounts = []mount.Mount{{Type: mount.TypeBind, Source: "/sys/fs/cgroup/", Target: "/c", ReadOnly: true}}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range s.mounts {
		if m.kind == guestspec.MountCgroup {
			got = append(got, fmt.Sprint(m.source, " ", m.target, " ", m.readOnly))
		}
	}
	if want := []string{"/sys/fs/cgroup /sys/fs/cgroup false", "/sys/fs/cgroup /c true"}; !slices.Equal(got, want) {
		t.Errorf("cgroup binds\n got %q\nwant %q", got, want)
	}
}

func TestSpecFromCreateModules(t *testing.T) {
	req := createRun(t)
	req.HostConfig.Binds = []string{"/lib/modules:/lib/modules:ro"}
	req.HostConfig.Mounts = []mount.Mount{{Type: mount.TypeBind, Source: "/lib/modules/6.18.64/kernel/", Target: "/k"}}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range s.mounts {
		if m.kind == guestspec.MountModules {
			got = append(got, fmt.Sprint(m.source, " ", m.target, " ", m.readOnly))
		}
	}
	if want := []string{"/lib/modules /lib/modules true", "/lib/modules/6.18.64/kernel /k false"}; !slices.Equal(got, want) {
		t.Errorf("modules\n got %q\nwant %q", got, want)
	}
	for _, hc := range []struct {
		binds  []string
		mounts []mount.Mount
	}{
		{binds: []string{"/lib:/lib"}},
		{mounts: []mount.Mount{{Type: mount.TypeBind, Source: "/lib/modulesx", Target: "/x"}}},
		{binds: []string{"/sys/fs/cgroup/kubepods:/x"}},
		{binds: []string{"/sys/fs:/x"}},
	} {
		req.HostConfig.Binds, req.HostConfig.Mounts = hc.binds, hc.mounts
		if _, _, err := specFromCreate(req); err == nil || !strings.Contains(err.Error(), "not an absolute Windows path") {
			t.Errorf("%v %v: %v", hc.binds, hc.mounts, err)
		}
	}
}

// A volume a mount makes gets the mount's labels, as Docker gives them:
// Testcontainers' Ryuk finds the volumes of a session by them.
func TestSpecFromCreateVolumeLabels(t *testing.T) {
	req := createRun(t)
	req.HostConfig.Binds = nil
	req.HostConfig.Mounts = []mount.Mount{{Type: mount.TypeVolume, Source: "tc-data", Target: "/data",
		VolumeOptions: &mount.VolumeOptions{Labels: map[string]string{"org.testcontainers.sessionId": "s1"}}}}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planMounts(s.mounts, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.volumes) != 1 || plan.volumes[0].labels["org.testcontainers.sessionId"] != "s1" {
		t.Errorf("volumes %+v", plan.volumes)
	}
}

// TestSpecFromCreateCaps takes --cap-add, --cap-drop, --security-opt and
// --group-add, and the empty lists of paths the docker CLI sends for
// systempaths=unconfined.
func TestSpecFromCreateCaps(t *testing.T) {
	req := createRun(t)
	req.HostConfig.GroupAdd = []string{"0", "audio"}
	req.HostConfig.CapAdd, req.HostConfig.CapDrop = []string{"sys_ptrace", "CAP_NET_ADMIN"}, []string{"all"}
	req.HostConfig.SecurityOpt = []string{"no-new-privileges", "label=disable"}
	s, warnings, err := specFromCreate(req)
	if err != nil || strings.Join(s.capAdd, " ") != "CAP_NET_ADMIN CAP_SYS_PTRACE" || strings.Join(s.capDrop, " ") != "ALL" {
		t.Errorf("%q, %q, %v", s.capAdd, s.capDrop, err)
	}
	if strings.Join(s.groupAdd, " ") != "0 audio" {
		t.Errorf("groups %q", s.groupAdd)
	}
	if !s.security.NoNewPrivileges || len(s.security.Given) != 2 {
		t.Errorf("security options %+v", s.security)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings %q", warnings)
	}
	if len(s.maskedPaths) == 0 || len(s.readonlyPaths) == 0 {
		t.Errorf("no paths confined: %q, %q", s.maskedPaths, s.readonlyPaths)
	}
	req.HostConfig.MaskedPaths, req.HostConfig.ReadonlyPaths = []string{}, []string{}
	if s, _, err = specFromCreate(req); err != nil || len(s.maskedPaths) != 0 || len(s.readonlyPaths) != 0 {
		t.Errorf("systempaths=unconfined: %q, %q, %v", s.maskedPaths, s.readonlyPaths, err)
	}
}

func TestSpecFromCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*dcontainer.CreateRequest)
		want string
	}{
		// The docker CLI sends a profile's JSON, never its file's name.
		{"seccomp file", func(r *dcontainer.CreateRequest) { r.HostConfig.SecurityOpt = []string{"seccomp=/p.json"} }, "--security-opt seccomp=/p.json"},
		{"seccomp NOTIFY", func(r *dcontainer.CreateRequest) {
			r.HostConfig.SecurityOpt = []string{`seccomp={"defaultAction":"SCMP_ACT_NOTIFY"}`}
		}, "SCMP_ACT_NOTIFY is not supported"},
		{"an unknown capability", func(r *dcontainer.CreateRequest) { r.HostConfig.CapAdd = []string{"NOPE"} }, `unknown capability: "CAP_NOPE"`},
		{"host network alias", func(r *dcontainer.CreateRequest) {
			r.HostConfig.NetworkMode = "host"
			r.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{"host": {Aliases: []string{"a"}}}}
		}, "invalid config for network host: invalid endpoint settings:\nnetwork-scoped aliases are only supported for user-defined networks"},
		{"container network without a name", func(r *dcontainer.CreateRequest) { r.HostConfig.NetworkMode = "container:" }, "invalid network mode: invalid container format container:<name|id>"},
		{"container network alias", func(r *dcontainer.CreateRequest) {
			r.HostConfig.NetworkMode = "container:x"
			r.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{"container:x": {Aliases: []string{"a"}}}}
		}, "invalid config for network container:x: invalid endpoint settings:\nnetwork-scoped aliases are only supported for user-defined networks"},
		{"link-local", func(r *dcontainer.CreateRequest) {
			r.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
				"app": {IPAMConfig: &dnetwork.EndpointIPAMConfig{LinkLocalIPs: []netip.Addr{netip.MustParseAddr("fe80::9")}}}}}
		}, "--link-local-ip is not supported"},
		{"sctp", func(r *dcontainer.CreateRequest) {
			r.HostConfig.PortBindings = dnetwork.PortMap{dnetwork.MustParsePort("132/sctp"): {{HostPort: "132"}}}
		}, "sctp ports cannot be published"},
		{"relative bind", func(r *dcontainer.CreateRequest) { r.HostConfig.Binds = []string{"./src:/src"} }, "relative"},
		{"rm and restart", func(r *dcontainer.CreateRequest) {
			r.HostConfig.RestartPolicy = dcontainer.RestartPolicy{Name: "always"}
		}, "--restart and --rm"},
		{"no image", func(r *dcontainer.CreateRequest) { r.Config.Image = "" }, "no image"},
		{"unconfined and other", func(r *dcontainer.CreateRequest) {
			r.HostConfig.SecurityOpt = []string{"label=disable", "seccomp=unconfined", "apparmor:unconfined", "apparmor=docker-default"}
		},
			"--security-opt apparmor=docker-default is"},
	} {
		req := createRun(t)
		tc.edit(&req)
		_, _, err := specFromCreate(req)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			continue
		}
		if httpStatus(err) != http.StatusBadRequest {
			t.Errorf("%s: status %d", tc.name, httpStatus(err))
		}
	}
}

// TestSpecFromCreateCPUSet takes CpusetCpus and CpusetMems, checked as
// Docker's daemon checks them.
func TestSpecFromCreateCPUSet(t *testing.T) {
	req := createRun(t)
	req.HostConfig.CpusetCpus, req.HostConfig.CpusetMems = "0", "0"
	s, _, err := specFromCreate(req)
	if err != nil || s.cpusetCpus != "0" || s.cpusetMems != "0" {
		t.Errorf("%+v, %v", s, err)
	}
	req.HostConfig.CpusetCpus = "0-999"
	if _, _, err := specFromCreate(req); err == nil || httpStatus(err) != http.StatusBadRequest || !strings.HasPrefix(err.Error(), "Requested CPUs are not available - requested 0-999") {
		t.Errorf("0-999: %v", err)
	}
}

// TestSpecFromCreateMAC reads an endpoint's MacAddress as the container's
// MAC on that network, and on runwhp's default network.
func TestSpecFromCreateMAC(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	if _, err := st.Create("front"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ mode, want string }{{"front", "front"}, {"bridge", ""}} {
		req := createRun(t)
		req.HostConfig.NetworkMode = dcontainer.NetworkMode(c.mode)
		req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
			c.mode: {MacAddress: dnetwork.HardwareAddr{2, 0, 0, 0xaa, 0xbb, 0xcc}},
		}}
		s, _, err := specFromCreate(req)
		if err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		n, err := planNetwork(root, s.network)
		if err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		if c.want != "" && (len(n.networks) != 1 || n.networks[0].MAC != "02:00:00:aa:bb:cc") || c.want == "" && n.mac != "02:00:00:aa:bb:cc" {
			t.Errorf("%s: %+v", c.mode, n)
		}
	}
}

// TestSpecFromCreateSharedNetwork reads a create request for a container in
// another's network as Docker's daemon does: the endpoint named as the mode
// alone counts, and what conflicts with sharing is refused in Docker's words.
func TestSpecFromCreateSharedNetwork(t *testing.T) {
	root := t.TempDir()
	shared := func(r *dcontainer.CreateRequest) {
		r.HostConfig.NetworkMode = "container:x"
		r.HostConfig.AutoRemove = false
	}
	req := createRun(t)
	shared(&req)
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"front":       {Aliases: []string{"a"}},
		"container:x": {MacAddress: dnetwork.HardwareAddr{2, 0x42, 0xac, 0x11, 0, 9}},
	}}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	if !s.memoryDefault {
		t.Error("no memory given, and not the default")
	}
	n, err := planNetwork(root, s.network)
	if err != nil || n.mode != "container:x" || n.enabled || len(n.networks) != 0 {
		t.Errorf("planned %+v, %v", n, err)
	}

	for _, tc := range []struct {
		name string
		edit func(*dcontainer.CreateRequest)
		want string
	}{
		{"published", func(r *dcontainer.CreateRequest) {
			r.HostConfig.PortBindings = dnetwork.PortMap{dnetwork.MustParsePort("80/tcp"): {{HostPort: "1234"}}}
		}, "conflicting options: port publishing and the container type network mode"},
		{"all published", func(r *dcontainer.CreateRequest) { r.HostConfig.PublishAllPorts = true }, "conflicting options: port publishing and the container type network mode"},
		{"exposed", func(r *dcontainer.CreateRequest) {
			r.Config.ExposedPorts = dnetwork.PortSet{dnetwork.MustParsePort("80/tcp"): {}}
		}, "conflicting options: port exposing and the container type network mode"},
		{"dns", func(r *dcontainer.CreateRequest) { r.HostConfig.DNS = []netip.Addr{netip.MustParseAddr("1.1.1.1")} }, "conflicting options: dns and the network mode"},
		{"ip6", func(r *dcontainer.CreateRequest) {
			r.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
				"container:x": {IPAMConfig: &dnetwork.EndpointIPAMConfig{IPv6Address: netip.MustParseAddr("fd51:7::9")}}}}
		}, "invalid config for network container:x: invalid endpoint settings:\nuser-specified IP address is supported on user-defined networks only"},
		{"extra hosts", func(r *dcontainer.CreateRequest) { r.HostConfig.ExtraHosts = []string{"x:1.2.3.4"} }, "conflicting options: custom host-to-IP mapping and the network mode"},
		{"ip", func(r *dcontainer.CreateRequest) {
			r.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
				"container:x": {IPAMConfig: &dnetwork.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("172.30.0.9")}}}}
		}, "invalid config for network container:x: invalid endpoint settings:\nuser-specified IP address is supported on user-defined networks only"},
	} {
		req := createRun(t)
		shared(&req)
		tc.edit(&req)
		s, _, err := specFromCreate(req)
		if err == nil {
			_, err = planNetwork(root, s.network)
		}
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// A container on the host's network: Docker's daemon looks at the host's
// endpoint alone, and discards published ports, saying so.
func TestSpecFromCreateHostNetwork(t *testing.T) {
	root := t.TempDir()
	req := createRun(t)
	req.HostConfig.NetworkMode = "host"
	req.HostConfig.PortBindings = dnetwork.PortMap{dnetwork.MustParsePort("80/tcp"): {{HostPort: "8080"}}}
	req.HostConfig.DNS = []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	req.HostConfig.ExtraHosts = []string{"x:1.2.3.4"}
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"front": {Aliases: []string{"a"}},
		"host":  {},
	}}
	s, warnings, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(warnings) != "[Published ports are discarded when using host network mode]" {
		t.Errorf("warnings %q", warnings)
	}
	n, err := planNetwork(root, s.network)
	if err != nil || n.mode != "host" || !n.enabled || len(n.networks) != 0 || n.publish != nil || len(n.hosts) != 1 || len(n.dns.servers) != 1 {
		t.Errorf("planned %+v, %v", n, err)
	}
	req.HostConfig.PortBindings = nil
	if _, warnings, err := specFromCreate(req); err != nil || len(warnings) != 0 {
		t.Errorf("without ports: %q, %v", warnings, err)
	}
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"host": {IPAMConfig: &dnetwork.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("172.17.0.99")}}}}
	s, _, err = specFromCreate(req)
	if err == nil {
		_, err = planNetwork(root, s.network)
	}
	if err == nil || !strings.Contains(err.Error(), "invalid config for network host: invalid endpoint settings:\n* user-specified IP address is supported on user-defined networks only") {
		t.Errorf("--ip: %v", err)
	}
}

// TestSharedNetworkStatuses answers a container whose network's container
// does not run as Docker's daemon does: a conflict while it is stopped, and a
// server error once it is gone, as its runwhp words them.
func TestSharedNetworkStatuses(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{container.HostNotRunning("web", "exited"), http.StatusConflict},
		{container.HostGone("f93d"), http.StatusInternalServerError},
		{fmt.Errorf("Cannot restart container b: %w", container.HostNotRunning("web", "exited")), http.StatusConflict},
	} {
		if got := httpStatus(c.err); got != c.want {
			t.Errorf("%v: %d, want %d", c.err, got, c.want)
		}
		again := container.ReplyError(container.Reply{Error: c.err.Error()})
		if got := httpStatus(again); got != c.want {
			t.Errorf("%v, from a reply: %d, want %d", c.err, got, c.want)
		}
		if !errors.Is(again, container.ErrNotRunning) {
			t.Errorf("%v, from a reply: not ErrNotRunning", c.err)
		}
	}
}

func TestPipePath(t *testing.T) {
	for _, in := range []string{"runwhp_engine-x", `\\.\pipe\runwhp_engine-x`, "//./pipe/runwhp_engine-x", `\.\pipe\runwhp_engine-x`, `\\.\PIPE\runwhp_engine-x`} {
		if got := pipePath(in); got != `\\.\pipe\runwhp_engine-x` {
			t.Errorf("pipePath(%q) = %q", in, got)
		}
	}
}

// RUNWHP_PUBLISH_ADDRESS is where ports listen that were published with no
// address: by -p, by -P, by the API and by compose. One given stays.
func TestPublishAddressSetting(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUNWHP_PUBLISH_ADDRESS", "0.0.0.0")
	for in, want := range map[string]string{"8080:80": "[0.0.0.0:8080->80/tcp]", "53/udp": "[0.0.0.0:0->53/udp]", "127.0.0.1:8080:80": "[127.0.0.1:8080->80/tcp]"} {
		if n, err := parseNetworkFlags(root, networkFlags{publish: []string{in}}); err != nil || fmt.Sprint(n.publish) != want {
			t.Errorf("-p %s: %v, %v; want %s", in, n.publish, err, want)
		}
	}
	req := createRun(t)
	req.HostConfig.PortBindings = dnetwork.PortMap{
		dnetwork.MustParsePort("80/tcp"):  {{HostPort: "8080"}},
		dnetwork.MustParsePort("443/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "8443"}},
	}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	n, err := planNetwork(root, s.network)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range n.publish {
		got = append(got, p.String())
	}
	sort.Strings(got)
	if want := []string{"0.0.0.0:8080->80/tcp", "127.0.0.1:8443->443/tcp"}; !reflect.DeepEqual(got, want) {
		t.Errorf("API ports %q, want %q", got, want)
	}

	t.Setenv("RUNWHP_PUBLISH_ADDRESS", "localhost")
	if _, err := parseNetworkFlags(root, networkFlags{publish: []string{"8080:80"}}); err == nil || !strings.Contains(err.Error(), `RUNWHP_PUBLISH_ADDRESS="localhost": "localhost" is not an IP address`) {
		t.Errorf("a bad setting: %v", err)
	}
	if _, err := parseNetworkFlags(root, networkFlags{publish: []string{"127.0.0.1:8080:80"}}); err != nil {
		t.Errorf("a bad setting, with an address given: %v", err)
	}
}
