# Status

- **Iteration 63** (2026-12-30): release and install. One line of PowerShell,
  or `runwhp-setup.exe`, installs runwhp for you alone, without administrator
  rights: it checks its files, puts itself on PATH, and offers to turn on the
  Windows Hypervisor Platform if that is off. `runwhp check` and every command
  that starts a container say in plain words why a PC cannot run one, before
  anything is downloaded. An upgrade goes beside the version in use, whose
  containers run on, and removal leaves only your containers, images and
  volumes. Releases are built on GitHub to the byte as anyone builds them, and
  tried there on a Windows that never had runwhp. And a guest that broke the
  rules of its disk's queue can no longer keep a processor of the host busy
  for seconds.
  See [Iteration 63 results](#iteration-63-results).
- **Iteration 62** (2026-12-25): FreeBSD containers, part three. Their images
  are built from Dockerfiles, whose stages may be of either system, a step in
  0.5 s; `diff` and `commit` work; they join and leave networks as they run;
  and they share volumes with Linux containers. The host's folders are about
  as fast as in a Linux container: `tar -x` of 2,000 files takes 2.2 s rather
  than 8.6, `ls -lR` 0.1 rather than 0.95, as init now asks runwhp through
  memory they share. What a container deletes gives its space back. In 100
  kills of a container as it wrote and deleted, none of 31,000 synced files
  was lost. And a guest of several processors no longer hangs or crashes as
  it boots if Windows is 10 s late with one of them.
  See [Iteration 62 results](#iteration-62-results).
- **Iteration 61** (2026-12-24): FreeBSD containers, part two. They have the
  host's folders and files, networks with Linux containers, names, aliases
  and IPv6 among them, and are made by Docker's CLI, Docker Compose and
  runwhp's compose, so that one project has services of both systems. A
  host change wakes their watchers, kqueue's and inotify's, in 25 ms. `cp`
  and `export`, `--ulimit`, `--read-only`, `top`, `pause` and `update`
  work; `diff`, `commit` and `build` do not yet. And a container that keeps
  the host busy gives way to others: beside 16 busy vCPUs a container starts
  in 0.25 s, where it took 2 to 4, and a FreeBSD one in 0.55, where it took
  half a minute.
  See [Iteration 61 results](#iteration-61-results).
- **Iteration 60** (2026-12-24): FreeBSD containers. `runwhp run --platform
  freebsd/amd64 ghcr.io/freebsd/freebsd-runtime:15.2 sh` runs FreeBSD's
  images, each container in a guest on FreeBSD 15.2's own kernel, as its
  release has it: streams, terminals, exit codes, users, `run -d`, `logs`,
  `exec`, `stop`, `start`, `kill`, restart policies, the default network with
  DNS and `-p`, tmpfs and named volumes. `run --rm` takes 0.25 s, `exec` 28
  ms, and an image's first run 1.3 s more. What such a container does not
  have yet, host folders, user-defined networks, the Engine API and compose
  among it, is refused by name. In 200 kills of a container as it wrote,
  none of 55,000 synced files was lost. Linux containers run as before.
  See [Iteration 60 results](#iteration-60-results).
- **Iteration 59** (2026-12-24): Reliability and security. A heap
  corruption that could end a runwhp at 16 vCPUs is found, proven and
  fixed: vCPUs were still being cancelled as their partition was
  deleted. So is the minute for which containers stood still: guests that
  start their processors at once spin on all of the host's, so guests now
  start them one by one, and seven of 16 vCPUs started together take 1.3 s
  rather than 3.4. A junction in a bind mount can no longer lead a
  container out of it, what a guest can make runwhp allocate is bounded,
  and 13 fuzz targets, to run each night on GitHub, read what it sends.
  A guest that stalls leaves a record, and a crash fails the e2e run.
  See [Iteration 59 results](#iteration-59-results).
- **Iteration 58** (2026-12-23): Shared-volume speed. The requests of
  containers that share a volume go to the guest that serves it, the
  volume's own or a running container's, through memory they share, rather
  than through a pipe, another process and vsock: an uncached `fstat` takes
  21 µs rather than 155, `tar -x` of 10,000 files 6.6 s rather than 21,
  or 9.5 rather than 30 beside a container that has the volume's disk,
  `ls -lR` 0.35 s rather than 1.6, and 200 MB are read back in 0.18 s
  rather than 0.66. A directory's listing is cached until a name in it
  comes or goes, with no change waiting for it. The kernel is unchanged.
  See [Iteration 58 results](#iteration-58-results).
- **Iteration 57** (2026-12-22): Build parity. `--cache-to` and
  `--cache-from`, and compose's `cache_to` and `cache_from`, keep a
  build's cache in a registry, a directory or the image itself, and a
  build that finds everything there boots no guest, fetches only its
  target's layers and gives the same image ID. Compose builds services
  at once, 3.4 s against 12.5 for four of them, sharing workers and equal
  steps; two builds that mount one cache take turns, across processes,
  where the second failed; a `# syntax=` of another frontend is refused
  rather than ignored. A container's log that another program held for a
  moment no longer reads as empty. See
  [Iteration 57 results](#iteration-57-results).
- **Iteration 56** (2026-12-22): Memory density. A privileged container's
  guest boots small and grows, as others' do, so Kubernetes' nodes, Docker
  in Docker, BuildKit's own builders and systemd take only what they use:
  an idle privileged alpine holds 92 MiB of the host's rather than 252,
  and an idle single-node kind cluster 1110 MiB rather than 2672. A
  container whose guest grows sees its own memory in `/proc/meminfo`,
  MemTotal its `-m` and the rest from its cgroup, as LXCFS gives on Linux,
  which kubelet sizes its node by. On runwhp's kernel, now 6.18.64-6, an
  image whose layers come to 2 GiB or less is read in place from the
  host's page cache, through virtio-pmem and ext4's DAX, so that all its
  containers share one copy: ten idle node:22-alpine containers commit
  18 % less, and reading every file of kindest/node takes 0.42 s rather
  than 0.98, and 1.2 s rather than 6 when the host has none of it cached.
  `run` and `exec` cost as before.
  See [Iteration 56 results](#iteration-56-results).
- **Iteration 55** (2026-12-21): Volumes. Any number of containers use
  a volume at once, as on Docker: a container started while another runs
  with the volume's disk is served the volume by that container's guest,
  whose processes keep the disk's speed, with locks holding between all of
  them; when that container ends, by `stop`, `kill`, exit, `restart` or
  `--rm`, its init hands the others' sessions, open files and locks
  included, to the volume's own server, and a process writing in a loop
  meanwhile sees no error and loses no write, waiting about 0.15 s at
  most. Sharing so lasts until the server stops, idle; then the next
  container alone has the disk again. A `cp` into a container made
  meanwhile reaches the volume too. Docker's local driver options are
  taken, by `volume create -o`, the Engine API, `--mount volume-opt=` and
  both composes' `driver_opts`, checked in Docker's words:
  `type=none,o=bind,device=PATH` is a host folder, a bind mount of each
  container using it, filled from the image while empty and left by
  `volume rm`, and `type=tmpfs` a tmpfs that a guest of its own serves and
  drops with its last container. `run` costs as before; a start on a held
  volume 10 ms more than on a free one.
  See [Iteration 55 results](#iteration-55-results).
- **Iteration 54** (2026-12-21): CLI and API parity. Prunes take
  Docker's filters, `until` and `label`, through the Engine API and
  runwhp's own `--filter`, so `docker system prune --filter until=24h`
  works; container lists take `before`, `since`, `publish`, `expose` and
  `is-task`, and image lists `until`. The options the API refused are
  taken: `--link`, an alias only the linking container resolves, on
  user-defined networks, which Docker Compose's `compose run` sends while
  its service runs; `--volumes-from`; `--mac-address`; `--cpuset-cpus`,
  which pins each vCPU's thread to the CPUs named, and `--cpuset-mems`;
  and `--domainname`, through the CLI, the API and both composes.
  runwhp's commands with Docker's names print what Docker 29's CLI
  prints: `ps`, `rm`, `inspect`, `info`, `version` and `events` are new,
  `images`, `stats`, `network ls`, `volume ls` and `system df` changed,
  and every `--format` takes Docker's Go templates; `list` and `state`
  keep runwhp's shapes. The `container`, `image` and `system` groups take
  Docker's subcommands, `stats -a` every container, and short flags
  combine. Network names may be one character, as Docker's. `run` costs
  0.1 to 1.1 ms more, `exec` about 1 ms, and the binary 5.8 MB.
  See [Iteration 54 results](#iteration-54-results).
- **Iteration 53** (2026-12-18): Kubernetes in containers. kind 0.33.0
  makes clusters of one node or several through the docker CLI on
  runwhp's API, as on Docker: nodes turn Ready, `kind load docker-image`
  puts runwhp's images in, `extraPortMappings` and `kubectl port-forward`
  reach Services from the host, pods reach each other across nodes, and
  kindnet enforces NetworkPolicies. Testcontainers' k3s module, Java's
  `K3sContainer` and Go's `k3s.Run`, starts a server a client reads and
  writes. A single-node kind cluster is Ready in about 30 s, as on WSL's
  Docker. For it, a container's process is now PID 1 of a PID and mount
  namespace of its own, as Docker's is: `ps` sees only the container's
  processes, a PID 1 with no handler ignores signals, and `stop` of one
  that does not handle SIGTERM waits out the timeout. `--init`, the API's
  `HostConfig.Init` and compose's `init: true` give Docker's docker-init,
  for 2.4 ms. systemd and s6-overlay boot as PID 1; `/dev/console` is a
  terminal container's tty; `--cap-add SYS_BOOT` and `--privileged` give
  CAP_SYS_BOOT, with which a reboot ends the container, with Docker's
  status, not its VM. A bind of `/lib/modules` gives the guest kernel's,
  and one of `/sys/fs/cgroup` the container's own cgroup. Kernel
  `6.18.64-5` has the netfilter, ipset and VXLAN pieces Kubernetes uses.
  A privileged container's guest boots with all its memory, as kubelet
  sizes its node at start, and a guest whose page cache thrashes now
  grows. `run` costs 0.8 ms more, `exec` what it did.
  See [Iteration 53 results](#iteration-53-results).
- **Iteration 52** (2026-12-17): host networking. `--network host`,
  through runwhp's CLI, the Engine API and runwhp's compose, puts a
  container on the host's network as Docker Desktop's host networking
  does. Each TCP port it listens on, and each UDP port it binds, is
  published on the same port of the host's loopback about 0.7 ms after it
  listens, and withdrawn as it closes. Its `localhost` reaches the host's,
  so containers on the host network reach each other there. Cgroup BPF
  programs, which runwhp assembles and init attaches, see the sockets and
  send loopback to the host; on a kernel without cgroup BPF, init polls
  `/proc/net`. Build steps take `RUN --network=host` with `--allow
  network.host`, and `build --network host`, in runwhp's builder, the
  API's classic one and BuildKit. nerdctl's containers take
  `io.runwhp.network=host`, as nerdctl refuses its own on Windows.
  Docker's texts, warnings and inspect shapes are followed. The new
  tests found a UDP server in the ephemeral port range going unpublished,
  and a bench found an older bug: the guest's connection tracking table
  held 2,048 connections, which 5,000 connects to a container's own
  server on a user-defined network outran. The matrix found another:
  `compose watch` failed to sync a file an editor saved by renaming it
  over the original, and could fail that save. All three are fixed. A
  host-network container starts within 2.5 ms of a default one. A
  connection within it costs 2 µs more, and a request to the host at
  `localhost` 0.1 ms more than through `host-gateway`. `run` costs what
  it did. See [Iteration 52 results](#iteration-52-results).

- **Iteration 51** (2026-12-17): IPv6. User-defined networks take
  `--ipv6`, as Docker 29's do, and `--ipv4=false` for IPv6 alone, through
  runwhp's CLI, the Engine API, runwhp's compose and Docker Compose. Each
  gets a ULA `/64`, chosen or given. Containers lease addresses from `::2`
  or `--ip6`, have their names answered for AAAA and `ip6.arpa`, ping each
  other, reach each other's link-local addresses, and join and leave such
  networks as they run. A container with IPv6 reaches outside IPv6
  addresses through the host's sockets and pings beyond the gateway
  through Windows's ICMPv6 helper, unelevated. It gets AAAA answers for
  outside names only while the host has an IPv6 route. `--dns` takes IPv6
  servers. A published port takes an IPv6 client to the container's IPv6
  address, and to its IPv4 one should it refuse there. The default network
  stays IPv4, as Docker's default bridge is. Five bugs the new tests found
  are fixed, among them UDP over IPv6, which Linux dropped for a zero
  checksum. The matrix found three older bugs, also fixed: `compose watch`
  could miss a change made as it started, a container sharing another's
  network named the wrong cause when that one was removed, and a file
  copied into a container could be run half written. IPv6 costs what IPv4
  does: 200 MB in 0.40 s either way, a ping in 0.82 ms against 0.79, and
  an AAAA lookup as fast as an A. `run` and `compose up` cost what they
  did. See [Iteration 51 results](#iteration-51-results).

- **Iteration 50** (2026-12-16): more Engine API clients. Testcontainers
  for Java 2.0.5 and for Node 12.2.3 run through runwhp's API as they do
  against Docker, with Ryuk: the core of each, and the PostgreSQL, MySQL,
  Kafka and Redis modules. So does Traefik 3.8.2's Docker provider,
  routing to containers as they start, stop and turn healthy, through the
  docker CLI, Docker Compose and runwhp's compose. Seven things in runwhp
  stood in their way and are fixed. `/version` gives the Docker release
  whose API runwhp serves, which Testcontainers for Java checks.
  `host.testcontainers.internal` reaches the host, for `exposeHostPorts`.
  A container that is not running leaves the default network for the one
  it joins, as Node's network aliases need. Logs take any tail Docker's
  do. A growing guest lets a JVM commit its heap. A peer that just joined
  a network is reached at once, not after up to a second. runwhp's
  compose warns where it panicked. The matrix found two older bugs,
  also fixed. Every module is ready sooner than on Docker in WSL, and
  Traefik routes a new container 84 ms after its start returns, against
  Docker's 65 ms. `run` and `compose up` cost what they did. See
  [Iteration 50 results](#iteration-50-results).

- **Iteration 49** (2026-12-15): compose's remaining commands. runwhp's
  compose has the eleven commands of Docker Compose 5.7.1 it lacked:
  `top`, `stats`, `cp`, `attach`, `export`, `commit`, `wait`, `scale`,
  `volumes`, `events` and `publish`, with the plugin's flags, texts and
  exit codes. `publish` pushes the OCI artifact Docker Compose pushes,
  byte for byte the same layers, and `-f oci://` and `include:` of one
  read what either pushed, cached by digest in the store. `top` takes
  114 ms and `stats --no-stream` 621 ms, against the plugin's 188 and 747
  through runwhp's API; an event shows within 240 ms; `publish` takes
  125 ms against the plugin's 386 to 524. The Engine API's events no
  longer miss a pause and unpause sent back to back, and runwhp ends with
  `TerminateProcess`, after its rare hang in `ExitProcess` held the
  matrix for 2.5 hours. `run` and `compose up` cost what they did. See [Iteration 49 results](#iteration-49-results).

- **Iteration 48** (2026-12-13): other platforms. `run`, `create`,
  `pull`, `build` and runwhp's compose take `--platform`,
  `DOCKER_DEFAULT_PLATFORM` and `platform:`, as Docker's do, and run images
  of linux/arm64, arm/v7, arm/v6, riscv64, ppc64le and s390x under QEMU's
  user-mode emulation, as Docker Desktop does, and linux/386 natively. The
  emulators, QEMU 10.2.3 as tonistiigi/binfmt builds it, pinned by digest,
  are fetched on first use, in about 6.5 s, and the guest of a container of
  another platform registers them before the container starts. The store
  keeps one platform per tag, as Docker's own does, with Docker's warnings
  and errors; the Engine API, image I/O and inspect carry platforms.
  runwhp's builder builds for another platform, its `RUN` steps emulated
  and its bases kept apart from the user's tags, and buildx's builder
  lists the emulated platforms and pushes an index of several. An arm64
  `run --rm` takes 16 ms more than an amd64 one, an emulated loop what
  WSL's QEMU takes, and a ten-`RUN` arm64 build 1.2 s, against 2.9 s for
  buildx in WSL; `run` and `compose up` cost what they did. The matrix
  found two failures under load, fixed: containers created at once that
  share a volume, and git's config in a build from a git URL. See
  [Iteration 48 results](#iteration-48-results).
- **Iteration 47** (2026-12-13): compose watch, and `up`'s loose ends.
  `runwhp compose watch` and `up --watch` act on `develop.watch` as
  Docker Compose 5's do, with its lines: `sync`, `rebuild`, `restart`,
  `sync+restart` and `sync+exec`, `ignore`, `include`, `initial_sync`
  and the build context's `.dockerignore`. A one-file change is in the
  container in 509 ms, against the Docker Compose plugin's 512 through
  runwhp's API, and a one-`RUN` rebuild has the new container's first
  line out in 669 ms; the 500 ms of quiet Compose waits for are in both.
  The plugin's watch, whose deletes failed, works. Attached `up`
  follows containers made or restarted after it started, as Docker
  Compose's does, and takes `--attach`, `--no-attach` and
  `--attach-dependencies`; `up` restarts the `restart: true` dependents of
  a service it makes again; and it makes a replacement before stopping the
  old container, so a service publishing a port is down for 46 ms rather
  than 605. `run` and `compose up` cost what they did. See
  [Iteration 47 results](#iteration-47-results).
- **Iteration 46** (2026-12-13): build parity. runwhp's own builder,
  which `runwhp build`, `runwhp compose build` and the Engine API's
  classic build use, takes what it refused: `RUN --mount=type=ssh` with
  `--ssh`, from an agent's pipe or key files; `--build-context` and
  compose's `additional_contexts`, `service:` included; `RUN --mount`
  `from=` a stage, an image or a named context, writable binds, and caches
  seeded from a stage; git and URL contexts, through the CLI, compose and
  the API's `remote`; and `-o` to a directory, a tar or stdout. Each does
  as Docker 29's BuildKit does, with its texts. An ssh mount adds 2 ms to
  a step, and exporting a one-binary stage from the cache 68 ms; `run`
  and the ten-`RUN` build cost what they did. See
  [Iteration 46 results](#iteration-46-results).
- **Iteration 45** (2026-12-12): another container's network through
  the Engine API and Compose. The docker CLI, docker-py, the Docker
  Compose plugin and the Dev Containers CLI make a container in
  `container:NAME` mode, with Docker's texts and HTTP statuses, where
  iteration 44 refused it; runwhp's own compose takes `network_mode:
  service:NAME` and `container:NAME`, so a compose dev container in its
  database's network comes up. A web made again makes its sidecar again,
  and in runwhp's compose the sidecar follows its service through
  `stop`, `start` and `restart`. A start that cannot join records why,
  and 128, as Docker's; members joining one container at once no
  longer fail or hang. The docker CLI's `run --rm` of a member takes
  264 ms, 24 more than in a container of its own; `run` costs what it
  did. See [Iteration 45 results](#iteration-45-results).
- **Iteration 44** (2026-12-10): `--network container:NAME`. `run` and
  `create` give a container another's network, as Docker's do, where
  they refused it: it reaches NAME's servers on `localhost`, and has
  NAME's addresses, hostname, hosts and `resolv.conf`, NAME's live
  network changes included. As a network namespace is one guest's, the
  container runs in NAME's guest, in namespaces of its own, rather than
  booting a VM: `run --rm` of `true` so takes 192 ms, against 156 in a
  guest of its own. `exec`, `top`, `stats`, `cp`, `pause`, `update` and
  the rest work on it. It stops with NAME, where
  Docker's goes on with loopback alone, and its restart policy waits for
  NAME. The Engine API and Compose still refuse it. `exec`'s output,
  which Git Bash's tools read at 6 MB/s, they read at 200 MB/s. `run`
  costs what it did. See [Iteration 44 results](#iteration-44-results).
- **Iteration 43** (2026-12-10): networking, round 2. `network connect`
  and `disconnect`, runwhp's, the docker CLI's and Compose's, change a
  running container's networks at once, paused or not, as Docker 29's do,
  where they refused before: in 95 ms from the CLI, at 1 vCPU as at 16,
  16-18 ms of it in the container's runwhp. The guest finds the new
  network device as init rescans its PCI bus, with no change to the
  kernel, so WSL's kernel does it too. The interface is named, the
  default route, published ports and DNS follow, and `/etc/hosts` is
  edited, as Docker does them. `run` costs what it did. A container filling
  memory fast in a guest that grows, which was killed now and then under
  load, is not: four causes were found in runwhp's log and fixed, and
  none of 60 fills under load was killed. See
  [Iteration 43 results](#iteration-43-results).
- **Iteration 42** (2026-12-10): networking parity. A port published
  without an address listens on `127.0.0.1` and `::1`, one host port for
  both, so a client that tries `localhost` as `::1` first no longer waits
  2 s for Windows to refuse it: Python's urllib took 2.10 s for its first
  request and takes 58 ms, where it takes 55 against a server of the
  host's own, and .NET Framework's 2.08 s and takes 39 ms. host-gateway
  reaches a host service listening on `::1` alone, as Node 17 or later
  binds `localhost`. `network create` takes `--subnet`, `--gateway`,
  `--ip-range`, `--aux-address`, `--internal` and the bridge's `-o`
  options, through runwhp's CLI, the Engine API and compose, as Docker 29's
  does. `run` costs what it did. See [Iteration 42
  results](#iteration-42-results).
- **Iteration 41** (2026-12-09): images and layers. An image's layers are
  one disk, so 50 layers add 23 ms to a run rather than 105, and an image
  of 255 layers runs on one vCPU, where 127 needed two. A second push of
  python:3.12-slim takes 0.10 s rather than 3.9, and a pulled image
  pushed to another repository of the same registry is mounted there,
  keeping its digests, rather than recompressed. `cp` of 10,000 small
  files out to Windows takes 9.1 s rather than 12.3 on E: and 11.1 rather
  than 17.0 on C:. Its target, 4 s, was missed: what is left is Defender
  scanning each new file, one at a time; where Defender does not scan
  runwhp, its extraction takes 1.9 s rather than go-archive's 5.1. `save`
  is faster too. See [Iteration 41 results](#iteration-41-results).
- **Iteration 40** (2026-12-09): density. At the default memory, an idle
  `alpine` container holds 88 MiB of this machine's memory rather than
  284, an idle `postgres` 160 rather than 437, a container 180 s after a
  `go build` 221 rather than 1376, and a 10-service compose project 1235
  MiB rather than 3317. On runwhp's kernel, now `6.18.64-4`, a container's
  guest boots on 256 MiB and runwhp plugs the rest of its memory into it
  through virtio-mem as it needs it, throttling the container for a moment
  rather than killing it; once idle, the guest gives it back. `update -m`
  changes a running container's memory. `run` at the default memory takes
  179 ms rather than 216. See [Iteration 40 results](#iteration-40-results).
- **Iteration 39** (2026-12-07): reliability. The e2e matrix, all four
  configurations with nerdctl's tests, passed three times in a row, where
  iteration 38's never passed twice. A file just written in a bind mount
  could show mode `0755` for an instant, and a directory just written
  could not be moved: a stat raced the write of a new file's owner and
  mode, and a move raced the guest's late releases. A guest's SYN for a
  connection the stack held in TIME-WAIT now reuses it at once, rather
  than waiting a second for its retry, and DNS on a user-defined network
  answers with replicas started since its last look. The e2e tests give
  up on a runwhp that does not end, with a dump of it. See [Iteration 39
  results](#iteration-39-results).
- **Iteration 38** (2026-12-06): build speed. Ten `RUN echo` steps build in
  1.28 s rather than 7.24, where Docker's BuildKit in WSL takes 3.98;
  ten one-file COPYs in 0.89 s rather than 1.08, and two stages of `RUN
  sleep 1` copied from in 1.47 s rather than 3.85. Every `RUN` had waited
  half a second for the host's time, which its guest was never sent; a
  `RUN`'s guest now reads back its own changes rather than a second guest,
  and stages that need nothing of each other build at once, in worker
  processes of runwhp's own. `COPY --from` copies hard links, which it
  could not before. `RUNWHP_TRACE=build` times each step's phases. The
  builder stays runwhp's own rather than BuildKit's. See [Iteration 38
  results](#iteration-38-results).
- **Iteration 37** (2026-12-06): bind-mount file speed. Extracting 10,000
  files with `tar` into an NTFS bind mount takes 13.6 s rather than 18.4,
  on a Dev Drive 10.2 rather than 15.5, and removing them 3.4 s rather
  than 3.6, and 2.3 rather than 3.1. The target, half of each on NTFS, was
  missed: nearly all that is left is Windows's own work, which grows as
  runwhp's shrinks. A released file is closed on the host after the
  reply, a new file gets its owner, mode and times in one call as it
  closes, and names missing from a directory the container made, and
  directories' attributes, are known without asking Windows while the
  folder watcher runs. `RUNWHP_TRACE=fs` times what bind mounts are asked
  and the Windows calls they make. See [Iteration 37
  results](#iteration-37-results).
- **Iteration 36** (2026-12-05): network speed and reliability. 200 MB
  crosses in 0.12 s out of a container rather than 0.24, in 0.17 s into it
  rather than 0.33-0.50, and in 0.15 s between two containers rather than
  0.23-0.28; round trips between containers are 50 us shorter. Under load,
  a connection to the host no longer waits 11-69 s now and then: the stack
  held a closed connection's ports for a minute and ignored a guest that
  used them again. nerdctl's `--annotation io.runwhp.privileged=true` runs
  a container unconfined, and `RUNWHP_TRACE=net` samples a container's
  network counters. A guest still goes no faster than about 1.6 GB/s,
  however many streams. See [Iteration 36 results](#iteration-36-results).
- **Iteration 35** (2026-12-04): boot cost. `run --rm -m 512m alpine:3.20
  true` takes 105 ms rather than 153, at the default memory 141 rather than
  218, and with 50 layers 207 rather than 313; a kept container, `run -d`
  and `start` take 10-47 ms less, and `exec` the same. runwhp makes the
  guest ready while it resolves the container, boots its kernel without the
  kernel's decompressor, maps ahead the memory boots touch, probes devices
  at once and ends the VM as soon as init is done. It needs a kernel of its
  own, `6.18.64-3`, without the virtual terminal. `RUNWHP_TRACE=boot` shows
  where a run's time goes. See [How a run works](../README.md#how-a-run-works)
  and [Iteration 35 results](#iteration-35-results).
- **Iteration 34** (2026-12-04): Docker's seccomp profile and device cgroup.
  A container that is not privileged is held to both, as with Docker:
  `unshare`, `keyctl`, `bpf` and reading its VM's disks through a node of
  its own are refused. `--security-opt seccomp=`, `--device-cgroup-rule`
  and `--privileged` give them back, by `run`, the Engine API and both
  composes. A pure Go compiler turns the profile into the filters runc
  would install, and init's fork child installs them. The shim follows a
  Linux spec, as ctr writes one, as runc would; nerdctl on Windows sends
  none of its Linux options, so its containers have Docker's defaults. See
  [Capabilities and limits](../README.md#capabilities-and-limits) and
  [Iteration 34 results](#iteration-34-results).
- **Iteration 33** (2026-12-03): Docker's privileges and limits. A container
  that is not privileged has Docker's 14 capabilities and masked paths, where
  it had every capability but SYS_BOOT: `mount`, `ip link`, `iptables`,
  `date -s` and `sysctl -w` now need what they need with Docker. A container
  made before keeps what it had. `run`, the Engine API and compose take
  `--cap-drop`, `--security-opt no-new-privileges`, `--read-only`,
  `--shm-size`, `--sysctl`, `--ulimit`, fractional `--cpus` and
  `--pids-limit`; `exec` takes `--privileged`; and `update` changes a running
  container's CPUs and pids limit, and a stopped one's memory. The first
  `docker compose build` waits for a builder that is slow to start. See
  [Capabilities and limits](../README.md#capabilities-and-limits) and
  [Iteration 33 results](#iteration-33-results).
- **Iteration 32** (2026-12-03): bind mounts their user can write. A dev
  container's `remoteUser`, `vscode` in Microsoft's images, owns the workspace
  and can write to it, `chmod` in it and use git there, with no `sudo` and no
  settings. For any other container, the label `io.runwhp.bind-owner` names
  the owner of the host files in its bind mounts, `www-data` for php-apache
  say; their modes stay. `run`, the Engine API and compose take `--cap-add`,
  for what containers have already, and `--group-add`. See [Host
  files](../README.md#host-files) and
  [Iteration 32 results](#iteration-32-results).
- **Iteration 31** (2026-12-03): the guest's devices are virtio over PCI, with
  MSI-X, and virtio-mmio is gone. A device's interrupt costs the guest no exit,
  so a small bind mount request takes one rather than three. The writable
  layer, volumes and bind mounts have a queue for each vCPU, up to 16: a small
  write to a bind mount takes about 20 us rather than 33-112, and 4 KiB
  reads of one run at 80,000-89,000 a second with eight readers rather than
  35,000-37,000. Images of 127 layers, Docker's most, run and build with two
  vCPUs or more. Booting costs about 6 ms more, and 36 ms more with 50 layers.
  It needs a kernel of its own, `6.18.64-2`. See [How a run
  works](../README.md#how-a-run-works) and
  [Iteration 31 results](#iteration-31-results).
- **Iteration 30** (2026-12-03): nothing lost. An attached client gets all of
  a container's output, however slowly it reads, where a reader below about
  1 MiB/s lost the end of it, without a word; `exec` too. Anonymous volumes,
  `-v PATH` and each `VOLUME` of an image, are volumes of their own, so that
  `postgres` without a `-v` keeps its data through `stop`, `start` and
  `delete`, until `volume prune` or `delete -v`, as with Docker, and through a
  `compose up` that makes it again, runwhp's or Docker's. Docker Compose can
  now make a service's new container while the old one has its volume or
  port: the new one waits, created, without a VM, and boots as it is started.
  And as Windows signs out, restarts or shuts down, containers are stopped
  with their stop signal and their own exit code, rather than killed. See
  [Volumes](../README.md#volumes), [The daemon](../README.md#the-daemon) and
  [Iteration 30 results](#iteration-30-results).
- **Iteration 29** (2026-12-01): shared volumes got fast. Each request
  hands itself on fewer times: the server's guest serves what it reads as
  it reads it, and keeps its vCPUs from halting a while after each
  request, at the lowest priority, so that the next finds them running;
  both runwhps read their pipes on the thread that waits, through a pipe
  package of runwhp's own, rather than go-winio's completion port; and
  the vCPU that kicked writes the request. A request takes about 0.2 ms
  rather than 0.45. And containers now cache what they are given of a
  shared volume, names, attributes and pages, as they would of their own:
  before another container's change returns, the volume's server recalls
  what it makes wrong from every container holding it, through threads of
  each container's init whose stat the server answers so that the kernel
  drops it, taking no lock a waiting request could hold. So a `stat` or a
  cached read on a shared volume costs nothing, opening and closing a file
  0.6 ms rather than 3.4, `ls -lR` of 10,000 files 2.3 s rather than 59,
  and two SQLite writers in two containers keep every row, faster than
  before. See [Shared volumes](../README.md#shared-volumes) and
  [Iteration 29 results](#iteration-29-results).

- **Iteration 28** (2026-11-29): file watchers see changes made
  elsewhere. A file saved on Windows into a bind mount raises inotify
  events in the container, as one saved there would, so nodemon, vite's
  and webpack's hot reload, `tsc --watch`, air, fsnotify and watchdog see
  it without polling, and read what changed at once; so do changes
  another container makes to a shared volume. The kernel stays
  unmodified: the container's runwhp watches the bind mounts' directories
  with `ReadDirectoryChangesW`, and a shared volume's server tells each
  container what the others changed; init, on a vsock port of its own,
  replays each change something watches through the guest's own file
  system, from a thread whose requests runwhp's file systems answer as the
  change, made already, would have them. The container's own changes come
  once, so a watcher writing into what it watches does not loop. On large
  ReFS volumes lookups no longer open the files they look up. See
  [Watching files](../README.md#watching-files) and [Iteration 28
  results](#iteration-28-results).
- **Iteration 27** (2026-11-29): containers that outlive a logoff, and
  start again as Docker's daemon starts them. `runwhp daemon enable` has
  Windows start a daemon for the store, at boot and as the user logs on,
  as a scheduled task that runs whether or not they are logged on, in an
  S4U logon of its own, which a logoff does not end: only an administrator
  can register it, so UAC asks once, and the daemon then runs with UAC's
  filtered token, so that no container runs elevated. Declined, or with
  `--logon-only`, it runs as the user logs on, and ends as they log off.
  As it starts, it starts the containers Docker's daemon would: `always`
  ones, even stopped by hand, and `unless-stopped` and `on-failure` ones
  that a logoff or shutdown ended, now that a stop by hand is recorded;
  with `--docker-api`, the Engine API too. While it runs, the runwhps that
  `run -d`, `create`, `start`, a restart's hand-over and `docker-api
  start` want in the background are its own, started from the handles the
  asker gives it, so that they outlive the asker's logon and any job that
  keeps its processes in, as ssh servers and CI runners make; without it,
  starting one from such a job failed. `runwhp update --restart`, and the
  Engine API's update, change a container's restart policy. See [The
  daemon](../README.md#the-daemon) and [Iteration 27
  results](#iteration-27-results).
- **Iteration 26** (2026-11-28): networking as Docker's. UDP ports are
  published, by `-p 53:53/udp`, `-P`, compose, the Engine API and
  nerdctl, each client of the host's port in a flow of its own, and
  reported with their protocol everywhere. On a user-defined network, as
  in every compose project, the container asks DNS at `127.0.0.11`, as on
  Docker, so nginx's `resolver 127.0.0.11` works: runwhp-init serves it,
  having the kernel redirect port 53 there through a table of its own in
  nftables, as Docker does with iptables, so that the container may still
  serve port 53 and Docker in Docker's rules leave it alone. `--dns`,
  `--dns-search` and `--dns-option`, and compose's `dns`, `dns_search` and
  `dns_opt`, set resolv.conf as Docker's do, and on a user-defined network
  the servers answer what is not a container's name. `ping` and
  `traceroute -I` reach beyond the host, through Windows's ICMP helper,
  unelevated. `RUNWHP_PUBLISH_ADDRESS` sets where ports published without
  an address listen, 127.0.0.1 unless set. A boot costs what it did. See
  [Networking](../README.md#networking) and
  [Iteration 26 results](#iteration-26-results).
- **Iteration 25** (2026-11-28): faster tests. The end-to-end tests run
  in parallel, 8 at a time, but for those that measure time or the
  machine, or touch what is global to the user's store, which run first,
  alone: the default configuration takes about 3 minutes rather than 13,
  and the four configurations, nerdctl's tests included, about 14 minutes
  rather than 49. `test/e2e/matrix.sh` runs them all and reports each
  run's phases and slowest tests. Running at once found five faults that
  a busy machine shows, now fixed: a container could not be removed as
  soon as a wait for it returned, as docker-py removes one; many
  connections at once to a host pipe had some reset, by vsock's backlog,
  by a signal interrupting init's connect, or by the host giving up on a
  busy pipe after 2 s; and removing a container failed while its exiting
  runwhp still held its files. The unit tests take 14 s rather than 28.
  See [Iteration 25 results](#iteration-25-results).
- **Iteration 24** (2026-11-27): shared volumes. Any number of running
  containers use a named volume at once, as with Docker. A volume they
  share is served by a guest of its own, in a runwhp of its own, `runwhp
  __volume`: its guest mounts the volume's disk and serves the file system
  over FUSE, each container's runwhp passing its guest's requests on, so
  that every container sees one file system, with names that differ in
  case alone, extended attributes, owners and locks, `flock`'s and
  POSIX's, held between containers as between processes. The server
  starts with the first container that needs it and stops ten seconds
  after the last. A container alone on a volume keeps its disk, as fast as
  before: a volume becomes shared, and stays so, when compose sees two
  services or replicas mount it, when a container is made beside a created
  one holding it, which boots again onto the server, as Docker Compose
  through the Engine API needs, when a running one holds it, from that
  one's next start, or when made with `--opt shared=true`. compose no
  longer refuses shared volumes. See
  [Shared volumes](../README.md#shared-volumes) and
  [Iteration 24 results](#iteration-24-results).
- **Iteration 23** (2026-11-27): BuildKit, through buildx. With buildx
  installed, `docker build`, `docker buildx build`, Docker Compose's
  `buildx bake` and Dev Containers build through the Engine API's `/grpc`
  and `/session`, as against Docker, with BuildKit v0.35.0 in a builder the
  server starts: a privileged container of `moby/buildkit`, running
  `runwhp-buildkitd`, BuildKit's daemon built for runwhp, with what
  Docker's embedded BuildKit adds: the `moby` exporter, which loads the
  image into runwhp's store, and the store's images as FROM's. Outputs,
  pushes, the registry cache, secrets, cache and bind mounts and parallel
  stages work as BuildKit's do. `--privileged` is taken: the container's cgroup
  read-write with controllers to delegate, `/sys` read-write and FUSE,
  TUN and kmsg, so docker:dind runs and builds, as does buildx's
  docker-container driver; every container now sees its cgroup at
  `/sys/fs/cgroup` in a namespace of its own, as Docker's do. An attached
  client that falls behind holds the container's output up, as Docker's
  do, rather than being cut off. See
  [BuildKit](../README.md#docker-engine-api) and
  [Iteration 23 results](#iteration-23-results).
- **Iteration 22** (2026-11-27): containers drive Docker's API, and
  reach any named pipe of the host. A pipe bound into a container, with
  `-v //./pipe/NAME:PATH` or `--mount`, is a Unix socket there: init
  listens on it and carries each connection over the virtio socket
  device, which now takes connections the guest opens, to the
  container's runwhp, which connects to the pipe, half-closes included.
  Docker's socket, `/var/run/docker.sock`, means runwhp's Engine API: the
  server that made the container, or the store's. So Testcontainers runs
  with Ryuk, which removes what a session left; the docker CLI in a
  container runs, attaches to and removes containers; Docker Compose's
  and `runwhp compose`'s `use_api_socket` work, with the docker CLI's
  credentials; and Dev Containers' docker-outside-of-docker gives a dev
  container's user docker. A volume a mount makes takes the mount's
  labels, the API takes SELinux label options, and a build on an image
  with an empty layer no longer fails. See
  [Host pipes](../README.md#host-pipes) and
  [Iteration 22 results](#iteration-22-results).
- **Iteration 21** (2026-11-26): Docker's own tools run through runwhp's
  Engine API, each tested end to end: Docker Compose's plugin, building
  with the classic builder it falls back to without buildx;
  testcontainers-go, its modules and wait strategies, with Ryuk off;
  Docker's Go SDK; docker-py; and the Dev Containers CLI, the code VS
  Code's extension runs, from an image, a Dockerfile with features and a
  compose file. What they needed came to runwhp's own commands too:
  random host ports, `-p PORT` and `-P` with `--expose`, bound at each
  boot and kept in the container's state, which `runwhp port` shows; `top`,
  which init lists from its own `/proc`; and names for containers made
  without one. The API gives a stop's and a restart's events, follows
  execs started with `-d`, takes archives compressed, reports runwhp's
  log as `json-file`, looks images up in their registry without pulling,
  and, with `docker-api start --docker-engine`, serves Docker's own
  `docker_engine` pipe, where tools look when given no context. A tar
  sent into a container that ended early no longer leaves it waiting. See
  [Docker's tools](../README.md#dockers-tools) and
  [Iteration 21 results](#iteration-21-results).
- **Iteration 20** (2026-11-26): the docker CLI runs containers through
  runwhp. `runwhp docker-api start` serves Docker's Engine API, versions
  1.40 to 1.56, from a runwhp in the background, on a named pipe of
  runwhp's own, and writes a docker context, `runwhp`, for it. Each request
  becomes what runwhp's own commands do, on the same store, and each
  container still runs in a runwhp of its own, so the API and runwhp see
  the same containers, which outlive the server. The stock docker CLI 29
  runs, attaches to, execs in, copies to and from, commits, inspects,
  stops and removes containers, follows their logs, stats and events,
  pulls, builds, tags, saves, loads and pushes images, logs in to
  registries, and manages networks and volumes, with Docker's types,
  framing and errors; what runwhp cannot do as asked is refused, each flag
  named. What boots a guest, a build, a save, a push or a stopped
  container's files, runs in a job of its own. See
  [Docker Engine API](../README.md#docker-engine-api) and
  [Iteration 20 results](#iteration-20-results).
- **Iteration 19** (2026-11-26): compose. `runwhp compose` runs a
  compose.yaml project as Docker Compose does, read with compose-go, the
  library Docker Compose reads it with: `up` builds and pulls what is
  missing, makes the project's networks and volumes, creates the services'
  containers in dependency order, several at once, and starts each once what
  it depends on is started, healthy or completed successfully, following
  their output until they stop or Ctrl+C stops them; `down`, `ps`, `logs`,
  `exec`, `run`, `build`, `push` and the rest work as Docker Compose's, with
  its labels, names, progress lines and texts. Each container runs in a
  runwhp of its own, as `run -d` runs one; what runwhp cannot do as a
  service asks is refused or warned of before anything is made. Containers
  get healthchecks, as Docker's daemon runs them, labels, and Docker's
  `list` filters; `--stop-signal` and `--stop-timeout` join run's flags.
  compose runs in `runwhp-compose.exe`, so that no other runwhp pays
  compose-go's start-up. See [Compose](../README.md#compose) and
  [Iteration 19 results](#iteration-19-results).
- **Iteration 18** (2026-11-26): containers reach each other. `network
  create` makes a network as Docker's user-defined ones are, and containers
  run on it with `--network NAME` reach each other by name, alias, ID or
  address, over TCP, UDP, ICMP or any IPv4 protocol, from their own
  addresses, and resolve each other's names through DNS at the gateway, as
  Docker's embedded DNS answers them. There is no switch and no daemon:
  each container's runwhp routes its guest's frames for the others straight
  to their runwhps, over named pipes, and answers its guest's ARP for them.
  A container on several networks has an interface on each. Addresses are
  leased as VMs boot, through files their runwhps hold open, so a killed
  runwhp's address is free at once. `network ls`, `inspect`, `rm`,
  `prune`, `connect` and `disconnect`, `--network-alias` and `--ip` work as
  Docker's do, but a running container cannot be connected, as its VM cannot
  take a new device. See
  [User-defined networks](../README.md#user-defined-networks) and
  [Iteration 18 results](#iteration-18-results).
- **Iteration 17** (2026-11-25): images are built and pushed. `build`
  builds an image from a Dockerfile as Docker 29's BuildKit does: its
  own parser, the same stages, arguments, configuration and history,
  COPY's and ADD's rules, heredocs, and cache, tmpfs, bind and secret
  mounts. Each step that changes files runs in a guest of its own, as
  Docker's classic builder ran each in a container, and steps are cached
  by what they were given, so a build again gives the same image. The
  cache keeps its layers from prunes until `builder prune`. `push` writes
  an image to a registry as Docker does, rebuilding and gzipping its
  layers, which the store does not keep compressed, and keeps its ID. See
  [Building images](../README.md#building-images) and
  [Iteration 17 results](#iteration-17-results).
- **Iteration 16** (2026-11-25): stock nerdctl runs Linux containers on
  runwhp. `runwhp containerd` runs a containerd of the user's own,
  unelevated, set up for runwhp, and nerdctl 2.4 drives it as it drives
  any: run, create, start, stop, kill, rm, ps, logs, exec, wait, pause and
  unpause, with published ports, bind mounts and volumes. containerd runs
  runwhp's shim for each task, which boots the container's VM in its own
  process, and outlives containerd; images go through runwhp's
  snapshotter, containerd's LCOW one with views that have no mounts, so
  that nerdctl's mount of each image on the host passes, and a container's
  snapshot keeps runwhp's writable layer. Every container gets runwhp's
  network. The VMM and the supervisor moved out of the command line into a
  package of their own, which the shim shares; runwhp.exe stays as it was.
  See [nerdctl and containerd](../README.md#nerdctl-and-containerd) and
  [Iteration 16 results](#iteration-16-results).
- **Iteration 15** (2026-11-25): a container's files, from Windows.
  `cp` copies into and out of a container, its volumes and bind mounts
  included, as `docker cp` does, `export` writes its root file system to a
  tar, `diff` lists its changes, and `commit` makes an image of them, which
  `save` writes as it does pulled ones. Each works on running, created,
  paused and stopped containers: init serves the files over vsock, and a
  stopped container's through a guest booted with its storage in about
  0.1 s. `pause` and `unpause` freeze and thaw a container's processes
  through a cgroup of their own, as Docker's do. The mount points init makes
  for itself now go in an init layer, as Docker's do, so they are not a
  container's changes. See [Container files](../README.md#container-files)
  and [Iteration 15 results](#iteration-15-results).
- **Iteration 14** (2026-11-24): images come and go without a registry.
  `save` writes images as Docker 29's `docker save` does, with the same
  IDs and, for alpine, the same bytes, and Docker loads them; `load`
  takes Docker's archives, and OCI layouts, with Docker's IDs; `import`
  makes an image of a root file system's tar; `tag` names an image anew;
  and `history` shows how one was built, with Docker's sizes. Every layer
  stored keeps its tar's metadata, as Docker keeps it, from which `save`
  rebuilds the tar byte for byte, reading the files in a guest it boots
  for the purpose. Pulls got a little faster despite it, converting,
  hashing and decompressing at once. See
  [Images in and out](../README.md#images-in-and-out) and
  [Iteration 14 results](#iteration-14-results).
- **Iteration 13** (2026-11-24): containers restart, and their logs are
  bounded and tell the time. `--restart` takes Docker's policies: the
  runwhp running a container boots it again when its process ends, after
  Docker's delays, unless it was stopped or killed, and a foreground run
  hands its container over to a runwhp in the background to do so. Logs
  record when each line was written, rotate at 20 MB keeping five files
  unless `--log-opt` says otherwise, and every kept container has one,
  foreground runs included; `logs` takes `-t`, `-n`, `--since` and
  `--until`. The container's process no longer starts before init has
  set the guest's clock, and a kept container whose runwhp died starting
  it again is no longer swept away. See [Containers](../README.md#containers)
  and [Iteration 13 results](#iteration-13-results).
- **Iteration 12** (2026-11-24): the store no longer only grows.
  `images` lists what is cached, with Docker's image IDs. `rmi` removes
  images, and `image prune`, `container prune` and `system prune` remove
  what nothing uses: layers no image or container lists, images no
  container was made from, stopped and created containers, old kernels
  and, with `--volumes`, volumes. `system df` shows what each takes and
  what a prune would free. Pulls and runs hold a lock on the store while
  they resolve images, so no prune removes layers they are about to use,
  and runs cost no more. The test machine's store had 141 images left by
  the end-to-end tests, which no longer leave any. See
  [Cleaning up](../README.md#cleaning-up) and
  [Iteration 12 results](#iteration-12-results).
- **Iteration 11** (2026-11-23): containers that run for a long time
  can be rejoined and keep good time. `attach` shows a running
  container's output and, for one in the background run with `-i`, takes
  input, with Docker's Ctrl+P Ctrl+Q to detach; `start -a` attaches from
  the first byte, and `wait` prints how containers ended. The guest's
  clock is set from the host's as init starts, every minute, and when
  Windows resumes: it was 0-1 s behind from boot, and is now within
  1 ms. The container can no longer reset, halt or power off its VM, as
  `reboot -f` and `halt -f` did, and the ACPI tables offer a power-off.
  See [Containers](../README.md#containers) and
  [Iteration 11 results](#iteration-11-results).
- **Iteration 10** (2026-11-23): I/O got faster. runwhp decodes the
  guest's accesses to device registers itself instead of through
  `WinHvEmulation.dll`, serves a bind mount's request on the vCPU that sent
  it, and suppresses needless notifications and interrupts with
  `EVENT_IDX`; the network device offers checksum offload. A small write
  to a bind mount takes about 90-110 µs instead of 120-200, and with
  `-v SRC:DST:delegated` the guest caches a bind mount's writes, which made
  writing 200 MB in small pieces take 1.2 s instead of 22-28. A bug that
  dropped frames for the guest, which made downloads slow and sometimes
  stall, is fixed. See [Delegated mounts](../README.md#delegated-mounts)
  and [Iteration 10 results](#iteration-10-results).
- **Iteration 9** (2026-11-23): containers get as much memory as they
  need and give back what they free. Guest RAM goes on above 4 GiB, up to
  the machine's, and defaults to half of it. It is committed 2 MiB at a
  time as the guest first touches it, so a guest takes from Windows only
  what it uses, and a virtio balloon with free page reporting gives back
  what the guest frees; an idle guest gives back its page cache too.
  `runwhp stats` shows what running containers use. Runs got faster:
  `run alpine:3.20 true` takes about 165 ms at 512m, and about 225 ms with
  half the machine's memory, against about 265 ms in iteration 8. See
  [Memory](../README.md#memory) and [Iteration 9 results](#iteration-9-results).
- **Iteration 8** (2026-11-22): containers outlive the command that made
  them. Every run keeps its container, with its writable layer, unless
  `--rm`; `run -d` and `create` run one in the background, in a runwhp of
  its own that survives closing the terminal; and runc's verbs, `start`,
  `kill`, `state`, `list`, `delete` and `exec`, with `stop`, `restart`,
  `rename` and `logs`, work on them by ID, prefix or name. A stopped
  container starts again in a new VM on its journaled writable layer.
  `exec` runs further commands over a new virtio socket device. See
  [Containers](../README.md#containers) and
  [Iteration 8 results](#iteration-8-results).
- **Iteration 7** (2026-11-21): containers write to disk. The writable
  layer lives on a sparse ext4 scratch disk made for each run instead of in
  guest RAM, so a 256 MiB guest writes gigabytes. Named volumes
  (`-v NAME:PATH`, `runwhp volume`) keep data between runs in journaled
  ext4 disk images, filled from the image as Docker fills them, and
  anonymous volumes and `--tmpfs` work too. A Go build cache in a volume
  takes a build of runwhp from 21 s to 3 s, and a run costs about 15 ms
  more, plus 10-20 ms per volume. See [Storage](../README.md#storage),
  [Volumes](../README.md#volumes) and [Iteration 7 results](#iteration-7-results).
- **Iteration 6** (2026-11-21): containers get more than one vCPU: the
  host's logical processors, up to 4, unless `--cpus` asks for more, up to
  64. The guest sees them as cores of one processor sharing its cache, so
  its scheduler spreads work over all of them. A cold `go build` of runwhp
  over bind mounts takes 18 s with 16 vCPUs, as long as on Windows itself,
  against 63 s with one, and starting 16 costs about 50 ms. See
  [Usage](../README.md#usage) and [Iteration 6 results](#iteration-6-results).
- **Iteration 5** (2026-11-21): `-v` and `--mount` bind host directories and
  files into the container. runwhp serves them itself over virtio-fs, and
  keeps the owners, modes, symlinks and special files the container makes in
  the format WSL uses, so WSL sees them the same way. See
  [Host files](../README.md#host-files) and [Iteration 5 results](#iteration-5-results).
- **Iteration 4** (2026-11-20): runwhp boots its own kernel, Linux 6.18 with
  everything it needs built in, fetched once from ghcr.io and pinned by
  digest. WSL is no longer needed, nor is copying a driver out of it, and
  `run alpine:3.20 true` takes under 300 ms instead of over 700. See
  [Kernel](../README.md#kernel) and [Iteration 4 results](#iteration-4-results).
- **Iteration 3** (2026-11-20): containers have a network. Outbound TCP and
  UDP leave through the host's own sockets, names resolve through the host's
  resolver, `-p` publishes container ports on the host, and
  `--add-host NAME:host-gateway` reaches services on the host's loopback. It
  needs no elevation and no new kernel module. See [Networking](../README.md#networking)
  and [Iteration 3 results](#iteration-3-results).
- **Iteration 2** (2026-11-20): `-i` passes stdin to the container with a real
  end of file, `-t` gives it a pseudo-terminal that follows the console's size,
  and Ctrl+C reaches the container as SIGINT instead of killing the VM.
  Container output no longer runs on the vCPU thread, so a slow reader stalls
  only its own stream. See [Usage](../README.md#usage) and
  [Iteration 2 results](#iteration-2-results).
- **Iteration 1** (2026-11-20): `runwhp run IMAGE [COMMAND...]` pulls an image,
  converts its layers to ext4, boots one VM, runs the entrypoint and command
  with the image's environment, working directory and user, sends stdout and
  stderr to the host separately, and exits with the container's exit code.
  See [Usage](../README.md#usage) and [Iteration 1 results](#iteration-1-results).
- **Proven by a spike** (2026-11-17): an unelevated Go program boots a Linux
  kernel on WHP. See [Boot spike](../README.md#boot-spike).
- **Proposed, not yet agreed**: the rest of the architecture in
  [Proposed design](../README.md#proposed-design).
- **Not started**: OCI bundles on runwhp's own command line, as runc takes
  them; containerd and nerdctl drive runwhp through its shim since
  iteration 16. See [Open questions](../README.md#open-questions).

## Iteration 1 results

Measured on the test machine, unelevated, from process start to exit,
including VM teardown, with the image already cached.

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true` | 723-729 ms over three runs |
| `run python:3.12-slim python3 -c 'print(1)'` (4 layers) | 770 ms |
| First run of `python:3.12-slim`, including pull and conversion | 14.5 s |
| 200 MB to stdout in 32 KiB writes, redirected to a file | 1.25 s in total |
| 200 MB to stdout from `head -c`, which writes in small pieces | 21 s |
| 200 MB in 32 KiB writes, piped into `wc` in Git Bash | 32.5 s |

The end-to-end tests cover image defaults and overrides, separate streams,
exit codes 3, 126, 127, 130 and 137, users, three parallel runs sharing layer
files, a real multi-layer image, and whiteouts and opaque directories across
layers.

Output costs a few VM exits per guest `write()` (the notification and the
interrupt that follows it), about 50-100 µs. Large writes therefore run at hundreds of MB/s
and many small writes are slow. Host-side writes happen on the vCPU thread, so
a slow reader, such as an MSYS pipe, stalls the guest.

## Iteration 2 results

Measured on the test machine as for iteration 1, after iteration 2's changes.

| Measurement | Iteration 1 | Iteration 2 |
| --- | --- | --- |
| `run alpine:3.20 true` | 723-729 ms | 707-709 ms over three runs |
| `run python:3.12-slim python3 -c 'print(1)'` (4 layers) | 770 ms | 762 ms |
| 200 MB to stdout in 32 KiB writes, redirected to a file | 1.25 s | 1.16-1.21 s |
| 200 MB to stdout from `head -c`, which writes in small pieces | 21 s | 3.0 s |
| 200 MB in 32 KiB writes, piped into `wc` in Git Bash | 32.5 s | 1.2 s |
| 200 MB to stdin with `-i`, redirected from a file | | 4.4-4.5 s |
| 200 MB to stdin with `-i`, piped from `cat` in Git Bash | | 24.5 s; a plain Go program reading the same pipe takes 23.8 s |

Small writes got faster because init now reads the process's output from a
pipe in pieces of up to 64 KiB, so many small writes reach the port as few
large ones. The Git Bash pipe no longer holds up the guest, because output is
written to the host off the vCPU thread.

The new end-to-end tests cover:

- piped stdin, empty stdin and 10 MB of stdin with its checksum
- stdin that arrives while the guest is idle, which shows that an interrupt
  raised from another thread wakes the halted vCPU
- stderr flowing while stdout is not being read
- reopening `/dev/stdout`, `/dev/stderr` and `/dev/stdin`
- Ctrl+Break against a container that does not handle SIGINT, one that traps
  it, and one that ignores it until the second Ctrl+Break
- `-it` on a Windows pseudo console: `tty`, the size and a resize, `TERM`,
  Ctrl+C as a key, and the exit code
- Ctrl+C during a line-mode `-i` read

## Iteration 3 results

Measured on the test machine. Boot times are from process start to exit, as
before, but taken with a different timer than the earlier tables, so compare
them with each other rather than with iteration 2's. Transfer times leave out
booting: they are timed inside the guest with `time`, or for published ports
on the host's end of the connection.

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true` with the network | 655-664 ms over three runs |
| `run alpine:3.20 true` with `--network none` | 654-658 ms over three runs |
| 200 MB from a host server into the container through `host-gateway` (`wget`) | 0.61-1.14 s over five runs |
| 200 MB from the container to a host server through `host-gateway` (`dd \| nc`) | 2.26-2.31 s |
| 200 MB into the container through `-p` | 0.75-0.80 s |
| 200 MB out of the container through `-p` | 2.28-2.44 s |
| 100 sequential `wget` runs against a host server | 0.27-0.28 s |
| Cold DNS lookups through the host's resolver | 50-180 ms each |
| `apk add curl` from the internet, including boot | 2.1-3.0 s |

The network costs nothing measurable at boot. Sending from the container is
about three times slower than receiving because it is bound by VM exits.
Sending 200 MB took about 16,000 frames each way: the stack acknowledges
almost every segment, and busybox `nc` writes small pieces. That came to
81,000 MMIO exits and 32,000 interrupts. Receiving the same amount took 6,500
frames of about 32 KiB, which the guest acknowledges in batches. Notification
suppression (`VIRTIO_F_EVENT_IDX`) is the usual cure and is not implemented
yet.

gVisor's `go` branch, the one Go programs import, has required Go 1.27 since
October 2026. runwhp pins its last commit that builds with Go 1.26
(2026-10-08), so it keeps building with the same toolchain.

The new tests cover:

- the virtio network device against a simulated driver: headers stripped
  from chains of several descriptors, frames split over mergeable receive
  buffers, frames held until the guest posts buffers and dropped beyond the
  backlog, and reset
- the stack against a second gVisor stack standing in for the guest: TCP
  both ways with half-close, a refused connection, which destinations are
  allowed, `host-gateway`, UDP including a 30 KB datagram, DNS over UDP and
  TCP for each record type, truncation and EDNS, published ports, a busy
  host port, and closing with connections open
- end to end: a host server reached through `host-gateway` and refused
  without it, 20 MB downloaded with its checksum, DNS and TLS to the
  internet, `--network none`, `-p` in both directions with a 20 MB checksum,
  and a busy host port

## Iteration 4 results

Both columns are measured the same way, with the same `runwhp.exe`, on the
test machine, over five runs from Git Bash, so compare them with each other
rather than with earlier tables. The WSL kernel booted with `--kernel` and
`--module`.

| Measurement | WSL kernel 6.6 | runwhp kernel 6.18 |
| --- | --- | --- |
| `run alpine:3.20 true` | 710-719 ms | 269-285 ms |
| `run alpine:3.20 true` with `--network none` | 709-720 ms | 265-271 ms |
| `run python:3.12-slim python3 -c 'print(1)'` (4 layers) | 761-785 ms | 324-329 ms, and 427 ms once |
| Kernel uptime when `/init` starts | 0.42 s | 0.18 s |
| bzImage | 16.0 MB, gzip | 7.7 MB, LZ4 |
| Initramfs | 2494 KiB, with `virtio_blk.ko` | 2433 KiB |
| `MemTotal` and `MemAvailable` with `-m 512m` | 461 and 426 MiB | 486 and 459 MiB |

On an empty store, the first `run alpine:3.20 true` took 5.5-6.4 s, pulling
the image and fetching the kernel; a run that fetched only the kernel took
2.7-2.8 s.

The build is reproducible: a local build, a second one without Docker's
cache, and the one CI published all produced the same bzImage, and the
local and published artifacts have the same manifest digest.

The same configuration with each compression:

| Compression | bzImage | `run alpine:3.20 true` |
| --- | --- | --- |
| LZ4 | 7.7 MB | 276-296 ms |
| zstd | 5.4 MB | 303-320 ms |
| gzip | 6.0 MB | 321-342 ms |

The new tests cover:

- the kernel artifact: a manifest that depends only on its content, and
  fetching the pinned build once, refusing to without permission, rejecting
  the wrong artifact type, a missing or oversized bzImage, one that is not a
  kernel and one whose bytes do not match, and three first runs at once
- which kernel boots: `--kernel`, then `RUNWHP_KERNEL`, then the store, whatever
  the pull policy, and `--module`
- end to end on runwhp's kernel: its release string; namespaces, cgroup v2,
  overlayfs, 9p, virtio-fs, FUSE, `binfmt_misc`, seccomp, vsock, IPv6 on the
  loopback and options in `/proc/config.gz`; `unshare` of a user and PID
  namespace; `#!` scripts; an opaque directory on the writable layer; and a
  wall clock within 5 s of the host's
- end to end from an empty store: the kernel is fetched, `--pull never`
  refuses to fetch it, and `runwhp pull` brings it back

The whole suite passes on runwhp's kernel and, through
`RUNWHP_E2E_RUN_FLAGS`, on the WSL kernel.

## Iteration 5 results

Measured on the test machine with runwhp's kernel, on its NTFS system volume
(`C:`, where the temporary directory is) and a ReFS volume (`E:`).

A bind mount costs almost nothing at start, over five runs from Git Bash:

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true` | 278-280 ms |
| the same with one `-v` | 279-286 ms |
| the same with five `-v` | 282-287 ms |

Moving 200 MB, timed inside the guest with `-m 1g`, over three runs. Reads
follow a `drop_caches`, so they come from the host. The overlay, a tmpfs in
guest RAM, is there for scale:

| Measurement | NTFS | ReFS | Overlay |
| --- | --- | --- | --- |
| `dd` in 1 MiB blocks, then `fsync` | 0.96-1.09 s | 0.97-1.03 s | 0.46-0.47 s |
| `dd` reading it back | 0.21 s | 0.18-0.21 s | 0.01-0.02 s |
| `head -c`, which writes about 820 bytes at a time | 34.7-34.9 s | 32.3-32.9 s | 1.24-1.26 s |

Large reads and writes go at 200 MB/s to 1 GB/s. Small writes are slow
because each `write()` is a request to the host, and a request costs about
100-150 µs: three or four VM exits for the notification and the interrupt,
which the MMIO fast path in [Known gaps](gaps.md) would cut, and the
Windows call. Writing 20 MB from `dd` took 0.12 s in 64 KiB blocks and
0.8 s in 4 KiB blocks. FUSE's writeback cache would gather small writes
together, but at a cost to host edits; see [Open questions](../README.md#open-questions).

A tree of 10,000 small files in 100 directories, one run each. "New
container" is the first run of a command after a fresh boot, "again" the
second in the same container. WSL2's `/mnt/c`, a 9p mount of the same NTFS
volume, is there for comparison:

| Measurement | NTFS | ReFS | WSL2 `/mnt/c` | Overlay |
| --- | --- | --- | --- | --- |
| `tar -x` from the overlay | 40.8 s | 35.9 s | 35.5 s | 0.37 s |
| `find`, new container | 0.36 s | 0.49 s | 0.35 s | 0.02 s |
| `ls -lR` | 0.33 s | 0.43 s | 27.5 s | 0.03 s |
| `git add -A` and `git commit` | 69 s | 53 s | 184 s | 0.9 s |
| `git status`, new container | 0.84-0.94 s | 0.94-1.05 s | 3.96-3.98 s | 0.02-0.03 s |
| `git status` again | 0.13-0.21 s | 0.17-0.33 s | 4.0 s | 0.03 s |
| `rm -rf` | 7.7-16.6 s over three runs | 14.3 s | 26.2 s | |

Reading a tree is fast: the guest caches what it learns, and listings carry
attributes. Making files is slow. `tar -x` made 12 requests per file, and
the host spent 20 of its 41 seconds in Windows calls: creating a file took
0.5 ms, each of the three changes to its owner, mode and times 0.26 ms, and
closing it after a write 0.14 ms. `git add` spent 15 s making 10,000 hard links at 1.5 ms each;
outside the VM, `CreateHardLink` alone takes 0.6-0.7 ms per link on NTFS and
0.24 ms on ReFS.

Statting files with `NtQueryInformationByName` instead of opening them,
8 µs instead of 38 µs per file on NTFS, halved `find` and `ls -lR`.

The new tests cover:

- the virtio-fs device against a simulated driver: its tag, requests and
  replies split over several buffers, requests completing out of order,
  FORGET without a reply, a reset with requests in flight, draining, and
  shared memory regions reading as absent
- the FUSE server against a fake file system: INIT with older and newer
  kernels, entries and negative entries, errors, forgets, reads across
  page-sized buffers, READDIRPLUS counting only the entries that fit, and
  SETATTR
- the host file system, on NTFS and, through `RUNWHP_TEST_DIR`, on ReFS:
  - lookups, case-insensitive ones included, and listings
  - creating, writing, truncating and setting times
  - metadata surviving into a new server, and the read-only attribute
  - removing open and read-only files
  - renames over a file, over an empty directory and to another case
  - hard links
  - WSL symlinks, FIFOs, sockets and device nodes
  - junctions not followed, and their targets translated
  - read-only mounts, file mounts, and forgetting nodes
- parsing `-v` and `--mount`
- end to end:
  - reading and writing both ways, with a 20 MB checksum each way
  - `:ro` and `readonly`
  - file mounts, including over `/etc/hosts`, which stays untouched on the host
  - nested mounts given in either order
  - owners with and without `-u`, and `git` as a non-root user
  - `chmod`, `chown`, a symlink and a FIFO surviving into the next run
  - renames, and removing an open file
  - a host change showing within a second
  - a junction to outside the mount not followed
  - a mount point through an image's link, and a working directory in a mount
  - missing sources and named volumes

The whole suite passes on runwhp's kernel and on the WSL kernel.

## Iteration 6 results

Measured on the test machine, which has 8 cores and 16 threads, with
runwhp's kernel, in one session from Git Bash. Times inside the guest come
from `/proc/uptime`.

More processors cost little at start, over five runs:

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true` with `--cpus 1` | 263-268 ms, and 327 ms once |
| the same with `--cpus 2` | 263-281 ms |
| the same with `--cpus 4`, the default here | 271-284 ms |
| the same with `--cpus 8` | 290-295 ms |
| the same with `--cpus 16` | 312-330 ms |

Work that runs in parallel scales with them, over three runs each. "16
hashes" is sixteen jobs that each hash 512 MB from `/dev/zero` through a
pipe. The build is a cold `GOOS=windows go build ./cmd/runwhp` in
`golang:1.26` with `-m 3g`, which reads runwhp's source and the host's Go
module cache through read-only bind mounts and keeps its build cache on the
overlay:

| `--cpus` | 16 hashes | `go build` |
| --- | --- | --- |
| 1 | 65.6-65.8 s | 62.1-65.1 s |
| 2 | 33.9-36.2 s | |
| 4 | 18.6-19.1 s | 25.8-31.0 s |
| 8 | 11.2-11.4 s | |
| 16 | 10.6-10.7 s | 17.6-18.7 s |

The same build takes 17.5-18.9 s on Windows itself, and 47.0-47.8 s in
WSL2's Docker with 16 vCPUs, reading the same files through `/mnt`.
Hashing gains little past 8 vCPUs: by then the machine's 8 cores are all
busy, and the second thread of a core adds little.

`git status` in a new container, on a tree of 10,000 files on NTFS like
iteration 5's, checks the files from several threads. It took 1.11-1.15 s
with 1 vCPU, 0.80-0.84 s with 4, and 0.95-0.96 s with 16.

Before runwhp described the topology in CPUID, the 15 secondary CPUs of a
16-vCPU guest took 1.24 s to come up; they now take 12 ms. See
[Findings](findings.md).

The new tests cover:

- the MADT for 1 to 64 processors, and the CPUID topology decoded as Linux
  decodes it
- the rules for stopping the guest, and the I/O APIC's routing to each
  CPU's local APIC, from concurrent goroutines and under the race detector
- parsing `--cpus`
- end to end:
  - the number of processors and the topology the guest sees, with and
    without `--cpus`, and refused values
  - a process on each CPU, and four busy loops spread over four CPUs
  - an exit code from the last CPU, and a reboot asked for from another
  - Ctrl+Break before the secondary CPUs have started
  - a CPU taken offline and brought back
  - four writers to a bind mount, four downloads from the host and four
    writers to stdout, all at once

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel.

## Iteration 7 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 6" is that iteration's build, run in turn
with this one.

Disks cost a little at start, over four or five runs:

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true`, iteration 6 | 244-255 ms, and 307 ms once |
| the same, iteration 7 | 262-271 ms |
| with one volume | 285-295 ms |
| with five volumes | 316-342 ms |

Of the scratch disk's cost, deleting it takes about 4 ms; it is formatted in
3 ms while the kernel loads. A volume costs mounting a journaled file system
and freezing it at the end.

Moving 200 MB, timed inside the guest with `-m 1g` as in iteration 5, over
three runs. Reads follow a `drop_caches`, which empties the guest's cache
but not a tmpfs:

| Measurement | Writable layer | Volume | Iteration 6's tmpfs |
| --- | --- | --- | --- |
| `dd` in 1 MiB blocks, then `fsync` | 0.53-0.54 s | 0.69-0.71 s | 0.47-0.48 s |
| `dd` reading it back | 0.08-0.09 s | 0.08-0.09 s | 0.02 s |
| `head -c`, about 820 bytes a write, then `sync` | 1.29-1.32 s | 1.39-1.42 s | 1.22-1.27 s |

A bind mount took 0.96-1.09 s, 0.18-0.21 s and 34.7 s for the same in
iteration 5.

The tree of 10,000 small files in 100 directories from iteration 5, in
`golang:1.26` with `--cpus 4`, two runs each:

| Measurement | Writable layer | Volume | Iteration 6's tmpfs |
| --- | --- | --- | --- |
| `tar -x` | 0.33 s | 0.24-0.25 s | 0.24-0.25 s |
| `find` | 0.01 s | 0.01 s | 0.01 s |
| `ls -lR` | 0.03 s | 0.02 s | 0.03 s |
| `git add -A` and `git commit` | 0.87-0.96 s | 0.69-0.73 s | 0.71-0.74 s |
| `git status`, twice | 0.01-0.02 s | 0.01-0.02 s | 0.01-0.02 s |

The writable layer is overlayfs over ext4, which makes files more slowly
than overlayfs over tmpfs; a volume is plain ext4. A bind mount took 36-41 s
to extract the same tree in iteration 5.

Reading the Go toolchain, about 16,000 files and 270 MB, out of
`golang:1.26`'s layers with caches dropped and `--cpus 4`, six runs each:

| Readers | Iteration 6 | Iteration 7 |
| --- | --- | --- |
| one | 3.45-4.12 s | 3.82-4.11 s, and 4.75 s once |
| four | 1.40-1.53 s | 1.33-1.39 s |

Handing every request to a worker thread, as this iteration's first version
did, took 5.0-5.3 s for one reader; see [Findings](findings.md).

A cold `GOOS=windows go build ./cmd/runwhp` in `golang:1.26` with `-m 3g`,
as in iteration 6, reading the source and module cache through read-only
bind mounts, two runs each:

| `--cpus` | Iteration 6 | Iteration 7 |
| --- | --- | --- |
| 4 | 27.1-27.4 s | 27.9-28.8 s |
| 16 | 19.8 s | 20.8-21.4 s |

The build cache is now on the scratch disk instead of in RAM, which costs
3-7%. In a volume it outlives the run: the next build took 3.1-3.2 s.

Also measured:

- Installing `python3` with `apt-get` in `debian:12`, its packages already
  downloaded, took 4.90-5.14 s on the writable layer, 5.15-5.25 s without
  `volatile` and 4.78-4.80 s on iteration 6's tmpfs.
- Truncating a 1 GiB file in the writable layer gave the host its space
  back within 3 s. Without `discard`, the host kept it until the run ended.
- A run that leaves 1 GiB of the writable layer unwritten when it ends no
  longer writes it out first. It was worth only 50-90 ms here, since the
  guest had written most of it back by then.
- `postgres:17` initialized its database on a new volume, which it refuses
  to do in a directory holding `lost+found`, and found it again on the next
  run.

The new tests cover:

- the disk files, on NTFS and, through `RUNWHP_TEST_DIR`, on ReFS: sparse
  creation, concurrent reads and writes, freeing ranges, exclusive and
  shared opens, and scratch disks deleted on close and when their process
  is killed
- the block device against a simulated driver: requests served by the
  kicking thread and by workers, out of order, past and across the end of
  the disk, read errors, a header changed after it was checked, reset with
  requests in flight, draining, discard and write-zeroes, and the features
  and configuration of each kind of disk
- the formatter, from 64 MiB to 1 TiB with and without a journal: every
  structure read back as the kernel would, the checksums, the bitmaps of
  uninitialized groups, and `e2fsck -fn` where it is installed
- copying a directory into a volume, as root in a Linux container: owners,
  modes, times, set-user-ID bits, symlinks, hard links, FIFOs, device nodes
  and extended attributes, and sockets skipped
- volume names, making a volume from several processes at once, and
  removing one in use
- parsing `-v`, `--mount`, `--tmpfs` and `--storage-opt`
- end to end:
  - 1 GiB written and read back in a 256 MiB guest, the writable layer's
    size, ENOSPC past it, and fsync not reaching the host
  - scratch disks gone after a run, a second Ctrl+Break and a killed
    runwhp, and one left behind swept away
  - data kept across runs, a volume filled from an image with every kind
    of file, `nocopy`, a volume under a bind mount filled from the image,
    `:ro`, one volume at two paths
  - a volume in use refused to a second container and to `volume rm`
  - a volume clean after a run, and after a second Ctrl+C in the middle of
    writes, replayed and clean after the next
  - anonymous volumes, under a bind mount and from the image
  - tmpfs mounts: `noexec`, `size`, `exec` and `tmpfs-mode`
  - all four kinds of mount nested
  - too many volumes for the I/O APIC
  - `volume create`, `ls`, `inspect`, `rm` and `prune`

## Iteration 8 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 7" is that iteration's build, run in turn
with this one.

Keeping a record costs a little at start, over six runs:

| Measurement | Result |
| --- | --- |
| `run alpine:3.20 true`, iteration 7 | 262-279 ms |
| the same with `--rm` | 275-290 ms |
| the same, kept | 301-315 ms |

Making a record, taking its lock, serving its pipe and writing its state
take 5-10 ms on NTFS, and the vsock device about 5 ms to boot. A kept
container also freezes its writable layer before the VM resets, as a volume
is frozen, which is most of the rest.

The lifecycle commands, over five runs, or three for the slower ones:

| Measurement | Result |
| --- | --- |
| `create` | 270-277 ms |
| `start` of a created container | 43-49 ms |
| `run -d`, until it returns | 271-285 ms |
| `stop` of a container that heeds SIGTERM | 131-138 ms |
| `stop -t 1` of one that ignores it | 1.085-1.090 s |
| `start` of a stopped container | 261-275 ms |
| `restart` | 353-380 ms |
| `delete -f` of a running container | 162-261 ms |
| `start` after its runwhp was killed, replaying the journal | 348-375 ms, against 258-269 ms after a clean stop |
| `list` with 100 containers | 58-68 ms |

`exec`, over eight runs for the first and three for the others:

| Measurement | Result |
| --- | --- |
| `exec ID true` | 43-47 ms |
| `exec` writing 200 MB to stdout, sent to the null device | 0.91-1.53 s |
| `exec -i` reading 200 MB from a file | 1.71-1.76 s |
| a foreground `run --rm` writing 200 MB to stdout, to a file, boot included | 1.15-2.23 s |
| a container in the background writing 200 MB to its log, until it has stopped | 1.29-1.82 s |

Output from `exec` goes about as fast as a foreground run's, through the
vsock device instead of a console port.

The new tests cover:

- the container records, on NTFS and, through `RUNWHP_TEST_DIR`, on ReFS:
  - making one, finding one by ID, name or prefix, and prefixes that match
    more than one
  - names, case-insensitive, taken from goroutines at once, renamed, and
    left behind by a container that is gone
  - the state replaced while it is being read
  - the lock held by another process, and a container whose runwhp died
  - `list` removing what dead runwhps left, and the volumes containers use
- the log's framing, frames cut short, and a damaged log
- signals by name and number
- the vsock device against a simulated driver, under the race detector:
  connecting, refused and unanswered; data both ways; flow control both
  ways, asking for credit, and a guest sending past its credit; small
  receive buffers; stray packets; closing; connections taking turns; reset
  and draining
- init's reaper, in WSL Docker under the race detector: processes that
  exit at once, killed ones, and sixteen at once
- the writable layer: a scratch one, a kept one, and a kept one opened again
- end to end:
  - kept containers: `list`, `state`, `delete`, names, renames, prefixes,
    a writable layer clean after a run, and fsync reaching the host only
    for a kept one
  - `/etc/hostname`, `/etc/hosts` and `/etc/resolv.conf` bound: edited in
    place but not replaced, over a volume on `/etc`, and a mount of the
    user's own winning
  - `volume rm` refusing a volume a stopped container uses
  - `--rm` leaving nothing after a run, a hard stop or a killed runwhp
  - `run -d` with output to the log, to a file after the ID, with `-t`,
    and with piped stdin; `logs -f`
  - `create`, `start`, `kill` of a created container, signals by name and
    number, `kill --all`, `stop` with SIGTERM heeded and ignored, `restart`
    on the same layer and hostname, `delete -f`, a killed runwhp recorded
    with 255 and its journal replayed, three `start`s at once, `kill` of a
    foreground run, a container in the background outliving the pseudo
    console its `run -d` ran in, and published ports bound again on restart
  - `exec`: streams, exit codes, `-e`, `-w` and `-u`, missing directories
    and users, refused in a created or stopped container, 10 MB of stdin,
    `-d`, four at once with 20 MB each, killed with the container, into a
    foreground run, Ctrl+Break, and `-it` on a pseudo console with a resize

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 9 results

Measured on the test machine, which has 15.3 GiB of RAM, with runwhp's
kernel, from Git Bash, with the store on NTFS (`C:`). "Iteration 8" is that
iteration's build, run in turn with this one. Half the machine's memory,
the new default, is 7852 MiB here.

Runs got faster, over seven runs:

| Measurement | Result |
| --- | --- |
| `run --rm alpine:3.20 true`, iteration 8 (512 MiB) | 255-272 ms |
| the same, iteration 9, `-m 512m` | 159-168 ms |
| the same, iteration 9, default memory (7852 MiB) | 216-233 ms |

What a guest takes from Windows to run `true`, against all of its memory
in iteration 8:

| Memory | Committed at most | Memory faults |
| --- | --- | --- |
| 512 MiB | 62 MiB | 25 |
| 2 GiB | 92 MiB | 39 |
| 4 GiB | 138 MiB | 62 |
| 7852 MiB | 206 MiB | 95 |
| 15 GiB | 336 MiB | 160 |

Most of it is the guest kernel's page descriptors, 1/64 of its RAM; each
GiB also adds about 8 ms to a run. Before the guest's touches mapped its
memory, committing and mapping 8 GiB up front took 140 ms, and the guest
kernel then spent 250 ms describing its pages, 7.6 µs per 4 KiB page
for the hypervisor to fill in its page tables; populating each chunk as
it is mapped took that to 22 ms. See [Findings](findings.md).

Giving memory back, watched from the host as the commit of the
container's runwhp process:

| Measurement | Result |
| --- | --- |
| a 4 GiB guest fills 3 GiB of tmpfs and deletes it | commit rose from 198 to 3289 MiB, and was back to 227 MiB 14 s after the delete |
| the same, `TestMemoryGivenBack`'s 1.5 GiB in a 3 GiB guest | 176 MiB, 1724 MiB full, 379 MiB 8.3 s after |
| 1.5 GiB of page cache in a 4 GiB guest, idle with `RUNWHP_RECLAIM_IDLE=5` | 1814 MiB, then 920 MiB 40 s later, a tenth of the cache every 5 s |
| a 4-vCPU `go build` of runwhp in a 4 GiB guest | 230 MiB before, 1190 MiB at its peak, 870 MiB once its page cache was dropped |
| a detached `postgres:17`, default memory, idle | 467 MiB a minute after it started, 462 MiB after seven idle minutes |

A cold `GOOS=windows go build ./cmd/runwhp` in `golang:1.26` with
`--cpus 16`, reading the source and module cache through read-only bind
mounts, as in iteration 6, two runs each:

| Build | Time | Committed at most |
| --- | --- | --- |
| iteration 8, `-m 3g` | 22.9 s, and 46.5 s the first time | 3 GiB |
| iteration 9, default memory, no `-m` | 18.5-22.5 s | 1.26 GiB |

Reading the Go toolchain out of `golang:1.26`'s layers, `tar` of
`/usr/local/go` with caches dropped, `--cpus 4 -m 1g`, three runs each:

| Build | Time |
| --- | --- |
| iteration 8 | 4.15-4.18 s, and 7.10 s the first time |
| iteration 9 | 2.96-3.15 s |

The guest fills its page cache from chunks populated whole rather than a
page at a time.

The balloon and init's cgroup mount each first cost about 15 ms a run,
waiting for an RCU grace period: the balloon's driver as the kernel shuts
it down, the mount as init makes it. Init now expedites grace periods for
both, as it did for freezing volumes, and they cost nothing measurable.

The idle postgres gave back little: its guest used 145 MiB, of which
138 MiB was page cache, below the reclaimer's floor of 2% of its RAM,
157 MiB here. The rest of what its runwhp held was the guest kernel's page
descriptors, about 123 MiB, runwhp itself, and memory `initdb` had freed in
blocks too small to report.

`runwhp stats --no-stream` for two containers takes about 0.55 s, most of
it the half second between its two samples.

The new tests cover:

- guest RAM in two ranges: spans in either and across the hole, one map
  per chunk from 16 goroutines at once, faults inside and outside RAM and
  across chunks, commit failing, and chunks given back whole and in part
  while others are faulted in, under the race detector
- the loader: e820 with and without RAM above 4 GiB, and an 8 GiB guest's
  initramfs below 2 GiB
- the balloon against a simulated driver: reports given back by address
  without slicing what they name, chains running past RAM, the idle
  inflate and deflate queues, a driver without reporting, and reset
- the reclaimer's decisions, `/proc/meminfo` and `/proc/stat` parsing,
  and counting tasks without the kernel's threads, on Linux
- `-m` and its default, `RUNWHP_RECLAIM_IDLE`, the stats table, CPU %
  from two samples, sizes, and a late answer from init not taken for the
  next request
- end to end:
  - `-m 6g`: `MemTotal`, System RAM above 4 GiB, and 512 MiB of random
    data through a tmpfs in the Normal zone, the RAM above 4 GiB
  - the default memory, recorded in `state`, and `-m` above the machine's
  - a guest committing only what it touches
  - 1.5 GiB filled and freed, and back to Windows within a minute
  - an idle guest's page cache given back, and kept with
    `RUNWHP_RECLAIM_IDLE=0`
  - `stats`: two busy loops on 2 vCPUs at 150-210%, an idle container's
    PIDs and memory, all running containers, the table, network bytes, a
    stopped container refused, and a foreground run

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`. WSL's kernel
builds in the balloon and free page reporting, so it gives memory back
too; it takes 64 MiB or so more of its own than runwhp's.

## Iteration 10 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 9" is that iteration's build, run in turn
with this one.

Runs got a little faster, as the boot's 2,800 device accesses no longer go
through the emulator, over seven runs:

| Measurement | Iteration 9 | Iteration 10 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 191-215 ms | 177-191 ms |
| the same, default memory | 266-291 ms | 245-275 ms |

Where a small request's time goes, for 20 MB written to a bind mount on
NTFS in 820-byte pieces, 25,600 requests, before this iteration's changes
and after them:

| Per request | Before | After |
| --- | --- | --- |
| Wall time | about 190 µs | about 85 µs |
| MMIO exits | 3.1, through the emulator, 17.8 µs each | 3.1, decoded by runwhp, 2.3 µs each besides the request |
| Windows' `WriteFile` | about 18 µs | 10-12 µs |
| Served by | a worker, while the vCPU halted | the vCPU that sent it |

Bind mounts, timed inside the guest with `-m 1g`, over three runs. "Small
writes" is 200 MB from `head -c`, about 820 bytes a write, then `sync`; the
others end with an `fsync`:

| Measurement | Iteration 9 | Iteration 10 | Iteration 10, delegated |
| --- | --- | --- | --- |
| NTFS, 200 MB in 1 MiB writes | 0.53 s | 0.44-0.50 s | 0.95-1.06 s |
| NTFS, 20 MB in 4 KiB writes | 0.90-1.00 s | 0.34-0.57 s | 0.10-0.12 s |
| NTFS, small writes | 30.2-51.9 s | 22.0-28.2 s | 1.17-1.18 s |
| ReFS, 200 MB in 1 MiB writes | 0.52-0.64 s | 0.45-0.50 s | 1.03-1.09 s |
| ReFS, 20 MB in 4 KiB writes | 0.53-1.06 s | 0.22-0.49 s | 0.10-0.11 s |
| ReFS, small writes | 50.0-51.1 s | 25.3-27.9 s | 1.18-1.19 s |

A delegated mount takes large writes followed by an `fsync` at about half
the speed: the guest copies them into its page cache first, and writes
them back in 512 KiB pieces when the `fsync` comes.

The tree of 10,000 small files in 100 directories from iteration 5, on
NTFS, in `golang:1.26` with `--cpus 4`, one run each:

| Measurement | Iteration 9 | Iteration 10 | Iteration 10, delegated |
| --- | --- | --- | --- |
| `tar -x` | 37.7 s | 35.9 s | 35.2 s |
| `git add -A` and `git commit` | 76.1 s | 63.3 s | 72.7 s |
| `git status`, new container | 0.75 s | 0.41 s | 0.44 s |
| `git status` again | 0.26 s | 0.19 s | 0.19 s |
| `rm -rf` | 18.9 s | 15.6 s | 19.5 s |

Making files is still slow: Windows takes most of the 3.5 ms each costs,
and the writeback cache does not gather creates, renames or removals.

Moving 200 MB, timed inside the guest, over four runs. Iteration 9 dropped
some frames for the guest, as [Findings](findings.md) explains, which made
downloads slow, and slower still each time the host's stack backed off:

| Measurement | Iteration 9 | Iteration 10 |
| --- | --- | --- |
| to a host server through `host-gateway` (`dd \| nc`) | 0.43-0.74 s | 0.36-0.53 s |
| from it (`wget`) | 0.50-6.39 s | 0.58-0.84 s |

The same upload took 30-45% fewer interrupts with `EVENT_IDX`, and a
download about 60% fewer.

Output, over four runs:

| Measurement | Iteration 9 | Iteration 10 |
| --- | --- | --- |
| 200 MB to stdout, to a file, boot included | 1.08-2.53 s | 1.01-1.84 s |
| `exec` writing 200 MB to stdout, to a file | 1.06-1.09 s | 0.97-0.98 s |

Console output takes about 1.0 s or about 1.8 s, run to run, in both.

Reading the Go toolchain out of `golang:1.26`'s layers, `tar` of
`/usr/local/go` with caches dropped, `--cpus 4 -m 1g`, three runs each in
turn; each pair ran faster than the one before, as the host's cache warmed:

| Build | Time |
| --- | --- |
| iteration 9 | 2.85 s, 2.78 s, 1.73 s |
| iteration 10 | 2.58 s, 2.21 s, 1.29 s |

A cold `GOOS=windows go build ./cmd/runwhp` in `golang:1.26` with
`--cpus 16`, reading the source and module cache through read-only bind
mounts, as in iteration 6, two runs each: 19.9 s with iteration 9, and
17.2-17.9 s with iteration 10.

The new tests cover:

- the instruction decoder: every mov form Linux uses for device
  registers, with each kind of memory operand, the forms it leaves to the
  emulator, and opcodes past prefixes
- `EVENT_IDX` against a simulated driver: interrupts held back until
  `used_event`, notifications asked for only once the device has run out,
  a chain added while the device asks, 70,000 chains across the 16-bit
  wrap, the no-interrupt flag without it, and reset; and every device's
  tests again with a driver that takes it, under the race detector
- the network device: a frame over several receive buffers returned at
  once, the checksum features, frames marked valid, and the driver's
  choice across a reset
- the stack: a guest leaving its checksums out, and frames for it with
  checksums or without, as the guest takes them
- virtio-fs: the first request served by the kicking goroutine and the
  rest by workers, a request the handler holds slow sent to a worker, and
  reset and draining with a request served either way
- hostfs, on NTFS and, through `RUNWHP_TEST_DIR`, on ReFS: files marked
  offline are slow, and write-only files readable with the writeback cache
- FUSE: the writeback cache taken only when asked for and offered, and
  requests about slow nodes kept off the vCPU
- parsing `:delegated` and `consistency=`, shares numbered per file
  system, and the device budget with both
- end to end: nearly every device access served without the emulator;
  delegated mounts: 20 MB in small writes and its checksum, appends,
  renames and removals reaching the host after the run, a file closed or
  synced reaching it while the container runs, and a consistent, a
  delegated and a read-only mount in one container

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 11 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 10" is that iteration's build, run in turn
with this one.

Runs cost the same, over seven runs:

| Measurement | Iteration 10 | Iteration 11 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 173-184 ms | 175-189 ms |
| the same, default memory | 239-258 ms | 243-251 ms |

The guest's wall clock against the host's, read with busybox's
`adjtimex` from an `exec`, whose 80-110 ms bounds each reading:

| Measurement | Iteration 10 | Iteration 11 |
| --- | --- | --- |
| at boot, over eight runs | 0.10 s ahead to 0.94 s behind | within 50 ms, the test's bound |
| a detached container, every 5 minutes for 45 minutes | 0.10-0.21 s behind, unchanged | -0.05 to +0.06 s, unchanged |
| the same, after Windows stepped its own clock back 1.286 s | 1.07-1.17 s ahead, for the next 85 minutes | -0.05 to +0.06 s |
| the host's time as init receives it, 120 messages, idle and busy | | 0.01-0.47 ms ahead of the guest's |

The guest's clock does not drift from the host's, but Windows corrects its
own: it stepped it back 1.286 s against time.windows.com while both ran.
Otherwise, the offset a guest booted with in iteration 10 stayed with it
for its life. Modern Standby, the only sleep this machine has, never
paused either guest; see [Findings](findings.md).

Attaching, over three runs. `start -a` boots the container, attaches,
then starts it; its 200 MB go to the null device, and to the log, which
`logs` then prints:

| Measurement | Result |
| --- | --- |
| `start -a` of a container writing 200 MB to stdout, boot included | 0.91-1.11 s |
| `logs` of the same 200 MB | 0.20-0.21 s |
| `start -a -i` of `wc -c`, 200 MB of input from a file, boot included | 1.86-1.98 s |
| `wait` for a container that sleeps 1 s | 1.035-1.040 s |

Iteration 10 took 1.01-1.84 s to write 200 MB to stdout in the foreground,
boot included, and iteration 8 1.71-1.76 s for 200 MB through `exec -i`.

The new tests cover:

- the ACPI tables: both sleep registers, `\_S5` ahead of `\_SB`, and the
  sleep control register's values
- frames both ways through the log's framing: each kind, empty ones, a
  write larger than a frame, one too large refused, one cut short
- the output hub: two attached runwhps in order, one attached midway, one
  that stops reading cut off at 4 MiB while the output and the other go
  on, and one that detaches
- input from attached runwhps: in order, ended by the first only when the
  container takes input once
- the detach keys: split across reads, a Ctrl+P that is not followed by
  Ctrl+Q, held keys at the end of the input, and parsing `--detach-keys`
- the control queue taking the time as the console reads the message,
  `RUNWHP_CLOCK_SYNC`, and init's choice to step, slew or leave the clock
- end to end:
  - `reboot -f`, `halt -f` and `poweroff -f` failing with EPERM in the
    container and in an `exec`, which lack CAP_SYS_BOOT, and init
    surviving `kill -TERM 1`, `reboot`, `halt` and `poweroff`
  - the kernel taking the ACPI power-off
  - a reset from a CPU other than the first, now init's own
  - the guest's clock within 50 ms of the host's at boot, put back after
    the container sets it back by years, and left alone with
    `RUNWHP_CLOCK_SYNC=0`
  - `wait`: two containers, one stopped already, one run with `--rm`, a
    missing one, and one whose runwhp is killed meanwhile
  - `attach`: two at once, a stopped container refused, a container run
    in the foreground, input from two attaches in turn to a `run -d -i`
    container, a pseudo console with keys, resizes, Ctrl+P Ctrl+Q and the
    exit code
  - `start -a` of a created container and again once stopped, and
    `start -a -i` with input ending the container's

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 12 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 11" is that iteration's build, run in turn
with this one.

Runs cost the same, though a run now holds the store's lock while it
resolves its image, over seven runs:

| Measurement | Iteration 11 | Iteration 12 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 191-206 ms | 194-207 ms |
| the same, default memory | 253-268 ms | 254-267 ms |

Taking the lock and letting it go, file opening included, takes about
0.1-0.14 ms on NTFS and 21 µs on ReFS.

The new commands, on a store of their own holding three images and 100
stopped containers, over five runs, with `list` for scale, which reads
the same containers:

| Measurement | Result |
| --- | --- |
| `list` | 90-96 ms |
| `images` | 98-106 ms |
| `system df` | 100-110 ms |
| `system df -v` | 99-108 ms |
| `rmi python:3.12-slim`, 4 layers | 115 ms |
| `container prune` of the 100 | 572 ms |
| `image prune -a` of the other two images, once the containers were gone | 73 ms |

The 100 containers' writable layers took 338 MiB, about 3.4 MiB each: a
new journaled ext4 file system, sparse, and what `true` left in it.

The test machine's own store held 151 image records, 2.25 GiB of layers
and one kernel, and no containers. 141 of the records, all but ten, were
images two end-to-end tests had served from registries of their own, one
record per run; their layers were mostly alpine's. `rmi` of the 141 took
305 ms and freed seven small layers no other image listed. The store
then held the ten images it had pulled from Docker Hub, all of which
`system df` reports as reclaimable, since no container uses them.

Fixed along the way:

- Two runs pulling one image at once wrote its record to the same
  temporary file, and readers did not let it be replaced; one of twelve
  concurrent runs in the prune race test failed on it. See
  [Findings](findings.md).
- Input that a second attached runwhp sent after a `create -i`
  container's input had ended could still reach the container, about
  half the time.
- `start -a` with its output going to a file printed it twice, once
  through the attach and once from the runwhp it started.

The new tests cover:

- image records: their IDs, recorded and worked out for older records,
  listing past records being written and junk, finding by reference and
  by ID prefix, ambiguous prefixes, the repository and tag Docker shows,
  and one reference recorded from eight goroutines while others read it
- layers: listing, removing, and one a guest holds open, on NTFS and,
  through `RUNWHP_TEST_DIR`, on ReFS; kernels: listing and removing
- records replaced while a reader has them open, and from eight
  goroutines at once
- package gc, on NTFS and ReFS, over a store made by hand: which images
  and containers list each layer, a container whose image was pulled
  again, `--layer` files in the store, shared and unique sizes, what
  dangles and what is unused, `rmi`'s rules, a layer held open, the kept
  kernels, unused volumes, and the lock, shared and exclusive
- `images`, `image inspect`, `rmi`, `image prune`, `container prune`,
  `system df` and `system prune` on stores made by hand, and their
  arguments
- the sweep of image records a pull stopped writing
- end to end, in stores of their own, pulling from a registry in the test
  process:
  - `images`, with the registry's configuration digests as IDs, its
    filters and JSON, and `image inspect` by reference and ID prefix
  - `rmi`, refused for an image a stopped container uses, `-f`, the
    container starting without its image, and its layers pruned once it
    is gone
  - `image prune -a` declined, then keeping the image a running container
    uses
  - pruning in a loop while an image is pulled and while twelve runs pull
    one with `--pull always`, which fails without the lock
  - `container prune` of a stopped and a created container, whose runwhp
    is gone after, beside a running one
  - `system df` counting a container's 50 MB, and its `-v` and JSON
  - `system prune -a --volumes` keeping a running container's image and
    volume and the kernel, and removing the rest
  - `start -a` with its output going to files

The whole suite passes with 4 and 16 vCPUs on runwhp's kernel, and on the
WSL kernel with its vsock modules passed with `--module`. With one vCPU
it passes but for `TestKernelClock`, which fails now and then, as it did
with iteration 11's build: the container can read the clock before init
has set it at boot. See [Known gaps](gaps.md).

## Iteration 13 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 12" is that iteration's build, run in turn
with this one.

Runs cost the same, though init now waits for the host's time before it
starts the process, over seven runs:

| Measurement | Iteration 12 | Iteration 13 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 191-198 ms, and 333 ms once | 186-199 ms |
| the same, default memory | 262-266 ms | 256-268 ms |

The guest's clock as the container's process first reads it, with one
vCPU, from `adjtimex` in a foreground run, against the host's before and
after the run, with 50 ms of slack:

| Build | Outside the bound |
| --- | --- |
| iteration 12 | 1 of 50 runs |
| iteration 13 | 0 of 100 runs |

Logs, over four or five runs each. A kept foreground run now also writes
its output to its log, and a log in the background stamps each frame and
rotates:

| Measurement | Iteration 12 | Iteration 13 |
| --- | --- | --- |
| kept foreground run writing 200 MB to stdout, to a file, `-m 1g` | 0.98-1.74 s | 1.08-1.21 s |
| `run -d` writing 200 MB to its log, until it has stopped | 1.03-1.54 s | 1.12-1.52 s |

Console output takes either about 1.0 s or about 1.75 s, run to run, as
before, so the log costs nothing measurable here. The 200 MB left four
files of 20 MiB and the start of a fifth, the oldest dropped.

Reading a full log, five files and 89 MB of numbered lines, the default
limit, three runs each:

| Measurement | Result |
| --- | --- |
| `logs` | 0.46-0.48 s |
| `logs -t` | 0.56-0.57 s |
| `logs -n 10`, which reads the log through twice | 0.70-0.73 s |
| `logs --since 1s`, which prints nothing | 0.45-0.50 s |

Before its output was buffered, `logs` of the same took 3.9-4.0 s, and
`logs -t` 12.4-13.2 s; see [Findings](findings.md).

Restarting: a container in a 512 MiB guest that exits 1 at once, with
`--restart on-failure:20` and `RUNWHP_RESTART_BACKOFF=10ms`, started again
every 121-134 ms, the time between its runs' first lines, so booting it
again takes about 115 ms beyond the delay. Docker's own delays start at
100 ms. Booted 50 times in one runwhp, the runwhp held 206 handles and
112 MiB of commit after 10 restarts, and 212 handles and 94 MiB after 50.

Fixed along the way:

- A kept container whose runwhp died while booting it again, as `start`
  does, was taken by `list` for a record never finished, and removed
  with its writable layer. It is now recorded as stopped, with 255.
- The console's readers of the control port and of attached input
  outlived their VM, waiting for input meant for the next; with restarts,
  they would have taken it.

The new tests cover:

- log files: the format's round trip, rotation at the size given with the
  files' generations, a lower `max-file` dropping files, a log of
  iteration 12 rotated aside, a frame cut short dropped, a damaged log,
  and a write that fails dropped once and reported once, on NTFS and,
  through `RUNWHP_TEST_DIR`, on ReFS
- reading logs: lines over frames and frames of several lines, partial
  lines of both streams, `-t`, `--tail` over files, `--since` and
  `--until` by each line's first byte, following through rotations, and
  a reader that starts, or falls behind into, a file starting in the
  middle of a line
- `--log-driver`, `--log-opt`, `--restart`, `--since` and `--until`
  times, `--tail`, `runwhp.log` kept to two files, and the foreground tee
- restart policies, Docker's delays, and the supervisor's decisions
  without a VM: on-failure's count, a process that never started, a kill,
  a signal to a foreground run, a stop while waiting, `wait` through the
  next run, and `start` leaving a restarting container be
- the store: a dead `restarting` record keeps its exit code, a dead
  container started again is kept, and a lock handed to another process
- the console's control port and attached input ending with their boot,
  and input left for the next
- init waiting for the host's time
- end to end:
  - logs: a million lines rotated at 1 MiB, `logs -f` seeing every one,
    `system df` counting the files, the default 20 MB rotation, a log of
    iteration 12, a foreground run's log, `--log-driver none`, refused
    options, `-t` times within the run, `--since` and `--until` in each
    form, `-n` with a partial last line, and `-f -n 0`
  - restarts: `on-failure:2`, `always` through `stop`, `start` and `kill`,
    a trapped `kill -s HUP`, a container waiting to start again refusing
    `exec`, `attach` and `delete` and left by `container prune`, `wait`
    and `stop` while it waits, `delete -f`, a port taken between runs, a
    runwhp killed while it waits, 50 boots in one runwhp, a foreground run
    handed over, and one interrupted and not

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 14 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`). "Iteration 13" is that iteration's build, run in turn
with this one. Images came from a registry on the test machine serving
what Docker Hub had served.

Runs cost the same, over seven runs:

| Measurement | Iteration 13 | Iteration 14 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 182-194 ms | 185-192 ms, and 215 ms once |
| the same, default memory | 245-257 ms | 239-261 ms |

Pulls keep each layer's tar metadata now, and got faster: converting a
layer to ext4, hashing it, taking its tar apart and decompressing it run
at once rather than in turn. Into an empty store, over three runs:

| Measurement | Iteration 13 | Iteration 14 |
| --- | --- | --- |
| `pull python:3.12-slim`, 5 layers, 124 MB of tars | 837-843 ms | 750-756 ms |
| `pull golang:1.26`, 7 layers, 901 MB of tars | 3.37-3.62 s | 2.65-2.86 s |

Before they ran at once, the metadata made the same pulls take 1.12-1.21 s
and 4.6-4.7 s; see [Findings](findings.md). The metadata, gzipped, is
0.1-0.4% of a large layer's tar: 326 KB for python:3.12-slim, 2.1 MB for
golang:1.26 and 2.0 MB for node:22.

The new commands, over three to five runs, with Docker 29.10's own
`docker save` in WSL, on the same machine, for scale:

| Measurement | runwhp | Docker in WSL |
| --- | --- | --- |
| `save -o` alpine:3.20, 8 MB | 184-194 ms | 339-373 ms |
| `save -o` python:3.12-slim, 123 MB | 0.91-1.00 s | 2.6-4.9 s |
| `save -o` golang:1.26, 900 MB | 6.6-7.7 s | 18.8-36.7 s |
| `load -i` alpine's archive, into an empty store | 97-103 ms | |
| `load -i` python's | 363-378 ms | |
| `load -i` golang's | 1.93-2.02 s | |
| `import` of python's 81 MB base layer | 235-251 ms | |

A save boots a guest of 256 MiB and two vCPUs, which takes most of
alpine's 190 ms; one of 1 GiB and four saved golang no faster. What
bounds it near 130 MB/s is not yet known.

The archives are Docker's: runwhp's save of alpine:3.20 held the same
layer, configuration and OCI manifest, byte for byte, as Docker 29's,
and Docker loaded runwhp's archives of alpine and python:3.12-slim with
their IDs and ran them, as runwhp loaded Docker's.

The new tests cover:

- layers: their tar metadata kept and rebuilt into the same tar, with
  directories, symlinks, hard links, whiteouts, names that are not UTF-8,
  PAX records and padding after the end; a changed file caught; metadata
  added to a layer stored without it; imports; removal and listing with
  and without either file; Docker's size; and the chunks shared among
  converting, hashing and taking apart, a consumer failing and a source
  failing, on NTFS and, through `RUNWHP_TEST_DIR`, on ReFS
- configuration blobs, untagged records, `run` by ID, and the prunes
  removing metadata and blobs, and untagged images, but not those a
  container uses
- Dockerfile changes, as `docker import -c` takes them, and the refused
- archives: go-containerregistry's, Docker 29's, OCI layouts alone with
  gzip and zstd layers, untagged images, other platforms and damaged
  digests; archives written and read back by runwhp and by
  go-containerregistry, as a tarball and as an OCI layout, with a layer
  two images share, an empty layer, and a file served wrong
- fetching what layers pulled earlier lack, with the registry there and
  gone, and for a record of iteration 11 without a configuration digest
- the file protocol between host and guest, and init serving files:
  names that are not UTF-8, `..`, symlinks on the way, missing files and
  directories
- `tag`, `history`, `load`, `import` and `save`'s arguments and output
- end to end: `tag` and `run` by tag and by ID, `rmi` of one tag of two;
  `history` with Docker's size for alpine's layer; `load` of the mirror's
  archives from a file and from stdin; `import` from plain, gzipped and
  zstd tars and stdin, run; `save` of alpine and python:3.12-slim read
  by go-containerregistry, the same through stdout, loaded back and run,
  saved by ID and loaded untagged, then pruned, and a repository saved
  with both its tags; `save` fetching the metadata of an image pulled
  without it, and failing with its registry gone; an image of 71 layers
  saved through two guests; and `system prune -a` looping during a save

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 15 results

Measured on the test machine with runwhp's kernel, from Git Bash, with the
store on NTFS (`C:`) and the Windows end of each copy on ReFS (`E:`), over
three to seven runs. "Iteration 14" is that iteration's build, run in turn
with this one.

Runs cost a few ms more, at most: alpine with a network lacks
`/etc/resolv.conf`, so its overlay is mounted twice, the second time with
the init layer, and init makes the container's cgroup and starts its file
server.

| Measurement | Iteration 14 | Iteration 15 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 182-201 ms, and 289 ms once | 180-192 ms, and 213 ms once |
| the same, default memory | 246-268 ms | 247-265 ms |

The new commands. A stopped container's take the 0.1-0.2 s of booting a
guest with its storage, and read from cold disks:

| Measurement | Running | Stopped |
| --- | --- | --- |
| `cp` of a 100 MB file in | 254-267 ms | 483-503 ms |
| `cp` of it out | 248-318 ms | 562-653 ms |
| `cp` of a small file out | | 162-183 ms |
| `cp` of 10,000 small files in | 2.0-2.3 s | |
| `cp` of them out | 11.7-11.8 s | |
| `export -o` of a python:3.12-slim container, 120 MB | 0.85-0.88 s, 1.9 s first | 1.7-1.9 s, 3.2 s first |
| `diff` of 1,010 changes | 71-74 ms | 186-199 ms |
| `commit` of a 100 MB change | 332-340 ms, paused meanwhile | 711-733 ms |
| `pause`, then `unpause`, of a busy loop | 60-68 ms, then 62-66 ms | |

Copying 10,000 files out spends 1.05 s getting them as a tar from the
guest, and the rest extracting them on Windows through go-archive, as
Docker's CLI does, about 1 ms a file on ReFS; GNU tar extracts the same tar
there in 2.7 s.

The new tests cover:

- **cp:** into and out of a running container, its volume and bind mount,
  a read-only mount, symlinks followed and not, tars on stdin and stdout,
  `-a`, and Docker's errors; a stopped container, its volume and bind
  mount; a created one; and a `start` refused while a cp holds a stopped
  one.
- **export** of a running and a stopped container, the same, without
  deleted files, volumes' or anonymous volumes' files.
- **diff** of a stopped container's changes, exactly as Docker lists them,
  a running one's, and none for busybox, whose mount points go in the init
  layer.
- **commit** with `-c`, `-m` and `-a`, of a running container, left
  running, then saved, removed and loaded with its ID; without pausing;
  untagged; of a stopped container; and of an unchanged one, which adds no
  layer.
- **pause** and **unpause**: a count that stops and goes on, `state` and
  `list`, `exec`, `attach` and `delete` refused, `kill` and `stop` of a
  paused container, and a created one refused.
- In the guest, against go-archive: tars of trees and of overlay upper
  directories byte for byte, extractions file for file, and the changes
  of an upper directory over a layer; and freezing a cgroup.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 16 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the stores on NTFS (`C:`), over three to seven runs, with containerd 2.4.2
and nerdctl 2.4.2 as installed. "Iteration 15" is that iteration's build,
run in turn with this one.

runwhp's own runs cost the same; the VMM's move into a package of its own
changed nothing they do, and runwhp.exe is 20.6 MB, as it was:

| Measurement | Iteration 15 | Iteration 16 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 181-202 ms, and 310 ms once | 185-205 ms |
| the same, default memory | 246-273 ms | 245-265 ms |

Through nerdctl, a run costs about a quarter of a second more, nerdctl's
and containerd's; the shim boots the VM as runwhp does:

| Measurement | nerdctl | runwhp |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, default memory | 503-539 ms | 245-262 ms |
| `exec` of `true` in a running container | 95-103 ms | 65-70 ms |
| `pull` of python:3.12-slim from a registry on the test machine, into an empty store | 1.18 s | 0.74-0.81 s |
| working set of the process running an alpine `sleep`, `-m 512m` | 103 MB, the shim | 100 MB, runwhp in the background |

The shim is 29.9 MB: containerd's API, ttrpc, gRPC for the snapshotter
and the LCOW snapshotter. Linked into runwhp.exe, they would have cost it
10.6 MB, and no measurable time; see [Findings](findings.md).

The new tests cover:

- **nerdctl, end to end,** each test with a `runwhp containerd` of its
  own: `run` with output, exit codes, input, `-e`, `-w`, `-u`,
  `--hostname`, `--cpus` and `--memory`, and the default hostname; a
  detached container's `logs`, `ps`, `exec` with input and exit codes,
  `pause` and `unpause` with exec refused, `stop` within its timeout,
  `start` keeping the writable layer, `kill`, `wait` and `rm`, leaving the
  shim's store empty; a published port, the host reached through
  host-gateway, and `io.runwhp.network=none`; bind mounts read-write and
  read-only, a named volume, an image's VOLUME and a named volume over it
  filled from the image; and a container outliving containerd, found
  again when `runwhp containerd` starts.
- **The spec** as nerdctl 2.4.2 wrote it for four runs, kept in testdata:
  the process, user, hostname, resources, published ports, mounts and
  their destinations, an image's VOLUME, a user mount over one, extra
  hosts and host-gateway, a Linux spec, and exec's process.
- **The shim:** logging binary URIs, file streams, closing input with a
  read under way, and the snapshotter's views and containers' snapshots.
- **runwhp containerd's configuration**, and runwhp's exec sessions over
  a fake exec server: streams, signals, a refused command, a detached one
  and the guest going away.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`; the shim
boots runwhp's kernel in each.

## Iteration 17 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`) and build contexts on ReFS (`E:`), over three to
five runs. "Iteration 16" is that iteration's build, run in turn with this
one; Docker is Docker 29.10, with BuildKit, in WSL on the same machine,
its contexts in WSL's own file system.

Runs cost the same:

| Measurement | Iteration 16 | Iteration 17 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 199-208 ms | 184-197 ms |
| the same, default memory | 250-265 ms | 257-265 ms |

Builds. A step that changes files boots its guests, where BuildKit starts
a container: a RUN costs about twice what Docker's does, a COPY a little
more. A build that needs no new steps, or one, is faster, as runwhp has
no daemon to reach and its cache is a key per step:

| Measurement | runwhp | Docker |
| --- | --- | --- |
| alpine, `RUN apk add --no-cache curl`, `COPY` of 50 files, with `--no-cache` | 2.19-2.37 s | 2.81-3.32 s |
| the same, from the cache | 78-80 ms | 304-317 ms |
| the same, one copied file changed | 221-229 ms | 418-447 ms |
| 10 `RUN echo` steps, with `--no-cache` | 8.05 s | 3.89-4.02 s |
| the same, the guests at `-m 512m` | 7.39-7.41 s | |
| 10 `COPY` steps of one file | 1.34-1.36 s | 0.90-1.12 s |
| `COPY` of a 100 MB file | 0.87-0.99 s | |
| the same, from the cache, its contents hashed | 142-154 ms | |
| `COPY` of 10,000 small files | 3.18-3.27 s | |
| the same, from the cache | 579-594 ms | |

A RUN takes about 0.8 s at the default memory, and 0.74 s with
`-m 512m`: two guests, one to run the command and one to read its
changes, as a guest stops with its process. A COPY boots one guest, about
0.13 s. A build from the cache hashes the files every COPY selects, about
50 µs a small file.

Pushes of python:3.12-slim, 4 layers, 124 MB of tars, to a registry on
the test machine. runwhp rebuilds and gzips every layer each time, about
3 s of the 3.2 s; Docker knows its layers are there:

| Measurement | runwhp | Docker |
| --- | --- | --- |
| `push` into an empty registry | 3.21-3.32 s, and 12.0 s once, first | 3.51 s |
| again | 3.12-4.18 s | 62-97 ms |

runwhp.exe is 22.0 MB, 1.35 MB more than in iteration 16: BuildKit's
Dockerfile packages 0.45 MB, the builder and push the rest.

The new tests cover:

- **Building, with a fake worker:** BuildKit's history and configuration
  for every metadata instruction; times, and `SOURCE_DATE_EPOCH`; the
  cache kept across a rebuild and a touched file, and broken by a changed
  one and `--no-cache`; global and build arguments, proxies kept out of
  history, and unused ones warned of; stages the target needs, and none
  else; COPY's destinations, owners, `--chmod`, `--exclude`, wildcards,
  heredocs and errors; RUN's arguments and heredocs, mounts, refusals,
  and failures, with the Dockerfile's line; ONBUILD; symbolic modes.
- **The guest:** extracting as BuildKit's COPY does, a directory there
  kept, the destination made, and parents given `--chown`'s owner.
- **The build cache and gc:** entries written at once and read back,
  layers they keep through an image prune, and `builder prune` with and
  without `-a`.
- **Pushing,** to a registry that counts uploads: a v2 schema 2 manifest
  with the image's ID, valid, and nothing uploaded again; a layer rebuilt
  wrong failing the push.
- **End to end:** a build run, its history, rebuilt from the cache with
  the same ID, and after a change; `-q`, `--iidfile`, `--no-cache` and an
  untagged build; stages and `--target`; COPY's owners, modes,
  destinations, symlinks, `--link`, ADD of a tar and of a URL with
  `--checksum`; heredocs; cache, secret, tmpfs and bind mounts, the cache
  kept between builds; a failing RUN; the host reached with `--add-host`
  and not without a network; Dockerfiles on stdin; Ctrl+C during a RUN;
  `builder prune` and `system df`; push, pulled back into another store
  with its ID and run, pushed again with nothing uploaded, a pulled image
  pushed elsewhere with all its tags, and what cannot be pushed.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`; build's
guests boot runwhp's kernel in each.

## Iteration 18 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over three to seven runs. "Iteration 17" is that
iteration's build, run in turn with this one; Docker is Docker 29.10 in WSL
on the same machine. Transfers and pings are timed inside the guests,
with busybox's `nc` and `ping`.

Runs cost the same on the default network, and about 10 ms more on a
user-defined one, for the lease, the pipe and the router:

| Measurement | Iteration 17 | Iteration 18 | Iteration 18, on a network |
| --- | --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 187-202 ms, and 247 ms once | 191-199 ms | 195-211 ms |
| the same, default memory | 248-283 ms | 252-262 ms | 260-270 ms |
| the same, `-m 512m`, on three networks | | | 216-246 ms |

Between containers on a network, against the way containers met before,
through a published port reached at host-gateway, and against Docker's
bridge:

| Measurement | runwhp | Docker |
| --- | --- | --- |
| 200 MB to another container | 0.44-0.48 s, and 0.79 s once | 1.40-1.52 s |
| 200 MB from another container | 0.41-0.54 s | 1.41-1.45 s |
| 200 MB through a published port and host-gateway | 0.57-0.76 s | |
| ping between containers, average of 50 | 0.93-0.96 ms | 0.14-0.16 ms |
| ping to the gateway, average of 50 | 0.43-0.59 ms | |
| `network connect` of a created container, booted again | 448-463 ms | |

Frames between containers go from one guest's virtio-net device to the
other's through the two runwhps and a named pipe, with nothing but a copy
in each; the link's 65520-byte MTU, where Docker's bridge has 1500, makes
bulk transfers fast. Pings are slow: each wakes two halted guests, each
costing WHP a few hundred microseconds, where the gateway's wakes one.

Named pipes are not what limits them: between two processes, frames of
1514 bytes went at 2.9-4.0 GB/s batched into few writes, and a 100-byte
round trip took 30-40 µs; see [Findings](findings.md).

runwhp.exe is 22.3 MB, 0.3 MB more than in iteration 17.

The new tests cover:

- **virtio-net:** a frame's partial checksum passed on with it from a
  header split across buffers, written into a guest's header that takes
  it and finished for one that does not, frames asking for segmentation
  dropped, and offsets past a frame refused.
- **netstack:** a stack on a network of its own, with DNS at its gateway,
  the host through either gateway, its subnet and other networks' kept
  from the host, and a published port reaching the guest's own address.
- **The router:** ARP for a peer answered with its MAC from a goroutine,
  never from the vCPU's call; ARP for the gateway, and frames for it, to
  the stack; unknown addresses looked for; broadcasts and multicasts
  flooded to peers; spoofed MACs dropped; frames from peers refused from
  another's MAC, for another guest, or with offsets past them.
- **Links:** records at the size limits; a refused hello; a thousand
  queued frames in a few writes; a stalled peer's frames dropped, never
  waited for; and a link dialed again after its peer went.
- **Two gVisor stacks as guests,** joined only by routers and links: 20 MB
  each way, UDP, and DNS for the peer's name, alias and address.
- **Networks in the store,** on NTFS and, through `RUNWHP_TEST_DIR`, on
  ReFS: subnets past the host's and other networks', names, prefixes and
  built-in networks; leases, lowest free first, from 32 goroutines and 4
  processes at once, all or none, a taken or foreign `--ip`, a killed
  holder's lease free at once and an exited one's reclaimed; removal
  refused while a container runs on a network; and what a container knows
  of the others, refreshed as it misses and as it goes stale.
- **init:** `/etc/hosts` and `/etc/resolv.conf` on the default network
  and on user-defined ones.
- **The CLI:** `--network`, its long form, `--network-alias` and `--ip`,
  with Docker's refusals; connecting and disconnecting configurations; the
  device budget with several networks.
- **End to end:** the network commands, their output and refusals;
  containers by name, alias, ID, hostname, `NAME.NETWORK` and address,
  ping, a 20 MB checksum, UDP and a closed port; isolation between
  networks, with outbound traffic and host-gateway kept; `--ip`;
  `connect` and `disconnect` of created, stopped and running containers;
  a restarted container found again; a killed runwhp's address taken by
  the next; a published port on two networks; `network prune` and `system
  prune`; and 200 MB between containers.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`.

## Iteration 19 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over three to six runs. "Iteration 18" is that
iteration's build, run in turn with this one; Docker is Docker 29.10 with
Docker Compose 5.8 in WSL on the same machine.

Runs cost what they did: labels, healthchecks and the typed spec add
nothing measurable, and runwhp.exe starts as fast as before, compose-go
being linked into `runwhp-compose.exe` alone (see [Findings](findings.md)):

| Measurement | Iteration 18 | Iteration 19 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 201-210 ms | 204-212 ms |
| the same, default memory | 272-277 ms | 271-284 ms |
| `run -d -m 512m alpine:3.20 sleep 1d` | 218-231 ms | 218-241 ms |
| `delete -f` of it | 217-222 ms | 219-231 ms |
| `runwhp help` | 36-41 ms | 39-42 ms |

A project of alpine services, each `sleep 1d` with `mem_limit: 512m`,
against the same containers made with `run -d` one after another, and
against Docker Compose:

| Measurement | runwhp compose | `run -d` one after another | Docker Compose |
| --- | --- | --- | --- |
| `up -d`, 1 service | 323-341 ms | 244-258 ms | 432-473 ms, and 872 ms once |
| `up -d`, 3 services | 403-427 ms | 598-611 ms | 974-987 ms |
| `up -d`, 5 services | 468-513 ms | 963-970 ms | 1473-1541 ms |
| `down -t 0`, 1 service | 167-275 ms | | 589-676 ms |
| `down -t 0`, 5 services | 210-320 ms | | 1174-1263 ms |
| `up -d --wait`, a dependency healthy after 1 s | 1512-1545 ms | | 2294-2834 ms |

compose creates and starts the containers of services that wait for
nothing at once, each booting in a runwhp of its own, so 5 services come
up in half the time 5 `run -d` take; a single one pays for loading the
project and starting `runwhp-compose.exe`, about 80 ms.

A healthcheck of `true` takes 1.8-3.4 ms in the container's runwhp, by
its results' times, and about 18 ms of its CPU, the guest's included.
Docker's example WordPress and MariaDB project ran unchanged: `up -d`
took 45 s, pulling both images, and WordPress's installer answered once
MariaDB was ready.

runwhp.exe is 22.4 MB, 0.1 MB more than in iteration 18, and
runwhp-compose.exe 25.7 MB.

The new tests cover:

- **The run spec:** run's flags parsed into a spec before the store is
  touched, entrypoints as lists, networks and mounts parsed apart from
  their planning; compose's containers and builds mapped onto the same
  spec and request, with run's checks.
- **Labels and filters:** `--label` and `--label-file` as Docker's client
  reads them, over the image's; Docker's container filters, a key's values
  alternatives and labels all required, with its texts for bad ones;
  network and volume filters; labelled networks and volumes on NTFS and,
  through `RUNWHP_TEST_DIR`, on ReFS.
- **Healthchecks:** Docker 29's sequence through the start period, retries
  and recovery, the intervals, output cut to 4096 bytes, five results kept;
  the supervisor's loop with a fake check, paused, ended with its boot, and
  started again; flags over an image's HEALTHCHECK, with Docker's checks.
- **compose:** loading with profiles, `.env`, `--env-file`, several files,
  names and Windows paths; every service key runwhp takes, refuses or
  warns of; volumes services would share; the config hash; the prefixed
  output.
- **End to end:** labels, filters and commit; healthchecks healthy,
  unhealthy, timed out, paused, restarted and from an image, and
  `--stop-signal` and `--stop-timeout`; a project with a healthy database,
  an app built for it and a web server reached from the host and by
  alias, taken down with its volumes and image; recreating on a change,
  `--force-recreate`, `--no-recreate` and orphans; scaling up and down,
  every replica found by name; attached `up` with
  `--abort-on-container-exit`, `--exit-code-from` and Ctrl+C;
  `depends_on` conditions met and failed; the other commands, push to a
  registry, and `-p` without a file; and the refusals, before anything is
  made.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`; compose's
containers boot runwhp's kernel in each.

## Iteration 20 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over three to five runs. "Iteration 19" is that
iteration's build, run in turn with this one. "docker → runwhp" is Docker's
static docker.exe 29.9.3 through runwhp's Engine API; Docker is Docker
29.10 in WSL on the same machine, its CLI there.

runwhp's own commands cost what they did. The Engine API adds nothing to
them: it is a command of its own, `docker-api`, and Moby's API types are
plain structs:

| Measurement | Iteration 19 | Iteration 20 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 187-218 ms | 188-203 ms |
| the same, default memory | 249-278 ms | 251-275 ms |
| `runwhp help` | 61-71 ms | 62-67 ms |

docker.exe itself takes 93-94 ms to print its version, connecting to
nothing, so every docker command through runwhp starts about 90 ms behind
runwhp's own; the API answers most requests in 1-10 ms:

| Measurement | runwhp | docker → runwhp | Docker |
| --- | --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 182-198 ms | 276-336 ms, and 573 ms once | 530-602 ms, and 820 ms once |
| the same, default memory | 244-269 ms | 335-356 ms | |
| `run -d -m 512m alpine:3.20 sleep 1d` | 196-267 ms | 236-255 ms | 326-359 ms |
| removing it with `-f` | 202-214 ms | 235-242 ms | 262-315 ms |
| `ps` of 10 containers (runwhp: `list`) | 64-68 ms | 97-108 ms | 34-39 ms |
| `inspect` | | 97-126 ms | 33-37 ms |
| `exec CONTAINER true` | 64-70 ms | 104-109 ms | 84-88 ms |
| `logs` of 200 MB in 2 million lines | 204-219 ms | 279-299 ms | 11.4-12.3 s |
| `build` from the cache, 50 files copied | 75-96 ms | 195-202 ms | |
| `build --no-cache`, `apk add curl` and `COPY` | 2.17-2.41 s | 2.36-2.75 s | |
| `cp` of 10,000 files into a container | 2.24-2.32 s | 2.59-2.85 s | 1.82-1.91 s |
| `cp` of them out | 10.9-11.0 s | 11.2-11.7 s | 5.1-5.8 s |
| `pull python:3.12-slim` from a registry on the machine | 747-790 ms | 773-831 ms | |

A `docker run` is four requests after the CLI's ping: create, which boots
the VM, as runwhp's own `create` does, attach, start, and a wait for the
container's removal. A cached build through the API sends the context to
a job, which writes it to disk, about 3.5 ms a file on Windows, before
the build hashes it. Docker's `ps` and `inspect` beat runwhp's because the
docker CLI on Linux starts in a few milliseconds; its `logs` is slow,
reading its json-file log, where runwhp's is framed.

Two of the server's costs came to light measuring it. The server has no
console, and Windows made one for each job it started, a console
program, about 300 ms: a cached build took 0.55 s through the API before
jobs were started without one. And a wait for a container's removal
looked every 100 ms; it looks every 20 ms now.

runwhp.exe is 24.0 MB, 1.6 MB more than in iteration 19: net/http's
server, Moby's API types and the server itself; runwhp-compose.exe 27.3 MB.

The new tests cover:

- **Requests to specs:** the body docker.exe sends for `docker run`,
  captured, taken with no warning; every field runwhp takes, from
  entrypoints reset to networks with aliases and addresses, ports, binds
  with drive letters, `--mount`, tmpfs, anonymous volumes, healthchecks and
  restart policies; Docker's `bridge` and `default` as runwhp's default
  network; and each refusal, with its status.
- **The pure parts:** API versions and Docker's too-new and too-old
  errors; filters as lists and as sets; JSON message streams; stats whose
  CPU percentage, by the docker CLI's formula, is runwhp's own; events
  found by comparing containers' states, dated by them and in order; event
  filters; pipe names however spelt; the supervisor's refusals as typed
  errors.
- **End to end, with the docker CLI:** runs attached, detached, with input
  and a terminal; streams and exit codes; refusals that make nothing;
  ps filters, logs, healthchecks, pause, rename, stop with the image's
  signal, wait, kill, restart, `start -a`, and their events; exec with its
  options, input and `-d`; cp in and out of running and stopped
  containers, diff, export and commit; pulls, image listing, inspect,
  history, an image in use refused removal, save and load with the same
  ID, import; a build with stages, arguments and a `.dockerignore`, rebuilt
  from the cache, and with the same ID as `runwhp build`'s; pushes, the
  second uploading nothing; login refused and accepted, and runwhp's own
  pull using what it stored; networks by name and alias, volumes kept,
  prunes, a published port; stats, system df and prune; containers made
  by either seen by the other, through a restart of the server; and the
  keys of thirteen answers against Docker 29.10's.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`; the API's
containers boot runwhp's kernel in each. `docker run -it` and
`docker exec -it` in a console are untried: the tests have no console.

## Iteration 21 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over four or five runs. "Iteration 20" is that
iteration's build, run in turn with this one. "docker → runwhp" is
Docker's static docker.exe 29.9.3, with Docker Compose 5.7.1's plugin,
through runwhp's Engine API; Docker is Docker 29.10, with Docker Compose
5.8.0, in WSL on the same machine.

runwhp's own commands cost what they did:

| Measurement | Iteration 20 | Iteration 21 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 184-192 ms | 185-191 ms, and 225 ms once |
| the same, default memory | 252-264 ms | 249-260 ms |
| `runwhp help` | 61-63 ms, and 116 ms once | 58-65 ms |

A random host port costs nothing measurable over a fixed one: the
listener is bound as the VM boots either way, and the port it got is in
the state written as it becomes ready. `top` asks init over the control
port, as `stats` does:

| Measurement | runwhp | docker → runwhp | Docker |
| --- | --- | --- | --- |
| `run -d -m 512m alpine:3.20 sleep 1d`, `-p 18321:80` | 193-201 ms | | 340-366 ms, and 623 ms once |
| the same, `-p 80` | 200-211 ms | 237-251 ms | 318-358 ms |
| `port` of it | 61-64 ms | 92-99 ms | 34-38 ms |
| removing it with `-f` | 112-241 ms | 144-246 ms | 357-398 ms |
| `top` of three processes | 62-66 ms | 94-100 ms, `aux` too | 43-53 ms |

Docker's tools through the API, against runwhp's own and Docker's: a
project of alpine services, each `sleep 1d` with `mem_limit: 512m`,
testcontainers-go's redis module run, used and terminated, as its test in
`test/clients/go` does, and the Dev Containers CLI bringing up a dev
container from `alpine:3.20`:

| Measurement | docker → runwhp | runwhp | Docker |
| --- | --- | --- | --- |
| `compose up -d`, 1 service | 431-508 ms | 319-338 ms | 433-623 ms |
| `compose down -t 0`, 1 service | 265-365 ms | 167-273 ms | 652-680 ms |
| `compose up -d`, 5 services | 587-602 ms | 472-504 ms | 1449-1534 ms |
| `compose down -t 0`, 5 services | 336-430 ms | 289-310 ms | 1171-1299 ms |
| testcontainers-go, redis | 627-632 ms, and 705 ms once | | 880-957 ms |
| `devcontainer up`, from an image | 1479-1529 ms | | 1333-1441 ms, and 5571 ms the first time |
| `devcontainer exec true` | 876-903 ms | | 992-1043 ms |

Docker Compose through the API pays for docker.exe and its own start, about
110-170 ms for one service beyond `runwhp compose`, and creates the
containers of five at once as `runwhp compose` does. The Dev Containers
CLI runs a docker command for each step, `docker version`, `inspect`,
`events`, `run`, `exec`, each starting docker.exe, about 93 ms, which
puts it about level with the same CLI against Docker in WSL, under Node 18
there and 26 here.

runwhp.exe is 24.1 MB, 0.1 MB more than in iteration 20, and
runwhp-compose.exe 27.5 MB; runwhp-init 3.1 MB.

The new tests cover:

- **Ports:** `-p PORT`, `-p IP::PORT` and `-p 0:PORT`, `--expose` and its
  ranges, and `-P` over the image's, `--expose`'s and the API's exposed
  ports, UDP left out; the API's `HostPort` `""` and `"0"`, a port with no
  bindings only exposed; the netstack reporting the port the system chose;
  a container's published ports bound while it runs and asked for
  otherwise; compose's `ports: ["80"]` and `expose`; nerdctl's host port 0.
- **top:** init's reading of `/proc/PID/stat`, `status` and `cmdline`, and
  of this machine's processes, run in a guest; the `-ef` and `aux`
  columns, `ps` options refused; the control port's answers matched to
  their requests.
- **The API's fidelity:** names made up for containers given none, unique
  in a store; distribution inspect of an image and an index in a
  registry, pulling nothing; `json-file` taken by `run` and the API;
  Docker's socket and named pipes refused as bind sources; a detached
  exec's session learning how its process ended; a tar that is not one,
  or ends early, refused rather than waited on, and one without its end
  marker given one.
- **Shapes:** `top`, `top aux`, distribution inspect and inspect of a
  container with random and exposed ports, against Docker 29.10's keys.
- **End to end, with runwhp:** random ports served, listed by `port` and
  `state`, and bound again by a restart; `top` of a running and a paused
  container, with users from its `/etc/passwd`, and of a stopped one.
- **End to end, with the docker CLI:** `-p 80`, `-P` and `--expose` with
  `docker port` and inspect; `docker top`; a stop's and a restart's
  events; a detached exec's exit code; a made-up name; a socket bind
  refused; `docker_engine` served with `--docker-engine`, found with no
  `DOCKER_HOST`, refused to a second server and when something else
  holds it, and given back by `stop`.
- **End to end, with Docker's tools:** Docker Compose, testcontainers-go,
  Docker's Go SDK, docker-py through `DOCKER_HOST` and through a context,
  and the Dev Containers CLI from an image, a Dockerfile with a feature
  and a compose file; see [Docker's tools](../README.md#dockers-tools).

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`, Docker's
tools included; the API's containers boot runwhp's kernel in each.
VS Code's "Reopen in Container", and `docker run -it` in a console, are
still to be tried by hand.

## Iteration 22 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over four or five runs. "Iteration 21" is that
iteration's build, run in turn with this one. Docker is Docker 29.10 in
WSL on the same machine; `docker:cli` is the docker CLI 29.10 in a
container, with Docker's socket bound.

runwhp's own commands cost what they did, and a socket costs a run
nothing measurable: init binds it as it makes the other mounts, and the
host listens for it on the vsock device it already has:

| Measurement | Iteration 21 | Iteration 22 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 187-199 ms | 189-193 ms |
| the same, default memory | 255-285 ms | 253-261 ms |
| the same, `-m 512m` and `-v /var/run/docker.sock:/var/run/docker.sock` | | 187-196 ms |
| `runwhp help` | 62-66 ms | 61-65 ms |

The docker CLI in a container, against runwhp's Engine API through the
socket, and against Docker through its own; and docker.exe on the host,
as the earlier iterations measured it:

| Measurement | `docker:cli` → runwhp | `docker:cli` → Docker | docker.exe → runwhp | Docker's CLI in WSL |
| --- | --- | --- | --- | --- |
| `docker version` | 18-19 ms | 34-35 ms | 98-105 ms | 39-46 ms |
| `docker ps` of 1 or 2 containers | 20 ms | 28-29 ms | 102-113 ms | 34-37 ms |
| `docker logs` of 200 MB, to `wc -c` in the container or nowhere on the host | 0.93-0.95 s | 9.8-10.0 s | 0.53-0.55 s | 10.9-11.1 s |

A docker command in a container through runwhp's API answers in under
20 ms, faster than through Docker's own socket in WSL: the docker CLI
starts in a few milliseconds on Linux, where docker.exe takes about 93,
and each request is one vsock connection, carried by the container's
runwhp to the API's pipe. 200 MB crosses the socket at about 215 MB/s,
`wc` included, against 380 MB/s to docker.exe on the host; Docker's
`logs` is slow either way, reading its json-file log.

testcontainers-go's redis module run, used and terminated, as its test in
`test/clients/go` does, with and without Ryuk:

| Measurement | runwhp | Docker |
| --- | --- | --- |
| Ryuk off | 650-717 ms | 948-1046 ms |
| Ryuk on | 1149-1175 ms | 1500-1595 ms, and 5026 ms the first time |

Ryuk costs about 0.5 s a session with either: its container is made and
started before the test's, and testcontainers-go waits for its log line
and its port.

Measuring a `docker run` attached through the socket, of a container
writing 200 MB as fast as `head -c` of `/dev/zero`, found that the
API's attach falls more than 4 MiB behind and is cut off, the
container's output never waiting for an attach: in 5 runs of 6 through
the socket, and in every run of 8 with docker.exe on the host. The
socket now forwards in 256 KiB pieces, with a 2 MiB vsock buffer in the
guest, and is cut off in 5 runs of 8; see [Known gaps](gaps.md).

runwhp.exe is 24.1 MB, as in iteration 21, runwhp-compose.exe 27.6 MB,
and runwhp-init 3.3 MB, 0.2 MB more.

The new tests cover:

- **vsock:** the host's listener taking a guest's connection, refusing
  one for a port nothing listens on, a second request for a pair, one
  past its backlog and any once closed or drained; data, credit and a
  half-close each way.
- **The forwarder:** init's token and the mount's index checked; a pipe
  in message mode, with its half-close carried both ways, and one in byte
  mode; twenty connections at once; a pipe nothing serves refused, and
  logged once a minute with a hint for the API's. init's splice and its
  socket, root's with mode 0660, in a guest.
- **Taking the mounts:** `-v`, `--mount` and the API's `Binds` and
  `Mounts` of Docker's socket in each spelling, of named pipes, and of
  `type=npipe`; compose's binds and `use_api_socket`; a volume made by a
  mount with its labels; SELinux label options taken, and others refused.
- **End to end, with runwhp:** a pipe of the test's own reached from a
  container, a hundred connections at once, from exec and after a
  restart, in byte mode too; a pipe nothing serves warned of; the docker
  CLI in a container reaching the API through each spelling of Docker's
  socket, running a container attached and with input, and inspect
  showing the mount as Docker's does; `use_api_socket` with `runwhp
  compose` and with Docker Compose, the credentials found; a build on an
  image with an empty layer.
- **End to end, with Docker's tools:** testcontainers-go and Docker's Go
  SDK with Ryuk on, which removes the container, network and volume a
  session that ended left; docker-py running the docker CLI in a
  container; the Dev Containers CLI with docker-outside-of-docker, whose
  user runs docker.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`, Docker's
tools included. VS Code's "Reopen in Container", with
docker-outside-of-docker, and `docker run -it` in a console, are still to
be tried by hand.

## Iteration 23 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over five runs. "Iteration 22" is that
iteration's build, run in turn with this one. buildx is v0.39.0, the
docker CLI docker.exe 29.9.3; Docker is Docker 29.10 with buildx 0.39.1
in WSL on the same machine.

runwhp's own commands cost what they did: the cgroup namespace and the
bind of `/sys/fs/cgroup` cost a run nothing measurable, nor does
`--privileged`:

| Measurement | Iteration 22 | Iteration 23 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 201-208 ms | 196-204 ms |
| the same, default memory | 259-277 ms | 263-273 ms |
| the same, `-m 512m --privileged` | | 199-210 ms |
| `runwhp help` | 66-72 ms | 65-70 ms |

Builds of the same context, `FROM alpine:3.20`, `RUN apk add --no-cache
curl` and a `COPY` of 50 files, with buildx through the API, the classic
builder through the API (`DOCKER_BUILDKIT=0`), runwhp's own, and Docker's
BuildKit in WSL:

| Measurement | buildx → runwhp | classic → runwhp | `runwhp build` | Docker |
| --- | --- | --- | --- | --- |
| from the cache | 801-860 ms | 211-238 ms | 80-84 ms | 270-277 ms |
| the same, the builder booting first | 1674-1812 ms | | | |
| `--no-cache` | 3.7-6.5 s | 2.8-4.0 s | 2.6-5.5 s | 3.0-5.3 s |

`--no-cache` varies with the network, `apk add` fetching from Alpine's
mirrors. A cached build through buildx starts the plugin, about 230 ms
before it sends anything, then a session, the context's checks, a solve
and an export over vsock, each a round trip through the container's
runwhp; an image the store has already is only tagged, where loading it
again took 0.3 s, which this iteration's last commit saved. The first
build after the server starts boots the builder, about 0.9 s.

200 MB attached to `docker run`, as fast as `head -c` writes it, to a
file: 1365-1612 ms, against 1538-1934 ms with iteration 22's server; a
reader that keeps up was not cut off then either. One that stops reading,
which was cut off at 4 MiB, now holds the container up and gets every
byte, 64 MiB in the tests.

runwhp.exe is 24.2 MB, 0.1 MB more than in iteration 22, runwhp-compose.exe
27.6 MB, runwhp-init 3.3 MB, and runwhp-buildkitd 37.9 MB.

The new tests cover:

- **Attaches:** a slow reader getting 64 MiB, the output waiting for it
  without a lock held; detach, a failed connection and the guest stopping
  each letting the output go; end to end with `start -a` and `docker run`.
- **Privileged:** an unprivileged container's cgroup at `/sys/fs/cgroup`,
  read-only, `0::/` for its process and an exec's; a privileged one's
  controllers, devices and `/sys`, an exec once the container has moved
  into a child cgroup, as docker:dind does, starting in that child, and
  pause freezing it; the API and compose taking `--privileged` and
  unconfined security options.
- **The API's BuildKit:** the h2c upgrade answered at once and carried
  with the bytes the client sent first; the session's headers; the
  builder kept out of prunes and lists.
- **End to end, with buildx:** images loaded and run by docker and
  runwhp, with the ID `--iidfile` gives; `docker build` forwarded to
  buildx; stages, arguments and `--network=none`; secret, cache and
  bind-from mounts; FROM an image only runwhp's store has, and `--pull`
  refusing it; local, tar, oci and docker outputs; a push and a registry
  cache from the builder to the test's registry; two builds at once; the
  cache kept across a restart of the server; Docker Compose building a
  service FROM another's image through bake; the Dev Containers CLI
  building a Dockerfile with a feature; buildx's docker-container driver;
  and docker:dind running and building.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`, Docker's
tools and buildx included; the builder boots runwhp's kernel in each. Its
stores were on ReFS (`E:`), as `C:` had little room, but for nerdctl's,
whose containerd snapshotter does not start on a ReFS root, and which
pass on NTFS. VS Code's "Reopen in Container" with buildx, and `docker
run -it` in a console, are still to be tried by hand.

## Iteration 24 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over two to five runs. "Iteration 23" is that
iteration's build, run in turn with this one. "Shared" is a volume shared,
served by its server; "alone" a volume a container has to itself; "bind"
a bind mount of a directory on NTFS.

runwhp's own commands cost what they did: a volume a container has alone
is opened as before, and its holder is only recorded in the container's
state:

| Measurement | Iteration 23 | Iteration 24 |
| --- | --- | --- |
| `run --rm alpine:3.20 true`, `-m 512m` | 185-196 ms | 187-194 ms |
| the same, default memory | 254-265 ms | 246-260 ms |
| the same, `-m 512m` and a volume | 208-225 ms | 199-240 ms |

The first container on a shared volume starts its server, about 0.1 s
more; the next finds it serving:

| `run --rm -m 512m -v VOLUME:/v alpine:3.20 true` | |
| --- | --- |
| first, starting the server | 298-316 ms |
| next | 200-220 ms |

System calls on each, timed in the container by a program of the
measurement's own, a request apiece on a shared volume but where said:

| Measurement | Shared | Alone | Bind |
| --- | --- | --- | --- |
| `pwrite` of 820 bytes | 549-554 µs | 0.7-0.8 µs | 55-131 µs |
| `pwrite` of 128 KiB | 902-920 µs | 50-51 µs | 263-310 µs |
| `pread` of 4 KiB, cached, which asks for the file's attributes | 425-448 µs | 0.4 µs | 1.1 µs |
| `fstat` | 400-450 µs | 0.4 µs | 0.5 µs |
| `fsync` | 766-802 µs | 670-746 µs | 422-467 µs |
| `open` and `close`, two path elements | 3.1-3.6 ms | 1.6-1.9 µs | 268-411 µs |
| `creat` and `close` | 3.8-4.1 ms | 8-10 µs | 0.71-1.4 ms |
| `unlink` | 2.6-2.7 ms | 3.4-5.3 µs | 0.33-0.74 ms |
| `flock`, taken and given up | 0.79-0.89 ms | 0.3 µs | 0.6 µs, the guest's own |

A request crosses the container's runwhp, a pipe, the server's runwhp and
vsock into the server's guest, and back. From the host straight to the
server, a GETATTR goes there and back in 255-280 µs, of which the pipe
takes 33-47 µs and the guest's file system about 12 µs: the rest is
handing the request from thread to thread, which a bind mount, served on
the vCPU that asked, does not. A vCPU that waits up to 1 ms for its reply,
rather than halting, saved 5-10 %. Before the server took
`HANDLE_KILLPRIV_V2`, the kernel asked for a file's capabilities before
every write, and a small write took 0.94-1.1 ms. Before containers stopped
caching names and attributes, which SQLite needed (below), `open` and
`close` took 1.3-1.4 ms and `fstat` nothing.

Throughput, with `dd`, and reading the file back with the page cache
dropped:

| Measurement | Shared | Alone | Bind |
| --- | --- | --- | --- |
| 200 MB in 1 MiB writes, then `fsync` | 1040-1099 ms | 350-380 ms | 470-500 ms |
| 20 MB in 4 KiB writes, then `fsync` | 2170-2350 ms | 39-50 ms | 260-560 ms |
| reading 200 MB | 960-990 ms | 99-119 ms | 199-219 ms |

A tree of 10,000 files, as iteration 5 measured bind mounts, from
`golang:1.26`:

| Measurement | Shared | Alone | Bind |
| --- | --- | --- | --- |
| `tar -x` | 72.0-74.3 s | 89 ms | 30.5-34.5 s |
| `find` | 1.2-1.4 s | 0-10 ms | 129-210 ms |
| `ls -lR` | 62.9-64.8 s | 30 ms | 179 ms |
| `rm -rf` | 18.8-19.3 s | 59-69 ms | 7.3-7.5 s |

`ls -l` takes about ten requests a file: a LOOKUP and a GETATTR for each
of its system calls' paths, and `listxattr`, which a bind mount answers
ENOSYS once, and the kernel asks no more. With the second's cache of
iteration 23's bind mounts, `ls -lR` took 5.3-5.7 s and `tar -x` 51-57 s.

Two containers, each inserting 500 rows into one SQLite database on a
shared volume, in transactions of 10, at once, with Python 3.12: 3.5-3.9 s,
every row kept. With the second's cache, it took 1.9-3.2 s, and one writer
failed with a disk I/O error in three runs of six.

runwhp.exe is 24.4 MB, runwhp-compose.exe 27.8 MB, and runwhp-init 3.5 MB.

The new tests cover:

- **FUSE:** lock requests, FLUSH's lock owner, extended attributes and
  their size probes, NoKeepCache, and HANDLE_KILLPRIV_V2's flags, offered
  only by file systems that serve them; FUSE over a stream, replies out of
  order, FORGET unanswered, 114 waiting SETLKWs holding up no other
  request, EIO once the stream ends, and the frame limit; virtio-fs's
  handlers that complete later, and Drain answering them.
- **The volume's file system**, run as root in a guest: files removed
  while open, names refused that would lead out, owners and setgid
  directories, locks between sessions, a waiter woken and one failed when
  its session ends, extended attributes, `copy_file_range`, `RENAME2`'s
  flags, setuid cleared, and listings continued in small replies.
- **Volumes:** marking one shared, the server's pipe name, its status and
  stop, its lock; the policy's decisions; the refusal read as 409.
- **compose:** which volumes a project shares, and driver options.
- **End to end:** two containers on a shared volume: each other's files,
  a file replaced seen at once, appends kept, `flock` and POSIX locks held
  against each other, names differing in case, extended attributes,
  owners; a running holder's refusal sharing the volume from its restart;
  created containers sharing when started; the server's grace, stop, cp of
  a stopped container and death; runwhp compose with two services and
  replicas on one volume and `--scale`; Docker Compose through the API
  with a service's replicas on another's volume.

The whole suite passes with 1, 4 and 16 vCPUs on runwhp's kernel, and on
the WSL kernel with its vsock modules passed with `--module`, which the
volumes' servers boot too, with their stores on ReFS (`E:`) but for
nerdctl's, which pass on NTFS.

## Iteration 25 results

Measured on the test machine, 16 threads and 16 GB, from Git Bash with
`test/e2e/matrix.sh`, the stores on ReFS (`E:`) but for nerdctl's, on
NTFS. "Before" is the suite as iteration 24 left it, one test at a time;
"after" is 8 at a time, over three to six runs.

| Configuration | Before | After | Serial phase | Parallel phase |
| --- | --- | --- | --- | --- |
| runwhp's kernel, default vCPUs | 779 s | 167-184 s | 39-41 s | 125-143 s |
| `--cpus=1` | 652 s | 152-173 s | 38-40 s | 115-133 s |
| `--cpus=16` | 727 s | 241-260 s | 41-44 s | 197-219 s |
| the WSL kernel | 853 s | 204-209 s | 49-52 s | 153-158 s |
| nerdctl's tests, each time | 18 s | 16-18 s | | |

The before times but the default's are iteration 24's own runs. The four
configurations with nerdctl's tests took 2946 s before, about 49 minutes,
and 843-872 s after, about 14, plus a minute to build the tests once.

Run at once, the tests' own times add up to 950-1010 s in the default
configuration, against 781 s one at a time: each takes about a quarter
longer, on a machine they keep busy, and the parallel phase is as long as
the work in it allows rather than as its longest test. With 16 vCPUs a
guest, eight guests share 16 threads, and their tests' times add up to
about 1570 s. `-parallel` 6 took 187 s, and 12 took 164 s, no faster
than 8.

The serial phase is the floor of each run. It holds the tests that time
what they test, or measure CPU, bandwidth or the console, and those that
touch the user's whole store, Docker's pipe or the containers runwhp
lists: TestHealthcheck 7.0 s, TestRestarting 5.4 s, TestClockResync 3.6 s
and TestStats 3.2 s are the longest. TestHealthcheck runs its four parts
at once, on containers of their own, 17.6 s before; TestRestarting waits
out a 2 s backoff rather than 3. The memory tests run in parallel, as
what they measure is their container's alone; TestMemoryReclaimedWhenIdle
watches its two containers at once, 31-34 s rather than 49.

The longest tests, in the parallel phase, with the default vCPUs:

| Test | Before | After |
| --- | --- | --- |
| TestDevcontainerCLI | 134.7 s | 49-70 s |
| TestDevcontainerBuildx | 36.9 s | 48-59 s |
| TestBuildx | 27.4 s | 47-55 s |
| TestGoClients | 15.5 s | 17-40 s |
| TestMemoryReclaimedWhenIdle | 48.8 s | 31-34 s |
| TestDockerRun | 26.1 s | 26-30 s |

TestDevcontainerCLI's cases run at once, the docker-outside-of-docker
case with an API of its own: Dev Containers' CLI builds every container's
features into one fixed tag, `dev_container_feature_content_temp`, which
two cases building at once on one daemon take from each other. Its base
image comes from the e2e mirror rather than MCR, as alpine does for the
tests that pushed it from Docker Hub.

Tests do not share stores they pull into. Seeding each test's store with
the images others pulled was left out: pulls and conversions from the
mirror are about 30-40 s of the parallel phase's work, 3-5 s of its time.

What a busy machine showed, now fixed:

- **Removal after a wait.** A container's runwhp answers those waiting
  for its end, then exits, holding the container until it has. docker-py's
  `run(remove=True)` removes it as soon as the wait returns, as Docker
  allows, and had 409, "container is exited", once in 20 runs with two
  16-vCPU guests busy. A delete waits up to 5 s for the runwhp of a
  container that has ended.
- **Removal of files still held.** The runwhp that ran a container may
  still hold its files once it has given up the lock, and Windows will not
  move the directory aside: removal tried for 0.3 s, and now for 3 s.
- **Many connections to a host pipe.** TestHostPipes opens 100 at once.
  With other guests busy, vsock's backlog of 16 reset some, now 256;
  then the host gave up on the busy pipe after 2 s, failing 8-42 of 100,
  now 10 s, Docker's client's own; then 1-3 of 100 were reset when Go's
  runtime signalled init's thread during its connect, which vsock then
  drops: init connects again.

One test failed for its own timing: TestSharedVolume held its locks for
3 s, which a container booting with 16 vCPUs on a busy machine missed. It
now holds them until the other container has found them held, and takes
4.5 s rather than 10-17.

`go test ./...` takes 14 s rather than 28. TestOutputHubSlow sends its
slow client 16 times the backlog rather than 64 MiB, 1.7 s rather than
6.6 s, and TestOpenLayerKept waits 100 ms rather than 2 s for a layer in
use: `internal/vmm`, 6 s rather than 13, no longer bounds the run.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's
kernel, and on the WSL kernel with its vsock modules: four runs of the
matrix, the first two failing a test each with 16 vCPUs, TestDockerPy and
TestSharedVolume, before the fixes above. Six runs of the default
configuration alone passed after TestHostPipes' fixes. With
`RUNWHP_E2E_SERIAL=1` it runs one test at a time, as before, and passes in
667 s, shorter than 779 s for the serial tests' shorter waits.

## Iteration 26 results

Measured on the test machine with runwhp's kernel, from Git Bash, with
the store on NTFS (`C:`), over five runs but where said. "Iteration 25"
is that iteration's build, run in turn with this one. Docker is Docker
29.10 in WSL on the same machine.

A boot costs what it did. On a user-defined network, init's embedded DNS
binds its two ports and installs its nftables batch in about 1.2 ms, 1.6
ms on WSL's kernel, while the interfaces are set up, so nothing of it
shows:

| `run --rm -m 512m alpine:3.20 true`, ten runs | Iteration 25 | Iteration 26 |
| --- | --- | --- |
| default network | 186-219 ms | 188-209 ms |
| a user-defined network | 195-217 ms | 192-210 ms |

Nor does the nat chain, which has conntrack follow every connection in a
user-defined network's guest, as Docker's does, slow one: 200 MB to
another container takes 0.43-0.49 s, against 0.45-0.51 s.

DNS for another container's name, 2000 UDP queries from a container,
the median and the 99th percentile:

| Asked at | Iteration 25 | Iteration 26 | Docker |
| --- | --- | --- | --- |
| the gateway | 131-209 µs, 345-424 µs | 134-216 µs, 354-465 µs | |
| `127.0.0.11` | | 420-453 µs, 807-884 µs | 254-261 µs, 532-545 µs |

A query to 127.0.0.11 is one to the gateway, relayed by init: the relay
doubles its cost, against Docker's, which answers it in the daemon.

Through published ports, a round trip from the host, the mean of 10,000,
as Windows's clock ticks every 0.5 ms:

| Port | runwhp | Docker |
| --- | --- | --- |
| UDP | 260-315 µs | |
| TCP, on one connection | 298-359 µs | 743 µs |

WSL forwards TCP from the host's loopback to Docker's ports, but not UDP.

`ping -c 20` from a container, against Windows's `ping -n 20`: to the
host's own LAN address, 0.9-3.9 ms, 1.4 ms on average, where Windows
answers itself at once; to 1.1.1.1, 47-53 ms, 48 ms on average, against
45-47 ms.

runwhp.exe is 24.6 MB, 0.2 MB more than in iteration 25, and runwhp-init
3.6 MB, 123 KB more: half of it is Go's TCP and UDP sockets, which init
did not use before, and the rest the nftables batch and the relay.

The new tests cover:

- **UDP ports:** a flow a client, a guest not listening yet, 60 KB
  datagrams, TCP and UDP on one port number, a random port, Close ending
  the flows, a busy port; records of TCP ports reading and writing as
  before; `-p` and `-P` with UDP and SCTP, the API's bindings and inspect,
  compose's ports and nerdctl's mappings; `runwhp port`. End to end, with
  runwhp, the docker CLI, compose and nerdctl, and `compose port
  --protocol udp` and `ps`.
- **The publish address:** `RUNWHP_PUBLISH_ADDRESS` for `-p`, `-P`, the
  API and compose, an address given winning, and a bad one refused; end
  to end on 127.0.0.2.
- **DNS at 127.0.0.11:** the nftables batch's messages, the relay over UDP
  and TCP, resolv.conf with and without the embedded server; end to end
  over UDP and TCP, beside a container serving port 53 itself, nginx's
  resolver in a compose project, and Docker in Docker on a user-defined
  network, whose dockerd's iptables and runwhp's table both work.
- **`--dns` and its kin:** their checks and Docker's refusals, resolv.conf
  on either kind of network as Docker writes it, which servers the
  embedded DNS asks and from where, a server that fails giving way to the
  next; end to end with a DNS server of the test's own on the host's
  127.0.0.77.
- **ping:** an echo beyond the link with its TTL less one and its reply
  from where it went, the reply's TTL, time exceeded from a router and
  from the gateway, refused destinations, the gateway still answering
  itself, host-gateway on a user-defined network, and the system's
  pinger; end to end to the host's LAN address and with `traceroute -I`.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's
kernel, and on the WSL kernel with its vsock modules, nerdctl's tests
included, with the stores on ReFS (`E:`) but for nerdctl's, on NTFS: two
runs of the matrix, taking 163-167 s, 176-179 s, 236-251 s and 195-196 s,
and nerdctl's tests 18-19 s each time. In the first, with the default
vCPUs, TestSharedVolumeCreated waited more than its 15 s for a
container's log once; it passed six times on its own and in the second
run, and nothing of this iteration's is on its path.

## Iteration 27 results

Measured on the test machine with runwhp's kernel, from Git Bash, the
store on NTFS (`C:`). "Iteration 26" is that iteration's build, run in
turn with this one.

Starting a container's runwhp through the daemon costs about 1 ms more
than starting it in the caller's session: from the asking runwhp's
handles duplicated into the daemon to the new runwhp's process, 7.4 ms
on average against 6.5 ms, over 30 starts each. What follows, the
guest's boot until the container is created, does not differ: 180 ms on
average through the daemon, 184 ms without it. `run -d alpine:3.20 sleep
60`, ten runs each:

| `run -d` | Median | Range |
| --- | --- | --- |
| iteration 26 | 264 ms | 256-276 ms |
| iteration 27, no daemon | 264 ms | 255-278 ms |
| iteration 27, through the daemon | 269 ms | 252-285 ms |
| iteration 27, `RUNWHP_DAEMON=0` with a daemon running | 264 ms | 254-342 ms |

The difference in the medians is the boot's spread: thirty runs of each,
in turn, gave medians of 181 ms and 179 ms to created. `docker run -d`
through the Engine API takes 293 ms, the median of ten, with the API
under the daemon, against 304 ms without, as the API's own runwhps then
start theirs where they are.

The daemon, idle, holds a working set of 19.4 MB, 51 MB private, 163
handles and 13 threads. Ten `always` containers, stopped by hand, were
all running 1.1 s after it started, four at a time, 240-371 ms each.
runwhp.exe is 24.8 MB, 0.2 MB more than in iteration 26.

On the test machine, an administrator's account in Performance Log
Users, `schtasks /create` of the S4U task needed elevation, and `/run`
of it did not; the task's daemon ran in session 0, in a BATCH logon of
its own, and started itself again with the filtered token, at medium
integrity. TestDaemonEnable passed with both kinds of task, registering
and removing each, UAC asking twice for the S4U one.

By hand, with `daemon enable --docker-api`: a container run with
`runwhp run -d --restart unless-stopped`, writing the time every 5 s,
and one run with `docker run -d` and no policy, both outlived a sign-out
and sign-in, the first's log going on every 5 s throughout, and the
daemon and the API serving still, in session 0. After a reboot, the
daemon started at boot, in its BATCH logon; the `unless-stopped`
container, which the shutdown had ended with 255, was running again
from the same second, 31 s after its last line before the reboot, and
the one with no policy had exited with 255, as Docker's daemon leaves
it.

The new tests cover:

- **Stopped by hand:** a stop, a kill and a stop while waiting to restart
  recorded, a start clearing it; Docker's rule for what the daemon starts,
  for each policy, exit and maximum, never started and `--rm`; end to end
  with eight containers, of which exactly the three the rule names start.
- **update --restart:** a running container's next exit decided by its
  new policy, one waiting to restart stopped by it, the record, `--rm`
  refused; the API's update of a policy, resources refused; end to end
  with runwhp and the docker CLI.
- **The daemon:** one per store, its status and stop, containers and the
  API outliving it, a second daemon starting nothing that runs; the task's
  XML for both kinds; what it agrees to start; `run -d`, a file for its
  output and `docker-api start` from a job that kills what is in it as it
  closes, outliving the job under the daemon and ending with it without;
  `enable` and `disable` with each kind of task, by hand.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's
kernel, and on the WSL kernel with its vsock modules, nerdctl's tests
included, but for what follows: two runs of the matrix, taking 220 s and
177 s, 176 s and 194 s, 243 s and 249 s, and 207 s and 199 s, and
nerdctl's tests 16-19 s each time. In the first, Docker Hub and ghcr.io
could not be reached for a while, and five tests that pull from them
failed, with `--cpus=1` and `--cpus=16`; and with `--cpus=1`, of the two
containers TestDockerCompose's project has Docker Compose create at once
on one volume, the second was refused the volume, as if the first had
it to itself and ran, which it did not: why is not yet known, and it
passed in the seven other runs. In the second, with 16 vCPUs,
TestDockerRun's attached 64 MiB lost 108 KB: iteration 26's build loses
it too on a machine kept busy (see [gaps](gaps.md)).

Starting a container's runwhp from a job that lets nothing leave it, as
TestDaemonStartsBackground does without the daemon, failed, as Go starts
a command once, even when starting it failed; a shared volume's server
and the containerd shim's task retried the same way, and are fixed too.

## Iteration 28 results

Measured on the test machine with runwhp's kernel, from Git Bash, the
store on NTFS (`C:`), with binds of a directory on NTFS (`C:`) and on
ReFS (`E:`). "Iteration 27" is that iteration's build, run in turn with
this one.

Watching costs a run nothing measurable. `run --rm -m 512m alpine:3.20
true`, ten runs, twenty with the ReFS bind:

| Bind | Iteration 27 | Iteration 28 |
| --- | --- | --- |
| none | 188-206 ms | 183-212 ms |
| NTFS | 188-203 ms | 191-206 ms |
| ReFS | 188-212 ms | 184-208 ms |

Nor does it slow the container's own writes to a bind, though runwhp
notes each, three runs each:

| Measurement | Iteration 27 | Iteration 28 |
| --- | --- | --- |
| 820-byte writes x10,000, NTFS | 1.12-1.28 s | 1.13-1.37 s |
| the same, ReFS | 1.13-1.21 s | 1.27-1.28 s |
| 200 MB in 1 MiB writes, then `fsync`, NTFS | 0.41-0.42 s | 0.41-0.43 s |
| the same, ReFS | 0.43-0.49 s | 0.42-0.52 s |

A container's runwhp, its bind watched and nothing changing, used
0.1-0.6 s of CPU in 30 s, as did iteration 27's, 0.02-0.25 s, and this
build's with `RUNWHP_WATCH=0`: what its guest does when idle varies more
than the watching costs.

From a write on the host to the event in the container, 180 writes to
files the container knows, timed by the host's clock and the guest's,
which follows it to within a millisecond:

| Bind | p50 | p90 | p99 | max |
| --- | --- | --- | --- | --- |
| NTFS | 21.9 ms | 22.6 ms | 23.2 ms | 23.5 ms |
| ReFS | 22.3 ms | 23.2 ms | 23.8 ms | 24.0 ms |

The 20 ms the watcher waits for the rest of a change, as an editor's save
is several, is nearly all of it: Windows reports a write within a
millisecond, and init replays it in about one.

Files made on the host at once, into a directory the container watches,
each one's creation seen:

| Files | Bind | Made in | The last event after the first file |
| --- | --- | --- | --- |
| 1,000 | NTFS | 0.60 s | 1.19 s |
| 1,000 | ReFS | 0.29 s | 1.65 s |
| 10,000 | NTFS | 5.84 s | 13.95 s |
| 10,000 | ReFS | 3.02 s | 15.87 s |

Replays go at about 700 files a second, each a few requests to the host
on the vCPU that sends them. A directory nothing watches costs none: init
replays only what its census of the guest's inotify watches names.

A container on a shared volume making 1,000 files took 5.70-6.48 s with
another container watching the volume, against 5.80-5.86 s alone: the
server notes each change and sends the watching container a batch every
20 ms. The watcher saw 983 of the 1,000: those made in their new
directory before it had watched the directory, as inotify's watchers on
Linux miss them, and find them as they read it.

runwhp.exe is 24.97 MB, 0.19 MB more than in iteration 27, and
runwhp-init 3.69 MB, 78 KB more.

Spikes, before any commit, settled the design: replaying each kind of
change raises the event a native one does, through read-only and
delegated binds too, on runwhp's kernel and on WSL's, the content fresh
at once; `ReadDirectoryChangesExW`'s extended records come on NTFS and
not on ReFS; `/proc/*/fdinfo` names each watch's inode; and a write's
change time against when the guest's own last write to the file returned
tells the guest's changes from the host's. See [findings](findings.md).

The end-to-end suite turned up what the spikes had not, now fixed: ReFS
records no removal of a directory a handle was open on as it went, which
the watcher's own stats, and hostfs's lookups, opened on a large ReFS
volume, whose 128-bit file ids give no stat by name; a name a process in
the container looked for as the host renamed it, remembered as missing,
stopped the rename's replay; a replayed truncate cleared setuid bits
through a ghost; a shared volume's server showed a directory removed
since with no links, which the guest took for its removal; and the case
and rename records ReFS and NTFS give. The store's records of containers,
networks and volumes, renamed into place just after they are written, or
aside to be removed, now wait out what briefly holds their files, an
antivirus scanner say, which the suite's new tests, making thousands of
files, kept busy: they failed with "Access is denied" in 22 tests of the
first matrix run.

The new tests cover:

- **Replay mode:** the replayer's claim, first only and anew after INIT;
  intents and their encoding, with inode numbers; a missing name
  uncached for the replayer; opens without the page cache; ghosts'
  attributes uncached; notes over a stream, and an unknown kind ending
  it. In hostfs: a file made, a directory, a ghost of one gone again, a
  removal, a rename looked up and not, a known file's old name, a write's
  truncate answered as the file is, a read-only share, a tree the host
  removed walked through as the guest knew it, and a file looked up again
  by name, and one made anew under it.
- **The watcher:** decoding both kinds of records, a record cut short;
  renames, moves, a modify merged, a modify after a rename, ReFS's and
  NTFS's renames of case alone, a removal no record told of; host changes
  seen with their inode numbers, the guest's own not, a host write after
  the guest's seen, a file share, a watch ending, and a directory removed
  while held open, on NTFS and ReFS.
- **Init:** fdinfo parsing, the kernel's device encoding, which changes
  it wants, and each change's syscalls and the events they raise.
- **volfs:** notes to the sessions that replay and not to the one that
  changed, and replays of a create, a removed tree, a rename and a write
  to a file moved since, shown the nodes the guest knew.
- **End to end:** an inotify watcher built for the guest; host changes
  of every kind, an editor's save, a rename of case alone, a removed tree
  and 1,000 files at once, each seen and read at once; the container's
  own changes seen once; read-only, single-file and delegated binds, and
  `RUNWHP_WATCH=0`; Node's `fs.watch`; and one container's changes to a
  shared volume seen by another.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's
kernel, and on the WSL kernel with its vsock modules, nerdctl's tests
included, with the stores on ReFS (`E:`) but for nerdctl's, on NTFS: two
runs of the matrix, after the fixes above, taking 172 s and 183 s, 177 s
and 163 s, 250 s and 251 s, and 228 s and 217 s, and nerdctl's tests
17-18 s each time. init's TestUntarAsGoArchive fails, as it does built
from iteration 27: a directory's time in the archive it extracts comes
out 0.2 ms off.

## Iteration 29 results

Measured on the test machine with runwhp's kernel, from Git Bash, the
store on NTFS (`C:`). "Iteration 28" is that iteration's build, run in
turn with this one; "no leases" is this one's with
`RUNWHP_VOLUME_CACHE_MS=0`, the fewer hand-offs alone.

Where a GETATTR's time went, from the container's queue to its vCPU let
go, at p50, as both runwhps' traces of `lat`'s requests showed it, before
and after:

| Hop | Iteration 28 | Iteration 29 |
| --- | --- | --- |
| the request taken and written to the pipe | 27.5 µs | 9.6 µs |
| to the server's process | 19.8 µs | 6.5 µs |
| into the server's guest | 15.1 µs | 6.9 µs |
| the server's guest: woken, served, answered | 160.7 µs | 73.9 µs |
| back from its guest | 19.4 µs | 19.3 µs |
| onto the pipe | 8.7 µs | 7.3 µs |
| to the container's process | 19.6 µs | 6.4 µs |
| the reply into the guest's ring | 17.4 µs | 18.5 µs |
| the vCPU woken | 15.4 µs | 19.5 µs |
| from the queue to the vCPU let go | 325 µs | 176 µs |

System calls on a shared volume, timed in the container by `lat`, two
runs each:

| Measurement | Iteration 28 | No leases | Iteration 29 |
| --- | --- | --- | --- |
| `pwrite` of 820 bytes | 515-518 µs | 301-373 µs | 299 µs |
| `pwrite` of 128 KiB | 886-895 µs | 926-1033 µs | 797-907 µs |
| `pread` of 4 KiB, cached | 440-441 µs | 204-219 µs | 1.7-1.8 µs |
| `fstat` | 429-439 µs | 206-207 µs | 0.4-0.6 µs |
| `open` and `close`, two path elements | 3.24-3.43 ms | 1.67-1.69 ms | 0.61-0.62 ms |
| `creat` and `close` | 3.91-4.02 ms | 2.07-2.20 ms | 1.42-1.44 ms |
| `unlink` | 2.66-2.68 ms | 1.35-1.38 ms | 0.76 ms |
| `mkdir` | 2.63-2.74 ms | 1.40-1.44 ms | 0.69-0.72 ms |
| `stat` of a name missing | 1.66-1.68 ms | 0.80-0.82 ms | 0.20-0.21 ms |
| `flock`, taken and given up | 0.82-0.89 ms | 0.46-0.50 ms | 0.47-0.51 ms |

A tree of 10,000 files, from `golang:1.26`, as iteration 24 measured it:

| Measurement | Iteration 28 | No leases | Iteration 29 |
| --- | --- | --- | --- |
| `tar -x` | 70.2 s | 36.3 s | 26.9-27.0 s |
| `find`, cold and warm | 1.21 s, 1.14 s | 0.67 s, 0.49 s | 0.19-0.22 s, 0.14 s |
| `ls -lR` | 59.5 s | 31.1 s | 2.27-2.38 s |
| `rm -rf` | 18.5 s | 9.9 s | 5.8-5.9 s |

`ls -lR` asks the server to list each directory, four requests, which no
lease spares; the entries' names and attributes come with the listing,
and are cached. A container stat-ing 300 files a second time asked the
server nothing; the first time, 402 requests.

Throughput with `dd`, three runs each:

| Measurement | Iteration 28 | Iteration 29 |
| --- | --- | --- |
| 200 MB in 1 MiB writes, then `fsync` | 0.97-1.00 s | 1.07-1.12 s |
| 20 MB in 4 KiB writes, then `fsync` | 2.19-2.33 s | 1.30-1.34 s |
| reading 200 MB, the page cache dropped | 0.96-0.98 s | 0.64-0.67 s |

Containers at once, three runs each:

| Measurement | Iteration 28 | Iteration 29 |
| --- | --- | --- |
| four making 1,000 files each in a directory of their own | 12.3-12.6 s | 5.8-6.1 s |
| two SQLite writers, 500 rows each in transactions of 10 | 3.43-3.57 s | 2.22-2.32 s, every row kept |
| one listing and reading a directory while another makes, renames and removes files in it, 2,000 times each | 23.7 s, no leases | 14.2-14.4 s |

In the last, the server recalled what the lister cached 131 times; each
recall was made, none ran out, and the changes waited for them 3.5 ms at
p50 and 10 ms at p99. Two containers unpacking 10,000 files each into
directories of their own took 36.6-37.0 s, against 26.1-26.3 s for one
alone, the server's two vCPUs and one journal busy with both: none of
their changes recalled anything.

A run costs what it did: `run --rm -m 512m alpine:3.20 true` took
182-201 ms against 183-197, and with a shared volume whose server is up
202-220 ms against 203-227, ten runs each. Bind mounts, served on the
vCPU as before, cost what they did: a small `pwrite` 75-129 µs against
63-119, `open` and `close` 208-326 µs against 197-348, and 200 MB in 1
MiB writes 430-489 ms against 449-469, three runs each. A server whose
container does nothing used 0.1-0.45 s of CPU in 30 s, iteration 28's
0.03-0.19 s, and this one's not spinning 0.25-0.61: what its guest does
when idle varies more than the spinning costs.

runwhp.exe is 25.06 MB, 0.09 MB more than in iteration 28, and
runwhp-init 3.80 MB, 0.11 MB more.

Spikes, before the commits, settled the design. The trace put the time in
the hand-offs above. A server guest polling with `idle=poll` took its part
from 120 µs to 56, and a thread at SCHED_IDLE spinning a while after each
request on each vCPU as much, without a core busy all the time; spinning
in the thread reading did not help, holding off the kernel's worker with
the request. A container's kernel took each recall on 6.18 and on WSL's
6.6, a name's through ESTALE and the lookup again it brings, a file's
pages through an mtime a nanosecond off, without a lock a waiting
request held, but for a directory's, shared; an open dropping pages
waited, on 6.6, behind a write in flight, and raised inotify events, so
is not used. See [findings](findings.md).

Not done: the server's process still passes bytes between the pipe and
its guest on goroutines of its own, and the container's vCPU is woken by
the thread that read its reply, about 20 and 30 µs of each request,
which a vCPU writing to or reading the pipe itself would spare, at the
risk of a vCPU waiting on a pipe a slow peer fills.

The new tests cover:

- **Pipes:** winpipe's order both ways at once in 1 MiB pieces, a close
  waking a read, the end of a pipe, deadlines, go-winio's client on its
  listener, a pipe nobody serves, and a pipe served twice.
- **FUSE:** breakers' claims, any number and anew after INIT, and their
  requests marked; leases in replies, a name's and attributes' each their
  own; a file system saying which opens keep pages, a breaker's never;
  recalls reaching a forwarder that takes them, acknowledgements reaching
  the server unanswered, and a forwarder that takes none failing on one.
- **Leases,** in volfs, as root in a guest: none before a breaker claims;
  a name recalled before its removal returns, its old file ESTALE to the
  breaker until it looks the name up again; a file's content recalled
  with a nudged mtime, and its pages from a guest that only opened it; a
  recall never made holding a change up no longer than the lease, and a
  guest whose recalls run out three times leased nothing; containers in
  directories of their own recalling nothing; a grant raced by a change
  not granted; what was forgotten not recalled; a directory's names
  recalling nothing of it, its chmod recalling it.
- **End to end:** a container caching a shared volume seeing another's
  every change at once, 120 rounds of writes read and mapped, files made
  again, editors' saves, chmods, directories made again and renamed under
  its working directory; two SQLite writers in two containers keeping
  every row, three rounds; and a second look at 300 files asking the
  server nothing.

The end-to-end suite turned up what the spikes had not, now fixed: the
writer that gathers frames could leave one queued as it let go, which
then waited for the next send, a request or reply with it, and a
container waited out a test's 15 s; containers made at once on a volume
not yet shared, as Docker Compose makes a service's replicas, could leave
one with the disk the server needed, and the others were refused, about
one run in three of TestDockerCompose; and TestSharedVolumeCreated read a
file between its making and its writing.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's
kernel, and on the WSL kernel with its vsock modules, nerdctl's tests
included, with the stores on ReFS (`E:`) but for nerdctl's, on NTFS: two
runs of the matrix after the fixes above, taking 189 s and 179 s, 169 s
and 168 s, 259 s and 266 s, and 227 s and 232 s, and nerdctl's tests
14-19 s each time. Among the runs before, TestAttachSlow and TestDockerRun
each lost some of an attached container's output once with 16 vCPUs, as
in iteration 27, and TestBindWatchOwnWrites and TestRemovedWhenKilled
each failed once with one, neither again in six runs alone.

## Iteration 30 results

Measured on the test machine with runwhp's kernel, from Git Bash, the store
on ReFS (`E:`). "Iteration 29" is that iteration's build, run in turn with
this one, 11 runs each unless said; medians.

| Measurement | Iteration 29 | Iteration 30 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 187 ms | 181 ms |
| `run --rm` of an image with one `VOLUME` | 180 ms | 181 ms |
| `run -d` of `alpine:3.20` | 189 ms | 190 ms |
| `run -d` of an image with one `VOLUME` | 188 ms | 211 ms, its volume made |
| 64 MiB through an attached `run`, 40 runs each, which fall in two groups | 23 at 433-677 ms, 17 at 881-980 ms | 28 at 439-491 ms, 12 at 891-974 ms |
| a background container's runwhp, private memory | 141.0 MB | 136.7 MB, its window made |

A new anonymous volume takes 412 KiB on ReFS. runwhp.exe is 25.13 MB, 0.07
MB more than in iteration 29, and runwhp-init 3.81 MB, 0.01 MB more.

Output of a container that had ended, at 60 KiB/s:

| Measurement | Iteration 29 | Iteration 30 |
| --- | --- | --- |
| `start -a` of 2 MiB | 209,100 bytes | all of it |
| `exec` writing 1 MiB | 774,196 bytes | all of it |

Docker Compose, changing a service with a published port and bringing it up
again, failed with iteration 29's build, "Only one usage of each socket
address": it makes the new container while the old one runs. It now works,
with a named volume, an anonymous one and one of the image's carried over,
and the named one not shared for it. `postgres:16-alpine` and
`redis:7-alpine` with no `-v`, made again by runwhp's `compose up`, kept
their rows and keys, postgres with no recovery.

At the end of a session, as `TestEndSession` sends it, three containers on
one shared volume stopped in 1.1 s in all, one of which took a second to do
so and one of which had to be killed after its `--stop-timeout 1`. What
Windows itself gives, a probe measured through a sign-out, a restart and a
shutdown: see [findings](findings.md).

Of the check of runwhp itself with Windows, on 2026-12-03, only part counts:

| Part | Result |
| --- | --- |
| Sign-out, a container in the session | Not tested. Windows Defender had quarantined `runwhp.exe` five minutes before, and most likely ended the container's runwhp |
| Restart, a container in the session | Passed: exit code 0, and postgres needed no recovery |
| Restart, session 0 | Half tested: the daemon was told, but had no container to stop |
| The daemon at boot | Not running two minutes after it, with nothing logged; the cause is not known |

Not done: nerdctl's containers are not stopped as a session ends, and
`on-failure` containers that exit with 0 at a shutdown
stay stopped, as with Docker. Anonymous volumes of containers made before
this iteration are not carried over.

The new tests cover:

- **Output:** a client reading slowly after the container has ended, one
  that takes nothing, the container's lock let go meanwhile, and a new run
  joining the pipe the last one's clients still read; init's relays, moving,
  stalled and ended; and, end to end, readers needing 8 s more through
  `start -a`, `docker run` and `exec`.
- **Waiting containers:** each thing one can be without, started while it is
  another's and once it is free, stopped, deleted, connected to a network
  and copied from meanwhile; and Docker Compose making a service again.
- **Anonymous volumes:** an image's `VOLUME`s against what the user mounts,
  on them, above them and with `--rm`, and over the guest's device limit;
  filled from the image, kept and removed by each command that can; a
  volume mounted by its name left alone; both composes carrying them over,
  `up -V`, `down` and `down -v`; and BuildKit's builders and Testcontainers
  leaving none behind.
- **The end of a session:** what it records of a container running, waiting
  to start again, stopped by hand already or in another session; and, end
  to end, the messages Windows sends, cancelled and not, with the daemon
  starting afterwards what it should. The notice to the daemon in session 0
  cannot be sent by a test.

The end-to-end suite turned up two tests to fix: TestWait let its first
container end as the second booted, and the Dev Containers CLI, run twice at
once, renames one file in the temp directory the two share.

The whole suite passes with 1, the default and 16 vCPUs on runwhp's kernel,
and on the WSL kernel with its vsock modules, nerdctl's tests included, with
the stores on ReFS (`E:`) but for nerdctl's, on NTFS: two runs of the matrix,
taking 196 s and 185 s, 189 s and 191 s, 296 s and 266 s, and 241 s and
231 s, and nerdctl's tests 18-19 s each time. TestAttachSlow,
TestAttachVerySlow, TestDockerRun and TestExecSlow also passed 20 of 20
times each beside two guests spinning six vCPUs each.

## Iteration 31 results

Measured on the test machine from Git Bash, the store on ReFS (`E:`).
"Iteration 30" is that iteration's build with its kernel, `6.18.64-1`, run in
turn with this one, with a local build of `6.18.64-2`. Medians of 25 runs each
for `run`, and of 60 with five layers, in two sets.

| Measurement | Iteration 30 | Iteration 31 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 190.1 ms | 196.1 ms |
| the same, an image of 5 layers | 204.2 and 200.8 ms | 208.6 and 208.5 ms |
| the same, an image of 50 layers | 313.2 ms | 349.0 ms |
| 820-byte write to a bind mount, p50, 5 runs | 33-112 us | 18-20 us |
| 4 KiB uncached reads of a bind mount, 1, 4 and 8 readers | 7,100-9,600, 24,700-26,300 and 35,300-37,200/s | 39,300-40,600, 87,000-99,900 and 80,300-89,200/s |
| the same of the writable layer | 5,800-17,200, 19,300-25,400 and 33,700-35,500/s | 28,900-33,200, 84,100-95,300 and 83,100-89,600/s |
| 820-byte write to a shared volume, p50, 3 runs | 343-541 us | 298-459 us |
| ping between containers, mean, 3 runs | 0.84-1.03 ms | 0.72-0.85 ms |
| 200 MB to and from a container, 3 runs | 0.64-0.74 and 0.69-0.73 s | 0.46-0.70 and 0.51-0.68 s |
| device accesses in a run of 20,000 writes to a bind mount | 63,133 | 22,336 |
| a background container's runwhp, private memory, mean of 6 | 143,591 KiB | 145,831 KiB |

Two costs are over what was planned. Booting was to cost at most 5 ms more,
and up to 12 ms was accepted once the spikes had shown it. Private memory was
to grow by at most 2 MB, and grew by 2.3.

`internal/kernel/pin.go` names `6.18.64-2`, whose bzImage CI published is byte
for byte the local build measured and tested here. Its predecessor has no
driver for the new devices, and runwhp says so if given such a kernel.

The end-to-end suite turned up two bugs, neither of PCI's:

- **An exec or attach whose streams both started at once could hang.** The lock
  that stdout and stderr share in the Engine API server was made on first use,
  unguarded, so that two first writes could each make one. `docker exec` then
  never returned, though its process had ended. TestDockerInDocker hung on it
  for two hours.
- **A `--rm` container could stay.** As one is removed, whoever reads its state
  takes its lock for a moment, which the removal took for a running container.
  Of 360 polled with `runwhp state`, 7 stayed until something listed them, and
  none since. TestAttachVerySlow, which polls so, had failed in two matrix runs
  of three with a container that stayed for seconds, very likely this.

The new tests cover:

- **PCI:** the capabilities, every access width, feature negotiation, reset,
  vectors for queues and without one, masked and pending vectors, sizing of
  the registers, the bus as the guest scans it, and a fuzz test of
  configuration and register accesses.
- **Queues:** several at once on disks and file systems, and their resets.
- **End to end:** a 127-layer image loaded, run, built upon, committed and
  saved; one exit a bind mount request; and the error for a kernel without
  virtio over PCI.
- **The two bugs above.**

Earlier in the iteration, vectors moved between vCPUs some 930,000 times in
three minutes, under
console, network, disk and bind mount traffic with 2, 4 and 16 vCPUs, lost no
ping and hung nothing.

The whole suite passes with 1, the default and 16 vCPUs on that local build
of `6.18.64-2`, and on the WSL kernel with its vsock modules, nerdctl's tests
included: two runs of the matrix after the fixes above, taking 177 s and
178 s by default, 177 s and 178 s with one vCPU, 255 s and 280 s with 16,
and 230 s and 216 s on WSL's kernel, and nerdctl's tests 19-20 s each time.
On the pinned kernel, without `RUNWHP_KERNEL`, a third run passed too, in 178,
171, 271 and 229 s, once the tests' own stores no longer got the old kernel
from the user's: TestSystemPrune had expected to be the only one to name one.
Before the first two, with the old build and a stress script beside it,
TestBindSeesHostChanges failed once: a change took 3.5 s to show, where the
test allows 3. It was not seen again: with eight guests of 16 vCPUs at once,
192 changes showed after 1.03 s at the median and 1.04 s at worst, as with
iteration 30's build. BuildKit builds, Docker in
Docker and Dev Containers were checked by the suite alone, not by hand.

## Iteration 32 results

Measured on the test machine from Git Bash, the store on `C:` and the bind
mounts on ReFS (`E:`), in turn with iteration 31's build, a1c93fd. Medians of
25 runs of each, in two sets. They were taken before the fix to how a `--rm`
container ends, below, which changes nothing but that.

| Measurement | Iteration 31 | Iteration 32 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 151.5 and 150.7 ms | 148.8 and 149.7 ms |
| the same with 10 bind mounts | 158.2 and 158.3 ms | 154.4 and 157.3 ms |

By hand, with the build before that fix: in a container the Dev Containers CLI
made from a Dockerfile with features, `vscode` wrote to a git repository made
on Windows, committed, checked out, and ran `chmod`, `cp -p` and `touch -d`;
with iteration 31's build it could read files and run a script, write nothing,
and git refused the repository. php:8-apache's PHP could not
write to a bind mount, and could with `-l io.runwhp.bind-owner=www-data`. VS
Code's extension was not tried.

The whole suite passes with the default, 1 and 16 vCPUs, and on the WSL kernel
with its vsock modules, nerdctl's tests included: two runs of the matrix on the
final code, taking 190 and 180 s by default, 175 and 187 s with one vCPU, 287
and 324 s with 16, and 227 and 237 s on WSL's kernel, and nerdctl's tests
20-21 s each time. TestBuildxCompose's wait for the builder, below, came
between the two.

It took seven runs to get there. Five were of code that is not the final one,
or failed:

- **Run 1** failed TestDockerRun, which still expected `--cap-add` to be
  refused, in every configuration, and TestUserNetworkThroughput once: the
  network stall below.
- **Run 2** passed, before the fix to `--rm`.
- **Run 3** failed TestSavePrune, with 16 vCPUs: the test pruned before the
  save it meant to race had taken hold of the store. The test is fixed.
- **Run 4** failed TestReopenStdio, on WSL's kernel: a bug of runwhp's, below.
- **Run 5** failed TestBuildxCompose, with 16 vCPUs: a limit, below.

What they turned up:

- **A `--rm` container could leave its anonymous volumes behind**, and say "no
  such container" on stderr, as a runwhp listing the containers removed it
  between its own giving its lock up and removing it. The bug is older than
  this iteration. A test that forces the order fails without the fix.
- **The first `docker compose build` fails if the builder takes over 20 s to
  start.** Holding its image back for 25 s in a registry did it each time, with
  the same message; the same command then worked. Not fixed: see [Known
  gaps](gaps.md).
- **A transfer between two containers stalled for 59.7 s, once, unexplained.**
  2,818 more like it, 1,018 of them one at a time, did not, nor did the 24
  of the six matrix runs after it. See [Known gaps](gaps.md).
- **`matrix.sh` exited 0 whatever the tests did**, as its last command was the
  summary. An exit code of an earlier iteration's run says nothing; its JSON
  results do. It now exits 1 if a suite fails.

The new tests cover the choice of owner from labels and metadata, the owner of
files in and out of delegated mounts, after a stop, a start and `cp`, git in a
repository made on Windows, a watcher's created file, capabilities and groups
through `run`, the Engine API and compose, and the Dev Containers CLI's
workspaces with and without buildx.

## Iteration 33 results

Measured on the test machine from Git Bash, the store on `C:`, in turn with
iteration 32's build, cea5af9, whose containers ran beside this one's. Medians
of 120 runs of each, in two sets. At most 2 ms more for `run`, and 1 ms for
`exec`, was accepted beforehand. Two sets of 25 runs, taken first, gave 2.6 and
1.5 ms more for `run`, the first of them over.

| Measurement | Iteration 32 | Iteration 33 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 148.9 and 150.7 ms | 150.7 and 151.3 ms |
| `exec true` | 21.1 and 20.6 ms | 21.0 and 20.7 ms |

`--ulimit nofile=2000` takes 2 ms more for an `exec` and 3.5 ms more for a
`run`, medians of 60.

**What broke with Docker's capabilities.** Before any of it was committed, the
matrix ran on a build with the capabilities and masked paths. Six tests failed,
the same six in each of the four configurations, each using or checking a
capability on purpose: TestClockResync, TestCapAdd, TestCPUHotplug, TestCPUExit,
TestDockerRun and TestMemoryAboveHole. Docker in Docker, BuildKit, Dev Containers,
Testcontainers, docker-py, Docker Compose and nerdctl passed.

By hand:

- nginx, postgres 17 and redis 7 with `cap_drop: [ALL]`, the capabilities
  each needs, `read_only`, `no-new-privileges`, a pids limit and ulimits, through
  `runwhp compose`; so too nginx-unprivileged, after the fix below.
- A container made by iteration 32's build kept its capabilities and its
  writable `/proc/sys` when this one started it, and that build started it
  again after. `update --cpus` of one that iteration 32's runwhp ran was
  refused, saying so; `update --restart` worked.

The whole suite passes with the default, 1 and 16 vCPUs, and on the WSL kernel
with its vsock modules, nerdctl's tests included: two runs of the matrix in a
row on the final code, taking 198 and 195 s by default, 201 and 198 s with one
vCPU, 295 and 294 s with 16, and 254 and 286 s on WSL's kernel, and nerdctl's
tests 19-23 s each time. The run before them failed TestCPUQuota with 1 and 16
vCPUs: the test passed `--cpu-quota` beside the `--cpus` the matrix gives every
run, which is refused.

What turned up:

- **A user other than root could not open its standard streams by name**,
  `/dev/stderr` say, as their pipes were root's. nginx-unprivileged, whose
  error.log is one, never started. The bug is older than this iteration;
  Docker's runc gives the pipes to the user. Fixed, for execs too.
- **A `--rm` container whose runwhp died left its anonymous volumes behind**,
  as was known. They now go with it. The test fails without the fix.
- **The first `docker compose build` with a slow builder** works now: an
  image held back for 25 s, and for 90 s, built on the first try with Compose
  and with buildx; without the fix both fail after 20 s.
- **The kernel's hard limit of 4096 open files** was as far as root could go,
  without CAP_SYS_RESOURCE. It is Docker's 1,048,576 now.

The new tests cover the capabilities of a process, an exec, a healthcheck and a
`RUN` step for Docker's combinations of adds and drops; what a container's root
cannot reach; setuid programs; ports below 1024 and pings without root; the
read-only root, `cp` and commit; `/dev/shm`, sysctls and ulimits; the CPU quota,
the pids limit and `update` on running, paused, stopped and created containers;
opening the standard streams; a slow builder; and a hardened service through
`runwhp compose` and Docker Compose. They do not cover update through an older
runwhp, checked by hand.

## Iteration 34 results

A container is now held to Docker's seccomp profile and device cgroup, as it
was to Docker's capabilities and masked paths in iteration 33. What a
container's root could still do that Docker's cannot, `unshare`, `keyctl`,
`bpf`, or reading its VM's disks through a node of its own, it can no longer
do; `--security-opt seccomp=`, `--device-cgroup-rule` and `--privileged` give
it back, as with Docker.

- **A fork child of init's own** starts every container process: Go's
  `ForkExec` has no hook between the process taking its user and exec'ing,
  where runc installs the filter. The child sets the rlimits too, so the
  `--ulimit` helper and its 2-3.5 ms are gone.
- **A seccomp compiler** in pure Go, `internal/seccomp`, turns the profile
  `moby/profiles` resolves into classic BPF by libseccomp's and runc's rules:
  x86_64, x32 and i386, runc's ENOSYS stub, the split of several conditions
  on one argument, every action but NOTIFY. Checked against the filters
  Docker 29.10.1 installed for five profiles, over every syscall number on
  each architecture and argument samples.
- **The device cgroup** is an eBPF program on the container's cgroup, made
  from Docker's list and `--device-cgroup-rule`, beside which Docker in
  Docker's runc attaches its own.
- **Options:** `--security-opt seccomp=FILE|JSON|builtin|unconfined` by
  `run`, the API (the docker CLI sends a file's JSON), runwhp compose and
  Docker Compose (a file in the project's directory); `--device-cgroup-rule`
  by `run`, `create`, compose's `device_cgroup_rules` and the API; `/info`'s
  security options name seccomp and cgroupns, as Docker's do.
- **The shim** follows a Linux spec, as ctr writes one, as runc would: its
  profile, devices, no_new_privs, rlimits, sysctls, masked and read-only
  paths, pids limit and fractional CPU quota. nerdctl on Windows, it turned
  out, sends none of these: its containers get Docker's defaults.

Commits on `dev`: the fork child; the compiler; seccomp and devices, together,
as they share most of the files they change; the shim; the e2e tests; and the
TestDevices fix below.

**Spikes.** S1 recorded Docker's filters, device list and Compose's handling of
a profile's file (see findings). S2's fork child was sound: `exec` 21.0 ms
against iteration 33's 21.2 and 20.5, `run` within 0.6 ms, `run --ulimit`
3-4 ms faster. S3, the matrix with both filters on, broke none of Docker in
Docker, BuildKit, Dev Containers, Testcontainers, docker-py or either compose:
only TestKernelFeatures's `unshare` of a user namespace, refused as under
Docker, and a BPF load that the verifier gave up on now and then (below). S4
found nerdctl's spec empty of Linux options.

**Benchmarks**, medians of 40-100 runs against iteration 33's build:

| | Iteration 33 | Iteration 34 |
| --- | --- | --- |
| `exec true` | 20.5-20.9 ms | 21.1-21.6 ms |
| `run --rm -m 512m alpine:3.20 true` | 148.9-152.6 ms | 152.7-157.7 ms |
| the same, `--privileged` | 152.1-153.1 ms | 152.7-154.6 ms |
| the same, `--ulimit nofile=2000` | 152.0-153.1 ms | 153.1-153.7 ms |

`--ulimit` now costs a run nothing, where it cost iteration 33's 2-3 ms.
`exec` is within its 1 ms budget; `run` is about 3 ms slower, over its 2 ms
budget, which was accepted for now: about 1.5 ms with neither filter, which the larger init (180 KB more
initramfs) accounts for, and about 1.5 ms for the device program. Init makes the
profile (0.6-3 ms) and loads the program (1-6 ms) beside its other boot work,
and waits under a microsecond for them; done in line, before, they cost 4-6 ms.
The seccomp filter itself costs a run nothing measurable.

By hand:

- A container made by iteration 33's build got the profile and the device
  cgroup when this one started it after a stop; one made by iteration 32's got
  neither. One created by iteration 33's, its VM up, kept its VM's spec until
  it stopped.
- nerdctl's specs for `run` with each of `--privileged`, `--security-opt`,
  `--ulimit`, `--sysctl`, `--pids-limit`, `--cap-*`, `--device-cgroup-rule`,
  `--read-only` and `-u`, captured from the shim.

The whole suite passes with the default, 1 and 16 vCPUs, and on the WSL kernel
with its vsock modules, nerdctl's tests included: two runs of the matrix in a
row on the final code, taking 199 and 203 s by default, 200 and 187 s with one vCPU, 294 and 319 s with 16, and 241 and 253 s on WSL's kernel, and nerdctl's tests 13-21 s each time. Among the runs before: TestDevices
assumed runwhp's kernel's disk number and TUN, which WSL's kernel numbers and
loads otherwise (fixed); TestBuildx's parallel builds hit "Access is denied" on
buildx's own activity file; TestComposeCommands found a service stopped before
its `kill`, once, and not in 12 runs alone, 8 of them under load; and
TestBindWatchOwnWrites, as in iteration 29, failed twice with 16 vCPUs, once a
watch on a new directory too late for the move into it, once an event twice; in
12 runs alone it failed neither with this build nor with iteration 33's.

What turned up:

- **The BPF verifier gives up with EAGAIN when a signal is pending,** which
  Go's preemption makes happen: a container's start failed now and then. Init
  tries the load again, as cilium's library does.
- **The verifier refuses an unreachable instruction**: the default after
  Docker's leading deny-all rule. The program ends at a rule that matches all.
- **A profile with only a default action** crashed the compiler. Fixed, found
  by the hand-written tests.
- **nerdctl on Windows passes over every Linux option**, `--privileged`
  among them: a nerdctl container cannot be run unconfined.
- **Docker's libseccomp is older than its profile**: Docker refuses
  `uretprobe`, `statmount`, `mseal` and the other newest syscalls that its
  profile allows; runwhp allows them.
- **Pre-existing, seen on the way:** in a privileged `exec`, `/proc/self`
  names a pid the container's `/proc` lacks, as in iteration 33's build; and
  TestUntarAsGoArchive, init's unit test, fails now and then when privileged.

The new tests cover Docker's profile for root, another user and
no-new-privileges, widened by `--cap-add SYS_ADMIN`, and none when unconfined or
privileged; a profile by file through `run`, the docker CLI, runwhp compose and
Docker Compose; an exec, a privileged one, a healthcheck and a `RUN` step; an
i386 program's syscalls; the devices Docker opens, a disk's node, FUSE and kmsg
refused but by `--device-cgroup-rule` or `--privileged`; nerdctl's containers;
and, in unit tests, each comparison, action and rule split, the fork child's
every attribute, and the device program in WSL's Docker. They do not cover a
container made by an older runwhp, checked by hand.

## Iteration 35 results

A run starts and ends sooner. Iteration 34's 3 ms over iteration 33 is won
back many times over: the boot trace, the first commit, showed where the
time went (see findings), and each step below took a share of it.

- **The guest is made ready early.** From the start of `run`, and in a
  detached runwhp as it boots a container, goroutines load the kernel,
  create the partition, reserve RAM, create the vCPUs, place the kernel and
  archive init and its modules, while the store resolves, records and locks
  the container; the spec follows as a second archive. No vCPU runs before
  the container is recorded and locked, as before.
- **No decompressor.** runwhp unpacks its own kernel's LZ4 payload once, into
  a `vmlinux` beside the bzImage in the store, and boots it at its 64-bit
  entry: the guest's clock starts 12 ms after its first vCPU rather than 24.
  Another kernel still boots as a bzImage.
- **A boot profile** names the 2 MiB chunks boots touch before their process
  starts, and a goroutine maps them ahead of the guest. A chunk joins once
  two boots in a row touched it, and leaves once a boot left it all zeros.
- **Devices probe at once,** with `driver_async_probe`: every driver of
  runwhp's kernel, and virtio's of another. Init names the network
  interfaces `eth0`, `eth1` and so on itself, in their order, which the
  probes no longer keep.
- **A run ends as soon as init is done.** Init freezes the storage before it
  reports the exit, marked final, and the host stops the VM as it reads
  that; the partition is deleted before the guest's RAM is freed, beside
  it, and both beside the writable layer's close and the container's
  removal. A removed `--rm` container's files go to the store's `tmp`,
  which the next run empties as it boots.
- **Kernel `6.18.64-3`:** no virtual terminal or VGA console, 7 ms of every
  boot, and page structures set up after boot, 10 ms at the default memory.

Side items: an exec through the shim now has its process's capabilities and
no_new_privs, as runc gives them; TestBindWatchOwnWrites's flake was the
watcher reporting a directory the guest had removed itself (fixed, with the
test waiting for its watch); and TestUntarAsGoArchive compared a root's
mtime it should not have.

Commits on `dev`: the trace; async probe; ending at init's exit; trash; the
early guest, profile and vmlinux; the release order, in two; the watcher;
the shim's exec; the archive test; the two archives; the kernel's
configuration; the e2e tests' memory and trash; interface names; the
profile's candidates; another kernel's probes; `start` and `delete` racing a
container's runwhp; TestRestartLeak, in two; and the pin.

**Benchmarks**, medians of 100 runs in two sets against iteration 34's build,
each with its own kernel:

| | Iteration 34 | Iteration 35 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 153.1-153.6 ms | 105.1-105.4 ms |
| the same, default memory | 217.4-217.7 ms | 140.7-141.1 ms |
| the same, 50 layers, 512 MiB | 312.5-314.3 ms | 206.7-207.3 ms |
| the same, 5 layers, 512 MiB | 165.3-166.5 ms | 111.7-112.3 ms |
| a kept container, `run` | 172.4-174.4 ms | 126.7-127.9 ms |
| `run -d`, until it returns | 172.7-173.2 ms | 143.9-144.7 ms |
| `start` of a stopped container | 53.4-53.9 ms | 43.2-43.5 ms |
| `exec true` | 24.0-24.1 ms | 24.0-24.1 ms |

Against iteration 33's build, the first row was 151.8 ms, iteration 34's 155.4
and this one's 107.2, in 100 runs of each. The targets agreed at the
checkpoint, 115, 165 and 230 ms for the first three rows, are met by 10-24 ms.
With the trace, at 512 MiB, runwhp's `main` comes 17 ms after the process's
start, the first vCPU runs 20 ms later, the kernel takes 34 ms (62 at the
default memory) and init 11, and the report comes 8.5 ms after the process
exits.

By hand:

- A container made by iteration 34's build, started by this one, kept its
  files.
- A `--rm` run leaves its container's directory in `tmp`, and the next run
  removes it; `list` and the other commands that do not sweep leave it.
- The booted kernel's `/proc/config.gz` is `kernel/full.config`.

The whole suite passes with the default, 1 and 16 vCPUs, and on the WSL kernel
with its vsock modules, nerdctl's tests included: two runs of the matrix in a
row on the final code, taking 203 and 204 s by default, 181 and 184 s with
one vCPU, 344 and 346 s with 16, and 246 and 259 s on WSL's kernel, and
nerdctl's tests 22-23 s each time. The runs before found:

- **WSL's kernel panicked** now and then with every driver probed at once:
  a third of its suite failed in one run. Another kernel now probes only
  virtio's drivers so.
- **`eth0` and `eth1` swapped** with async probe, in three of ten runs on two
  networks; init renames them.
- **The boot profile only grew,** to 256 MiB committed with 16 vCPUs; it now
  keeps what boots write.
- **`start` refused a container another `start` was booting,** and `delete
  -f` failed when the container's runwhp exited as it asked; both handle it
  now, as Docker does.
- **Tests:** TestMemoryCommittedLazily counted memory exits a prefaulted boot
  does not take, and allows 16 MiB more for the kernel's 4; TestLoadArchives
  found the trash in `tmp`; TestRestartLeak sampled the commit at a guest's
  peak, then missed the moment between guests under load, and now takes the
  least over 1.5 s with 200 ms between boots.
- **Not runwhp's:** TestBuildx's parallel builds hit "Access is denied" on
  buildx's activity file, as in iteration 34; and ghcr.io refused tokens and
  stalled the Dev Containers features for a quarter of an hour, failing
  TestDockerImages's kernel pull. TestNetworkInternet timed out on DNS twice
  with 16 vCPUs, as iteration 34's build does under that load.

The new tests cover the vmlinux's parsing and LZ4, the loader with parts, the
profile's learning, prefaulting and the scan for unwritten chunks, the
command line for either kernel, the shim's exec capabilities, and the
watcher's own removals. End to end, the profile is exercised only as the
matrix's stores, fresh for each test, start without one.

## Iteration 36 results

A container's network is two to three times faster than iteration 35's to
and from the host, and about 1.6 times between two containers, and a
connection to the host no longer stalls under load. `RUNWHP_TRACE=net`,
the first commit, showed where a transfer's time went (see findings).

- **Host sockets with 4 MiB buffers**, each way, for a guest's connections
  and published ports: Windows's defaults held a transfer through the
  loopback to 0.3-0.9 GB/s, run to run. Their copy moves 256 KiB at a
  time, where `io.CopyBuffer` had let the sockets copy 32 KiB, and a guest
  connection's receive window grows to 16 MiB, from gVisor's 1 MiB.
- **One copy out of the guest.** The device hands the stack a frame's parts
  in the guest's buffers, which the stack copies once, into its own buffer,
  on the vCPU, where the frame was copied into a slice, queued, and copied
  again. On a user-defined network the router does the same for frames to
  the gateway.
- **A lock for each of the network device's queues,** so that frames for
  the guest no longer wait while its transmissions are served.
- **Links between containers over winpipe,** as shared volumes' are: reads
  and writes wait on the thread that made them, not on go-winio's
  completion goroutine.
- **Pooled frames:** frames of 32 KiB or more, between containers and from
  the stack to the guest, come from a pool of 64 KiB buffers and go back to
  it once written or copied, where each was a fresh slice for the
  collector.
- **TIME-WAIT of 200 ms.** Under 8 guests' load, 2 or 3 downloads in some
  1,100 from the host took 11-69 s: the guest reused the port of an earlier
  connection that the stack had closed first and kept in gVisor's 60 s
  TIME-WAIT, in which gVisor answers no SYN without a listener. The guest's
  frames reach the stack in order, so a moment is enough; with a second,
  none stalled, at 6 vCPUs a guest or 16. A second proved too long in the
  e2e matrix: the guest's SYN, sent again a second on, now and then came as
  the TIME-WAIT ended, and gVisor reset it, so 200 ms it is.
- **`io.runwhp.privileged`:** nerdctl sends the shim none of its Linux
  options, so `--annotation io.runwhp.privileged=true` does what `run
  --privileged` does.

Two items of the plan were dropped on their spikes: multi-queue, as a
guest's network went no faster with more vCPUs, interfaces or streams, and
a kernel of iteration 36's own, as the guest was not what held it back. A
goroutine draining the transmit queue, which had paid in the spike, made
transfers slower once frames were copied out once.

Commits on `dev`: the trace; the host sockets; the copy out of the guest
with the queues' locks; winpipe; the pools, between containers and to the
guest; the annotation; the parallel streams' e2e tests; and TIME-WAIT.

The e2e matrix took six runs to pass twice in a row, and found, beside two
tests of this iteration's that raced, two old faults of the store, both
fixed: `wait` took another process looking at a container whose runwhp
had died for that runwhp, and said it had not said how the container
ended; and `delete` failed with "Access is denied" when something, a
scanner say, opened a container's files once they were moved aside,
though the container was gone. They now wait such a moment out, and
leave what cannot be deleted yet in the store's trash. One run's runwhp
never ended, in Windows, and one test's connection now and then goes
unanswered (see gaps).

**Reliability.** Beside the TIME-WAIT stall, 2,000 transfers of 200 MB
between two containers, one at a time, took at most 0.94 s, 27 of them over
0.5 s, with no retransmission; the slow ones kept a small window (see
gaps). Beside 6 guests of 6 vCPUs under load, 2.5 vCPUs a logical
processor, they take about a second, and at worst 7-8 s, as with iteration
35's build; its loaded guests stalled 5 times in 5 minutes on the host,
this build's not once. DNS lookups, inside and out, stayed under 1 s
throughout. Iteration 32's 59.7 s stall between containers did not recur.

**Benchmarks**, medians of two sets of 100 against iteration 35's build:

| | Iteration 35 | Iteration 36 |
| --- | --- | --- |
| 200 MB out of a container, to the host | 234.8-236.6 ms | 120.6-124.1 ms |
| 200 MB into a container, from the host | 331.6-503.1 ms | 166.9-170.0 ms |
| 4 streams of 200 MB out | 695.3-775.1 ms | 475.7-480.9 ms |
| 4 streams of 200 MB in | 962.1-1032.1 ms | 643.9-739.0 ms |
| 200 MB to another container | 231.7-232.2 ms | 153.2-157.0 ms |
| 200 MB from another container | 268.2-278.9 ms | 143.7-144.4 ms |
| 4 streams to another container | 963.4-965.8 ms | 652.7-667.8 ms |
| 4 streams from another container | 971.6-973.3 ms | 683.4-684.9 ms |
| a 100-byte round trip to the host | 296.7-319.6 us | 309.4-325.5 us |
| the same, to another container | 418.6-420.3 us | 370.2-374.5 us |
| ping another container | 0.86-0.93 ms | 0.85-0.90 ms |
| a DNS lookup | 0.71-0.72 ms | 0.70 ms |
| `run --rm -m 512m alpine:3.20 true` | 101.2-102.1 ms | 101.5-103.0 ms |
| `exec true` | 19.9-20.4 ms | 20.2-20.6 ms |

Against the targets set at the start: out of a container took 0.51-0.52 of
iteration 35's time, short of half; into it 0.33-0.51, its baseline's own
spread; between containers 0.52-0.68, which the checkpoint had let go;
and 4 streams at once move what one does, short of 1.5 times, the
per-guest ceiling above. A run took 0.3-0.9 ms more, within its 1 ms. A
round trip to the host took 6-13 us more, in medians whose runs vary by
20 us, `exec` 0.2-0.3 ms more with the same tenth percentile, and the
rest no more.

## Iteration 37 results

Making files in a bind mount is a quarter to a third quicker than with
iteration 36's build, and removing them up to a quarter, short of the
half set for NTFS. `RUNWHP_TRACE=fs`, the first commit, showed where a
file's 1.97 ms went (see findings): about 0.55 ms in the guest and the
trip to the host, and the rest in Windows calls.

- **A new file's metadata written as it closes.** GNU tar sets a file's
  times, owner and mode on the open file before closing it. For a file the
  container made and holds open alone, runwhp keeps them and answers at
  once, and writes them as the file is closed, in one extended-attribute
  call and one basic-information call, through the handle; the file is
  made without WSL attributes, as they are written then. A stat sees them
  meanwhile, and another open, a change or `fsync` writes them first. With
  `HANDLE_KILLPRIV_V2` the kernel no longer asks for a file's attributes
  before each `chown`, and a GETATTR of a file the container made and holds
  open goes through its handle.
- **Released files closed in the background,** by four closers, after the
  reply, as a close takes about 0.1 ms on NTFS. A directory waits for the
  closes in flight before it moves, as Windows refuses to move one with a
  file under it open.
- **Directories known while watched.** In a directory the container made,
  runwhp knows every name it put there, so a lookup of a missing name, which
  the kernel makes before each create, is answered without Windows; and a
  directory's attributes, which the kernel asks for after each change in
  it, are kept for a second, their times moved on with the container's own
  changes. Another program's change in the directory, lost records, a
  directory moved and the watch's end drop them.

FLUSH answered with ENOSYS, so that the kernel stops sending one at each
close, saved nothing measurable and was left out. The time-boxed
transport spike was not made: a request's round trip to the host is
about 15 us, and the guest's whole share, 0.37 ms of a file's 1.4, would
not have reached the half had it gone.

Each change to the host's calls on NTFS moved part of its saving into the
next `NtCreateFile`, slowed by the work in flight beside it, scanning and
NTFS's own: lookups and directory GETATTRs answered without Windows saved
about 0.19 ms a file, and the create took 0.14 more. Of 14.2 s for 10,000
files in a traced run, 12.9 went in serving requests, nearly all of it in
Windows calls. A Dev Drive, Defender on as on C:, takes a quarter to a
third less.
`rm -rf` waits on each unlink's close, which cannot move, as Windows keeps
a deleted name until the handle that deleted it closes.

Commits on `dev`: the trace and its count of where requests are served;
metadata at close with `HANDLE_KILLPRIV_V2` and GETATTR through the
handle; background closes; one call for a new file's WSL attributes;
directories known while watched; and e2e tests of GNU tar's metadata and
of moving a directory just written.

The e2e matrix passed twice in a row, all four configurations with
nerdctl's tests. A first run had nerdctl's containerd start with TMP on
the Dev Drive, where it exits at once. In the unit tests,
`TestWatchOwnChanges` failed once in 150 runs beside a loaded machine,
taking a modification of the container's own for another program's;
iteration 36's build fails the same way under the same load.

**Benchmarks**, medians of 5 runs (git 3, `run` two sets of 15) against
iteration 36's build, the tree of 10,000 files in `golang:1.26` with 4
vCPUs:

| | Iteration 36 | Iteration 37 |
| --- | --- | --- |
| `tar -x`, NTFS (C:) | 18.38 s (17.98-21.01) | 13.63 s (13.50-14.30) |
| `rm -rf`, NTFS | 3.62 s (3.28-3.73) | 3.37 s (3.20-3.86) |
| `tar -x`, Dev Drive (E:) | 15.50 s | 10.24 s |
| `rm -rf`, Dev Drive | 3.05 s | 2.30 s |
| `tar -x`, delegated, NTFS | 19.71 s | 14.05 s |
| `rm -rf`, delegated, NTFS | 4.18 s | 3.96 s |
| `git add -A` and commit, NTFS | 36.2 s | 35.1 s |
| `git status`, cold and warm | 270 ms, 149 ms | 280 ms, 149 ms |
| `find`, cold and warm; `ls -lR` | 149, 139; 189 ms | 149, 129; 179 ms |
| 200 MB `dd` in 1 MiB, with `fsync` | 400 ms | 410 ms |
| 20 MB in 4 KiB, with `fsync` | 200 ms | 190 ms |
| reading the 200 MB back, cached | 120 ms | 120 ms |
| `run --rm -m 512m alpine:3.20 true`, from bash | 155, 152 ms | 154, 154 ms |

Against the targets set at the start: `tar -x` on NTFS took 0.74 of
iteration 36's time and `rm -rf` 0.93, where half was the target. `run`
took the same within the spread of its sets, 152-155 ms, timed from bash
with 1 ms steps. `git status` cold took 10 ms more, the step of the
guest's clock it is timed by, in 3 runs of 270-309; the rest took no
more.

## Iteration 38 results

runwhp's own builder, behind `runwhp build`, `compose build` and the
Engine API's classic builds, builds ten `RUN` steps in less than a third
of the time BuildKit takes in WSL, where iteration 37's took nearly
twice as long. The target, 10 `RUN echo` no slower than Docker 29's
BuildKit, was met by the first fix: `RUNWHP_TRACE=build`, the first
commit, showed a `RUN echo` of 0.7 s spending 0.54 of it before its
process started (see findings).

- **The clock sent to a step's guest.** Init waits up to 500 ms for the
  host's time before it starts a process that keeps the clock, and the
  guests that run build steps were never sent it, since iteration 17.
- **One guest a RUN.** A step's guest no longer stops with its process:
  it tells the host the process has ended and keeps serving its root
  until the host has read the step's changes, rather than a second guest
  booting on the same disk to read them. Its writable layer is formatted
  while the guest is prepared, as a container's is.
- **Stages at once.** Each stage the target needs builds once those it is
  built on and copies from have, on the build's own process or a worker,
  `runwhp __build-worker`, which the build starts when a stage is ready
  and every process is busy, in a job that ends it with the build. A
  worker only hosts guests: it boots, runs and closes one as the build
  asks, and relays the build's connections to the guest's root; the
  cache, the layers and the files stay the build's. `RUNWHP_BUILD_WORKERS`
  sets how many processes, by default a quarter of the processors, from 1
  to 4; `1` builds one stage at a time, as before. `COPY --from` reads
  its source on another process while its own step's guest boots, and
  spools it first, as before, only when none is free. Cache mounts of one
  ID go to one step at a time.
- **Hard links in `COPY --from`,** which failed in every build since
  `COPY --from` came, are copied as links.

Sessions, a stage's steps sharing one guest, and making a step's layer
ext4 while the next runs, both planned, were left out once the target
was met: the user chose stages at once instead. The question whether
`runwhp build` should build through BuildKit, as the Engine API's
BuildKit builds do, is settled: it keeps a builder of its own.

Images are the same as iteration 37's. For a corpus of COPYs, ADDs,
heredocs, `--chown` and `--chmod`, RUNs that leave a whiteout, an opaque
directory, a hard link and a directory's mode changed, and three stages
with `COPY --from` (`out/bench/i38-identity.sh`), the layers of builds
with no cache list the same entries, contents, owners, modes and xattrs
under both builds, and each build hits the cache the other filled, step
for step, with the same image ID. Times differ: the directories a step
changes, a heredoc's file and a whiteout keep the second the step ran,
in both builds, so two builds with no cache have one ID only within a
second. An e2e test builds stages at once and one at a time and compares
their layers.

Commits on `dev`: the build trace; the clock sent to step guests; one
guest a RUN; `COPY --from` keeping hard links; the build worker; stages at
once, with e2e tests of stages built at once and of Ctrl+Break while two
stages run, which leaves no worker and no step disk.

The e2e matrix ran four times, all four configurations with nerdctl's
tests: the second and fourth passed whole, and the first and third each
failed one bind-mount test of iteration 37's, under load, that passed
alone 30 and 40 times. `TestBindRenameAfterWrite`'s `mv` of a directory
just written was refused once; `TestBindOwner` saw a file just closed
with mode `0755` at one vCPU, a race between a closer writing a new
file's owner and mode and a GETATTR beside it (see findings). Neither
was fixed in this iteration. The builder's unit tests found no race
under the race detector, in WSL, where `TestCopy` fails as it expects
the modes Windows gives a context's files.

**Benchmarks**, medians of 15 runs, runwhp's builds alternating run for
run, Docker 29.10's BuildKit in WSL on the same machine, contexts in
WSL's own file system:

| | Iteration 37 | Iteration 38 | Docker |
| --- | --- | --- | --- |
| 10 `RUN echo`, `--no-cache` | 7.24 s | 1.28 s | 3.98 s |
| the same, `-m 512m` a step | 6.85 s | 0.89 s | |
| 10 one-file `COPY`s | 1.08 s | 0.89 s | 0.90 s |
| alpine, `apk add curl`, 50 files, cold | 2.54 s | 1.83 s | 4.41 s |
| the same, cached | 82 ms | 82 ms | 305 ms |
| the same, one file changed | 197 ms | 177 ms | 431 ms |
| 100 MB `COPY`, cold and cached | 843, 150 ms | 758, 149 ms | 2855, 300 ms |
| 10,000-file `COPY`, cold and cached | 3.49 s, 574 ms | 3.37 s, 576 ms | 4.49 s, 780 ms |
| two stages of `RUN sleep 1`, `COPY --from` each | 3.85 s | 1.47 s | 1.94 s |
| `golang:1.26` build stage, alpine final | 5.87 s | 5.13 s | 6.00 s |
| `run --rm -m 512m alpine:3.20 true` | 157 ms | 157 ms | 571 ms |

Against the targets: 10 `RUN` takes a third of Docker's time; the small
cold build 0.72 of iteration 37's, its runs spread by `apk`'s downloads
(1.4-8.4 s); cached builds and `run` the same. The two stages take 2.67 s
one at a time with `RUNWHP_BUILD_WORKERS=1`.

## Iteration 39 results

Iteration 39 made the e2e matrix pass three times in a row, the
iteration's target: all four configurations, the default, `--cpus=1`,
`--cpus=16` and WSL's kernel, each with nerdctl's tests apart. Iteration
38's matrix had passed only every other run. Every failure on the way
was found and fixed, not retried; the order below is the commits'.

- **A new file's mode, `0755` for an instant.** A file the guest creates
  gets its owner and mode written as it closes. A GETATTR, LOOKUP or
  READDIRPLUS that stat'ed it on Windows before that write, and looked
  for what was pending after it, found neither and gave Windows's
  `0755`, which the guest then cached: `TestBindOwner` in iteration 38's
  matrix. Whatever stats such a file now holds its pending from the stat
  to the reply. The same code lost a mode changed as an fsync wrote the
  pending, and a pending left on a handle just closed.
- **A directory just written, not moved.** The guest sends a file's
  release in the background after it is closed, and it can reach the
  host after a `mv` of its directory, which Windows refuses while the
  file is open: `TestBindRenameAfterWrite`. A move Windows refuses is now
  tried again, as the releases come, for up to 2 s.
- **A reconnect from the same port.** gVisor gives a SYN for a
  connection in TIME-WAIT only to a listener, which runwhp's forwarder
  is not: a guest connecting again from the port it just used, to a
  server that closed first, waited a second for its SYN's retry, and was
  refused if it came as the TIME-WAIT ended (`TestNetworkPortReuse`). Such
  a SYN now ends the connection in TIME-WAIT and goes to the forwarder;
  the reset the stack would send the guest as it ends it, after which
  Linux sends its SYN again, is dropped. The first matrix run after the
  fix found that resend.
- **DNS behind a scale.** A container's DNS answered a name it knew from
  a snapshot of the network up to 2 s old, and once more while it read
  the network again: under the matrix's load `TestComposeScale` saw one
  of three replicas for 5 s. It now reads the network again before
  answering whenever its snapshot is older than 250 ms.
- **A runwhp that does not end.** The runwhp that hung in ExitProcess in
  iteration 36's matrix, which nothing could end, held its configuration
  up for 150 minutes. The tests' runs now fail after 10 minutes,
  `RUNWHP_E2E_CMD_TIMEOUT`, with the process's threads and handles and a
  minidump in `out\e2e-hangs`. runwhp logs what Windows answers as it
  deletes a partition, its vCPUs and the guest's memory, which it had
  dropped, and `RUNWHP_TRACE=boot` times both; the resume notification
  is no longer left registered at exit. In an hour of the command that
  hung, 1,160 runs at 16 vCPUs beside two busy guests, none hung.

Left out, as the user chose: the receive window that keeps about 3 in
100 transfers between containers at 84 KiB, the one 60 s stall of
iteration 32, and BuildKit's and the shared volumes' flakes at 16 vCPUs,
none of which the matrix showed this time.

Commits on `dev`: the pending race; directory moves; TIME-WAIT reuse; the
teardown's diagnostics; the tests' guard; the reset dropped; DNS.

**Checks.** Each fix has a unit test that failed on iteration 38's code:
seams in hostfs drive the stat, READDIRPLUS, fsync and closed-handle
races and a late release; a second gVisor stack reconnects around a
TIME-WAIT's end and counts resets; a directory sees a replica join. Under
load, beside two busy 6-vCPU guests: `TestBindOwner`,
`TestBindRenameAfterWrite` and `TestBindTarMetadata` passed 30 times
each at one vCPU and at 16; `TestNetworkPortReuse`, which now reconnects
before, as and after the TIME-WAIT ends and fails on any SYN sent again,
100 times at 16 vCPUs and, after the reset was dropped, 100 at one and
50 at 16. Iteration 38's build resent two or three of its six SYNs every
run.

The matrix ran five times. The first ran nerdctl's tests with TMP on the
Dev Drive, where its snapshotter cannot start, a mistake in the script
that ran it; its other configurations passed. The second failed
`TestNetworkPortReuse` at one vCPU, the resend above, and
`TestComposeScale`, DNS. The last three, after both fixes, passed whole,
313 tests in each configuration, one more than iteration 38's, the
guard's own.

**Benchmarks**, against iteration 38's build, run for run:

| | Iteration 38 | Iteration 39 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true`, median of 25 | 169 ms | 168 ms |
| `tar -x` of 10,000 files, NTFS bind mount, median of 5 | 13.58 s | 13.48 s |
| `rm -rf` of them | 3.28 s | 3.19 s |
| `tar -x`, Dev Drive, median of 7 | 10.65 s | 10.63 s |
| `rm -rf` of them | 2.38 s | 2.40 s |

## Iteration 40 results

Iteration 40 cut what a running container holds of this machine's memory,
its runwhp's commit, at the default memory of 7852 MiB. Its targets, an
idle alpine at 90 MiB or less, an idle postgres at 250 or less and a
container after a `go build` at 400 or less, could not be met by tuning:
most of an idle container's memory was its guest's page descriptors, a
sixty-fourth of the RAM it boots with, held for the guest's life. So the
iteration went in two stages, as the user chose: tuning first, then
guests that boot small and grow, tried first on a kernel built locally,
and published as `6.18.64-4` only once it had passed every gate.

- **Stage 1, tuning.** `stats --format json` gives the guest's committed
  RAM, free memory and cache. Each runwhp holds 32 MiB less: Go's unused
  32 MiB entropy buffer is made read-only, which Windows takes back. An
  idle guest reclaims its page cache after 30 s rather than 60, a quarter
  at a time down to 32 MiB, and drops the kernel's caches once it gets
  there. Idle alpine went from 287 to 252 MiB, postgres from 440 to 377.
- **Guests that grow.** A container of 512 MiB or more boots on 256 MiB,
  with a virtio-mem device whose region holds the rest. init holds the
  container's `memory.max` at its memory, as Docker does, and its
  `memory.high` a sixteenth under what the guest has, 128 MiB at least; as
  the container crosses it, the kernel throttles and reclaims, and init
  tells runwhp at once, which plugs a quarter more, 256 MiB at least.
  After three of init's reports, every 10 s, of more than half the guest
  available, runwhp unplugs all but what is used and a quarter more.
  Volume servers, helpers and other kernels boot as before;
  `RUNWHP_VIRTIO_MEM=0` has every guest do so.
- **The kernel.** `6.18.64-4` adds memory hot-plug and hot-remove,
  migration, compaction and virtio-mem, plugged memory coming online at
  once in ZONE_MOVABLE where it can. Its `/proc/config.gz` is
  `kernel/full.config`.
- **What a build leaves.** init compacts memory once each idle round,
  after dropping the kernel's caches, so that free page reporting finds
  whole 2 MiB blocks: without it, a guest 180 s after a `go build` held
  780 MiB, with it 324, and with the 256 MiB base 221.
- **Smaller pieces.** The console's receive queues are offered small, as
  Linux fills each with page-sized buffers, 6 MiB in all; runwhp lets go
  of init's program and the initramfs once they are in guest memory,
  makes the block device's MiB of zeros on first use, and keeps no heap
  profile.
- **`update -m`** changes the memory of a running container whose guest
  grows, up to this machine's memory; the Docker API's `update` too.
  `stats --format json` gives `vmMemory`, what the guest has now.

The gate that failed on the way: the spike's first base, 512 MiB, left an
idle alpine at 116 MiB. The user chose to keep the 90 MiB target and chase
it before the kernel was published; the 256 MiB base and the smaller
pieces above met it. The spike's first throttle never let the guest grow,
its headroom taken from the container's limit, and its first policy polled
the guest every second, at about 30 times an idle container's CPU; both
were fixed before the gates were run again.

Commits on `dev`: stats; the entropy buffer; idle reclaim; the kernel;
its pin; configuration changes; console queues; what boots alone need;
compaction; the virtio-mem device; the hot-plug region; a stale test;
guests that grow and `update -m`; stats' `vmMemory`.

**Checks.** Unit tests cover the configuration change and its vector,
each virtio-mem request and its refusals, the hot-plug region's chunks,
the console's queue sizes, and the plug policy's growth, shrinking and a
lowered limit. The e2e suite boots a default container on less with
`memory.max` its memory, fills 2 GiB of a 4 GiB container's tmpfs and
sees the guest grow and, once it is freed, shrink, changes a running
container's memory with `update -m` and the Docker API, and keeps the
full-memory path's tests with `RUNWHP_VIRTIO_MEM=0`.

The e2e matrix, all four configurations with nerdctl's tests apart,
passed the first three times it ran, 291 tests in each configuration
besides nerdctl's; on WSL's kernel the tests of guests that grow are
skipped.

**Benchmarks**, against iteration 39's build, at the default memory
unless said, host commit of the container's runwhp:

| | Iteration 39 | Iteration 40 |
| --- | --- | --- |
| idle `alpine:3.20 sleep`, at 120 s | 284 MiB | 88 MiB |
| idle `postgres:17`, at 120 s | 437 MiB | 160 MiB |
| 180 s after a `go build` of runwhp | 1376 MiB | 221 MiB |
| the `go build` itself | 26 s | 26 s |
| 10 idle services of a compose project, all their runwhps | 3317 MiB | 1235 MiB |
| `run --rm alpine:3.20 true`, median of 20 | 215.5 ms | 178.5 ms |
| `run --rm -m 512m alpine:3.20 true`, median of 20 | 177 ms | 179 ms |
| 3 GB `dd` into a tmpfs | 1.9-2.0 GB/s | 1.8 GB/s |
| idle CPU of 3 containers over 230 s, each build alone | 10.2-12.7 s | 3.8-5.7 s |

The idle figures for iteration 40 are the median of three rounds, run
beside the spike's build, which held 96 and 166 MiB; iteration 39's are
one round's. A guest given 2.5 GB and then freeing it is back on its base 37 s later.
Idle CPU varies three- to fivefold with the order containers of two
builds were started in, whichever started second using more, so each
build was measured alone, twice.

## Iteration 41 results

Iteration 41 took on three gaps in how images and layers are handled, the
three the user chose: layers that cost a device each, a push that
remembered nothing, and `cp` out to Windows. `save`'s throughput was left
out, on condition that it got no slower; it got faster.

- **Layers on one disk.** runwhp makes up a GPT disk from an image's layer
  files as the guest reads it: a protective MBR, the table, each layer a
  partition starting on a 1 MiB boundary, zeros between, the backup table
  at the end, the same bytes each time. It is one read-only virtio-blk
  device, serial `layers`, with a queue for each vCPU, up to 16. init
  waits for its partitions, mounts them 16 at a time, and has RCU expedite
  grace periods from the layers' mounts until the container's cgroup is
  made. Linux reads at most 255 partitions on a disk, so an image has at
  most 255 non-empty layers, and `run` says so of one with more.
  `RUNWHP_LAYER_DISK=0` gives each layer a disk of its own, as before. The
  guest `save` and `push` boot to read layers takes them all on one disk
  too, so one guest serves every layer of an image.
- **Where a layer's boot cost went.** The spike, run before anything was
  kept, found 50 layers' cost in three places: the devices' probe, gone
  with one disk; the ext4 mounts, one after another; and an RCU grace
  period the mounts left pending, which the first `synchronize_rcu` after
  them, the first open of `/proc/<pid>` or the network's configuration,
  waited 8-16 ms on. Every gate passed: 50 layers' cost fell from 100.9 ms
  to 19.5, alpine's run was unchanged, 127, 195 and 255 layers ran with
  `--cpus 1`, WSL's 6.6 kernel read the disk, and dmesg was clean.
- **Push remembers.** Beside each layer, `<hex>.sources.json` lists the
  compressed blobs it is known by, up to 32, each with its registry and
  repository: those a pull downloaded and verified against the digest, and
  those runwhp uploaded. A layer the store had already when an image is
  pulled is remembered for the new repository only if its blob's digest
  was remembered already. For each layer, push asks the target repository
  for a remembered blob, then mounts one from another repository of the
  same registry, as Docker does, and only then rebuilds, gzips and uploads
  it, and remembers what it uploaded. Looking up the tag to push among the
  store's 499 records had cost every push 0.75 s; push now reads that
  tag's record alone.
- **`cp` out.** `internal/untar` extracts a tar as go-archive's `Unpack`
  does, but keeps a handle on each directory, opened relative to its
  parent and never through a link, creates each file relative to its
  directory's handle, and has eight workers write, time and close the
  files. Only directories and regular files with plain names, with nothing
  in their way, take that path: links, devices, extended attributes, names
  Windows would rewrite and names already taken go to go-archive itself,
  as a tar of that entry alone, once the workers are done. `cp` out and
  the Docker API's build contexts extract with it.
- **The `cp` target.** 10,000 small files in 4 s could not be met. Defender
  scans each new file as runwhp closes it, about 0.8 ms for a small one,
  one at a time however many threads close files, and that is most of
  what is left: runwhp's extraction of the tree takes 8.1 s to
  go-archive's 11.1 when Defender scans the process, and 1.9 s to 5.1
  when it does not. The comparison the target was set against, GNU tar's
  2.7 s, was that of a process Defender excludes by name on this machine,
  as it excludes `python.exe`.

Commits on `dev`: the GPT disk; layers on one disk; the layers' disk's
queues; one layer server; what registries know a layer as; pulls
recording it; push asking before it rebuilds; push reading one record;
untar; `cp`; build contexts; a `cp`'s hold on a container told from
another start's; and seven to tests the matrix failed, below.

**Checks.** Unit tests parse the GPT disk with a reader of their own, CRCs,
backup copies and reads across every boundary included, with 1, 127 and
200 partitions; count the devices with 1, 127 and 255 layers and refuse
256; record a pull's blobs, and not a skipped layer's unknown one; and
push to a registry that keeps each repository's blobs: a second push opens
no layer, a push to another repository mounts, and one the registry
declines rebuilds. untar's tests extract 32 tars with untar and with
go-archive and compare errors, trees, contents, links and times: escapes,
symlinks, junctions, hard links, replacements both ways with and without
`NoOverwriteDirNonDir`, device names, odd names, devices, extended
attributes and truncated tars among them. The e2e suite runs 127 layers
with `--cpus 1`, and checks the old refusal with `RUNWHP_LAYER_DISK=0`.

The matrix ran twenty times, and the last three passed whole: 291 tests in
each configuration besides nerdctl's six, of which one is skipped, and
seven on WSL's kernel. Of the seventeen before, nine failed, none on a
layer, a push or a
`cp`, and each failure was looked into before the count started again:

- `TestConcurrentStart`: a start that found a container's lock held gave
  another start 2 s to show it was running, and under load said the
  container was busy, as when a `cp` holds it. A `cp`, `export`, `diff` or
  `commit` now says so beside the lock, and a start looks for 10 s.
- `TestDockerPy`: one request read nothing for 60 s, and not in 12 runs
  alone; docker-py now logs each request, so another shows which.
- `TestRestarting`, in three configurations: it took `wait` to last a
  second of a 2 s restart delay, which a prune reading the 515 records of
  the store it ran in outlasted; iteration 40's build fails it too. It
  now checks that the wait saw the next run.
- `TestRestartLeak` at 16 vCPUs: one count of handles, at any moment of a
  boot; it now takes the fewest over 1.5 s, as it does of memory.
- `TestDevcontainerBuildx` at one vCPU: BuildKit waited 60 s for Docker
  Hub's token for `docker/dockerfile:1.4`, the frontend the Dev Containers
  CLI heads its Dockerfile with. The test now has the CLI leave it out,
  and BuildKit's own frontend builds it.
- `TestNetworkPortReuse` at 16 vCPUs, as in iteration 36: a connection
  from the port of the one before failed with "Address not available",
  that one's socket still waiting for its last ACK. The test raced
  itself; it now waits for the guest to let the port go.
- `TestDevcontainerCLI` at one vCPU: apk, installing the Common Utilities
  feature's packages from Alpine's CDN, said `vim-common: IO ERROR`, as
  it says of any read that fails as it downloads. 24 such installs at
  once, the test three times and 240 downloads of the package from guests
  of one vCPU found no error of a guest's disk and no failed dial of
  runwhp's; one download was refused by the CDN. Nothing was changed for
  it.
- `TestUserNetworkCommands` at one vCPU, the next run: its store of its
  own pulled alpine from Docker Hub, whose token request the remote end
  reset. It and `TestUserNetworkSystemPrune` run the e2e mirror's copy
  now.
- `TestUserNetworkConnect` at 16 vCPUs, after one clean run: `network
  connect` on a created container got no answer from its runwhp, which
  closed the pipe, though every request it takes is answered. About 150
  runs under load did not do it again, and the container's log went with
  it; the test now prints the container's state and log when it fails.
- On WSL's kernel, the next run, `TestWritableLayerBeyondMemory` and
  `TestMemoryReclaimedWhenIdle` got I/O errors writing a GiB each: the
  test machine's C:, where the shared store was, had under 3 GB free,
  and a clean run took it down to 0.76 GB. The matrix's shared store is
  on E: since. `TestLabels` there was Docker Hub again.

**Benchmarks**, against iteration 40's build, the two run in turn; each
`run` is the median of 25:

| | Iteration 40 | Iteration 41 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 160.2 ms | 159.9 ms |
| the same with `l5`, 5 layers | 167.2 ms | 162.6 ms |
| the same with `l50`, 50 layers | 265.1 ms | 183.0 ms |
| what 50 layers add | 104.9 ms | 23.1 ms |
| 127 and 255 layers with `--cpus 1` | refused | run |
| uncached tar of golang:1.26's `/usr/local/go`, one at a time | 1.2-2.5 s | 1.1-1.2 s |
| the same, four at once | 0.8-1.8 s | 0.73-0.89 s |
| push python:3.12-slim to a new repository of the same registry | 3.9 s | 0.11 s |
| push it again | 3.9 s | 0.10 s |
| `save golang:1.26` | 6.4-6.5 s | 4.9-5.0 s |
| `save python:3.12-slim` | 1.65-1.72 s | 1.27-1.28 s |
| `cp` out of 10,000 small files to E: (ReFS) | 12.2-12.6 s | 9.1 s |
| the same to C: (NTFS) | 16.9-17.0 s | 11.1 s |
| extracting those files where Defender does not scan, go-archive against untar | 5.1 s | 1.9 s |

Pulls take as long as before, 3.0-3.4 s for python:3.12-slim from the
local mirror.

## Iteration 42 results

Iteration 42 took on networking parity with Docker, in the two parts the
user chose: ports on `::1` too, and `network create`'s options. IPv6 inside
containers, `network connect` on a running container and `--network
container:NAME` were left out, and stay refused.

- **The wait.** On Windows, a connect to a loopback port nothing listens
  on is refused after about 2 s, not at once. Clients that try
  `localhost` as `::1` first, then `127.0.0.1`, waited that long for each
  new connection to a port runwhp published on `127.0.0.1` alone: Python's
  urllib and .NET Framework's WebClient did; Go's net/http, Node and
  curl did not.
- **Ports on both.** A port published without an address, by `-p`, `-P`,
  the Engine API or compose, listens on `127.0.0.1` and `::1`, as Docker's
  listens on `0.0.0.0` and `::`. A random host port is the same on both:
  runwhp binds the first address on a port the system picks and the
  others on that one, and tries again, up to 8 times, if one of them is
  taken. A host without IPv6 listens on `127.0.0.1` alone.
  `RUNWHP_PUBLISH_ADDRESS` takes a comma-separated list, and a network's
  `host_binding_ipv4` comes before it. `port`, `list`, `ps` and inspect
  list each address, IPv4 first; inspect's `PortBindings` keep a port
  asked for without an address as one binding with none, as Docker's do,
  and compose's `port` prints the first, as Docker Compose's does.
  nerdctl's `0.0.0.0` listens on `::` too.
- **host-gateway to `::1`.** A connection a container with host-gateway
  makes to its gateway goes to `127.0.0.1` if something listens on the
  port there or on `0.0.0.0`, else to `::1` if something listens there or
  on `::`, else to `127.0.0.1`, which refuses it as before. Windows lists
  its TCP listeners and UDP sockets in 17-28 us, so runwhp looks at each
  connection's port, with no cache.
- **What Docker does.** Before any code, Docker 29.10.1 in WSL was asked
  each option's edge cases, and runwhp follows what it answered, in its
  words. A gateway defaults to the range's first address, or the
  subnet's; a `/31` or `/32` keeps no network or broadcast address; an
  auxiliary address is never handed out; a subnet may overlap the host's
  interfaces but not another network; an IPv6 configuration is dropped
  from a network made without IPv6, and an `--aux-address` with no name
  is dropped; `-o` keys Docker does not know are kept and change nothing.
  A container on internal networks alone has no default route, gets
  SERVFAIL for names beyond its networks, and has its ports published
  nowhere, silently. `enable_icc=false` drops traffic between the
  containers but still answers their names, and `container_iface_prefix`
  numbers each prefix on its own.
- **Addresses.** A network's record keeps its range, auxiliary addresses,
  whether it is internal, and its driver's and IPAM's options; old
  records read as before. Containers' addresses come from the range,
  past the gateway's, the auxiliary ones and the network's and broadcast
  addresses; `--ip` may be anywhere in the subnet but on those. The CLI
  matches each range, gateway and auxiliary address to the subnet holding
  it, as Docker's CLI does, and the Engine API and compose take a
  network's IPAM configuration, so `docker network create` and Docker
  Compose make such networks.
- **Internal networks.** An internal network's stack reaches nothing
  beyond the network, host-gateway included, and its DNS answers its
  containers' names alone. A container's default route and published
  ports go through its first network that is not internal, rather than
  its first network.
- **Bridge options.** `com.docker.network.driver.mtu` sets the guest's
  interface and its stack's link, from 68 to runwhp's 65520;
  `host_binding_ipv4` where ports given no address listen;
  `enable_icc=false` has the containers' runwhps carry ARP between them
  but no IPv4; `container_iface_prefix` names the interfaces. runwhp
  refuses the options it cannot honour, as its containers reach beyond
  their networks only through the host's sockets:
  `enable_ip_masquerade=false`, `inhibit_ipv4=true` and a
  `gateway_mode_ipv4` other than `nat`.

| | Iteration 41 | Iteration 42 |
| --- | --- | --- |
| Python 3.13 urllib, first request to `localhost:P`, a new process each | 2102 ms | 57.9 ms |
| the same, later requests in one process | 2055 ms | 23.6 ms |
| .NET Framework WebClient, first request, a new process each | 2075 ms | 39.3 ms |
| Go net/http, first request | 19.4 ms | 19.8 ms |
| `run --rm -m 512m alpine:3.20 true` | 157.4 ms | 155.2 ms |
| the same with `-p 80` | 156.8 ms | 158.0 ms |
| 200 MB between two containers, default MTU, 5 runs | 0.48 s | 0.42 s |

Medians of 25, the builds interleaved (`out/bench/i42.sh`), against `run
-d -p P:80` of each build.

The target for a first request, 50 ms, was met by .NET Framework and Go
but not by Python, by 8 ms, and is below what Python reaches on this
machine without runwhp: urllib's first request to `localhost` of a server
of the host's own, listening on both families, takes 55 ms, of which
`getaddrinfo("localhost")` alone takes 19 ms in a new process. runwhp's
port adds about 3 ms to that.

Commits on `dev`: `RUNWHP_PUBLISH_ADDRESS` taking a list; ports on `::1`
as well; host-gateway reaching `::1`; a network's own subnet, gateway,
range and auxiliary addresses; internal networks; bridge options;
`network create`'s options by the CLI, the Engine API and compose; ports
as Docker shows them; the e2e tests; compose's kill waiting for a killed
container; a kernel's download tried again; `TestMemoryPlugged`'s
diagnostics; and these docs.

**Checks.** Unit tests pair random ports and retry one taken, with an
injected listener; choose the host's loopback from its listener tables;
check every option against Docker's texts; hand addresses out from ranges
past auxiliary ones; route an internal network's container through its
next network, and drop IPv4 between isolated containers but not ARP;
name interfaces by prefix and set the MTU in the guest's spec; and match
the CLI's flags to subnets. The e2e suite adds `TestPublishLocalhost`,
`TestNetworkHostGatewayIPv6`, `TestUserNetworkSubnet`,
`TestUserNetworkInternal` and `TestUserNetworkOptions`, takes a list in
`TestPublishAddress`, and makes such networks with the docker CLI,
`runwhp compose` and Docker Compose.

The matrix ran nine times, and the last three passed whole: 295 tests in
each configuration besides nerdctl's six, and 289 on WSL's kernel, with
7 skipped. Of the six before, four failed, one test each, and two passed; each
failure was looked into before the count started again, and none was a
port's or a network's:

- `TestComposeCommands`: `compose kill` said a container was killed once
  the signal was sent, so a second kill right after found it still
  running and failed as it ended. With SIGKILL, kill now waits up to
  10 s for the container to stop, as Docker's daemon does.
- `TestMemoryPlugged` at 16 vCPUs, twice: filling 2 GiB was killed. See
  [gaps](gaps.md); the test now prints why the next time.
- `TestKernelFetch`: GitHub's CDN reset the connection as runwhp read the
  kernel. A download cut short is now tried again, up to three times.

## Iteration 43 results

Iteration 43 took on two parts the user chose: `network connect` and
`disconnect` on a running container, and, as a side part, the memory
growth kill iteration 42 left open. `--network container:NAME` and IPv6
inside containers were left out, and stay refused.

- **What Docker does.** Before any code, Docker 29 in WSL was asked how
  a running container joins and leaves networks, and runwhp follows what
  it answered: an interface joined live gets the lowest `eth` free; the
  default route and the published ports go through the first network, by
  name, that is not internal, chosen again on each change, and with none
  left the container has neither; `/etc/hosts` gains and loses the line
  naming the container; `resolv.conf` stays; a paused container changes
  as a running one; the errors are Docker's.
- **A device while the guest runs.** runwhp's PCI bus takes a device as
  function 0 of an empty slot, and gives it up. Linux finds such a device
  when init writes `/sys/bus/pci/rescan`, which needs no PCI hotplug in
  the kernel, and assigns its BAR itself, wherever it finds room, so the
  bus finds each function's registers by where its BAR now is, through
  a view the vCPUs read without a lock. To leave, init writes the
  device's `remove`, which unbinds its driver, and only then does runwhp
  take it off the bus, as the next rescan would find it again. All of
  configuration space is mapped at boot; a boot costs what it did.
- **Init's part.** For a network joined, init rescans, waits for the
  interface with the network's MAC, checks it is the device at the
  address runwhp gave, names and configures it, and moves the default
  route if runwhp says to; for one left, it checks the device, moves the
  route off it, and lets go of the device. It edits the hosts file and
  has the embedded DNS server ask the new first network's gateway. It
  opened sysfs and the hosts file before entering the container's root,
  whose `/sys` is read-only. A device that fails to come up is let go
  of again.
- **runwhp's part.** A guest's network leases the address, makes the
  device with its stack and router, puts it on the bus and asks init,
  holding its lock only to prepare and to commit. A step that fails
  undoes those before it; a device init may still hold, as when it did
  not answer, stays on the bus, unused, rather than be taken from under
  its driver. The published ports are now served by a `Publisher` of
  the guest's, which carries each connection to the primary network's
  stack, whichever that is, and the DNS names follow the networks.
  Changes are made one at a time, with updates of resources, and
  recorded once made.
- **The CLI's wait.** `network connect` on a running container first
  tried to lock it, and waited 200 ms for a runwhp that was ending before
  it asked the one running it. It now asks at once.
- **The memory growth kill.** A reproducer, `TestMemoryPluggedStress`,
  fills 2 GiB in containers of 4 GiB at 16 vCPUs beside guests keeping
  16 vCPUs busy. It killed 2 of its first 20 fills, and none of 93 with
  `--debug`, whose console output slows the guests, so runwhp learned to
  log a kill without it: the guest's report, the host's last notes on
  its memory, and the console's tail. Each kill it caught was the
  guest's own OOM killer, and each had its own reason. A crossing of
  `memory.high` while a plug was on its way was dropped. The kernel
  keeps back from the container's pages part of each zone under the one
  memory is plugged into, which grows with it, 58 MiB at 1.9 GiB, and
  `memory.high` was not held under it. A writer whose pages cannot be
  reclaimed goes about 3 % past `memory.high` before the kernel holds it,
  as its source says, which the fixed 128 MiB of headroom did not leave
  room for; it is now 64 MiB and a tenth of the guest. And a writer
  starved of the host's processors made its guest look idle for 30 s,
  so the host took memory back under it while init held `memory.high`
  for what the guest had had: the host now tells init, which follows the
  guest's memory down, and a guest whose use grows is not idle. One
  report of a kill was lost to the report after it, which no longer
  happens. With all of it, none of 60 fills was killed.
- **A stall.** Twice under that load, a 16-vCPU container took over
  10 minutes to start: once, with `--debug`, a vCPU waited on the others
  for an IPI, and fast MMIO exits took 316 ms on average; once, without,
  its runwhp had not got as far as the guest. It was not seen in the last
  60 starts. A container in the background that has not started 30 s
  after its boot began now logs every goroutine's stack, what each vCPU
  is doing, and the console's last lines.

| | Iteration 42 | Iteration 43 |
| --- | --- | --- |
| `network connect` to a running container, 1 vCPU | refused | 94.5 ms |
| the same, 16 vCPUs | refused | 95.8 ms |
| `network disconnect`, 1 vCPU | refused | 95.2 ms |
| the same, 16 vCPUs | refused | 107.6 ms |
| of a connect or disconnect, in the container's runwhp, 1 / 16 vCPUs | | 16 / 18 ms |
| `run --rm -m 512m alpine:3.20 true` | 165.8 ms | 166.3 ms |
| `TestMemoryPluggedStress`, 2 fills beside 2 busy guests, killed | 2 of 20 | 0 of 60 |

Medians of 25 (`out/bench/i43.sh`), of 100 for `run`, the builds
interleaved; connect and disconnect from the CLI's start to its end, the
container's runwhp's part from its `--debug` log. The target, 300 ms
from the request to the interface being up, was met at both; `run` is
0.5 ms slower, within the 1.5 ms allowed, and shorter runs of the bench
put it 0.6-2.0 ms slower, about as far apart as two runs of one build.

The matrix ran three times, and all three passed whole: 296 tests in each
configuration besides nerdctl's six, with 2 skipped, and 290 on WSL's
kernel, with 8 skipped. `TestMemoryPlugged` at 16 vCPUs, which failed twice in nine of
iteration 42's matrices, passed in each.

## Iteration 44 results

Iteration 44 took on `--network container:NAME`, which iteration 43
left as a candidate, as the user chose: through runwhp's own `run` and
`create`, with the per-container commands on the container; one that
stops with NAME; the Engine API and Compose left out.

- **What Docker does.** Before any code, Docker 29 in WSL was asked what
  it takes with `container:` mode, what it refuses and with which words,
  and what happens to such a container as the other stops, starts and
  goes. runwhp gives Docker's texts and states, except where its
  containers live differently, which [Known gaps](gaps.md) lists.
- **A container in another's guest.** A network namespace belongs to
  one guest, so the container runs in NAME's, as a *member*. Its own
  runwhp keeps its record, lock, logs, state and restart policy, and
  boots no VM: it asks NAME's runwhp to take it. That runwhp opens the
  member's image disk, writable layer, shares and volumes, as it would
  for a boot of its own, puts them on its guest's PCI bus, as iteration
  43 put network devices, and asks its init for the member, which
  rescans the bus and starts a member init: runwhp's init again, forked
  into PID, mount, UTS, IPC and cgroup namespaces of its own and rooted
  in the initramfs, which mounts the member's disks and starts the
  container as init does for its own. Each member has its own vsock
  ports, which the member's runwhp reaches through NAME's runwhp's pipe,
  as `exec` already did. A member that ends lets go of its disks, and
  NAME's runwhp takes them off the bus.
- **Memory.** In a guest that grows, a member's `-m` is added to what
  the guest may grow to, and is its cgroup's limit; without `-m` it
  shares NAME's. Both are held under one cgroup, a pod level above the
  container's and the members', which costs a run nothing measurable.
- **Its lifecycle.** A member stops, killed, as NAME's guest does, and one
  with a restart policy waits for NAME to run and joins it again, as one
  the daemon starts after NAME does. A member started while NAME does not
  run fails with Docker's text; one created stays Created.
- **The bus.** A member's devices are counted before any is added, and
  one that would not fit is refused, naming NAME; a boot leaves 30 slots
  free.
- **Output to MSYS's tools.** A program of MSYS's or Cygwin's that reads
  a pipe pays a timer tick, ~15 ms, for each write to it, and runwhp
  wrote `exec`'s output 32 KiB at a time, so `exec ... | wc -c` in Git
  Bash read 6 MB/s. runwhp now reads while a write is under way and
  writes all that has come at once: 200 MB/s. A container's own output
  in the foreground, which goes through its console, reads 30 MB/s so,
  as it did.

| | Iteration 43 | Iteration 44 |
| --- | --- | --- |
| `run --rm --network container:A alpine:3.20 true` | refused | 192.5 ms |
| `run -d --network container:A`, to running | refused | 144.7 ms |
| `exec` in a member, against `exec` in A | | 74.5 against 72.2 ms |
| 256 MiB from `exec`, read by Git Bash's `wc -c` | 38.0 s | 1.3 s |
| the same from a member's `run`, against a container of its own | | 1.40 against 8.5 s |
| `run --rm -m 512m alpine:3.20 true` | 157.9 ms | 157.5 ms |

Medians of 30 (`out/bench/i44.sh member`), of 100 for `run`, the builds
interleaved; streams once each, three times. The targets, 200 ms for a
member's run, 250 ms for its `run -d`, `exec` within 5 ms of A's and
`run` within 1.5 ms of iteration 43's, were met.

The matrix ran seven times, and its last three passed whole: 304 tests
in each configuration besides nerdctl's six, with 2 skipped, and 297 on
WSL's kernel, with 9 skipped. The four before failed one test each, and
each was taken apart:

- A member that started again waited for its host as Restarting, which
  `stop` did not end, and waited forever for a host removed for good.
  Now `stop` ends the wait, and a member whose host is gone ends as
  Docker's does, with 137 and "No such container", its policy spent.
- A member removed with its host once recorded another exit code than
  137; one that leaves with its host now always records 137.
- `logs --tail 2` printed three lines of a container writing five a
  second: a line written between the printer's count and its print was
  printed too. Without `--follow` it no longer is.
- `TestMemoryReclaimedWhenIdle` had checked nothing since guests grow, in
  iteration 40: below 500 MiB of commit, its bar wrapped around. It now
  checks a guest that boots with all its memory, as it was written to.
- iteration 36's `ExitProcess` hang came back once, at 16 vCPUs: an
  access violation in `ntdll.dll` inside `ExitProcess`, then Go's
  exception handler waiting for a lock no thread would let go of. It is
  in [Known gaps](gaps.md).

## Iteration 45 results

Iteration 45 took on what iteration 44 left out: `container:NAME` mode
through the Engine API, and `network_mode: service:` and `container:` in
Compose, with a sidecar that follows its service in runwhp's own compose,
as the user chose.

- **What Docker does.** Docker 29 in WSL was asked, through its API,
  what it takes with `container:` mode and with which status it refuses
  the rest, and Docker Compose 5.8 what it does to a sidecar as its
  service is made again, restarted, stopped and started. The docker CLI,
  docker-py and Docker Compose, run against runwhp's API, were found to
  send the mode and nothing else that would conflict with it.
  [Findings](findings.md) has both.
- **The Engine API.** A create in `container:` mode goes where `run`'s
  does, and gets the same refusals, now as 400s; an alias in the mode's
  endpoint is refused and its other endpoints and MAC ignored, as
  Docker's daemon does. A start answers 409 while the other container
  does not run and 500 once it is gone, with Docker's words and without
  runwhp's prefix; a restart says "Cannot restart container". A
  container with `AutoRemove` whose start fails is removed, which the
  docker CLI's `run --rm` waits for. A member without `-m` made through
  the API or Compose shares its host's memory, as one made by `run`.
- **A start that cannot join.** A member whose start fails stays
  Created with the error in its state and 128 for an exit code, or keeps
  the 137 it ended with, as Docker's; a start that succeeds clears both.
- **Compose.** `service:NAME` becomes `container:` and the ID of NAME's
  first container as the sidecar is made, and goes into its config hash,
  so a NAME made again has its sidecars made again, after they are
  stopped. A sidecar's `run` joins NAME as well, and with no NAME running
  both fail with Docker Compose's text. In runwhp's compose, `stop`,
  `start` and `restart` of NAME take its sidecars too, after it or
  before, and `restart` goes service by service in dependency order with
  the dependents that ask for it, as Docker Compose's does; the Docker
  Compose plugin, which runwhp cannot change, leaves a sidecar stopped
  after `stop` and `start` of NAME, as it does with Docker.
- **Members joining at once.** Members joining one container four at a
  time failed a round in two, and one hung: as a member ended, the guest's
  kernel let go of its devices, and before the host had taken them off
  the bus, another's join rescanned it and the kernel found them again,
  bound them, moved other devices' registers, and held them for good. The
  host now tells init as each device leaves the bus, and init rescans only
  once those its kernel let go of have; 480 members joining four and eight
  at a time all ran. A member's disk also counts as found only once it
  opens: Linux lists a disk a moment before it can be opened, and a
  member, whose disks come as its init looks, once found its layer in that
  moment.

| | Iteration 44 | Iteration 45 |
| --- | --- | --- |
| docker CLI `run --rm --network container:A alpine:3.20 true`, against `run --rm` | refused | 263.8 against 239.7 ms |
| `compose up -d` of web and a sidecar, against web and a service of its own | refused | 338.4 against 298.3 ms |
| `run --rm -m 512m alpine:3.20 true` | 161.9 ms | 162.5 ms |

Medians of 30 (`out/bench/i45.sh docker`), 10 for compose and 100 for
`run`, the builds interleaved. The targets, a member's docker CLI run
within 45 ms of its own and `run` within 1.5 ms of iteration 44's, were
met.

The matrix ran five times, and its last three passed whole: 307 tests
in each configuration besides nerdctl's six, with 2 skipped, and 300 on
WSL's kernel, with 9 skipped. The two before failed:

- `TestBindWatchOwnWrites` at one vCPU, as in iterations 29 to 34: a
  container watching its own bind mount saw one of its writes twice. On
  ReFS a rename sets the file's change time, and the watcher, statting
  the write's record as the guest's rename ran, saw that later time
  before the rename had marked the file as the guest's. A rename and a
  removal now mark it from the start; a test that leaked 6 times in 300
  leaks none in 3000.
- `TestComposeSidecar`: a member's layer disk, listed but not yet open,
  as above; and, looking for it, members joining at once.
- `TestDevcontainerCLI` at one vCPU: apk, downloading the Common
  Utilities feature's packages from Alpine's CDN, said `IO ERROR`, as in
  iteration 41. 120 downloads from four guests of one vCPU at once failed
  none. runwhp's network stack closes a connection that fails without a
  word unless the VM's debug log is on, so which end failed is not known;
  nothing was changed for it.

In the third run, every test at 16 vCPUs waited 70 s at once, as in
iterations 43 and 44, and none failed.

## Iteration 46 results

Iteration 46 took on build parity for runwhp's own builder: SSH mounts,
contexts and `--output`, as the user chose; cache export and import were
left out. `docker buildx` and the Docker Compose plugin build with a real
BuildKit in a guest, since iteration 23, and gain nothing.

- **What BuildKit does.** Docker 29.10 with buildx 0.39 in WSL was asked
  where it puts an ssh mount and with which owner, what it does without
  the agent, how a named context, a mount `from=`, a git or URL context
  and an export behave, and what each says when refused.
  [Findings](findings.md) has it; [gaps](gaps.md) the differences left.
- **SSH.** `--ssh default` forwards the user's agent, at `SSH_AUTH_SOCK`
  when it is a named pipe or OpenSSH for Windows's; `--ssh ID=PIPE`
  another's; `--ssh ID=KEY` key files, which runwhp serves from an agent
  of its own, `golang.org/x/crypto`'s, on a pipe only the user can open.
  A step's guest gets the agent as a socket, through the forwarder
  containers' socket mounts use, now started for build steps too, with
  BuildKit's path, owner and mode, and `SSH_AUTH_SOCK`. compose's
  `build.ssh` takes the same.
- **Named contexts.** `--build-context` serves `FROM`, `COPY --from` and
  mounts from a directory, an image or a git or URL context, ahead of a
  stage of the same name; a directory as `FROM` is an image of one
  layer, cached by what it holds. compose's `additional_contexts` takes
  them, and `service:NAME` builds NAME first.
- **Mounts from elsewhere.** A step's guest gets the layers of the stage
  or image it mounts from as more partitions of its layers' disk, which
  init stacks read-only at the target, below the root's own: the layers
  already there are not copied. A named directory context is a share of
  the host. A writable bind is an overlay with a tmpfs upper, over a
  share as well, which overlayfs takes; a cache `from=` is seeded as
  init makes the volume.
- **Git and URL contexts.** runwhp clones with Git for Windows, shallow
  where the server allows, with submodules, and takes git's modes and
  symlinks from its index, not the checkout, so a repository's script
  runs whatever the user's line ends and symlink settings. A URL's tar,
  gzip, bzip2, xz or zstd, is unpacked with its owners; anything else is
  the Dockerfile. The API's `remote`, which docker-py's `build(path=URL)`
  and the docker CLI without buildx send, is fetched the same way.
- **`--output`.** The target's files go to a directory, a tar file or
  stdout, with BuildKit's progress and headers, and no image is recorded.
  The guest reads the image's layers as an overlay of their own, mounted
  detached, so neither init's mounts nor runwhp's `lost+found` go out.
- **e2e.** Six tests drive it through the CLI, compose and the API: an
  agent client built for Linux lists the key and has it sign, in a step;
  a repository served by `git http-backend` has a branch, a subdir, a
  submodule, an executable script and a symlink.

| | Iteration 45 | Iteration 46 |
| --- | --- | --- |
| One-`RUN` build, `--no-cache`, with an ssh mount, against without | refused | 166.5 against 164.2 ms |
| One-binary scratch stage from the cache, `-o DIR`, against `-t` | refused | 143.7 against 76.0 ms |
| Ten-`RUN` build, `--no-cache` | 906 ms | 912 ms |
| `run --rm -m 512m alpine:3.20 true` | 157.0 ms | 158.0 ms |

Medians of 30 (`out/bench/i46.sh ssh` and `output`), 10 for the ten
`RUN`s and 100 for `run`, the builds interleaved. The targets, an ssh
mount within 15 ms, an export within 0.25 s, the ten `RUN`s within 3 %
and `run` within 1.5 ms of iteration 45's, were met.

The matrix ran four times, and its last three passed whole: 313 tests
in each configuration besides nerdctl's six, with 2 skipped, and 306 on
WSL's kernel, with 9 skipped. The first failed:

- `TestNetworkContainerStopsWithHost` at 16 vCPUs: a member with
  `--restart always`, whose host was removed by force, started again
  while the host's runwhp was ending, which took the join and closed
  without a reply. The member gave up on that, recorded 125, and ended
  with it rather than the 137 it last ended with. A member waiting for
  its host now asks again when the host's runwhp goes away as it is
  asked, and so finds the host gone.
- `TestBuildRemote` and `TestBuildRemoteAPI` skipped rather than ran: the
  matrix's shell finds MSYS's git first, whose `--exec-path` is a path of
  its own. The tests now ask `cygpath` for Windows's, and runwhp's clones
  pass with MSYS's git as with Git for Windows's.

## Iteration 47 results

Iteration 47 took on compose parity: `watch`, and `up`'s loose ends, as
the user chose; the missing commands and parallel `compose build` were
left out. The Docker Compose plugin reaches runwhp through the Engine API,
which had the routes its watch uses, and gained one fix.

- **What Docker Compose does.** Compose 5.8.1 with Docker 29.10 in WSL,
  behind a proxy logging its API calls, was asked how its watch batches,
  syncs, ignores and rebuilds, what attached `up` prints as containers
  are made again, restarted or left out, and in which order `up` replaces
  a container. The Compose plugin on Windows was run against iteration
  46's API. [Findings](findings.md) has it; [gaps](gaps.md) the
  differences left.
- **Watching folders.** A watcher of its own, `internal/dirwatch`, reads
  a folder's changes, its subfolders' included, with
  `ReadDirectoryChangesW`, takes a rename as the old name's removal and
  the new one's change, reads the whole folder again when Windows loses
  changes, and gathers them until 500 ms pass without one. It is tested
  on ReFS and NTFS.
- **`watch`.** compose-go's `develop.watch` becomes rules with a matcher
  of Compose's editor files, `.git`, the build context's `.dockerignore`,
  `ignore` and `include`, and Compose's refusals. `runwhp compose watch`
  `up -d`s the services, unless `--no-up`, then acts on each batch, one
  service at a time: `rm -rf` and a tar upload to each container for
  `sync`, a restart, an exec of the rule's command, or a build and the
  service made again alone, `--prune` removing the old image's layers.
  `up --watch` runs it beside the containers' output, its lines marked
  with Compose's green `⦿`.
- **Attached `up`.** It looks at the store every 200 ms, every 10 while
  it replaces a container, and follows each run of each container of
  the services it attaches to on its own, so a container made again,
  restarted by its policy or by `compose restart`, or scaled up after it
  started keeps printing, its exit lines in Docker Compose's order and
  words. `--attach`, `--no-attach` and `--attach-dependencies` choose the
  services, with Compose's refusals.
- **`restart: true`.** Before `up` makes a service again, it stops the
  services that depend on it so, with their members, and starts them
  after it, as Compose does.
- **Replacing a container.** `up` makes the replacement first, as
  Compose 5 does, under `ID12_NAME`, then stops the old, removes it,
  and renames and starts the new. A created container used to park,
  without a VM, while another held its port, so this alone gained
  nothing: a created container on a network of `network create`'s now
  boots, and takes its ports as it starts. A container with volumes, an
  `ipv4_address`, or in another's network is still stopped first.
- **The API's exec.** A second start of an exec answers as Docker 29's,
  200 and a stream frame when attached, 409 when not, so the Compose
  plugin's watch deletes files.
- **e2e.** Six tests: watch's actions, ignores, replicas, initial sync
  and rebuild; `up --watch` printing the rebuilt container; `--attach`,
  `--no-attach` and a restart during attached `up`; `restart: true`; the
  outage of a replaced service, under 400 ms; and the Compose plugin's
  watch through the API.

| | Iteration 46 | Iteration 47 |
| --- | --- | --- |
| One-file sync, write to the container seeing it, `watch` | none | 509 ms |
| The same, the Compose plugin through the API | 508 ms, deletes failing | 512 ms |
| 1,000 new files, then a marker: the marker seen | none | 628 ms |
| One-`RUN` rebuild, write to the new container's first line | none | 669 ms |
| A port-published service's outage, `up -d --force-recreate` | 605 ms | 46 ms |
| `compose up -d`, ten services | 663 ms | 651 ms |
| `run --rm -m 512m alpine:3.20 true` | 155.1 ms | 155.5 ms |

Medians of 20 syncs, 10 batches and rebuilds, 6 recreates, 10 `up`s and
100 `run`s (`out/bench/i47.sh`), the last three interleaved with iteration
46's build. Each watch figure holds the 500 ms of quiet Compose waits
for. The targets, a sync within 20 ms of the plugin's, a batch within 2 s
of the quiet, a rebuild within 2.0 s, an outage under 120 ms, `compose up`
within 3 % and `run` within 1.5 ms of iteration 46's, were met. A
service with a volume is down about 600 ms, as in iteration 46.

The matrix ran four times, and its last three passed whole: 319 tests
in each configuration besides nerdctl's six, with 2 skipped, and 312 on
WSL's kernel, with 9 skipped. The first failed:

- `TestDevcontainerCLI` at 1 vCPU: the dev container's `docker run --rm
  alpine echo nested` printed nothing, and exited 0. The
  docker-outside-of-docker feature relays Docker's socket to its user
  through socat, which closes a connection 0.5 s after one side shuts
  its writes, as the docker CLI's attach does before it starts the
  container; under the matrix's load the output came later. Docker 29 in
  WSL, through the same relay, loses output that comes 0.3 s on. The
  test reads the nested container's output from its logs.

## Iteration 48 results

Iteration 48 took on other platforms, as the user chose: images of
linux/arm64, arm/v7, arm/v6, riscv64, ppc64le and s390x run, pull and
build under QEMU's user-mode emulation, as on Docker Desktop, and
linux/386 natively. The store keeps one platform per tag, as Docker's own
does; the emulators are tonistiigi/binfmt's, pinned by digest; runwhp's
builder and buildx's both build other platforms. nerdctl was left out.

- **What Docker does.** Docker 29.10 on overlay2 in WSL, behind a proxy
  logging its API calls, was asked how it pulls, runs, creates, saves,
  loads, imports and builds images of other platforms, with its texts and
  statuses. WSL's own QEMU handlers, registered without `F`, cannot run a
  container's binaries, so the emulators' cost there was taken with
  tonistiigi's QEMU run by hand. buildx was run against iteration 47's
  API.
  [Findings](findings.md) has it; [gaps](gaps.md) the differences left.
- **Platforms.** `internal/platform` parses, normalizes and matches
  platforms as containerd does: `aarch64` is arm64, `armhf` arm/v7, an
  arm/v7 platform takes arm/v6 images, and the host is linux/amd64 at its
  CPU's level, v3 on the test machine. The store pulls one platform of an
  index; `load` takes `--platform`'s, else the host's, else the first;
  `import --platform` and `commit` give one; records hold any linux
  platform.
- **The emulators.** `internal/emulator` fetches the first layer of the
  pinned `tonistiigi/binfmt:qemu-v10.2.3-68`, nine static `qemu-*`, into
  the store as an ext4 disk of 78 MB, trying three times, as the kernel is
  fetched; `RUNWHP_EMULATOR` names a mirror or another image. gc keeps the
  pin's and those containers use, and `system prune` removes the others.
- **In the guest.** A container of another platform's image gets the
  emulators as the last partition of its layer disk; its init mounts
  `binfmt_misc` and registers eight handlers, flags `POCF`, before it
  enters the root, in under 10 ms. A member of another container's network
  copies its own platform's emulator to a tmpfs of the host's guest and
  registers it there, as its disk is unplugged when it ends; a handler
  registered already is fine.
- **`run`, `create` and `pull`.** `--platform` and
  `DOCKER_DEFAULT_PLATFORM` choose the image, which is pulled again when
  the tag's is of another platform, unless `--pull never`; Docker's
  warning, errors and `WARNING` status are printed as Docker prints them,
  and the emulators are fetched as the kernel is.
- **The Engine API.** create, pull, import, load, save and the classic
  build take `platform`, with Docker's 404 on a create whose platform the
  tag's image lacks, after which the docker CLI pulls.
- **compose.** A service's `platform:`, or `DOCKER_DEFAULT_PLATFORM` from
  the project's environment, reaches pull and create, and `up` pulls a tag
  of another platform again, as Docker Compose does; `build.platforms`
  builds the service's one platform, with Compose's text when it lacks
  it, and buildx's refusal of two.
- **runwhp's builder.** `--platform` sets the target and `TARGET*`; a
  stage's platform is its `FROM --platform`'s, or the build's, and a stage
  FROM a stage takes that stage's. `RUN` steps of a stage of another
  platform boot with the emulators. A base of another platform than its
  tag's image's is pulled into an unlisted base record, so that the tag
  stays the user's, as BuildKit keeps its bases apart; `system df` counts
  it with the build cache, and `builder prune -a` removes it. Cache keys
  for the host's platform are what they were. The image's platform is the
  one the build names, else its target stage's, as BuildKit's.
- **BuildKit's guest.** The worker lists the platforms of the
  `buildkit-qemu-*` its image bundles, which BuildKit runs steps through;
  runwhp's store serves a FROM only for the platform BuildKit resolves,
  which the worker passes it; and the moby exporter loads any platform,
  of an index the host's or the first, its progress naming which.
- **Inspect.** `runwhp image inspect` shows the image's variant, as
  Docker's does.
- **e2e.** Eight tests, on a mirrored alpine:3.20 of four platforms and
  the mirrored emulators: runs, exec, healthchecks and restarts of arm64,
  arm/v7 and 386 containers; pulls into one tag, with Docker's warnings
  and errors; save, load, commit, push and import; arm64 members of an
  amd64 container's network; builds with runwhp's builder and compose;
  compose's `platform:`; and the docker CLI and buildx.

| | Iteration 47 | Iteration 48 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 155.4 ms | 156.0 ms |
| The same, `--platform linux/arm64` | none | 173.7 ms |
| A busy loop of 1e6, arm64 | none | 23.3 s |
| Ten-`RUN` build, `--platform linux/arm64`, `--no-cache` | none | 1.23 s |
| The emulators' first fetch, 78 MB | none | 6.5 s |
| `compose up -d`, ten services | 702 ms | 672 ms |

Medians of 100 `run`s interleaved with iteration 47's build, twice, whose
mean is shown; 100 arm64 `run`s interleaved with amd64's (157.7 ms there);
10 loops, 5 builds, and 10 `up`s interleaved with iteration 47's
(`out/bench/i48.sh`). WSL's Docker took 22.2 to 24.2 s for the loop with
the same QEMU, run by hand, as its handlers cannot run a container's
binaries, and 2.93 s for the build with a buildx docker-container builder,
whose BuildKit runs the steps under its own QEMU, as Docker's own BuildKit
cannot. The targets, `run` within 1.5 ms of iteration 47's, an arm64 `run`
within 25 ms of amd64's, the loop under 25.6 s, the build no slower than
WSL's, and `compose up` within 3 %, were met.

The matrix ran 13 times, and its last three passed whole: 327 tests in
each configuration besides nerdctl's six, with 2 skipped, and 320 on WSL's
kernel, with 9 skipped. Of the ten before, runs 1, 5, 7 and 8 passed; each
of the others failed, under the matrix's load, for a cause found and fixed
but one:

- `TestComposeRecreateDowntime` at 16 vCPUs, twice. Its last probe of a
  round could miss, a 20 ms dial or a 500 ms read, though the service
  was answering again, and the round was taken for an outage of an hour:
  the outage is now the failed probes until the service answers again.
  Then a round of 443 ms among 187 and 340 ms passed the bound of 400 ms
  that tells making the replacement first from stopping the old first,
  about 620 ms unloaded against 50 now: the median round is now judged.
  Beside a guest spinning 16 vCPUs, iteration 47's build and this one are
  down alike, for seconds.
- `TestDockerCompose` at 1 vCPU, a race in runwhp. A container being
  created opened its volume's disk as it booted, but its state named the
  disk only once its guest was ready; another made at once that needed
  the volume, as Docker Compose makes db and backup, found the disk held
  by no container it could name, waited 3 s, and was left without a VM,
  so the volume was never made shared, and backup's start failed. The
  state now names the disks as the VM gets them. Beside a guest spinning
  16 vCPUs, two such creates at once left the volume unshared in 2 of 3
  rounds before, and in none of 6 after.
- `TestComposeUpDown` at 16 vCPUs asked the web service once, right after
  `up -d`, whose `Started` is httpd's start, not its listening, as with
  Docker: it now waits for an answer.
- `TestBuildRemote` at 16 vCPUs, in the test's `git clone`, and on WSL's
  kernel, in runwhp's own `git init` for a git context: "could not write
  config file ...: Permission denied". Something holding the files git
  has just written, as it can hold runwhp's store's, kept git from
  replacing its config. Both run git again then, up to three times.
- `TestDockerComposeWatch` on WSL's kernel: Compose's watch locks a
  project with a file of its PID in the user's
  `LocalAppData\docker-compose`, and leaves it when killed, as the test
  ends it; Windows had since given that PID to another process, and
  Compose refused the project. The test's Compose has a folder of its own,
  through `XDG_RUNTIME_DIR`.
- `TestRestartLeak` at 16 vCPUs restarted its container 41 times, not 50,
  in its 2 minutes: every test running then, eight, stopped for about 70 s
  together and then ended together, though the same tests had run side by
  side in the run before in seconds. Windows logged nothing then, and the
  page file had been used little. The last three runs sampled the host
  every 2 s; none stalled, and its free memory, down to 444 MB at the
  least, always recovered within seconds.

## Iteration 49 results

Iteration 49 took on compose's remaining commands, as the user chose,
with `publish` and reading `oci://` projects back; animated progress, a
parallel `compose build` and `compose bridge` were left out.

- **What Docker Compose does.** WSL's Docker 29.10 with Compose 5.8.1, and
  the Compose 5.7.1 plugin the e2e runs, through iteration 48's API, were
  run on a two-replica project for each command's output, errors and exit
  codes, and 5.7.1's source read for the rest; what it pushes for
  `publish` was dumped from go-containerregistry's in-memory registry.
  The plugin's eleven commands all worked through runwhp's API.
  [Findings](findings.md) has it; [gaps](gaps.md) the differences left.
- **Commands on one container.** `top`, `stats`, `cp`, `attach`, `export`,
  `commit` and `wait` find the service's containers, as `exec` does, and
  run runwhp's own commands on them: `cp` to every replica, `-` read once
  for all, from the first unless `--index`, one-offs with `--all`;
  `stats` with `-a`, `--aggregate`, `--all-projects` and `--no-trunc`;
  `wait` with Compose's line per container and `--down-project`.
- **`scale` and `volumes`.** `scale` is `up -d` of the services named,
  with their replicas, and what they depend on unless `--no-deps`;
  `volumes` lists the project's volumes, or those the services' running
  containers mount, as a table, JSON or names.
- **`events`.** The store is read every 200 ms and compared with what was
  seen, as the Engine API's events are, into create, start, die, pause,
  unpause, rename, health and destroy events in Compose's text or JSON;
  `--since` replays them from the containers' states and `--until` ends.
  Both watchers took a restart's die for nothing until the start after
  it; a container being booted again now shows its die at once. The
  Engine API looks at the store before it answers a pause, so that a
  pause and unpause sent back to back both show.
- **`publish` and `oci://`.** `internal/compose` builds Compose's
  artifact: the compose files, extended files, env files and image
  digests as inline layers, `env_file` and `extends.file` paths replaced
  in the YAML by their hashed names, the scalar alone where Compose
  rewrites to the line's end; OCI 1.1, 1.0, or 1.1 falling back to 1.0;
  `--app`'s index. Compose's prompts and refusals come first, with its
  keyword rules for secrets. A compose-go resource loader fetches
  `oci://` files through the store's registry options and `docker
  login`'s credentials, caches each digest under `compose\oci`, and `up`
  and `run` print the stack's place and variables and ask, as Compose's
  do, unless `up -y`.
- **Ending.** A `run --rm` at 16 vCPUs hung in `ExitProcess` in the
  matrix, as in iterations 36 and 44, and spun a core until Windows
  restarted; the test, waiting on it outside the e2e's 10-minute guard,
  held its configuration for 2.5 hours. runwhp and the containerd shim
  now end with `TerminateProcess`, which skips the DLLs' detach, where the
  access violation came, and the tests that interrupt a runwhp wait for it
  within the guard. A git context's submodule update that fails is tried
  again after `git submodule sync`, as git once took a submodule's
  relative URL against the clone's own directory.
- **e2e.** Eight tests of runwhp's compose, one per command or two, and
  publishing to an in-memory registry and running from it; the plugin's
  test runs its `stats`, `volumes`, `cp`, `export`, `commit`, `scale`,
  `events` and `wait` through the API; and the plugin and runwhp each read
  what the other published.

| | Iteration 48 | Iteration 49 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 153.1 ms | 153.7 ms |
| `compose up -d`, ten services | 645.4 ms | 644.0 ms |
| `compose top`, ten services | none | 118 ms (plugin 189 ms) |
| `compose stats --no-stream`, ten services | none | 624 ms (plugin 751 ms) |
| An event after its stop or start | none | 135-145 ms, at most 236 ms |
| `compose publish --with-env` | none | 125 ms (plugin 386-524 ms) |
| `compose -f oci:// config`, cold and cached | none | 116 and 115 ms (plugin 379-514 and 377-510 ms) |
| `compose config` of the same files on disk | | 108 ms |

Medians of 20 `run`s interleaved with iteration 48's build; the mean of
the medians of two runs of 40 `up`s interleaved with it, one 2.3 % faster
than iteration 48's and the other 1.9 % slower; of 20 of the others
(`out/bench/i49.sh`), the plugin through runwhp's API on a pipe of its
own, against go-containerregistry's in-memory registry. The plugin's
publish and reads took 380 ms before Windows restarted and 510 to 524 ms
after, runwhp's the same both times. The targets, `run` within 1.5 ms of
iteration 48's, `up` within 3 %, `top` and `stats` no slower than the
plugin's and an event within 300 ms, were met.

The matrix ran four times, and its last three passed whole: 336 tests in
each configuration besides nerdctl's six, with 2 skipped, and 329 on WSL's
kernel, with 9 skipped. The first failed twice, for causes fixed:

- `TestVolumeAfterHardStop` at 16 vCPUs: its `run --rm` hung in
  `ExitProcess`, as above, and held the configuration for 2.5 hours, until
  the test binary's timeout; Windows had to restart to end the process.
- `TestBuildRemote` at 16 vCPUs: git took the submodule's `../mod.git`
  against the clone's own directory, not against origin, and found no
  repository there.

A run before those, on a build made with Go 1.27.4 by mistake, failed
`TestBuildOutput` in every configuration, for the symlink in
[Findings](findings.md); it is not counted.

## Iteration 50 results

Iteration 50 took on more of the Engine API's clients, as the user chose:
Testcontainers for Java and for Node, each with its core and four
modules, and Traefik's Docker provider. Testcontainers for Python and
.NET were left out.

- **Suites.** `test/clients/java` is JUnit 5 under Maven, on
  Testcontainers' 2.0.5 BOM. `test/clients/node` is `node --test` on
  Testcontainers 12.2.3 and its modules, from a lockfile. Each tests:
  - ports, env, labels and commands;
  - waits for a log line, HTTP, health and a port;
  - exec, copies in and out, binds of a Windows directory, and tmpfs;
  - a network with aliases, and an image built from a Dockerfile;
  - `exposeHostPorts`, logs and a memory limit;
  - PostgreSQL and MySQL by a query, Kafka by a record produced and
    consumed, and Redis by its protocol.

  Both pass on WSL's Docker 29.10.1. Two mistakes of their own were fixed
  there: Java's `withCommand(String)` splits on spaces, and mysql2 needs
  `allowPublicKeyRetrieval` for MySQL 8.4. Each starts Ryuk before its
  first timed start, and runs its tests in name order.
- **The engine's version.** Testcontainers for Java checks that it is
  1.6.0 or more, and runwhp gave its own, 0.20.0. `/version` and `/info`
  now give 29.9.0, the Docker release whose API runwhp serves; runwhp's
  own is a component in `/version`.
- **`exposeHostPorts`.** It gives containers `host.testcontainers.internal`
  at its sshd container's address, which on runwhp's default network is
  every container's own, and connects them to `bridge`. That name now
  reaches the host's loopback, as `host-gateway` does.
- **The default network.** Node's library makes a container with network
  aliases on the default network, then connects it to the aliases'
  network, which runwhp refused. Now:
  - a container that is not running moves from the default network to
    the one it joins;
  - one connected to the default network stays as it is;
  - one that is running is refused, with Docker's message where Docker
    has one.
- **Logs and memory.** Node's library asks for logs with `tail=-1`, which
  runwhp refused; it now reads it as all, as Docker reads any tail that
  is not a count. Confluent's Kafka image starts a JVM that commits
  1 GiB, which a guest booted on 256 MiB refused under the kernel's
  heuristic overcommit. A guest that grows now always overcommits, and
  `-m` still holds.
- **Discovery.** Testcontainers for Java finds the API through
  `DOCKER_HOST` or `docker_engine`. Found on `docker_engine`, it records
  its strategy in `~/.testcontainers.properties`. Node's finds
  `docker_engine` alone: its URL parser drops the `.` of
  `npipe:////./pipe/NAME`. The README says so, and runwhp writes nothing
  for either.
- **Traefik.** It follows the API's events, and lists and inspects the
  containers on each start, die and health status. Its first request to
  a container that had just started waited up to a second: runwhp's
  router answered ARP and routed frames from a snapshot of the network's
  directory up to 2 s old. A miss now has the directory read again and
  waits for it, about 10 ms. Traefik lists the containers, skipping
  those not running, before it follows events, so it misses one that
  starts in between, with Docker too. Under the matrix's load a compose
  project once started its whoami that late, and the e2e now starts
  Traefik after the whoami. runwhp's compose panicked on its warning
  that the store's API was not serving a container's socket; it warns
  now.
- **e2e.** `TestTestcontainersJava` and `TestTestcontainersNode` run the
  suites on a test's API, with Ryuk on, and wait for it to remove
  everything. `TestTraefik` runs Traefik with the docker CLI, and
  `TestTraefikCompose` with runwhp's compose and the plugin.

| | Iteration 49 | Iteration 50 | Docker in WSL |
| --- | --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 153.3 ms | 150.5 ms | |
| `compose up -d`, ten services | 672.3 ms | 681.9 ms | |
| Traefik routes a container, after its start returns | | 84 ms, p90 129 | 65 ms, p90 119 |
| Traefik drops it, after its stop returns | | 13 ms | 12 ms |
| Java: Redis's `start()` | fails | 203 ms | 453 ms |
| Java: PostgreSQL, MySQL and Kafka ready | fails | 1.31, 9.91 and 0.72 s | 1.90, 12.83 and 0.87 s |
| Java: the suite's 15 tests, Maven included | fails | 28.7 s | 57.3 s |
| Node: Redis's `start()` | fails | 265 ms | 382 ms |
| Node: PostgreSQL, MySQL and Kafka ready | fails | 1.50, 9.26 and 5.24 s | 2.48, 12.79 and 5.87 s |
| Node: the suite's 15 tests | fails | 29.9 s | 74.8 s |

These are medians (`out/bench/i50.sh`):
- of 30 `run`s and 15 `up`s, interleaved with iteration 49's build; the
  `up`s' mean was 0.9 % faster than iteration 49's;
- of 20 Traefik rounds, 3 s apart for its throttle, with a client keeping
  its connections;
- of 3 runs of each suite.

Docker's suites ran in maven:3.9-eclipse-temurin-21 and node:26. They
read Maven's repository and the node modules from C: over WSL's file
share, which slows their whole runs but not their starts.

The targets were met:
- `run` within 1.5 ms of iteration 49's, and `up` within 3 %;
- Redis's start no slower than Docker's, and the modules ready within
  1.25 times Docker's;
- Traefik routing and dropping within 1 s.

The matrix ran seven times, and its last three passed whole: 341 tests
in each configuration besides nerdctl's six, with 2 skipped, and 334 on
WSL's kernel, with 9 skipped. The first two failed, four tests between
them, each for a cause fixed:

- `TestTraefikCompose` at one vCPU: Traefik's list before it follows
  events, above. The e2e now starts Traefik after the whoami, and prints
  Traefik's log, the containers' states and the API's log when a route
  does not come.
- `TestComposePublish`: caching an `oci://` artifact renamed a file just
  written, which something on Windows still held, and failed with access
  denied. It now waits the hold out, as the store's renames do.
- `TestDockerCompose` on WSL's kernel: compose waited for a service to be
  healthy and was told it had no healthcheck. A container's start
  recorded it running, and its health starting a moment later; a client
  that inspected it between the two saw no health. Both are now recorded
  at once.
- `TestBuildx` at 16 vCPUs: a build's export failed with an I/O error in
  the builder, while both Testcontainers suites, the memory tests and the
  Dev Containers builds ran. Its cause is not proven. Sampled in the runs
  after, those tests together took the host's commit to 20.9 GiB of its
  21.3, with under 1 GB of memory free. The tests that fill gigabytes now
  wait for a share of 6 GiB, the Node suite runs alone, and a failed API
  test prints the API's and builder's logs. Peaks did not fall, 20.5 to
  21.2 GiB while the memory tests and the Dev Containers builds ran, but
  Windows manages the page file and grows it past that limit, as it did
  for a few seconds at 21.2.

The third and fourth runs passed whole, but came before the tests shared
memory that way, and are not counted.

## Iteration 51 results

Iteration 51 took on IPv6, as the user chose, over Kubernetes, host
networking and reliability loose ends. The user also chose IPv6 beyond
the host and IPv6-only networks, left the default network IPv4, and had
published ports fall back to IPv4.

- **Docker as the reference.** Docker 29.10.2 in WSL, with no
  `daemon.json`, set what runwhp follows: the subnets and addresses, the
  texts, inspect's fields, `/etc/hosts`, the sysctls, the DNS answers and
  the published ports. See [findings](findings.md).
- **The store.** A network has `IPv6`, `NoIPv4`, `Subnet6`, `Gateway6`
  and `IPRange6`, and an endpoint `IPv6`, all left out of the JSON when
  unset, so networks and containers made before read as IPv4.
  - Each store picks a ULA `/48` at random, once, and hands out its
    `/64`s lowest first, past those of other networks and the host's
    interfaces.
  - IPv6 reserves the subnet-router anycast address, the gateway and the
    auxiliary addresses.
  - An IPv6-only network's MACs take the last 32 bits of the address, and
    one that would match another container's or the gateway's is refused.
- **The switch.** The router carries IPv6 between guests by MAC and
  answers neighbour solicitations for peers, global and link-local, as it
  answers ARP. It drops duplicate address checks, router messages,
  redirects and multicast listener reports, and floods other multicast.
- **The stack.** gVisor's stack has IPv6 on such a network: the gateway,
  DNS on it, TCP and UDP beyond the host, the IPv6 gateway as the host's
  loopback with `host-gateway`, and ICMPv6 echo beyond it through
  `Icmp6SendEcho2`. It refuses the network's own subnets, other runwhp
  networks, loopback, link-local, multicast and IPv4-mapped addresses.
  AAAA answers for outside names wait on a check of the host's IPv6
  route, kept 10 s.
- **Published ports.** An IPv6 client is dialled to the container's IPv6
  address and, on a reset, to its IPv4 one. UDP takes the client's
  family.
- **The guest.** Init adds the IPv6 address over rtnetlink with
  `IFA_F_NODAD` and the default route through the gateway, sets
  `disable_ipv6` on interfaces without IPv6, and names the container in
  `/etc/hosts` at each address, at boot and on a live connect.
- **The front ends.** `network create --ipv6`, `--ipv4=false` and an IPv6
  IPAM configuration beside the IPv4 one; `--ip6` on `run`, `create` and
  `network connect`; `ip6=` in `--network`; IPv6 `--dns`; and the inspect
  fields, as the CLI, the Engine API and compose's `enable_ipv6`,
  `enable_ipv4` and `ipv6_address` give them. `--link-local-ip` and
  `link_local_ips` are still refused.
- **Found by the new tests, and fixed:**
  - UDP over IPv6 from the stack got no answer in a Linux guest: with
    checksums offloaded, gVisor left the checksum zero, which IPv6 forbids
    and Linux drops whatever the frame says. DNS at the IPv6 gateway,
    outside UDP and published UDP were affected. The stack fills it in.
  - A live connect to a network without IPv6 failed: the container's
    `/proc/sys` is read-only by then. Init opens the IPv6 sysctls as it
    starts.
  - Moving the default route failed where there was no IPv6 one to
    delete, which the kernel gives as ENOENT, not IPv4's ESRCH.
  - The docker CLI's `--ip` and `--ip6` given no `--network` were dropped
    rather than refused.
  - `compose up` made an `ipv6_address` service's replacement before
    stopping it, where the address is one VM's at a time.
- **e2e.** `test/e2e/netipv6_windows_test.go` has nine tests: dual-stack
  networks, IPv6-only ones, live connect, published TCP and UDP from
  `[::1]` with the fallback, the host's `::1` at the IPv6 gateway with
  ping6 and IPv6 `--dns`, isolation, 200 MB over IPv6, the docker CLI,
  and runwhp's compose and Docker Compose.

| | Iteration 50 | Iteration 51 | Docker in WSL |
| --- | --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 151.5 ms | 151.3 ms | |
| `compose up -d`, ten services | 638.2 ms | 654.1 ms | |
| `run --rm`, IPv4 network / dual-stack | | 159.0 / 157.9 ms | |
| 200 MB between containers, IPv4 / IPv6 | | 0.40 / 0.40 s | 1.39 / 1.37 s |
| ping between containers, IPv4 / IPv6 | | 0.79 / 0.82 ms | 0.15 / 0.15 ms |
| Published port from 127.0.0.1 / `[::1]` / `[::1]` through the fallback | | 6.5 / 6.5 / 7.0 ms | |
| 200 lookups of a container's name, A / AAAA | | 0.22 / 0.22 s | 0.32 / 0.32 s |

These are medians (`out/bench/i51.sh`, results in `out/bench/i51/`):
- of 25 `run`s and 20 `up`s, interleaved with iteration 50's build;
- of 20 `run`s on each network, interleaved;
- of 20 transfers, and 10 rounds of the others; a published port's
  figure is the median of 20 requests, each on a new connection, from Go.

The targets were met:
- `run` within 1.5 ms of iteration 50's, and `up` within 3 %, at 2.5 %;
- `run` on a dual-stack network within 3 ms of an IPv4 one;
- IPv6's transfer and ping within 10 % of IPv4's;
- a published port from `[::1]`, directly and through the fallback,
  within 2 ms of `127.0.0.1`;
- an AAAA lookup no slower than an A.

The matrix ran twenty-one times, and its last three passed whole: 350
tests in each configuration besides nerdctl's six, with 2 skipped, and
343 on WSL's kernel, with 9 skipped. The nine IPv6 tests ran in each,
WSL's kernel among them. Nine runs failed, each for a cause found, and
fixed but for one:

- `TestIPv6Publish` at 16 vCPUs: the test picked its UDP port by binding
  one and letting it go, and Windows then refused it to runwhp
  (`WSAEACCES`). It now has runwhp pick the port, and reads it back.
- `TestNetworkPortReuse` at 16 vCPUs: with the host saturated, the
  server's FIN came after nc's input ended, the guest closed first, and
  its socket waited in TIME-WAIT, which the test waited out past its
  time. nc reuses such a port at once, so the test waits only for the
  others.
- `TestComposeEvents` at one vCPU: the test gave `--until` in whole
  seconds, which cut off an event less than a second old.
- `TestBuildMountFrom`: a build ended with `STATUS_HEAP_CORRUPTION` in a
  step. Its cause is not known. The access violation in iteration 44's
  hang dump is in `RtlFreeHeap`'s free, so the two may be one; 1,539
  builds of 20 steps, three at once, did not show it again, and Go turns
  off Windows Error Reporting, so it left no dump. The e2e now turns it
  back on and keeps a runwhp's dump in `out/e2e-hangs`; no run since
  left one.
- `TestRestarting` everywhere, and `TestVolumeInUse` and
  `TestVolumeAfterHardStop`: that stress had left 30,000 build cache
  entries in the e2e store, which `container prune`, `system df` and the
  other prunes read whole, and the run was a third slower. They are
  pruned; the stress belongs in a store of its own.
- `TestBuildRemote` at one vCPU: `git init` could not replace the config
  it had just written, as iteration 48's clone could not, and is tried
  again.
- `TestComposeRecreateDowntime` at 16 vCPUs: beside an emulated build
  and Testcontainers' Java, the hypervisor ran at 100 % through all three
  rounds, a median of 404 ms against 400. Timed, it now runs alone.
- `TestComposeUpWatch`: `up --watch` said "Watch enabled" before its
  first read of the directories' changes, and missed a change made in
  between, so no rebuild came. compose watch and `up --watch` now say it
  once the watch is up, as Docker Compose does, and `up --watch`
  attaches only then.
- `TestNetworkContainerStopsWithHost` at 16 vCPUs: a container in
  another's network, starting again, read its host's record as exited,
  then found it gone, as `delete -f` stops a host and then removes it, and
  ended saying the host was exited. It now says the host is gone.
- `TestTestcontainersJava`: Kafka's container exited with 126 three
  times. It waits in a loop for its start script to appear and runs it,
  and init made the file at its name and then wrote into it what came
  from the host: run while still open for writing, exec refuses it. A
  file copied into a container is now written under another name and
  renamed once it is whole.
- `TestTraefikCompose` at 16 vCPUs: the test counted each answer by the
  whoami's hostname, its container's short ID, and any other by its
  status code, and one ID, 333631390334, read as a status. Statuses are
  now counted apart.

## Iteration 52 results

Iteration 52 took on host networking, as the user chose, over FreeBSD,
Kubernetes and reliability loose ends. The user chose Docker Desktop's
semantics, at layer 4, ports published on the loopback as `-p` publishes
them, cgroup BPF in init with no new dependency, and build steps and
nerdctl besides; `--uts host` was left out.

- **Docker as the reference.** Docker 29.10.2 in WSL set the texts, the
  warnings, inspect's and `network inspect`'s shapes, the files, and
  BuildKit's entitlement rules. See [findings](findings.md).
- **The store.** `host` is a built-in network, driver `host`, listed by
  `network ls` and refused as a name, as Docker's is. A container on it
  has `NetworkMode: host` and the default link, and `network connect`
  and `disconnect` refuse it with Docker's words.
- **The guest.** Init loads 13 cgroup BPF programs, assembled in
  `internal/hostnet` with no new dependency, while the root is mounted,
  and attaches them to the pod's cgroup as the container starts, waiting
  for them only before its process. They track listening TCP sockets
  and UDP sockets bound to a port of their own choosing in a hash map,
  and tell init through a ring buffer; init tells runwhp, in batches. A
  connect or UDP send to a loopback address and a port nothing in the
  guest serves goes to the gateway, and getpeername and recvmsg give
  back the address asked for. A listener on `127.0.0.1` alone gets a
  DNAT rule, with `route_localnet`. On a kernel without cgroup BPF, init
  reads `/proc/net` every 250 ms instead.
- **The host.** runwhp opens a listener pair on the publish addresses,
  `127.0.0.1` and `::1` unless `RUNWHP_PUBLISH_ADDRESS` names others, for
  each port as it comes, and closes it as it goes, up to 1,024 ports. A
  port the host has stays the container's, and the log says so.
- **The front ends.** `--network host` on `run` and `create`, the API's
  `NetworkMode: "host"`, compose's `network_mode: host`, with `-p`
  discarded and the rest refused as Docker does; the hostname is the
  host's and `/etc/hosts` Docker's.
- **Builds.** `RUN --network=host`, granted by `--allow network.host`,
  and `build --network host`, for every step, in runwhp's builder and the
  API's classic one, compose's `build.network` and `entitlements`
  included; the cache tells such steps apart. In BuildKit, runwhp's
  buildkitd moves each `network=host` step into a cgroup that has the
  programs.
- **nerdctl.** `--annotation io.runwhp.network=host` puts a shim
  container on the host network.
- **Found, and fixed:**
  - A UDP server bound to a port in the guest's ephemeral range went
    unpublished: the programs took any such socket for a client's. The
    bind program now marks the sockets bound to port 0 instead.
  - The guest's connection tracking table held 2,048 connections, and
    once nftables' NAT is in use every connection stays in it 120 s after
    it closes, so 5,000 connects to a container's own server, on a
    user-defined network since iteration 26, timed out after about
    2,200. Init raises it to 262,144.
  - `--network host` first cost 5 ms of a boot: init attached the
    programs before entering the root, and runwhp probed the host's IPv6
    loopback for the publish addresses. Both are off the boot's path now.
- **e2e.** `test/e2e/nethost_windows_test.go` has 13 tests: publishing,
  TCP and UDP, on `0.0.0.0`, `::` and `127.0.0.1` alone, and withdrawal;
  `localhost` to the host's `127.0.0.1` and `::1`, the container's own
  listener first, UDP, and getpeername; two containers through
  `localhost`; a port the host has; the files, refusals, inspect and
  network commands; a member; the docker CLI, docker-py, runwhp's compose
  and Docker Compose; runwhp's builder, the classic one and buildx; the
  connection tracking room; and nerdctl.

| | Iteration 51 | Iteration 52 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 154.9 ms | 153.1 ms |
| The same, default network / `--network host` | | 153.5 / 156.0 ms |
| A `listen()` to the host's first connect / a close to the host's first refusal | | 0.72 / 0.68 ms |
| A request to a host server at `localhost` on the host network / through `host-gateway` | | 1.53 / 1.43 ms |
| Connect, accept and close within the container: default network / host network / host network, server on `127.0.0.1` alone | | 24.9 / 27.2 / 31.7 µs |
| A request on a new connection to a published port: host network / `-p` | | 1.72 / 1.69 ms |
| 200 MB from a published port: host network / `-p` | | 136 / 133 MB/s |

These are medians (`out/bench/i52.sh`, results in `out/bench/i52/`):
- of 30 `run`s, interleaved with iteration 51's build, and 60 on each
  network, interleaved;
- of 50 listens, timed with `QueryPerformanceCounter`, less half a
  round trip of the container's stdin and stdout;
- of 15 samples of 200 requests, and of 2,000 connections, from Python
  in the container;
- of 20 samples of 20 requests, and 20 transfers, from Go on the host,
  to busybox `nc`.

The targets were met:
- `run` within 1.5 ms of iteration 51's;
- `--network host` within 3 ms of the default network, at 2.5 ms, and
  0.9 ms by the mean;
- a port published within 5 ms of the `listen()`;
- a request to the host at `localhost` within 0.2 ms of `host-gateway`;
- a connection within the container under 5 µs slower than on the
  default network;
- a published port within 5 % of `-p`, at 2.2 %.

What is left of the boot's cost is the attach: each attach type turns a
kernel static key on, which patches the guest kernel's text with IPIs to
every vCPU, 4 to 10 ms in all, mostly while the root is prepared.

The matrix ran four times, and its last three passed whole: 362 tests
in each configuration besides nerdctl's seven, with 2 skipped, and 355 on
WSL's kernel, with 9 skipped. The 12 host network tests ran in each, WSL's
kernel among them, and nerdctl's in each of its four. The last run took
537 s on WSL's kernel against about 395, as its two Dev Containers builds
with the `common-utils` feature, which installs packages from the
internet, took 204 and 214 s at once, against 22 to 48 s in the other
eleven; both passed, and kept no log of where the time went. The first
run failed, for causes found and fixed:

- `TestDockerRun` and `TestComposeRefusals` everywhere: they still took
  host networking for what runwhp refuses. They take `--pid host` and
  `ipc: host` now.
- `TestComposeWatch` on WSL's kernel: `compose watch` opened a file as
  the test renamed it over another, as an editor saves, and failed with
  a sharing violation. It opened the files it syncs without sharing
  deletes, which fails such a rename too while the file is open. It
  shares them now, leaves out a file gone since it was listed, and keeps
  the sync whole for a file cut short as it is read.

## Iteration 53 results

Iteration 53 took on Kubernetes in containers, as the user chose, over a
PID 1 iteration of its own, daemon and Windows loose ends, and CLI and API
parity. The user chose kind and Testcontainers' k3s module, Java's and
Go's, a PID namespace for every container, as Docker gives one, and
`--init` besides; `--pid host`, a `runwhp kubernetes` command and
LoadBalancer services were left out. As the iteration went, the user
chose that privileged containers' guests boot with all their memory, and
that memplug's blindness to a thrashing page cache be fixed now.

- **Docker as the reference.** Docker 29.10.2 in WSL set PID 1's answers,
  `--init`'s, `reboot`'s statuses and `/dev/console`'s, and kind 0.33.0
  on it the timings. See [findings](findings.md).
- **PID 1.** Init clones the container's process into a PID and a mount
  namespace of its own; the child makes `/` a slave, mounts the
  namespace's procfs, and replays Docker's `/proc` masks over it. An
  `exec` joins the PID namespace on a locked thread and the mount
  namespace in its fork child, as its first step. A member's process is
  PID 1 of its own namespace too. `top` still lists the guest's PIDs.
- **`--init`.** runwhp-init answers to `docker-init` and is bound
  read-only at `/sbin/docker-init`; it runs the command in a process
  group of its own, passes it every signal tini passes, reaps, and exits
  as the command does. The CLI's `--init`, the API's `HostConfig.Init`,
  given back by inspect as Docker gives it, and compose's `init: true`
  take it; runwhp's hidden guest-init flag is now `--guest-init`.
- **CAP_SYS_BOOT.** A reboot from a PID namespace below init's ends that
  namespace's PID 1, so init no longer drops CAP_SYS_BOOT: `--cap-add
  SYS_BOOT`, `ALL` and `--privileged` give it, and `reboot -f` ends the
  container with 129, `halt -f` and `poweroff -f` with 130.
- **systemd's needs.** `/dev/console` is the pty's slave with `-t`. A
  container with CAP_SYS_ADMIN may remount `/sys` read-only, as kind's
  entrypoint does: init writes the guest's sysfs through one of its own.
  Init keeps a slave of the pty open until the process ends, so output
  goes on while the process has none open, as systemd's console lines do.
- **Kubernetes' needs.** Binds of `/lib/modules` give the guest kernel's,
  an empty directory, and of `/sys/fs/cgroup` the container's own cgroup,
  as K3sContainer binds it. Kernel `6.18.64-5` adds iptables' matches and
  targets kube-proxy and kindnet use, conntrack labels and netlink,
  nftables' reject, numgen, fib and queue, ipsets and VXLAN; CI's build
  is byte for byte the local one.
- **Memory.** A privileged container's guest boots with all its memory:
  kubelet sized kind's node at the 745 MiB a growing guest had at start,
  and it stayed NotReady. An idle privileged alpine holds 239 MiB rather
  than 89, and runs in about 172 ms rather than 140. Init also reports the
  container's page cache refaults, and at 4 MiB a second a crossing of
  `memory.high` grows the guest whatever is available, and the guest is
  not counted idle; a 600 MiB file re-read in a 2 GiB guest made it grow
  in 0.6 s, where it stayed on 233 MiB.
- **Found, and fixed:**
  - kindnet's network policies failed with EOPNOTSUPP: they set a
    conntrack label, and the kernel had no `NF_CONNTRACK_LABELS`.
  - systemd's console lines stopped reaching the log once journald had
    its output: a pty master reads EIO whenever no slave is open.
  - kind's entrypoint could not remount `/sys` read-only: init held files
    of the guest's sysfs open for writing.
  - `run --init` cost 7 ms: docker-init's subscription to every signal
    made 64 round trips to a thread of Go's own, each waking another
    vCPU. docker-init holds its threads on one CPU while it subscribes.
  - Testcontainers' K3sContainer was refused its bind of `/sys/fs/cgroup`.
- **e2e.** `test/e2e/pid1_windows_test.go` has `TestPID1`, `TestInit`,
  `TestInitClients`, `TestSystemdBoot` (kind's node image to
  `multi-user.target`) and `TestS6Overlay`; `TestSysBoot`,
  `TestPrivilegedSysReadOnly`, `TestMemoryPrivileged` and
  `TestMemoryThrash` are new, and `TestConsoleTTY` and `TestBindSources`
  grew. `test/e2e/kube_windows_test.go` has `TestKind`, of two nodes;
  the Java and Go client suites have k3s tests. The tests that stop,
  signal or kill a PID 1, in 14 e2e files and both client suites, were
  changed to Docker's answers: a trap, `--init`, or the timeout.

| | Iteration 52 | Iteration 53 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 153.3 ms | 154.1 ms |
| `exec` of `true` | 69.2 ms | 68.2 ms |
| `run --rm --init -m 512m alpine:3.20 true`, beyond `run` | | 2.4 ms |
| kind, one node: create / nodes Ready / delete, runwhp | | 13.5-13.8 / 28.6-30.2 / 0.7-0.8 s |
| The same on WSL's Docker | | 14.6-15.9 / 30.6-31.5 / 1.3 s |
| kind, two nodes: create / nodes Ready | | 21.0-25.7 / 32.3-38.2 s |
| `kind load docker-image` of two images into two nodes | | 2.9 s |
| Testcontainers' K3sContainer test, Java / k3s test, Go | | 15.3 / 21 s |

These are medians (`out/bench/i53.sh`, results in `out/bench/i53/`), of
100 `run`s interleaved with iteration 52's build and of 100 with and
without `--init`, and of 40 `exec`s interleaved; kind's are each run of
`out/_spike/i53/kindtime.sh`, after a first cold one, and on WSL's Docker
of `kindwsl.sh`.

The targets were met:
- `run` within 1.5 ms of iteration 52's, at 0.8 ms;
- `exec` within 0.5 ms, at -1.0 ms;
- `--init` within 3 ms, at 2.4 ms;
- kind's single-node create within 1.5 times WSL's Docker's, at 0.9.

The matrix ran eight times, and its last three passed whole: 373 tests in
each configuration on runwhp's kernel besides nerdctl's seven, with 2
skipped, and 363 on WSL's kernel, with 12 skipped. The kind, k3s, PID 1,
`--init`, systemd and s6-overlay tests ran in each configuration on
runwhp's kernel; on WSL's, kind, the k3s tests and `TestMemoryThrash`
skip, as its netfilter pieces are modules. A configuration took 372 to 452 s on runwhp's kernel and 408 to 416 on
WSL's, against 329 to 427 in iteration 52's last runs: kind and the k3s
tests take most of the tests' memory budget for a minute or so, and the
tests that need it wait. The first two runs passed as well; the three
between them and the last three failed, for causes found and fixed:

- `TestS6Overlay` on 16 vCPUs (m53-3): stop took 5.2 s, beyond the
  test's 5. s6-overlay's shutdown takes some 3 s of its own, 3.4 s on
  Docker 29 and 3.2 on runwhp; the test now checks that s6 ends the
  container with 0 before stop's timeout. The plan's target, a stop
  within a second or two, holds for systemd, which halts in 0.85 to
  0.89 s, and not for s6-overlay, on Docker either.
- `TestSharedVolumeSQLite` on 16 vCPUs (m53-4): a volume's server was not
  ready after 30 s, while the host's processors ran at 96 to 100 % and it
  paged, with no log left to say why. This iteration's runs had under
  2 GB of the host's memory free a tenth of the time, where iteration
  51's had 1.3 %: a privileged container's guest keeps its page cache
  while it works, and kind and k3s are new. Docker in Docker and
  BuildKit's container driver now take 1 GiB of the tests' memory budget,
  and a failed test of a shared volume logs its server's log.
- The default configuration hung for its 2.5 hours (m53-5): `TestKind`
  took 5 GiB of the budget before it took its place among the parallel
  tests, and waited for a place that tests waiting for memory held. It
  now takes its place first.

## Iteration 54 results

Iteration 54 took on CLI and API parity, as the user chose, over memory
density, daemon and Windows loose ends, and build parity. The user chose
filters and prunes, the container options the API refused, and runwhp's
CLI with Docker's command names and Go templates; registries and logs
were left out. They chose that `--volumes-from` refuse a volume a running
source has to itself, with a hint to restart it; that the commands with
Docker's names switch to Docker's exact output, `list` and `state`
staying runwhp's; and that `--link` on runwhp's default network be
refused, pointing to `network create`.

- **Docker as the reference.** Docker 29.10.2 in WSL, with its classic
  store, set the texts, shapes, exit codes and filters; its outputs are
  the unit tests' goldens, in `cmd/runwhp/testdata/docker29`. See
  [findings](findings.md).
- **Filters and prunes.** `gc.Filter` holds `until`, `label` and
  `label!`, which the container, image, network, volume and build-cache
  prunes apply, through the Engine API and runwhp's own `--filter`, with
  Docker's keys per kind, texts and refusals; `system prune` splits them
  by kind. Build prune takes Docker's space limits, freeing the cache
  used longest ago first. Container lists take `before`, `since`,
  `publish`, `expose` and `is-task`, image lists `until`.
- **`--link`** is a name in the linking container's endpoint, which its
  runwhp's DNS answers with the target's address on a network the two
  share, looked up as it is asked, as Docker 29's links work on its
  user-defined networks. The CLI, the API's `HostConfig.Links` and
  endpoint `Links`, Docker Compose's `links`, `external_links` and
  `compose run`'s, and runwhp compose's take it.
- **`--volumes-from`** turns the source's mounts back into mount
  specifications, put before the container's own; the volume claim
  already shared a volume a created container's VM held and refused one
  a running container held, with a hint to restart it.
- **`--mac-address`** sets an endpoint's MAC, which ARP and neighbour
  answers, the directory and link-local addresses follow; the router's
  drop of frames to MACs not of `02:42` now asks the directory first.
  The default network's device takes it too.
- **`--cpuset-cpus`** gives the guest a vCPU for each CPU named, unless
  `--cpus` asks fewer, and sets each vCPU thread's group affinity to the
  set before it runs; `update` repins them live and has init narrow the
  container's cgroup. `--cpuset-mems` is checked against the host's NUMA
  nodes.
- **`--domainname`** is set in the container's UTS namespace, with the
  FQDN in `/etc/hosts`.
- **Docker's output.** `internal/dockerfmt` writes Docker's tables, JSON
  lines and templates, with docker/cli's template functions and tab
  writer, from the API's types; `ps`, `rm`, `inspect`, `info`, `version`
  and `events` are new commands, the `container`, `image` and `system`
  groups take Docker's subcommands, `stats -a` lists every container, and
  short flags combine.
- **Found, and fixed:**
  - Network names of one character were refused, which Docker allows,
    and a bad name answered 500 rather than 400.
  - runwhp's `inspect` of an image gave a size of 0.
  - A filtered image prune swept every layer nothing listed, 51.6 MiB of
    them in the e2e store for a `label=` filter that matched no image; a
    filtered prune now removes only its images' layers.
  - The matrix found that a `list` right after runwhp was killed could
    leave its `--rm` container behind: Windows signals a killed process's
    end before it has closed all its handles, and the container's lock
    was still held. Once the runwhp a container's state records has
    ended, `list` waits up to 2 s for its lock.
  - The matrix found that a BuildKit step on host networking could fail
    in a guest of 16 vCPUs, and runwhp-buildkitd crash: the BPF verifier
    gives up with EAGAIN on a pending signal, as Go's runtime preempts
    with SIGURG, and the failed load then closed a nil value. Loads are
    tried again, as libbpf's are. The bug came with iteration 52.
  - A TestDockerCLINames comparison failed when docker/cli's own order of
    an image's names changed, which it takes from a Go map.
- **e2e.** `test/e2e/filters_windows_test.go` has `TestPruneFilters` and
  `TestListFilters`; `test/e2e/options_windows_test.go` has `TestLink`,
  `TestComposeRunLinks`, `TestVolumesFrom`, `TestMacAddress`, `TestCPUSet`
  and `TestDomainname`; `test/e2e/cliparity_windows_test.go` has
  `TestDockerCLINames`, which compares runwhp's commands with the docker
  CLI's on one store. The tests that read the old tables of `images`,
  `stats`, `network ls`, `volume ls`, `system df` and `container ls` were
  changed to Docker's.

| | Iteration 53 | Iteration 54 |
| --- | --- | --- |
| `run --rm -m 512m alpine:3.20 true` | 153.3 ms | 154.4 ms |
| `exec` of `true` | 67.7 ms | 68.7 ms |
| `runwhp ps -a` / `list`, 50 containers | | 75.3 / 75.1 ms |
| `runwhp inspect` / `state` | | 66.9 / 67.7 ms |
| A `--link` name / a network alias, looked up in a guest | | 1.57 / 1.60 ms |
| `--cpuset-cpus 2,5`, two vCPUs spinning: CPUs 2 and 5 / their share of the added load | | 100 % / 92-95 % |
| runwhp.exe | 28.7 MB | 34.5 MB |

These are medians (`out/bench/i54.sh`, results in `out/bench/i54/`): of
100 `run`s interleaved with iteration 53's build, and of 100 `exec`s;
of 30 each of `ps`, `list`, `inspect` and `state`; of 8 samples of 1000
lookups each; and of `typeperf`'s per-CPU counters over 8 seconds, three
runs.

The targets:
- `run` within 0.5 ms of iteration 53's: borderline. Five runs gave
  +4.5 (40 runs, the first), +0.6, +1.0 and +1.1 ms, and five builds
  interleaved, from iteration 53's through this one's commits, +0.1 ms,
  with no commit standing out; `inittrace` puts the template packages'
  init at 0 ms.
- `exec` within 0.5 ms: missed, at about 1 ms in two runs, though the
  means were +0.2 and +0.8 ms and `runwhp help` starts as fast as before.
- `ps -a` within 10 % of `list`, at 0.3 %, and `inspect` within 5 ms of
  `state`, at -0.8 ms: met.
- A link within 0.1 ms of an alias, at -0.03 ms: met.
- At least 95 % of the guest's time on CPUs 2 and 5: CPUs 2 and 5 ran at
  100 % throughout, and the vCPU threads' affinity is exactly those two,
  but the share of all the host's added load on them came to 92 to 95 %,
  as the counters cannot tell the guest's load from the host's noise.

The matrix ran clean three times in a row (m54-4 to m54-6), each with
the default kernel, one vCPU, 16 vCPUs and WSL's kernel, and nerdctl in
each: 407 tests passed and 2 skipped with runwhp's kernel, 397 and 12
with WSL's, and nerdctl's 7 every time. Runs took 377 to 391 s by
default, 378 to 391 s with one vCPU, 467 to 499 s with 16 and 414 to
424 s with WSL's kernel, against iteration 53's 372 to 524 s. Before
them, m54-1 failed the `--rm` lock and image order tests and m54-3 the
BuildKit host network test, each fixed as above, and m54-2 ran clean.
One attempt at m54-5 was stopped with the shell that started it, with
no test failed, and was run again.

## Iteration 63 results

Iteration 63 was about release and install, as the user chose, over images and
registries, what Docker's commands still lack, and a fourth part of FreeBSD.
Of the ways to ship it the user chose a GitHub release with a zip, a line of
PowerShell and a setup.exe, and neither winget nor Scoop; that releases stay
unsigned for now, with what an antivirus may do about it explained; that the
installer offer to turn the hypervisor on; and that releases be tried on
GitHub's Windows. A find of the nightly fuzzing came first.

- **The fuzz find.** FuzzDevice had ended with nothing but "exit status 2",
  which is how Go ends an input that takes over 10 s. A guest says how far it
  has filled a queue by a counter, and the block device believed one that was
  further ahead than the queue is long: it went over the same requests up to
  65,535 times, 4.7 s for the input found. Such a queue is refused now, as
  Linux's own devices refuse it. Only that guest's own runwhp was kept busy.
- **The layout.** Each version has a folder of its own, since a container's
  runwhp reads its guest's init from beside itself at every restart, and an old
  runwhp must not boot a new init. `bin\runwhp.exe`, which is on PATH and in
  the daemon's task, is a hard link to the version in use. The plan had a
  junction there, which made every start of a process 3 ms slower: `exec` took
  2.9 ms more. A hard link costs nothing, and is changed by two renames, about
  0.1 ms apart.
- **`runwhp setup`** does all the installing; the script and setup.exe bring
  the files and call it. It checks them against `SHA256SUMS`, adds one entry to
  the user's PATH, leaving the rest and its variables as they are, starts an
  older version's daemon and Engine API anew, says which containers are on
  older versions still, and deletes versions nothing runs from.
- **Removal** refuses while containers run, unless told to stop them, and
  keeps the store unless told `-Purge`, since volumes are in it.
- **The check** tells apart the feature being off, on but waiting for a
  restart, virtualization off in the firmware, a hypervisor that did not start,
  a virtual machine without nested virtualization, and Windows on Arm. It asks
  the registry first, as WMI takes 2 to 4 s. `runwhp check` also names files
  that are gone from beside runwhp, and says that an antivirus may have taken
  them. Nothing in runwhp was changed to avoid being detected.
- **The release.** `release/build.sh` makes the same bytes on Windows and on
  Linux, from a full clone or a shallow one. Go's own stamp of the commit
  depends on which tags a clone has, so runwhp has one of its own. GitHub's zip
  of 0a07dec was byte for byte the one built here. A tag `v*` makes a draft,
  with attestations, that a person publishes.
- **Found, and fixed, on the way:**
  - `run` on a PC without the hypervisor downloaded the kernel and the image
    first, and then failed with the name of a DLL.
  - With runwhp in a folder of Žofie's, `runwhp check` said that an antivirus
    had taken the daemon's program, and removal would have left its scheduled
    task: `schtasks` prints a task in the console's code page, which has no Ž.
    The Task Scheduler itself is asked now. TestInstallDaemon found it, which
    the user ran, as it registers a real task.
- **Tests.** Odd values of PATH, links repointed, each cause of the check from
  answers given it, sums that do not match and a tag against the version in
  unit tests; TestInstall, InstallUpgrade, Uninstall, InstallScript,
  InstallDaemon and NoHypervisor in the e2e suite, each with a folder and a
  registry key of its own, never the user's PATH; and `RUNWHP_E2E_EXE`, with
  which any test runs from an installed copy.

Checks; the numbers are in `out/bench/i63/results.txt`:
- The fuzz input takes 0.00 s, for 4.7, and is in the corpus. FuzzDevice ran 30
  minutes, 3.8 million inputs, with nothing found: met.
- Against iteration 62's build, in pairs: `run --rm` 0.34 ms more in the mean,
  give or take 1.55, and installed 0.58 less, give or take 1.50 (150 pairs);
  `exec` 0.02 less in both, give or take 0.24 (250). For 1 ms: met for `exec`;
  for `run` the means are within it, and the spread is wider than it.
- Setup from an unpacked zip takes 0.5 s, for 5: met. Among the matrix's tests
  it mostly takes 1 to 2 s with an Engine API to start anew, 4.4 at most in the
  clean runs, and 7.8 once in m63-3 with 16 vCPUs a guest, on a host with no
  processor to spare.
- With the hypervisor taken to be off, `run`, `create`, `build`, compose and
  `check` each say what is wrong and what to do within 3 s, and nothing is
  downloaded: met.
- An upgrade with four containers running stops none, and one that its policy
  restarts then boots its own version's init, where the new version was built
  without one on purpose. Containers of both versions share a volume. The
  Engine API is the new version's as setup ends, and so is a daemon that a real
  scheduled task started, with setup taking 2 s in all, for 5: met.
- Removal leaves the store and the user's PATH byte for byte: met, for the
  stand-in key the tests use, and for the real PATH on GitHub's runner.
- One commit built here, in WSL and on GitHub: the same files: met.
- GitHub's `windows-2025` runner has a hypervisor. In Windows PowerShell 5.1 and
  in PowerShell 7 it installed by script, ran containers, installed setup.exe
  over that, was refused removal while a container ran, and removed runwhp.
- A tag, v0.63.0-rc.1, made a draft there whose zip was the one built here, with
  attestations that name its commit. Fetched from it, `install.ps1` took 2.7 s
  and setup.exe over it 4.9 s, and removal left the PATH it had found.

The matrix ran clean four times in a row (m63-4 to m63-7), the last on the final
code; the three before it lack the fix to how a scheduled task is read, which
only `check`, `daemon status` and removal use. Each ran with the default kernel,
one vCPU, 16 vCPUs and WSL's kernel, and nerdctl in each: 435 tests passed and 3
skipped with runwhp's kernel, 398 and 40 with WSL's, and nerdctl's 7 every time.
Runs took 601 to 634 s by default, 571 to 619 s with one vCPU, 759 to 855 s with
16 and 521 to 538 s with WSL's kernel, against iteration 62's 564 to 605, 537 to
586, 763 to 797 and 478 to 486: the install tests build several runwhps, and run
containers of them, beside the others. The default configuration then ran clean
from an installed release too, once the tests looked for its files among its
version's.

The runs before them, and what they brought out, all of it in the tests:
- m63-1, TestInstallUpgrade with one vCPU: it ends a container by an `exec`,
  and the container may be gone before that `exec` has said so.
- m63-3, TestNetworkPortReuse with 16 vCPUs, which earlier iterations saw fail
  for other reasons: the container had closed its connection first, 0.58 s
  after its guest booted. Linux marks a connection's last timestamp in whole
  seconds of uptime, takes 0 for none, and does not reuse a port for 60 s
  without one. Closing first within the first second has the next connection
  refused every time, 16 of 16, and after it never. The test starts later now,
  and [gaps](gaps.md) has it.
- m63-2 was clean.

**Not tried:** turning the Windows Hypervisor Platform on for real, and what
follows the restart it needs. It is on already both here and on GitHub's
runner; the tests have a stand-in answer that it is off.

## Iteration 62 results

Iteration 62 went on with FreeBSD containers once more, as the user chose, over
release and install, images and registries, and what Docker's commands still
lack. Of what was left the user chose all four parts, `build`, `diff` and
`commit`, networks, volumes and faster host folders; that volumes be shared
through the server Linux containers have, rather than UFS ones served live;
and, on top, the slow first `pkg install` and giving deleted space back.

- **Host folders.** A request no longer goes over a network device. Init puts
  it in memory it shares with runwhp and writes to an I/O port, and the
  answer is there as that ends: a look-up takes 0.03 ms rather than 0.35. The
  kernel is FreeBSD's own still, and needs no driver for it. A directory's
  listing brings its files' attributes with it, which the host answers the
  look-ups that follow from. What may take long goes the old way.
- **`diff` and `commit`.** The guest has the image's root as another disk, and
  init compares the two trees by number, generation and change time.
- **`build`.** Each step runs in a FreeBSD guest, and the disk it leaves is the
  root of the next, over the one before: nothing is unpacked again. The image
  built runs at once, and one built on another needs only its own layers
  unpacked. `RUN` has cache, tmpfs, secret and read-only bind mounts.
  BuildKit's own builder refuses a FreeBSD `RUN`, and says what to use.
- **Volumes.** A FreeBSD container reaches a volume for Linux through whatever
  guest serves it. Its open flags and lock types, which FreeBSD numbers
  otherwise, are translated in runwhp beside it, as a server may be an older
  runwhp's. A volume nothing has used yet is UFS, for one container, until a
  second one is made with it.
- **Networks.** The network device is found on the bus as it is plugged in,
  given to the container's jail, and let go of again; default routes and
  `/etc/resolv.conf` follow.
- **Space.** UFS says what it has freed, and runwhp gives that back to the host
  after the next flush, not before: if Windows stops in between, no file that
  is still there reads as zeros. A volume from before learns to at its next
  start.
- **`pkg install`** is slow by its own work: 99 of its first 130 s it computes,
  on one processor, an index it has no setting for. The README shows the cache
  mount with which a build does that once: 140 s, then 15.
- **Found, and fixed, on the way:**
  - `commit`, `export` and `cp` of a Linux container failed if a socket was
    among its files. Archives leave sockets out now, as Docker's do.
  - `diff` missed what a FreeBSD program had changed through a mapping a
    moment before.
- **Found by the matrix, and fixed: a Linux guest that hung as it booted.**
  Linux gives each processor it starts 10 s to begin, and then goes on
  without it; one that begins later comes up on the stack of another. On a
  host that crawled, short of memory and of processors, a `run` with 16 hung
  for good. With vCPUs held back by 10 s on purpose guests hung in the same
  way, crashed, or had a processor less. A vCPU that starts another is now
  held until that one has begun, as only FreeBSD's were before, and by a
  better sign of it, which has FreeBSD start faster too. The fault is as old
  as guests of several processors.
- **Found by the matrix too, and fixed:**
  - One in 50 FreeBSD containers with `--cpus 1` and a host folder lost its
    output, and started 5 s late: the guest's only processor was held in
    runwhp, with a request for the folder, while runwhp waited for the guest
    to say what another connection was for. That came with this iteration.
  - A container whose runwhp was killed in its first milliseconds was listed
    for a minute more.
- **Tests.** Roots over roots, merged and swept, the flags and locks FreeBSD
  numbers its own way, a create over a file that is there, ranges freed and
  written to again before a flush, processors that begin late, streams that
  wait for one another, and each refusal in unit tests; FuzzSlots, and
  FuzzOverlay with what is freed; and TestFreeBSDDiff, Build, BuildRefused,
  ComposeBuild, SharedVolume, VolumeOfLinux, VolumeCreated, NetworkLive and
  Trim in the e2e suite. TestFreeBSDBinds and Watch ran without shared memory
  too, once.

Checks; the numbers are in `out/bench/i62/results.txt`:
- Linux containers, against iteration 61's build: `run --rm` 109.2 ms against
  108.3 (medians of 60), and `exec` 23.1 against 22.6 (of 100), for 1 ms
  either way: met.
- FreeBSD's `run --rm` 252.4 ms against 250.7 (medians of 300 pairs), 1.6 more
  in the mean, give or take 2.0, for 3 more at most: met.
- Host folders, 2,000 files: `tar -x` 2.2 s, for 5.5, and 3.5 in a Linux
  container; `ls -lR` 0.1 s, for 0.3, and 0.06; reading them 0.6 s, for 1.3,
  and 0.33; writing 200 MB 0.56 s, for 0.7, and 0.29: met.
- A `RUN true` takes 0.47 s, for 0.8. An image just built runs as fast as
  later, and one just committed in 0.43 s, for 1.5: met.
- The first `diff` of a running container takes 0.2 s, for 1, and later ones
  0.05. A network is joined in 53 ms and left in 49, for 500: met.
- 1 GiB in 1,000 files, deleted, leaves 9 MiB on the host, for 100, where it
  left all of it. Deleting takes 1 % longer than without TRIM in the mean of
  40 rounds on ten volumes, and 11 in an earlier 20 on five, for 20: met.
- 100 kills, half of a container with a volume and half of a kept one, as they
  wrote and deleted: of 31,666 files said to be synced none was lost: met.
- A volume that a Linux container serves was to be measured only. In a FreeBSD
  container and a Linux one: `tar -x` of 2,000 files 2.3 s and 1.7, `ls -lR`
  0.15 s and 0.03, reading them 0.49 s and 0.2, writing 200 MB 0.59 s and
  0.56, reading it back 0.99 s and 0.16.
- FuzzSlots, FuzzOverlay, FuzzStream and FuzzServer ran ten minutes each with
  nothing found.

The matrix ran clean three times in a row on the final code (m62-8 to
m62-10), each with the default kernel, one vCPU, 16 vCPUs and WSL's kernel,
and nerdctl in each: 430 tests passed and 2 skipped with runwhp's kernel, 393
and 39 with WSL's, where FreeBSD's tests have nothing to do, and nerdctl's 7
every time. Runs took 564 to 605 s by default, 537 to 586 s with one vCPU, 763
to 797 s with 16 and 478 to 486 s with WSL's kernel, against iteration 61's
506 to 525, 475 to 482, 654 to 669 and 489 to 515: with WSL's kernel, which
runs none of the new tests, they are no slower.

The runs before them, and what they brought out:
- m62-1, stopped after its first configuration, and m62-2: TestFreeBSDBuild
  counted on an empty build cache in the store that the tests share, and two
  compose tests had projects of one name there. The guest that hung as it
  booted is above; in the same minute, with the host down to 650 MiB of
  memory, TestRestartPortTaken missed the 0.2 to 0.4 s it had to take a
  port, eight times. The test program itself had grown to 5 GiB; it keeps
  to one now.
- m62-3, TestRemovedWhenKilled, and m62-4, TestFreeBSDBinds with one vCPU: the
  two finds above.
- m62-5 to m62-7 were clean, on a build that answered discards together, which
  was then found to be the slower way and taken out.

**Not explained:** in m62-3, with WSL's kernel, two tests passed about 95 s later
than in any run before, TestComposeDepends and MySQL's start in
TestTestcontainersJava, the latter on a host with nothing else to do. It was
the first run in which a vCPU is held as it starts another, which was looked
into for that: 3,500 fresh guests, 50 million wake-ups between vCPUs beside
other guests, and 72 starts of MySQL showed no difference, and the runs since
have not had it again. The tests now tell of each command that takes over
20 s, and what it wrote.

The unit tests brought out two of their own that counted on time:
TestPingRefused, beside those of all other packages, and TestDirCacheMissing,
once in 60 runs.

## Iteration 61 results

Iteration 61 went on with FreeBSD containers, as the user chose, over release
and install, images and registries, and busy hosts and the daemon. Of what
was left the user chose events for host changes and the common options, over
networks joined while a container runs, and `diff`, `commit` and `build`;
that host folders be right first and fast later; and, a question open since
iteration 59, that a busy container give way by default.

- **Host folders.** FreeBSD has no virtio-fs. Its fusefs has a program serve a
  file system: init passes the kernel's requests on, over a stream of the
  control link, to the server Linux guests have, and nullfs shows each
  folder or file where the container has it. Both are modules of FreeBSD's
  kernel, which runwhp's artifact has from revision 2 on.
- **Host changes** are made again in the guest by a process of init's, by the
  rules Linux's init has, which are a package of both now.
- **Networks.** The host's side had all it takes. Init sets up every network's
  interface, with IPv6 where the network has it.
- **Files.** The server behind `cp` and `export` is a package of both inits
  too. On FreeBSD a process with the container's root for its own answers
  each request.
- **Options and commands.** Limits are set by a helper in the process's own
  place, `pause` stops the jail's processes by a signal, `update --cpus`
  narrows the jail's processors, and `--init` has nothing left to do.
- **Docker's tools.** An image's root is made by a runwhp of its own, once
  for all who wait for it. A volume made for nobody in particular, as compose
  makes them, takes the file system of its first container's system.
- **Priority.** A guest that keeps a processor busy for half a second has its
  vCPUs' threads run one step lower, all together, until it no longer does.
  `RUNWHP_CPU_PRIORITY=normal` turns it off.
- **Found, and fixed, on the way,** all in how FreeBSD's fusefs differs from
  Linux's; [findings](findings.md) has the reasons:
  - An edit on the host that kept a file's size was never seen.
  - Appending to a file failed, unless something else had it open to read.
  - After a host change, a file a program had open could not be read.
  - A file a program merely watched could not be replaced on the host, as
    editors do when they save.
  - Reading a file changed its access time on the host.
- **Found, and fixed, later:** runwhp did not fetch FreeBSD's kernel for a
  container made through the Engine API, nor for one started after an update
  that boots another kernel. The tests had the files from a folder, through
  `RUNWHP_FREEBSD`, which hid it. They fetch them now, and `pull` brings the
  kernel with the image.
- **Found, and left:**
  - Host folders are slower than a Linux container's, by about 0.4 ms a
    request. That is in [gaps](gaps.md), with where it goes.
  - `docker start -a` of a container that has stopped is refused, as it was
    before this iteration. That is in gaps too.
  - `container prune` reads the record of every image, at about 1.7 ms each:
    1.8 s in the tests' store, which has 1,055.
- **Tests.** The open flags, against a file of the host's too, what a FreeBSD
  guest may keep cached, handles closed and opened again, from several
  threads, the choice to give way, over loads given it, a volume's change of
  system, and each refusal in unit tests; the file server's on Linux and
  FreeBSD; the fuzz targets of the host's folders, with FreeBSD's ways; and
  TestFreeBSDBinds, Watch, UserNetwork, Files, Options, Docker, Compose and
  KernelFetch in the e2e suite.

Checks; the numbers are in `out/bench/i61/results.txt`:
- Linux containers, against iteration 60's build: `run --rm` 115.4 ms against
  114.6 (medians of 60; means 115.4 and 115.3), and `exec` 24.9 against 24.7
  (of 100), for 1 ms either way: met. Files in bind mounts are as before.
- FreeBSD's `run --rm` takes 312.7 ms against 309.4 (of 60), for 5 more at
  most, and 333.1 with a host folder, for 50 more: met.
- 200 MB go through a host folder and back, and between two containers by
  name, byte for byte, the latter at 169 MB/s to a FreeBSD container and 180
  to a Linux one, their checksums made meanwhile, for 100: met.
- A host change reaches a watcher in 24.5 ms with inotify and 24.1 with
  kqueue (of 30), against 23.6 in a Linux container, for 100: met.
- Beside 16 busy vCPUs a Linux container of 4 starts in 0.23 to 0.27 s and a
  FreeBSD one in 0.50 to 0.57, for 0.5 and 1: met.
- `go build` in a container alone on the host takes 8.46 s and 8.44 without
  giving way: met. An idle container's runwhp uses 307 ms of a processor in
  30 s against 288, six of each, whose ranges overlap: met.
- Host folders were to be measured, not to be fast. In a FreeBSD container
  and a Linux one: `tar -x` of 2,000 files 8.6 s and 4.2, `ls -lR` of them
  0.95 s and 0.06, reading them 4.2 s and 0.45, writing 200 MB 1.9 s and 0.3.
- The fuzz targets this iteration changed or reaches, FuzzOps, FuzzServer and
  FuzzStream, ran a minute each with nothing found.

The matrix ran clean three times in a row on the final code (m61-13 to
m61-15), each with the default kernel, one vCPU, 16 vCPUs and WSL's kernel,
and nerdctl in each: 420 tests passed and 2 skipped with runwhp's kernel, 393
and 29 with WSL's, where FreeBSD's tests have nothing to do, and nerdctl's 7
every time. FreeBSD's kernel was the published one.

Eleven runs came before. Six were clean, three of them (m61-2 to m61-4) with
FreeBSD's kernel from a folder. Five failed, each in one test and through the
test, not runwhp:
- m61-1, TestFreeBSDUserNetwork: of two networks that two containers share, the
  first that knows a name answers for it, as with Docker, and the test asked
  for an IPv6 address whichever that was. It asks on the network that has IPv6
  now.
- m61-5, TestNerdctlContainerdRestart: it read a file that the container had
  just emptied to write it anew. The container writes it beside and renames it
  now.
- m61-7, TestRestarting: its checks had the 2 s before the next restart, and
  `container prune` took 1.8 of them. They have a container that waits an hour
  now.
- m61-9, TestInit: a `stop` took 3.07 s, for 3 at most. Tests beside it took 2
  to 4 s longer than they do, with the host's processors 13 % busy, and
  Windows has file operations of 2 to 8 s on that disk in most hours of the
  matrix, so most likely the disk stood still. Limits like it only tell a
  container that ended by itself from one that `stop` killed after 10 s, and
  are 9 s now in tests that run beside others. The matrix logs how long a
  small write takes, every second.
- m61-11, TestBuildx: one of two builds at once ended with "Access is denied".
  buildx replaces a file in its folder as it starts, once, and another program
  had the old one open. Which is not known: it was once in 683 runs, and did
  not come again. The builds have a folder each now.

Runs took 506 to 525 s by default, 475 to 482 s with one vCPU, 654 to 669 s
with 16 and 489 to 515 s with WSL's kernel, against iteration 60's 419 to
463, 437 to 454, 525 to 558 and 462 to 480. Most of it is the new tests, which
wait for memory with the others. But with WSL's kernel, which runs none of
them, the same 393 tests add up to about 5 % more too (medians of three; the
fastest run is level with iteration 60's). Why is not known: runwhp's commands
do the same file operations as iteration 60's, and the tests that were slower
showed no steady difference with `RUNWHP_CPU_PRIORITY=normal`, but for
TestCPUBindConcurrent, 3.35 s against 2.7 beside other tests and the same
alone.

GitHub has published revision 2 of the FreeBSD artifact, as 15.2-2, and runwhp
is pinned to it. With nothing in the store, the first FreeBSD container had
its kernel and its image, and ran, after 16 s.

## Iteration 60 results

Iteration 60 took on a FreeBSD guest, as the user chose, over release and
install, images and registries, busy hosts and daemon loose ends. The user
chose FreeBSD containers with a whole life over a proof that boots, named
volumes with them, FreeBSD's stock kernel over one of runwhp's own, and that
it go on `dev`, marked experimental. Host folders, user-defined networks and
the Engine API were left out.

- **The machine.** runwhp boots kernels that start by PVH, and has what
  FreeBSD's drivers look for: MSI-X tables in a BAR of their own and a PCI
  Express host bridge. Linux guests have the same machine, and boot as fast.
- **The kernel** is GENERIC from FreeBSD 15.2's release, byte for byte, with
  its `/rescue` program for `newfs` and `fsck_ffs`. A workflow publishes both
  to ghcr.io from the release's files, whose checksums are in the repository,
  and runwhp is pinned to their digest. Settings alone bring its boot from
  578 ms to about 100.
- **The control link.** FreeBSD has no vsock, and its virtio console loses
  input. Streams, `exec` and messages are TCP connections over a second
  network device to a small network stack in runwhp, which the container
  cannot see.
- **The root.** An image's layers are unpacked once into one UFS file
  system, by a guest; each container writes to an overlay of its own, a
  sparse file in clusters of 64 KiB, which survives a killed runwhp.
- **Init** for FreeBSD runs the container's process in a jail within a jail,
  with a network it can use but not change, and Docker's usual devices. What
  it has in common with Linux's init is a package of both.
- **Volumes** are UFS disks, made by a FreeBSD container's `-v NAME:/path` or
  by `volume create -o type=ufs`, and used by one container at a time. Each
  system's containers are refused the other's volumes, saying how to make the
  right kind.
- **Refusals.** What a FreeBSD container cannot have is refused, by name, in
  one place, whether asked of `run`, `create`, a command on the container,
  the Engine API, compose or a Dockerfile.
- **Found, and fixed, on the way:**
  - Files that were synced lost their names, or their contents, when runwhp
    was killed: first through soft updates, then through inodes UFS
    initialises late. [Findings](findings.md) has both.
  - A FreeBSD boot beside many others stood still for minutes, as the kernel
    had all its processors meet 3,000 times to try a clock it does not use.
  - FreeBSD's kernel panicked as it booted if a vCPU's thread had not run
    within 5 s of being started, as on a busy host it may not have: the
    matrix's third run had seven such. runwhp now starts these vCPUs itself,
    and the guest does not begin to count until each has run.
  - Data into a published port stalled: 40 to 160 MB/s, and now 830.
  - `system df` did not count the new volumes.
- **Found, and left:** many FreeBSD containers started at once start slowly,
  three to four times as slowly as Linux's; one started beside containers
  that keep every processor busy takes half a minute, where Linux's takes 4
  s; and a file made on a volume costs 0.3 ms. All are in [gaps](gaps.md).
  The second has a cure, which iteration 59 left to the user: with the busy
  containers' threads one priority step below normal it is 0.5 s, and 0.2
  for Linux, but then the user's own programs always go before containers.
- **Tests.** The kernel loader, the ISO writer, the overlay against a plain
  file, the control link, UFS's headers, the disk that flushes itself, image
  roots' removal, volume kinds and each refusal in unit tests; FuzzOverlay
  and FuzzCtrlLink; and TestFreeBSDRun, Terminal, Lifecycle, Network, Layers,
  Volume and Refused in the e2e suite.

Checks; the numbers are in `out/bench/i60/results.txt`:
- `run --rm` of the runtime image takes 251 ms (median of 40), for 800 at
  most: met. That image has no `true`, so this is `sh -c :`; `true` in the
  notoolchain image takes 245, and 198 with 2 vCPUs.
- An image's first run takes 1.59 s, 1.3 more, for 5 at most: met.
- `exec` takes 28 ms (of 100), for 100 at most: met.
- 200 MB arrive byte for byte through stdin, at 174 to 194 MB/s, stdout, 256
  to 260, into a published port, 127, with their checksum made in the guest
  meanwhile, and out of one, 293 to 301, for 100 each: met.
- An idle container commits 184 MiB, for 200 at most: met.
- 50 kills while writing to a volume: 100 on volumes and 100 on kept
  containers lost none of 55,658 synced files, each next start worked, and
  `fsck_ffs` ended clean: met.
- Linux containers, against iteration 59's build: `run --rm` 157.8 ms
  against 160.2 (medians of 40; 155.9 against 156.5 of 60 before the last
  fix), and `exec` 70.8 against 70.5 (of 100), for 1 ms either way: met. Files in bind mounts, 200 MB between containers and an
  idle container's memory are as before.
- Each new fuzz target ran 10 minutes with nothing found: met.

The matrix ran clean three times in a row on the final code (m60-7 to
m60-9), each with the default kernel, one vCPU, 16 vCPUs and WSL's kernel,
and nerdctl in each: 412 tests passed and 2 skipped with runwhp's kernel, 393
and 21 with WSL's, where FreeBSD's tests have nothing to do, and nerdctl's 7
every time. Runs took 419 to 463 s by default, 437 to 454 s with one vCPU,
525 to 558 s with 16 and 462 to 480 s with WSL's kernel, against iteration
59's 390 to 411, 413 to 426, 485 to 503 and 451 to 470 s, with seven tests
more. Before that m60-1, m60-2 and m60-5 were clean, and three runs each
failed in one test at 16 vCPUs: m60-3 brought out the panic above; in m60-4
the host ran out of memory, as the FreeBSD tests did not take their share of
what the suite allows itself; and in m60-6 a container's start beside
fourteen others took longer than its test waited. What a user sees when the
host's memory runs out now says so.

## Iteration 59 results

Iteration 59 took on reliability and security, as the user chose, over
release and install, images and registries, and daemon loose ends. The user
chose, beside the heap corruption, an audit of what a guest sends the host,
with fuzzing, nightly on GitHub Actions too, and the stalls and slow
starts. Hostile images and archives, and hardening runwhp's own process,
were left out.

- **The heap.** The goroutine that cancels a stopping guest's vCPUs was not
  waited for, and could go round once more as `WHvDeletePartition` ran. A
  cancel then writes to memory Windows has freed. Provoked, it ended the
  process with `STATUS_HEAP_CORRUPTION` 8 times in 8; the dump of iteration
  57's matrix fits it. Run waits for it now, and a closed partition refuses
  every call other threads make. Not all earlier sightings left enough to
  say that they were this.
- **A minute's standstill.** Linux starts its processors together, and each
  spins until the first has seen to it. Two or three guests of 16 vCPUs
  booting at once so kept all 16 of the host's processors busy waiting for
  vCPUs that Windows, short of a processor, had yet to start: every
  container stood still for 35 to 85 s, as in iteration 48's matrix. The
  soak caught it. Guests now start their processors one by one
  (`cpuhp.parallel=0`).
- **Bind mounts.** Every open, stat, rename and link by name has Windows
  refuse a path with a link on the way, and the guest looks the name up
  again. Before, a junction moved into the place of a directory led 17
  kinds of operation out of the share. Shares on network paths and on
  volumes named by GUID hold their root open instead.
- **What a guest sends.** A chain of buffers, a queue's requests, vsock's
  resets and connections, the console's announcements and init's messages
  are each bounded, and no device waits with a lock held.
- **Fuzzing.** 13 targets, with their seeds as unit tests: the devices and
  their rings, MMIO instructions, PCI and the IOAPIC, FUSE and its stream,
  shared memory, frames, links, messages, and operations in a share beside
  junctions. `test/fuzz.sh` runs them, and so does the new `test` workflow
  each night, which vets and tests what builds on Linux on each push. Its
  first runs failed in tests that counted on more processors than a
  runner has, or on an order nothing promised; run over and over on two
  processors, they brought out two more such, and the umask below.
- **A record of a stall.** The runwhp of a container in the background, and
  a volume's server, log what each vCPU, device and goroutine is doing when
  a vCPU, a disk or a share is stuck, or the host gives it no processor.
  Of the standstill above it wrote one record in twelve slow rounds, of a
  vCPU held 14 s in one exit on a host 100 % busy; that the guests' kernels
  waited for their own vCPUs took samplers from outside to see.
- **The e2e suite** fails when a runwhp crashed, whatever the tests say, and
  keeps the host's load and the stalls' records beside its results.
- **Found, and fixed:**
  - `compose watch`'s and bind mounts' directory watches had Windows write
    to memory that could move, and could wait for good as they ended.
  - Two FUSE requests of one unique had the container's stop wait for good.
  - The bound on a queue's requests stopped a port for good once its reader
    fell a ring behind. The matrix found it; it was never released.
  - Now and then Go's runtime wrote to a containerd shim's stderr as the
    process ended, and `nerdctl run` failed: 9 of 2,000 before, none now.
  - A container that shared two volumes could make other containers' files
    on the second with its own umask taken from their mode, 0644 for 0666.
- **Found, and left:** ReFS never reports a file's removal if a program had
  it open just then, so inotify in a bind mount and `compose watch` miss
  it; and a start beside vCPUs or programs that fill every processor is
  slow, 11 s at 16 vCPUs. Both are in [gaps](gaps.md).
- **Tests.** TestTeardownHeap, TestClosedPartition, TestJunctionSwapped,
  TestCloudFolder, TestHeldRoots, the devices' limits, TestStallRecorded
  and the fuzz targets' seeds in unit tests; TestBindJunctionEscape and
  TestCrashDumpFound in the e2e suite.

Checks, against iteration 58's build; the numbers are in
`out/bench/i59/results.txt`:
- 2,000 teardowns at 16 vCPUs, each heap checked, are clean: met.
- Each fuzz target ran 10 minutes with nothing found: met. FuzzOps is slow,
  at some 15 inputs a second, as each makes a share on disk.
- `run --rm` takes 154.4 ms against 154.5 (medians of 60), and `exec` 69.6
  against 69.6 (of 100), both within 1: met. Starting the processors one by
  one, which came after, changed the first by 0.3 ms, 158.2 against 157.9
  (of 40), and costs a guest of 16 about 3 ms.
- `tar -x` of 2,000 files into a bind mount 4.79 s against 4.84 on NTFS and
  3.76 against 3.76 on ReFS, and 200 MB between containers 400 ms against
  410, all within 3 %: met.
- An idle container's CPU: eight of each build used 638 ms against 742 in 80
  s, in bursts both builds have: met.
- Soaks of an hour each: 4,593 starts of 16 vCPUs beside two busy guests,
  none failed, the slowest 9.1 s; 4,622 transfers of 200 MB between
  containers beside them, none failed, the slowest 7.0 s, where iteration
  32 saw 59.7 once; and 92 rounds of the platform tests at 16 vCPUs, of
  which four stalled. With the runs
  that looked for the cause, 12 rounds of 142 stalled; of 74 after the fix
  none did, each taking 35 to 38 s, where 41 to 47 had been usual.

The matrix ran clean three times in a row on the final code (m59-6 to
m59-8), each with the default kernel, one vCPU, 16 vCPUs and WSL's kernel,
and nerdctl in each, and now with no crash allowed: 405 tests passed and 2
skipped with runwhp's kernel, 393 and 14 with WSL's, and nerdctl's 7 every
time. Runs took 390 to 411 s by default, 413 to 426 s with one vCPU, 485 to
503 s with 16 and 451 to 470 s with WSL's kernel, against iteration 58's
413 to 418, 421 to 426, 511 to 528 and 433 to 440 s. m59-1 to m59-3 had
been clean too, before the processors were started one by one. After it,
one test failed in each of two runs, between them a clean one, as Alpine's
CDN broke off a download or let it wait; the host's own `curl` had one of
360 broken off too, and guests beside it none of 360. The suite now serves
those packages from a mirror of its own, as it does Docker Hub's images.

## Iteration 58 results

Iteration 58 took on shared-volume speed, as the user chose, over release
and install, images and registries, and daemon and Windows loose ends. The
user chose requests through memory shared with the serving guest, fewer
requests, and cached listings; that the kernel stay upstream's, with a
change of its configuration allowed, which was not needed. A file's owner,
mode and times answered before the server has them, a patch to virtio-fs,
caching for a holder's clients and an extended attribute cache were left
out.

- **A stream in shared memory.** `internal/shmstream` carries bytes each
  way through a ring in memory two processes, or a process and a guest,
  share. A side that sleeps says so there, and is woken with a byte on the
  connection the frames used to take. FUSE's forwarder and server, the
  hand-over of sessions and the recalls run over it unchanged.
- **The memory.** 64 MiB of the page file's, committed 256 KiB at a time,
  placed in the serving guest as a virtio-pmem device with an ext4 file
  system, which init mounts with DAX, nowhere, and maps a file of for each
  session. A volume's server has it from its boot; a container's guest is
  given it as the container is first asked to serve. The relay duplicates
  its handle into the client's runwhp.
- **Who looks.** The vCPU that sent a request looks for the reply for up
  to 200 us, reading others' too; the serving guest's reader looks for the
  next request for 100 us, 50 in a container's guest, and its idle-priority
  threads for 500 after. A change is served on the reader's thread, unless
  it waits.
- **Fewer requests.** The container's runwhp answers a FLUSH unless its
  owner asked for POSIX locks on the file, and a RELEASE as it sends it.
- **Cached listings.** An OPENDIR is answered with whether the listing the
  kernel cached is still right, so nothing is recalled and no change waits.
  A guest that looks names up lists anew, which brings their attributes.
- **Starts do not wait.** A container goes on booting while its session is
  given its memory, holding its requests; should a holder end meanwhile, it
  connects to the volume's server.
- **Found, and fixed:**
  - A lock request waiting as its session closed could try a descriptor
    just closed, and answer EBADF: 2 of 60 runs of TestLocks on iteration
    57's code, none of 150 since.
  - A volume's server that ran for 30 s logged that its container had not
    started, with every goroutine's stack: it has none to start.
  - A holder made every file on a thread of its own, for init's umask; it
    does so now only for a mode the umask would change.
  - TestHostPorts took a UDP port from those Windows had reserved, and
    failed 7 times in 12, on iteration 57's code too.
- **Tests.** The stream, with a million messages and corrupt indexes, the
  looking vCPUs, early answers, hand-overs over both kinds of stream,
  memory given and refused over a real pipe, the memory handed out until
  none is left, and the listings' rules in unit tests;
  TestSharedVolumeMemory, TestSharedVolumeMemoryKilled,
  TestSharedVolumeListing and TestVolumeLiveMemory in the e2e suite. The
  plan's e2e test of more containers than the memory has room for became
  the unit test of handing it out, as it would have taken 60 guests.

Benches, `out/bench/i58*.sh` against iteration 57's build; the numbers are
in `out/bench/i58/results.txt`:
- An uncached `fstat` 20.8 us against 154.8, within 100: met.
- `tar -x` of 10,000 files 6.6 s against 21.1, within 10, and by a holder's
  client 9.5 against 30.3, 31 % against a target of 45: met.
- `ls -lR` of them 0.35 s against 1.61, within 1.0: met. A second look at
  them, 10 ms against 179, sends one request a directory that is waited
  for, and one more for `find`'s own `lstat`.
- 200 MB written and synced in 0.77 s against 1.13, over the target of 0.7:
  missed. About 0.17 s of it is the container's kernel, 0.21 the fsync and
  0.13 the server's writes. Read back uncached in 0.18 s against 0.66,
  within 0.4: met.
- `run --rm` takes 156.7 ms against 158.3, and on a free volume 164.0
  against 163.9 (medians of 40), both within 1: met.
- A start on a held volume 167.5 to 171.0 ms against 169.8 to 170.1; a
  holder's own `tar -x` 290 ms against 300: met.
- An idle server with a client commits 3.8 MiB more, within 4, the same
  build differing from itself by 1.7, and uses the CPU it did: met.
- Recorded: four containers making 1,000 files each 2.28 s against 4.20;
  two SQLite writers 1.31 against 1.97, every row kept; `tar -x` into a
  tmpfs volume 7.5 against 27.4.
- Recorded: a client that writes as its holder stops stalls for 130 ms, as
  before, and loses no write. Not tried: giving the memory's handle from
  the daemon's session, as a scheduled task, to the user's. Where that is
  refused, the stream of iteration 57 is used.

The matrix ran clean three times in a row on the final code (m58-2 to
m58-4), each with the default kernel, one vCPU, 16 vCPUs and WSL's kernel,
and nerdctl in each: 403 tests passed and 2 skipped with runwhp's kernel,
391 and 14 with WSL's, the four new tests passing in all four, and nerdctl's 7
every time. Runs took 413 to 418 s by default, 421 to 426 s with one vCPU,
511 to 528 s with 16 and 433 to 440 s with WSL's kernel, against iteration
57's 375 to 414, 379 to 411, 494 to 535 and 423 to 435 s. m58-1 was clean
too, on a build from before the last commit.

## Iteration 57 results

Iteration 57 took on build parity, as the user chose, over images and
registries, daemon and Windows loose ends and shared-volume speed. The
user chose cache export and import, and builds at once with cache mounts;
that a cache mount of `sharing=shared` waits in turn, as `locked` does,
across processes; and that frontends other than Dockerfile's be refused.
Outputs and flags (`-o type=oci|docker|registry`, `--push`, `--ulimit`,
`--no-cache-filter`, `--metadata-file` and `ADD` of git) and reproducible
images were left out.

- **Cache mounts take turns.** A step locks its cache volumes, in the
  order of their IDs, with a file lock Windows releases however the
  process ends, and says what it waits for; Ctrl+C ends the wait.
  `sharing=private` takes the first volume of its cache that is free, and
  makes another if none is. `sharing` is not part of a step's key.
- **Frontends.** `# syntax=` and `BUILDKIT_SYNTAX` naming
  `docker/dockerfile`, at any tag and from any mirror, keep the built-in
  parser; any other is refused at its line, before a pull, pointing to
  `docker buildx`. The API's classic build ignores the line, as Docker's
  does.
- **Builds at once.** A `build.Group` shares its workers, progress and
  the steps under way: a step another build of the group is running is
  waited for, not run twice. Compose's `build`, `up`, `create`, `run` and
  `watch` build through one function, which starts a service once the
  images it needs are built, found in its Dockerfile as well as in
  `additional_contexts`; `depends_on` alone no longer orders builds. The
  first failure stops the rest.
- **Layers when needed.** With a `--cache-from` that loaded, a base image
  is resolved without its layers, which are fetched once a step that
  runs, or the image, needs them.
- **The cache.** An OCI image manifest whose configuration lists the
  steps' keys and layers, in a registry or an OCI layout, or a field of
  the image's own configuration for `type=inline`. `mode=min` keeps the
  image's layers, `mode=max` every step's; base images' never. Where a
  layer nobody has turns out to be needed, the build starts over with
  those steps counted as misses, and says so. A source that is missing or
  foreign is a warning. The format is runwhp's own: BuildKit's caches are
  not read.
- **Found, and fixed:**
  - Seeded cache volumes were removed before the workers holding them had
    ended, found on review.
  - memplug's test files were checked out with CRLF, and its test failed
    on Windows; `.gitattributes` keeps them LF.
  - TestGoClients read an empty log from a container that had written to
    it (m57-4). A log file that could not be opened was taken for one
    rotated away, so one held by another program for a moment read as
    empty, with no error. A unit test that holds the file shows it; that
    this is what happened in m57-4 is inferred, as 1,700 further runs did
    not show it again. The reader now waits up to a second, then fails.
  - TestUserNetworkByName, TestUserNetworkIP and TestIPv6Network took a
    network's subnet for a /16, and got a /20 of 192.168's once parallel
    tests, and three networks left by runs killed in earlier iterations,
    had every other (m57-4); they take the subnet as it is now.
- **Tests.** The locks, syntax lines, groups, image references, on-demand
  layers and the three kinds of cache in unit tests;
  TestBuildCacheMountProcesses, TestBuildSyntax, TestComposeBuildParallel,
  TestBuildCacheRegistry, TestBuildCacheMin and the rest of
  `test/e2e/buildcache_windows_test.go` and `buildgroup_windows_test.go`
  in the e2e suite.

Benches, `out/bench/i57.sh` against iteration 56's build; the numbers are
in `out/bench/i57/results-1.txt` to `results-3.txt`:
- Four services of one `RUN sleep 3` each build in 3418 ms against
  12547, 27 %, against a target of 40: met.
- A fully cached build takes 85.6 ms against 85.9, ten `RUN`s 1044.9
  against 1042.8, a cached one-service `compose build` 119.9 against
  119.0 and one with a `RUN` 223.1 against 220.6, all within 3 %: met.
- A cache with a 200 MB layer is exported in 1288 ms with `mode=max`,
  again, unchanged, in 88 ms, and imported into an empty store in 503
  ms, giving the same image ID, with no guest: met.

The matrix ran clean three times in a row (m57-5 to m57-7), each with
the default kernel, one vCPU, 16 vCPUs and WSL's kernel, and nerdctl in
each: 399 tests passed and 2 skipped with runwhp's kernel, 387 and 14
with WSL's, the seven new tests passing in all four, and nerdctl's 7
every time. Runs took 375 to 414 s by default, 379 to 411 s with one
vCPU, 494 to 535 s with 16 and 423 to 435 s with WSL's kernel, against
iteration 56's 365 to 411, 380 to 405, 497 to 542 and 412 to 425 s.
m57-1 to m57-3 were clean too, the first on a build from before the
seeded volumes' fix; m57-4 found the log's bug and the networks' test
fault above.

## Iteration 56 results

Iteration 56 took on memory density, as the user chose, over build
parity, daemon and Windows loose ends and shared-volume speed. The user
chose that privileged containers' guests grow too, and that image layers
be shared between guests through the host's page cache, with virtio-pmem
and ext4's DAX; that every container whose guest grows see `-m` as
MemTotal; and that DAX be the default for images of up to 2 GiB of
layers, with `RUNWHP_LAYER_DAX` to force it either way. Shedding a busy
guest's cache under host pressure, volume servers and helpers that grow,
runwhp's own footprint and free page reporting finer than 2 MiB were
left out.

- **The container's meminfo.** init mounts a FUSE file system of its
  own, from `fsopen`, never attached in its tree, and the container's
  process moves a clone of its file over `/proc/meminfo` after mounting
  its `/proc`; init renders the file at each open from the guest's and the
  container's cgroup (`memplug.Meminfo`). A container on another's
  network gets a file of its own. The host turns it on, through
  `guestspec.Spec.MemInfo`, for guests that grow. busybox's `cat`, which
  reads through `sendfile`, needed the server to store a page at each
  open, so that the kernel asks it; see [findings](findings.md).
- **Privileged guests grow.** `vmm.Grows` is gone: every container's
  guest on runwhp's kernel boots on 256 MiB and grows, privileged or not,
  with memory.max at `-m` and memory.high under what the guest has, as
  before; `update -m` works on privileged containers.
- **Kernel 6.18.64-6** adds ZONE_DEVICE, LIBNVDIMM with PFN, pmem,
  virtio-pmem and FS_DAX. Without PFN or BTT the raw namespace failed to
  attach, silently. CI published it from main, and its bzImage matched
  the local build's.
- **Layers as memory.** `vm.Prepared.MapRegion` maps a region of file
  views and bytes read-only past the hot-plug region: each layer file's
  view, opened for read only, at the offset of its partition in a GPT
  sized to the region, and the table and gaps from a buffer. Chunks of
  2 MiB are mapped on the guest's first touch, a memory-access exit;
  after boot runwhp populates those the guest touched, and a profile per
  layer layout maps and populates ahead what earlier boots touched, and
  keeps a RAM profile of its own for regions of 128 MiB or more, so that
  the RAM profile does not flap. Views are closed after the partition is
  deleted. runwhp sets every vCPU's MTRRs to write-back, without which
  Linux maps DAX uncached. A `virtio.Pmem` device (ID 27) describes the
  region; init finds `/dev/pmem0`, sets it read-only and mounts each
  partition `dax=always,noload`, falling back to a plain mount. A write
  that lands stops the guest with an error naming the address.
- **Found, and fixed:**
  - The GPT's backup header, 0x4200 bytes ending at the region's end, did
    not start on a page, which the region's layout refused for any span:
    only file views need page-aligned offsets now.
  - Mapping the region moved the RAM the guest touched at boot, so the
    RAM profile missed by a run, 2 ms; regions learn their own.
  - A privileged write to `/dev/pmem0` stopped the guest with exit 125;
    init sets the device read-only, and the write fails with EPERM.
  - busybox's `cat /proc/meminfo` printed nothing in a container whose
    guest grows; see above.
  - nerdctl's containers had never grown: runwhp containerd hands its
    shims the user's store's kernel by path, and vmm took a kernel named
    by path for another one, so they booted with all their memory, the
    bzImage decompressed each time, and without the view or DAX. The
    pinned build is now known by its path in any store (m56-1's
    TestNerdctlRun, in every configuration).
  - Under the matrix's load a run failed to open a layer to map it that
    a prune or pull held a moment; the view now retries as the block
    disk's open does (m56-1's TestPruneRace).
  - TestEmbeddedDNS looked for an answer in 172.16.0.0/12, and its
    network got one of 192.168's while the matrix's parallel tests held
    the 172 ranges (m56-2); it looks for its server's address now.
  - TestRestarting waited for its container's second restart, which had
    gone by when the steps before its `wait` took longer than the 2 s
    delay and a run, under WSL's kernel in the matrix (m56-3, and m51-7);
    it takes any later restart now.
- **Tests.** `memplug.Meminfo`, the FUSE files and their open notice, the
  region's layout, `virtio.Pmem`, `disk.NewGPTAligned` and its spans, the
  DAX policy, the region profile and its pruning, in unit tests;
  TestMemInfo and TestLayersDAX in the e2e suite, TestKernelFeatures
  checking VIRTIO_PMEM, NVDIMM_PFN and FS_DAX, TestNerdctlRun checking
  MemTotal and pmem0, and TestMemoryPrivileged, TestMemoryDefault,
  TestMemoryPlugged and the tests that read MemTotal changed.

Benches, `out/bench/i56.sh` against iteration 55's build; the numbers are
in `out/bench/i56/results.txt`:
- An idle privileged alpine holds 92 MiB of the host's at 2 minutes,
  against 252: met. A privileged `run --rm -m 1g` takes 154.6 ms against
  an unprivileged one's 155.2: met. After reading 1.5 GB, a privileged
  container holds 239 MiB against 1661: met; the read took 1195 ms
  against 835, as the guest reclaims as it reads.
- kind with one node, its layers through DAX: created in 16.1 s and Ready
  in 31.3, against 15.9 and 30.3, within 10 %: met; idle at 2 minutes,
  1110 MiB of commit against 2672, 42 %: met. Three nodes: 1835 MiB
  against 4419, 58 % lower: met (2346 on the block disk in stage 1),
  and up 4-6 % later.
- `run --rm` takes 153.8 ms against 154.8 with `-m 512m`, and 153.3
  against 154.9 by default: met. `exec` took 0.7, 0.3 and -0.6 ms more
  in the medians of three runs, 0.1 ms on average: met.
- An image of 1.82 GiB of layers boots 6.1 ms slower with DAX than on
  the block disk, against 15: met.
- Ten idle node:22-alpine containers commit 1088-1106 MiB, against
  1326-1351, 18-19 % less, over five rounds: met. The host's memory in
  use, from Windows's Available MBytes before and at 2 minutes, is
  17-18 % less: met. The bench measures each arm from its own baseline,
  and the arm that ran first, whatever it was, measured from one
  300-450 MiB lower, so iteration 55's build, first in the first three
  rounds, read 796-905 MiB; run last, it took 1285-1323 MiB, as the
  block disk did. postgres:17-alpine committed 1768 MiB against 1722,
  2.7 % more, and python:3.12-slim 1243 against 1416, 12 % less:
  recorded.
- A `go build` of runwhp in golang:1.26 took 36 s in each arm: met; its
  peak commit was 1012 MiB against 1045, 33 less: missed against 300,
  as the build reads only 116 MiB of the image's layers.
- Reading every file of kindest/node, 898 MiB, takes 0.42 s against
  0.99 with the host's cache warm, and 1.16 s against 6.0 cold: met.

The matrix ran clean three times in a row (m56-4 to m56-6), each with
the default kernel, one vCPU, 16 vCPUs and WSL's kernel, and nerdctl in
each: 392 tests passed and 2 skipped with runwhp's kernel, 380 and 14
with WSL's, which skips the two new tests, and nerdctl's 7 every time.
Runs took 365 to 411 s by default, 380 to 405 s with one vCPU, 497 to
542 s with 16 and 412 to 425 s with WSL's kernel, against iteration 55's
380 to 412, 380 to 384, 487 to 520 and 419 to 428 s. m56-1 to m56-3
found the two bugs and the two test faults above.

## Iteration 55 results

Iteration 55 took on volumes, as the user chose, over memory density,
build parity, and daemon and Windows loose ends. The user chose live
sharing of a volume a running container has, and Docker's local driver
options for host folders and tmpfs; NFS and CIFS volumes, which need a
kernel with their clients, shared-volume speed and volume export, import
and resizing were left out. They chose that a holder's clients move to a
dedicated server as it ends, with no I/O errors, rather than failing;
that the holder serve them uncached, with leases again once a server
serves; that sharing stop being for good, `shared=true` and compose's
pre-sharing apart; and that tmpfs volumes live in a guest of their own,
gone with their last container.

- **Docker as the reference.** Docker 29.10.2 in WSL and Docker Compose
  5.8.1 set the texts and behaviour of live sharing and of the local
  driver's options; see [findings](findings.md).
- **Moving a session.** volfs exports a session, its nodes by file handle
  and path, its open files and directory places, its locks from what it
  granted, and the FUSE server's per-stream state, and imports it on
  another mount of the disk, reopening by path when it still names the
  inode, by handle otherwise. The container's forwarder, told a session
  moved, holds new requests, reconnects with the token it was given, and
  sends again what was not answered, in order.
- **A holder serves.** On `OpServeVolume` the holder's init serves the
  volume's file system on a vsock port of its own, uncached, creating on
  threads of their own with a umask of 0 so that the container's processes
  keep theirs, and its runwhp takes the volume's server lock and relays
  the volume's pipe to it. A claimant connects to a served pipe at once,
  asks a running holder to serve, boots a created one again, or waits, as
  before, for one being made. `volume inspect` shows `Served` and
  `ServedBy`.
- **Handing on.** Before init freezes the container's storage at its end,
  it stops each client session reading, lets the requests it took finish,
  exports the sessions and sends each a note after its last reply; the
  holder's runwhp writes them beside the volume and starts the volume's
  server, which boots once the disk is free, imports them, and keeps them
  a minute for their containers to take up. A client retries any failure
  to resume until its server comes, starting one after 2 s.
- **Local driver options.** A volume keeps its `type`, `o` and `device` as
  given, and has no disk. A host folder's mounts become bind mounts of a
  share at boot, with copy-up from the image; a tmpfs volume's server
  mounts a tmpfs with `o` and makes its directory with `o`'s owner and
  mode, in a guest sized for it, and stops with its last client.
- **Found, and fixed:**
  - Under the parallel e2e run, a client resuming its session gave up on
    the first failure other than "no server", such as the holder's pipe
    closing between its dial and its answer, and its container got I/O
    errors; and the e2e store's clean-up stopped only shared volumes'
    servers, missing a served one still booting.
  - A `cp` into a container made while a running one had its volume
    booted it as created, which a holder serves nothing; it is now served,
    its ports still waiting for its start. A port another holds still
    fails such a `cp` on the default network, which TestCreateHeld now
    expects, and gaps.md records.
  - A start on a held volume took 469 ms, against 161 on a free one:
    the disk's exclusive open retried three times, 100 ms apart, for a
    scanner. It now connects to a served pipe first, and retries only when
    no container has the disk: 177 against 167 ms, and the first start
    beside a holder 180 ms, from 480.
  - A lookup through a holder took 596 us against a server's 322: the
    holder's guest let its vCPUs halt. It spins them as a server does, and
    takes 312 us.
- **Tests.** volfs export and import on loop-mounted ext4, the forwarder's
  hand-over with a fake server, the claim table, the relay, the options'
  checks, the bind mounts' rewrite and the tmpfs guest's memory, in unit
  tests; TestVolumeLive, TestVolumeLiveHandover (stop, kill, exit, `--rm`),
  TestVolumeLiveRestart, TestVolumeLiveSQLite, TestVolumeLiveCompose,
  TestVolumeBind, TestVolumeBindCompose and TestVolumeTmpfs in the e2e
  suite, with TestVolumeInUse, TestSharedVolumeAutomatic,
  TestSharedVolumeCreated, TestVolumesFrom and TestCreateHeld changed.

Benches, `out/bench/i55.sh` against iteration 54's build, on the e2e
store; the numbers are in `out/bench/i55/results.txt`:
- `run --rm -m 512m` 155.3 against 155.2 ms, and on a free volume 166.0
  against 165.7 ms: met.
- A start on a held volume within 30 ms of one on a free volume: 177 and
  167 ms, met after the fix above.
- A lookup through a holder within 0.1 ms of an uncached server's: 312
  and 318 us, met after the fix above. 200 MB through the holder: 168-183
  MB/s written and 164-174 read, met.
- The holder's `tar -x` of 10,000 files with a client connected within
  5 % of it alone: 270 and 280 ms, met.
- A client writer's longest wait as its holder stops under 0.5 s: 140 ms,
  the median of 10, with no write failed; and the holder's `stop -t 0`
  with a client within 0.3 s of without: 110 and 87 ms, met.
- A host folder's volume within 5 % of a bind mount: `ls -lR` 300 and 300
  ms, `tar -x` 19.4 and 19.2 s on E:, met.
- A tmpfs volume's first start within 150 ms of none: 250 and 158 ms,
  met. Recorded: `tar -x` of 10,000 files into one 28.5-28.9 s against
  0.5 s into `--tmpfs`, as into any shared volume (28.6 s), and 200 MB
  written in 0.83 s and read in 0.72 s, against 0.12 and 0.02 s.

The matrix ran clean three times in a row (m55-1 to m55-3), each with
the default kernel, one vCPU, 16 vCPUs and WSL's kernel, and nerdctl in
each: 390 tests passed and 2 skipped with runwhp's kernel, 380 and 12
with WSL's, and nerdctl's 7 every time, the eight new tests among them
(m54-6's log, counted the same way, has 382). Runs took 380 to 412 s by
default, 380 to 384 s with one vCPU, 487 to 520 s with 16 and 419 to
428 s with WSL's kernel, against iteration 54's 377 to 499 s.
