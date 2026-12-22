package compose

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
)

// project writes files into a directory of their own and loads the
// project there.
func project(t *testing.T, files map[string]string, o LoadOptions) (*types.Project, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "My.App_X")
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o.ProjectDir = dir
	for i, f := range o.Files {
		o.Files[i] = filepath.Join(dir, f)
	}
	p, err := Load(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

const full = `
services:
  web:
    extends:
      file: base.yaml
      service: base
    build:
      context: ./app
      args: {V: "1"}
    command: ["sh", "-c", "echo $${GREETING}"]
    entrypoint: /bin/sh -c
    environment:
      GREETING: ${GREETING:-hello}
      UNSET:
    env_file: [web.env]
    ports: ["8080:80", "127.0.0.2:8443:443/tcp", "9000", "5353:53/udp"]
    expose: ["9100", "9200/udp"]
    extra_hosts: ["h:host-gateway", "x=1.2.3.4"]
    networks:
      front:
        aliases: [www]
      back:
        ipv4_address: 172.30.0.9
    volumes:
      - ./data:/data:ro
      - type: bind
        source: ./cache
        target: /cache
        consistency: delegated
        bind: {create_host_path: false}
      - named:/named:nocopy
      - /anon
      - type: tmpfs
        target: /tmp/t
        tmpfs: {size: 1048576, mode: 0o1777}
    tmpfs: ["/run:size=64m"]
    secrets: [pw, {source: pw, target: other}]
    configs: [conf]
    restart: unless-stopped
    mem_limit: 512m
    cpus: 1.5
    healthcheck:
      test: ["CMD", "wget", "-q", "localhost"]
      interval: 2s
      retries: 4
      start_period: 10s
      start_interval: 1s
    depends_on:
      db: {condition: service_healthy}
    hostname: web-host
    user: "1000:1000"
    working_dir: /app
    tty: true
    stdin_open: true
    stop_signal: SIGUSR1
    stop_grace_period: 1500ms
    labels: {tier: front}
    logging:
      driver: json-file
      options: {max-size: 10m, max-file: "3", compress: "true"}
    pull_policy: always
    platform: linux/amd64
    storage_opt: {size: 8g}
  client:
    image: alpine:3.20
    links: ["web:frontend", "db"]
    external_links: ["outside:o"]
    networks: [back]
  db:
    image: postgres:17
    networks: [back]
    deploy:
      replicas: 1
      resources:
        limits: {memory: 1g, cpus: "2"}
      restart_policy: {condition: on-failure, max_attempts: 3}
  worker:
    image: alpine:3.20
    network_mode: none
    scale: 3
    attach: false
    healthcheck: {disable: true}
volumes:
  named: {}
networks:
  front: {}
  back: {}
secrets:
  pw: {file: ./pw.txt}
configs:
  conf: {file: ./conf.ini}
`

func TestTranslate(t *testing.T) {
	p, dir := project(t, map[string]string{
		"compose.yaml": full,
		"base.yaml":    "services:\n  base:\n    image: mine/web:1\n    labels: {from: base}\n",
		"web.env":      "FROM_FILE=1\n",
		"pw.txt":       "secret",
		"conf.ini":     "x=1",
	}, LoadOptions{})
	if p.Name != "myapp_x" {
		t.Errorf("project name %q", p.Name)
	}
	var pr Problems
	Check(p, ServicesOf(p, nil), &pr)
	web := Translate(p, p.Services["web"], &pr)
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}
	want := Container{
		Service: "web", Image: "mine/web:1",
		Entrypoint: []string{"/bin/sh", "-c"}, EntrypointSet: true, Command: []string{"sh", "-c", "echo ${GREETING}"},
		Env:        []string{"FROM_FILE=1", "GREETING=hello"},
		WorkingDir: "/app", User: "1000:1000", Hostname: "web-host", TTY: true, StdinOpen: true,
		Memory: 512 << 20, NanoCPUs: 15e8,
		Networks: []Attachment{{Name: "myapp_x_back", Aliases: []string{"web"}, IPv4: "172.30.0.9"},
			{Name: "myapp_x_front", Aliases: []string{"web", "www"}}},
		Ports:      []Port{{HostPort: 8080, Target: 80, Protocol: "tcp"}, {HostIP: "127.0.0.2", HostPort: 8443, Target: 443, Protocol: "tcp"}, {Target: 9000, Protocol: "tcp"}, {HostPort: 5353, Target: 53, Protocol: "udp"}},
		Expose:     []string{"9100", "9200/udp"},
		ExtraHosts: []string{"h:host-gateway", "x:1.2.3.4"},
		Mounts: []Mount{
			{Kind: MountBind, Source: filepath.Join(dir, "data"), Target: "/data", ReadOnly: true, Create: true},
			{Kind: MountBind, Source: filepath.Join(dir, "cache"), Target: "/cache", Delegated: true},
			{Kind: MountVolume, Source: "myapp_x_named", Target: "/named", NoCopy: true},
			{Kind: MountVolume, Target: "/anon"},
			{Kind: MountTmpfs, Target: "/tmp/t", Options: "size=1048576,mode=1777"},
			{Kind: MountTmpfs, Target: "/run", Options: "size=64m"},
			{Kind: MountBind, Source: filepath.Join(dir, "pw.txt"), Target: "/run/secrets/pw", ReadOnly: true},
			{Kind: MountBind, Source: filepath.Join(dir, "pw.txt"), Target: "/run/secrets/other", ReadOnly: true},
			{Kind: MountBind, Source: filepath.Join(dir, "conf.ini"), Target: "/conf", ReadOnly: true},
		},
		Restart:     "unless-stopped",
		Health:      &Health{Test: []string{"CMD", "wget", "-q", "localhost"}, Interval: 2 * time.Second, StartPeriod: 10 * time.Second, StartInterval: time.Second, Retries: 4},
		StopSignal:  "SIGUSR1",
		StopTimeout: ptr(2),
		StorageSize: "8g",
		Labels:      map[string]string{"tier": "front", "from": "base"},
		LogDriver:   "local", LogOpts: []string{"max-file=3", "max-size=10m"},
		PullPolicy: "always", Platform: "linux/amd64", Replicas: 1, Attach: true,
	}
	if !reflect.DeepEqual(web, want) {
		t.Errorf("web:\n got %+v\nwant %+v", web, want)
	}
	if !slices.ContainsFunc(pr.Warnings, func(w string) bool { return strings.Contains(w, "log option compress is ignored") }) {
		t.Errorf("warnings: %q", pr.Warnings)
	}

	// A link is the linking service's alone.
	client := Translate(p, p.Services["client"], &pr)
	if len(client.Networks) != 1 || !reflect.DeepEqual(client.Networks[0].Links, []string{"web:frontend", "db:db", "outside:o"}) {
		t.Errorf("client: %+v", client.Networks)
	}
	db := Translate(p, p.Services["db"], &pr)
	if db.Memory != 1<<30 || db.NanoCPUs != 2e9 || db.Restart != "on-failure:3" || db.Image != "postgres:17" ||
		len(db.Networks) != 1 || !reflect.DeepEqual(db.Networks[0].Aliases, []string{"db"}) {
		t.Errorf("db: %+v", db)
	}
	worker := Translate(p, p.Services["worker"], &pr)
	if !worker.NoNetwork || worker.Replicas != 3 || worker.Attach || !worker.Health.Disable || worker.Restart != "no" {
		t.Errorf("worker: %+v", worker)
	}
	if name := ImageName(p.Name, types.ServiceConfig{Name: "api"}); name != "myapp_x-api" {
		t.Errorf("a built image's name: %s", name)
	}
	if got := DependsOnLabel(p.Services["web"]); got != "db:service_healthy:false" {
		t.Errorf("depends_on label %q", got)
	}
	if ContainerName("p", p.Services["web"], 2) != "p-web-2" || OneoffName("p", "web", "0123456789abcdef") != "p-web-run-0123456789ab" {
		t.Error("names")
	}
}

func ptr[T any](v T) *T { return &v }

// Docker's socket and named pipes reach runwhp's run with their sources as
// written, for it to read as sockets.
func TestSocketMounts(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  ci:
    image: docker:cli
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - //./pipe/docker_engine:/var/run/desktop.sock
      - type: npipe
        source: \\.\pipe\openssh-ssh-agent
        target: /run/ssh.sock
  api:
    image: docker:cli
    use_api_socket: true
  own:
    image: docker:cli
    use_api_socket: true
    volumes: ["//./pipe/docker_engine:/var/run/docker.sock"]
`}, LoadOptions{})
	for name, want := range map[string]string{"api": "/var/run/docker.sock", "own": "//./pipe/docker_engine"} {
		var pr Problems
		c := Translate(p, p.Services[name], &pr)
		if err := pr.Err(); err != nil || len(c.Mounts) != 1 || c.Mounts[0].Source != want || c.Mounts[0].Target != "/var/run/docker.sock" {
			t.Errorf("%s: mounts %+v, %v", name, c.Mounts, err)
		}
	}
	var pr Problems
	ci := Translate(p, p.Services["ci"], &pr)
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ci.Mounts {
		got = append(got, m.Kind+" "+m.Source+" "+m.Target)
	}
	want := []string{
		`bind /var/run/docker.sock /var/run/docker.sock`,
		`bind //./pipe/docker_engine /var/run/desktop.sock`,
		`bind \\.\pipe\openssh-ssh-agent /run/ssh.sock`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts\n got %q\nwant %q", got, want)
	}
}

// TestTranslateBuild translates a build section's ssh into --ssh's specs.
func TestTranslateBuild(t *testing.T) {
	p, dir := project(t, map[string]string{"compose.yaml": `
services:
  app:
    build:
      context: .
      ssh:
        - default
        - key=./id_ed25519
      additional_contexts:
        extra: ./other
        img: docker-image://busybox:1.36
        dep: service:base
  base:
    build: ./base
  named:
    image: me/named:1
    build: ./base
  user:
    build:
      context: .
      additional_contexts: {n: "service:named"}
`}, LoadOptions{})
	var pr Problems
	b := TranslateBuild(p, p.Services["app"], &pr)
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"default", "key=" + filepath.Join(dir, "id_ed25519")}
	if !slices.Equal(b.SSH, want) {
		t.Errorf("ssh %q, want %q", b.SSH, want)
	}
	wantCtx := map[string]string{"extra": filepath.Join(dir, "other"), "img": "docker-image://busybox:1.36", "dep": "docker-image://myapp_x-base"}
	if !maps.Equal(b.Contexts, wantCtx) || !slices.Equal(b.After, []string{"base"}) {
		t.Errorf("contexts %q after %q, want %q", b.Contexts, b.After, wantCtx)
	}
	if b := TranslateBuild(p, p.Services["user"], &pr); b.Contexts["n"] != "docker-image://me/named:1" {
		t.Errorf("a context of a service with an image: %q", b.Contexts)
	}
}

// TestTranslateBuildCache passes caches on, leaves out one to read of a
// type there is no reading, and refuses one to write.
func TestTranslateBuildCache(t *testing.T) {
	p, dir := project(t, map[string]string{"compose.yaml": `
services:
  app: {image: a, build: {context: ., cache_from: [reg.io/app:cache, type=gha, "type=local,src=c"], cache_to: ["type=local,dest=c,mode=max"]}}
  bad: {image: b, build: {context: ., cache_to: ["type=s3,bucket=b"]}}
`}, LoadOptions{})
	var pr Problems
	b := TranslateBuild(p, p.Services["app"], &pr)
	if !slices.Equal(b.CacheFrom, []string{"reg.io/app:cache", "type=local,src=c"}) || !slices.Equal(b.CacheTo, []string{"type=local,dest=c,mode=max"}) || b.Dir != dir {
		t.Errorf("caches: from %q, to %q, in %q, want %q", b.CacheFrom, b.CacheTo, b.Dir, dir)
	}
	if len(pr.Warnings) != 1 || !strings.Contains(pr.Warnings[0], "type gha is not supported") || len(pr.Errors) != 0 {
		t.Errorf("problems: %+v", pr)
	}
	if TranslateBuild(p, p.Services["bad"], &pr); len(pr.Errors) != 1 || !strings.Contains(pr.Errors[0].Error(), "type s3 is not supported") {
		t.Errorf("problems: %+v", pr)
	}
}

// TestTranslateBuildNetwork passes build.network: host on, and the
// network.host entitlement; other entitlements are ignored, with a word.
func TestTranslateBuildNetwork(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  host: {image: a, build: {context: ., network: host}}
  allow: {image: b, build: {context: ., entitlements: [network.host, security.insecure]}}
  other: {image: c, build: {context: ., entitlements: [device=x]}}
`}, LoadOptions{})
	var pr Problems
	if b := TranslateBuild(p, p.Services["host"], &pr); !b.HostNetwork || b.AllowNetworkHost || b.NoNetwork {
		t.Errorf("network host: %+v", b)
	}
	if b := TranslateBuild(p, p.Services["allow"], &pr); b.HostNetwork || !b.AllowNetworkHost {
		t.Errorf("entitlement: %+v", b)
	}
	if len(pr.Warnings) != 0 {
		t.Errorf("warnings %q", pr.Warnings)
	}
	TranslateBuild(p, p.Services["other"], &pr)
	if !slices.Equal(pr.Warnings, []string{`service "other": build entitlements is ignored`}) {
		t.Errorf("warnings %q", pr.Warnings)
	}
}

// TestSharedNetworkMode translates network_mode service: and container:,
// which joins no network of the project's.
func TestSharedNetworkMode(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  web: {image: a}
  side: {image: a, network_mode: "service:web"}
  ext: {image: a, network_mode: "container:other"}
`}, LoadOptions{})
	var pr Problems
	for name, want := range map[string]string{"side": "service:web", "ext": "container:other", "web": ""} {
		c := Translate(p, p.Services[name], &pr)
		if c.SharedNetwork != want || want != "" && len(c.Networks) != 0 {
			t.Errorf("%s: %q, networks %+v", name, c.SharedNetwork, c.Networks)
		}
	}
	if err := pr.Err(); err != nil {
		t.Error(err)
	}
	if d := p.Services["side"].DependsOn["web"]; d.Condition != "service_started" || !d.Restart {
		t.Errorf("side's dependency on web: %+v", d)
	}
}

// network_mode: host puts the service on the host's network, joining none
// of the project's, and discards its ports, saying so, as Docker Compose
// does; networks beside it are refused, as by compose-go.
func TestHostNetworkMode(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  web: {image: a, network_mode: host, ports: ["8080:80", "53:53/udp"], expose: ["9000"]}
  side: {image: a, network_mode: "service:web"}
`}, LoadOptions{})
	var pr Problems
	c := Translate(p, p.Services["web"], &pr)
	if !c.HostNetwork || len(c.Networks) != 0 || c.Ports != nil || fmt.Sprint(c.Expose) != "[80/tcp 53/udp 9000]" {
		t.Errorf("web: %+v", c)
	}
	if err := pr.Err(); err != nil {
		t.Error(err)
	}
	if fmt.Sprint(pr.Warnings) != `[service "web": Published ports are discarded when using host network mode]` {
		t.Errorf("warnings %q", pr.Warnings)
	}
	if side := Translate(p, p.Services["side"], &pr); side.SharedNetwork != "service:web" || side.HostNetwork {
		t.Errorf("side: %+v", side)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`
services:
  web: {image: a, network_mode: host, networks: [n]}
networks:
  n: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), LoadOptions{ProjectDir: dir}); err == nil || !strings.Contains(err.Error(), "service web declares mutually exclusive `network_mode` and `networks`") {
		t.Errorf("network_mode host with networks: %v", err)
	}
}

// A service's platform is its own, else DOCKER_DEFAULT_PLATFORM's, from
// the environment or .env.
func TestPlatform(t *testing.T) {
	p, _ := project(t, map[string]string{
		"compose.yaml": `
services:
  arm: {image: a, platform: linux/arm64}
  plain: {image: a}
`,
		".env": "DOCKER_DEFAULT_PLATFORM=linux/riscv64\n",
	}, LoadOptions{})
	var pr Problems
	Check(p, ServicesOf(p, nil), &pr)
	arm, plain := Translate(p, p.Services["arm"], &pr), Translate(p, p.Services["plain"], &pr)
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}
	if arm.Platform != "linux/arm64" || plain.Platform != "linux/riscv64" {
		t.Errorf("platforms %q and %q", arm.Platform, plain.Platform)
	}
}

// A build is for the service's platform alone, which build.platforms must
// list if it lists any; else for build.platforms, as Docker Compose's.
func TestBuildPlatforms(t *testing.T) {
	files := map[string]string{"compose.yaml": `
services:
  one: {image: a, build: {context: ., platforms: [linux/arm64]}}
  two: {image: b, build: {context: ., platforms: [linux/amd64, linux/arm64]}}
  pick: {image: c, platform: linux/arm64, build: {context: ., platforms: [linux/amd64, linux/arm64]}}
  plain: {image: d, build: .}
`}
	p, _ := project(t, files, LoadOptions{})
	var pr Problems
	for name, want := range map[string][]string{"one": {"linux/arm64"}, "two": {"linux/amd64", "linux/arm64"}, "pick": {"linux/arm64"}, "plain": nil} {
		b := TranslateBuild(p, p.Services[name], &pr)
		if !slices.Equal(b.Platforms, want) || b.PlatformErr != "" {
			t.Errorf("%s: platforms %q (%s), want %q", name, b.Platforms, b.PlatformErr, want)
		}
	}
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}

	files[".env"] = "DOCKER_DEFAULT_PLATFORM=linux/riscv64\n"
	p, _ = project(t, files, LoadOptions{})
	if b := TranslateBuild(p, p.Services["plain"], &pr); !slices.Equal(b.Platforms, []string{"linux/riscv64"}) {
		t.Errorf("DOCKER_DEFAULT_PLATFORM: platforms %q", b.Platforms)
	}
	b := TranslateBuild(p, p.Services["one"], &pr)
	if want := `service "one" build.platforms does not support value set by DOCKER_DEFAULT_PLATFORM: linux/riscv64`; b.PlatformErr != want {
		t.Errorf("DOCKER_DEFAULT_PLATFORM outside build.platforms: %q", b.PlatformErr)
	}
}

func TestRefused(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  host: {image: a, network_mode: "bridge2"}
  shares: {image: a, network_mode: "service:host"}
  dev: {image: a, devices: ["/dev/sda:/dev/sda"]}
  gpu: {image: a, gpus: all}
  vf: {image: a, volumes_from: [dev, "pid:ro", "container:outside", "container:other:rw"]}

  pid: {image: a, pid: host}
  sctp: {image: a, ports: ["132:132/sctp"]}
  range: {image: a, ports: ["8000-8001:80-81"]}
  ok: {image: a, links: [range]}
  sub: {image: a, volumes: [{type: volume, source: v, target: /v, volume: {subpath: x}}]}
  envsecret: {image: a, secrets: [es]}
  ipv6: {image: a, networks: {n: {ipv6_address: "fd00::9", link_local_ips: ["fe80::9"]}}}
  six: {image: a, networks: {n6: {ipv6_address: "fd00:6::9"}}}
  mac: {image: a, mac_address: "02:00:00:00:00:0a", networks: {n: {}, n6: {mac_address: "02:00:00:00:00:0b"}}}
  macdef: {image: a, mac_address: "02:00:00:00:00:0c", network_mode: bridge}
  macproj: {image: a, mac_address: "02:00:00:00:00:0d"}
  pinned: {image: a, cpuset: "0,1"}
  dom: {image: a, hostname: web, domainname: example.com}
volumes:
  v: {}
  dv: {driver: nfs}
networks:
  n: {}
  n6: {enable_ipv6: true, enable_ipv4: false, ipam: {config: [{subnet: "fd00:6::/64"}]}}
  ov: {driver: overlay}
  ip: {ipam: {driver: dhcp, config: [{subnet: 10.9.0.0/16}]}}
  in: {internal: true, ipam: {config: [{subnet: 10.8.0.0/16}]}, driver_opts: {com.docker.network.driver.mtu: "1400"}}
secrets:
  es: {environment: HOME}
`}, LoadOptions{})
	var pr Problems
	Check(p, ServicesOf(p, nil), &pr)
	for _, name := range ServicesOf(p, nil) {
		Translate(p, p.Services[name], &pr)
	}
	got := pr.Err().Error()
	if strings.Contains(got, `"shares"`) {
		t.Errorf("network_mode service: refused: %s", got)
	}
	for _, want := range []string{
		`service "host": network_mode bridge2 is not supported`,

		`service "dev": devices is not supported`,
		`service "gpu": gpus is not supported`,

		`service "pid": pid host is not supported`,

		`service "sctp": port 132/sctp cannot be published: runwhp publishes TCP and UDP ports`,
		`service "sub": /v: volume subpath is not supported`,
		`service "envsecret": secret es: only secrets from a file are supported`,
		`service "ipv6": network n: link_local_ips are not supported`,
		`volume dv: driver nfs is not supported`,
		`network ov: driver overlay is not supported`,
		`network ip: ipam driver dhcp is not supported`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no error saying %q in:\n%s", want, got)
		}
	}
	// Internal networks, their ipam config and driver options are taken,
	// as are IPv6 networks and ipv6_address.
	if strings.Contains(got, "network in") || strings.Contains(got, "n6") || strings.Contains(got, `"six"`) || len(pr.Warnings) > 0 {
		t.Errorf("network in or n6 refused or warned of: %s %q", got, pr.Warnings)
	}
	if c := Translate(p, p.Services["six"], &Problems{}); len(c.Networks) != 1 || c.Networks[0].IPv6 != "fd00:6::9" {
		t.Errorf("ipv6_address: %+v", c.Networks)
	}
	// mac_address: the service's on its first network, a network's own on
	// that network, and on runwhp's default network the service's.
	if c := Translate(p, p.Services["mac"], &Problems{}); len(c.Networks) != 2 || c.Networks[0].MAC != "02:00:00:00:00:0a" || c.Networks[1].MAC != "02:00:00:00:00:0b" || c.MacAddress != "" {
		t.Errorf("mac_address: %+v %q", c.Networks, c.MacAddress)
	}
	if c := Translate(p, p.Services["macdef"], &Problems{}); !c.DefaultNetwork || c.MacAddress != "02:00:00:00:00:0c" {
		t.Errorf("mac_address on the default network: %+v", c)
	}
	if c := Translate(p, p.Services["pinned"], &Problems{}); c.Cpuset != "0,1" {
		t.Errorf("cpuset: %q", c.Cpuset)
	}
	if c := Translate(p, p.Services["dom"], &Problems{}); c.Domainname != "example.com" || c.Hostname != "web" {
		t.Errorf("domainname: %q %q", c.Hostname, c.Domainname)
	}
	if c := Translate(p, p.Services["macproj"], &Problems{}); len(c.Networks) != 1 || c.Networks[0].MAC != "02:00:00:00:00:0d" {
		t.Errorf("mac_address on the project's network: %+v", c.Networks)
	}
	if c := Translate(p, p.Services["vf"], &Problems{}); !reflect.DeepEqual(c.VolumesFrom, []string{"myapp_x-dev-1", "myapp_x-pid-1:ro", "outside", "other:rw"}) {
		t.Errorf("volumes_from: %q", c.VolumesFrom)
	}
	// compose-go makes a range of ports single ones, which runwhp takes.
	r := Translate(p, p.Services["range"], &Problems{})
	if !reflect.DeepEqual(r.Ports, []Port{{HostPort: 8000, Target: 80, Protocol: "tcp"}, {HostPort: 8001, Target: 81, Protocol: "tcp"}}) {
		t.Errorf("a range: %+v", r.Ports)
	}
}

func TestIgnored(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  a:
    image: a
    privileged: true
    cap_add: [NET_ADMIN, cap_sys_boot]
    cap_drop: [ALL]
    group_add: ["0", audio]
    init: true
    dns: [1.1.1.1]
    dns_search: [corp.test]
    dns_opt: [ndots:2]
    expose: ["80"]
    logging: {driver: syslog}
    deploy: {resources: {reservations: {memory: 1g}}}
`}, LoadOptions{})
	var pr Problems
	c := Translate(p, p.Services["a"], &pr)
	if err := pr.Err(); err != nil {
		t.Fatal(err)
	}
	if !c.Privileged || !c.Init || !reflect.DeepEqual(c.CapAdd, []string{"NET_ADMIN", "cap_sys_boot"}) || !reflect.DeepEqual(c.GroupAdd, []string{"0", "audio"}) {
		t.Errorf("privileged %v, cap_add %q, group_add %q", c.Privileged, c.CapAdd, c.GroupAdd)
	}
	all := strings.Join(pr.Warnings, "\n")
	if strings.Contains(all, "privileged") {
		t.Errorf("privileged warned of: %s", all)
	}
	if !reflect.DeepEqual(c.DNS, []string{"1.1.1.1"}) || !reflect.DeepEqual(c.DNSSearch, []string{"corp.test"}) || !reflect.DeepEqual(c.DNSOptions, []string{"ndots:2"}) {
		t.Errorf("dns %q, dns_search %q, dns_opt %q", c.DNS, c.DNSSearch, c.DNSOptions)
	}
	for _, want := range []string{
		"logging driver syslog is runwhp's local log here", "deploy.resources.reservations is ignored"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning saying %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "expose") || strings.Contains(all, "dns") || strings.Contains(all, "init") {
		t.Errorf("expose, dns or init warned of: %s", all)
	}
}

// TestSeccompProfile checks that a profile named by file is read in the
// project's directory, as Docker Compose reads it, and sent as its JSON.
func TestSeccompProfile(t *testing.T) {
	p, _ := project(t, map[string]string{
		"compose.yaml": `
services:
  a:
    image: a
    security_opt: ["seccomp:./p.json", "seccomp=unconfined"]
  b:
    image: b
    security_opt: ["seccomp=missing.json"]
`,
		"p.json": "{\n  \"defaultAction\": \"SCMP_ACT_ALLOW\"\n}\n",
	}, LoadOptions{})
	var pr Problems
	c := Translate(p, p.Services["a"], &pr)
	if err := pr.Err(); err != nil || len(pr.Warnings) != 0 {
		t.Fatalf("%v, warnings %q", err, pr.Warnings)
	}
	if want := []string{`seccomp={"defaultAction":"SCMP_ACT_ALLOW"}`, "seccomp=unconfined"}; !reflect.DeepEqual(c.SecurityOpt, want) {
		t.Errorf("security_opt %q, want %q", c.SecurityOpt, want)
	}
	Translate(p, p.Services["b"], &pr)
	if err := pr.Err(); err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Errorf("a missing profile: %v", err)
	}
}

// TestHardened checks that what a hardened service asks for reaches its
// container, without a warning.
func TestHardened(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  a:
    image: a
    cap_drop: [ALL]
    cap_add: [CHOWN]
    security_opt: ["no-new-privileges:true"]
    read_only: true
    shm_size: 128m
    sysctls: {net.core.somaxconn: 1024}
    pids_limit: 50
    cpu_quota: 50000
    cpu_period: 100000
    ulimits: {nproc: 65535, nofile: {soft: 20000, hard: 40000}, core: 0}
`}, LoadOptions{})
	var pr Problems
	c := Translate(p, p.Services["a"], &pr)
	if err := pr.Err(); err != nil || len(pr.Warnings) != 0 {
		t.Fatalf("%v, warnings %q", err, pr.Warnings)
	}
	if !reflect.DeepEqual(c.CapDrop, []string{"ALL"}) || !reflect.DeepEqual(c.CapAdd, []string{"CHOWN"}) ||
		!reflect.DeepEqual(c.SecurityOpt, []string{"no-new-privileges:true"}) {
		t.Errorf("cap_drop %q, cap_add %q, security_opt %q", c.CapDrop, c.CapAdd, c.SecurityOpt)
	}
	if !c.ReadOnly || c.ShmSize != 128<<20 || c.Sysctls["net.core.somaxconn"] != "1024" {
		t.Errorf("read_only %v, shm_size %d, sysctls %v", c.ReadOnly, c.ShmSize, c.Sysctls)
	}
	if want := []string{"core=0:0", "nofile=20000:40000", "nproc=65535:65535"}; !reflect.DeepEqual(c.Ulimits, want) {
		t.Errorf("ulimits %q, want %q", c.Ulimits, want)
	}
	if c.PidsLimit != 50 || c.CPUQuota != 50000 || c.CPUPeriod != 100000 {
		t.Errorf("pids_limit %d, cpu_quota %d, cpu_period %d", c.PidsLimit, c.CPUQuota, c.CPUPeriod)
	}
	// A float32 is not what it was written as.
	p, _ = project(t, map[string]string{"compose.yaml": `
services:
  a: {image: a, cpus: 0.1}
  b: {image: b, deploy: {resources: {limits: {cpus: "0.7", pids: 9}}}}
`}, LoadOptions{})
	if a, b := Translate(p, p.Services["a"], &pr), Translate(p, p.Services["b"], &pr); a.NanoCPUs != 1e8 || b.NanoCPUs != 7e8 || b.PidsLimit != 9 {
		t.Errorf("cpus 0.1 is %d, deploy's 0.7 %d, its pids %d", a.NanoCPUs, b.NanoCPUs, b.PidsLimit)
	}
}

func TestSharedVolumes(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  a: {image: a, volumes: ["data:/d"]}
  b: {image: a, volumes: ["data:/d:ro"]}
  mig: {image: a, volumes: ["seed:/s"]}
  app: {image: a, volumes: ["seed:/s"], depends_on: {mig: {condition: service_completed_successfully}}}
  many: {image: a, volumes: ["solo:/s"], deploy: {replicas: 2}}
  bind: {image: a, volumes: ["./x:/x"]}
  bind2: {image: a, volumes: ["./x:/x"]}
  one: {image: a, volumes: ["asked:/s", "alone:/t"]}
volumes: {data: {}, seed: {}, solo: {}, asked: {driver_opts: {shared: "true"}}, alone: {}}
`}, LoadOptions{})
	var pr Problems
	Check(p, ServicesOf(p, nil), &pr)
	if pr.Err() != nil {
		t.Fatalf("volumes services share are refused: %v", pr.Err())
	}
	scale := func(name string) int { s := p.Services[name]; return s.GetScale() }
	got := SharedVolumes(p, ServicesOf(p, nil), scale)
	want := []string{"myapp_x_asked", "myapp_x_data", "myapp_x_solo"}
	if !slices.Equal(got, want) {
		t.Errorf("shared volumes %v, want %v", got, want)
	}
	// A replica more makes a volume one service mounts shared.
	got = SharedVolumes(p, []string{"one"}, func(string) int { return 2 })
	if !slices.Equal(got, []string{"myapp_x_alone", "myapp_x_asked"}) {
		t.Errorf("scaled up: %v", got)
	}
	// driver_opts other than shared and the local driver's are refused.
	p2, _ := project(t, map[string]string{"compose.yaml": `
services:
  a: {image: a, volumes: ["v:/v", "w:/w"]}
volumes: {v: {driver_opts: {type: nfs}}, w: {driver_opts: {shared: "maybe"}}}
`}, LoadOptions{})
	pr = Problems{}
	Check(p2, ServicesOf(p2, nil), &pr)
	if err := pr.Err(); err == nil || !strings.Contains(err.Error(), "driver_opts: type=nfs is not supported") || !strings.Contains(err.Error(), `shared="maybe"`) {
		t.Errorf("driver_opts: %v", err)
	}
}

func TestLoad(t *testing.T) {
	files := map[string]string{
		"compose.yaml":  "services:\n  web: {image: alpine, environment: {V: \"${V}\"}}\n  dbg: {image: busybox, profiles: [debug]}\n",
		".env":          "V=from-dotenv\n",
		"other.env":     "V=from-envfile\n",
		"override.yaml": "services:\n  web: {labels: {extra: \"1\"}}\n",
	}
	p, _ := project(t, files, LoadOptions{})
	if v := *p.Services["web"].Environment["V"]; v != "from-dotenv" || len(p.Services) != 1 {
		t.Errorf("defaults: V=%s, services %v", v, p.ServiceNames())
	}
	p, _ = project(t, files, LoadOptions{EnvFiles: nil, Profiles: []string{"debug"}, Name: "named",
		Files: []string{"compose.yaml", "override.yaml"}})
	if p.Name != "named" || len(p.Services) != 2 || p.Services["web"].Labels["extra"] != "1" || len(p.ComposeFiles) != 2 {
		t.Errorf("profiles, name and files: %s %v %v %v", p.Name, p.ServiceNames(), p.Services["web"].Labels, p.ComposeFiles)
	}
	dir := filepath.Join(t.TempDir(), "envfile")
	os.MkdirAll(dir, 0o755)
	for n, c := range files {
		os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644)
	}
	p, err := Load(context.Background(), LoadOptions{ProjectDir: dir, EnvFiles: []string{filepath.Join(dir, "other.env")}})
	if err != nil || *p.Services["web"].Environment["V"] != "from-envfile" {
		t.Errorf("--env-file: %v", err)
	}
	t.Setenv("COMPOSE_PROFILES", "debug")
	if p, err := Load(context.Background(), LoadOptions{ProjectDir: dir}); err != nil || len(p.Services) != 2 {
		t.Errorf("COMPOSE_PROFILES: %v, %v", err, p.ServiceNames())
	}
	if _, err := Load(context.Background(), LoadOptions{ProjectDir: dir, Name: "Bad Name"}); err == nil ||
		!strings.Contains(err.Error(), `invalid project name "Bad Name"`) {
		t.Errorf("a bad name: %v", err)
	}
	empty := t.TempDir()
	if _, err := Load(context.Background(), LoadOptions{ProjectDir: empty}); err == nil || !strings.Contains(err.Error(), "no configuration file provided: not found") {
		t.Errorf("no file: %v", err)
	}
}

func service(env types.MappingWithEquals) types.ServiceConfig {
	s := types.ServiceConfig{Name: "a"}
	s.Image, s.Environment = "alpine", env
	return s
}

func TestConfigHash(t *testing.T) {
	s := service(types.MappingWithEquals{"A": ptr("1"), "B": ptr("2")})
	h := ConfigHash(s)
	if h != ConfigHash(service(types.MappingWithEquals{"B": ptr("2"), "A": ptr("1")})) {
		t.Error("the hash depends on key order")
	}
	same := s
	same.Scale, same.PullPolicy, same.Profiles = ptr(3), "always", []string{"x"}
	same.Build = &types.BuildConfig{Context: "."}
	same.DependsOn = types.DependsOnConfig{"db": {Condition: "service_started"}}
	same.Deploy = &types.DeployConfig{Replicas: ptr(2)}
	plain := service(s.Environment)
	plain.Deploy = &types.DeployConfig{}
	if ConfigHash(same) != ConfigHash(plain) {
		t.Error("scale, pull policy, profiles, build or dependencies change the hash")
	}
	if same.Deploy.Replicas == nil {
		t.Error("ConfigHash changed its argument's deploy")
	}
	changed := s
	changed.Environment = types.MappingWithEquals{"A": ptr("2")}
	if ConfigHash(changed) == h {
		t.Error("the environment does not change the hash")
	}
}

func TestPrefixer(t *testing.T) {
	var out, errs bytes.Buffer
	p := NewPrefixer(Width([]string{"a-1", "bb-1", "longername-1"}), false, true)
	a, bb := p.Writer("a-1", &out), p.Writer("bb-1", &errs)
	a.Write([]byte("a partial"))
	bb.Write([]byte("bb hello\r\nbb two\n"))
	a.Write([]byte(" done\nlast"))
	a.Close()
	p.Exited(&out, "bb-1", 3)
	if got := out.String(); got != "a-1           | a partial done\na-1           | last\n\r\x1b[Kbb-1 exited with code 3\n" {
		t.Errorf("stdout %q", got)
	}
	if got := errs.String(); got != "bb-1          | bb hello\r\nbb-1          | bb two\n" {
		t.Errorf("stderr %q", got)
	}

	out.Reset()
	c := NewPrefixer(4, true, true)
	w1, w2 := c.Writer("db-1", &out), c.Writer("ab-1", &out)
	w1.Write([]byte("x\n"))
	w2.Write([]byte("y\n"))
	c.Exited(&out, "ab-1", 0)
	if got := out.String(); got != "\x1b[36mdb-1  | \x1b[0mx\n\x1b[33mab-1  | \x1b[0my\n\x1b[33m\r\x1b[Kab-1 exited with code 0\n\x1b[0m" {
		t.Errorf("coloured %q", got)
	}

	out.Reset()
	n := NewPrefixer(4, true, false)
	n.Writer("db-1", &out).Write([]byte("bare\n"))
	if out.String() != "bare\n" {
		t.Errorf("no prefix: %q", out.String())
	}
}
