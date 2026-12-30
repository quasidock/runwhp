# runwhp - lightweight, rootless container runtime for Windows

`runwhp` is an experimental OCI runtime that runs Linux containers on any Windows
edition, including Home. It drives the Windows Hypervisor Platform (WHP)
directly from an ordinary user process, so it needs no Hyper-V role, no WSL, no
HCS, and no administrator rights at run time.

## Status

`runwhp` is experimental. It runs Linux containers from registry images,
interactively or not, with a network, TCP and UDP ports published on the
host, Docker's DNS and ping beyond the host, the host's files and volumes of their
own, which containers running at once share, each volume served to them
by a guest of its own, on a kernel of its own and on several
processors. File watchers in a container see what the host changes in its
bind mounts, and what other containers change in a shared volume, as
inotify events. Containers on a
network of the user's reach each other by name, as on Docker's user-defined
networks, with no daemon between them. Containers are kept
after they stop, can run in the background, and can be started again,
stopped, signalled, attached to and run more commands in, and started
again by Docker's restart policies, which `update` changes; they have
Docker's capabilities, and its flags for those and for limits, and see
their own memory in `/proc/meminfo`. runwhp's
daemon, which Windows starts at boot and logon, starts them as Docker's
daemon does, and runs them in a logon of its own that outlives the
user's. As Windows signs out or shuts down, they are stopped, not killed.
Their logs carry the time of each
line and are rotated. A container has half the
machine's memory by default, but takes only what it uses, and gives back
what it frees, and the containers of an image read its layers from the
host's page cache, which keeps one copy for all of them. Images,
containers and volumes can be listed, measured and
pruned as Docker's can, and images tagged, imported, and saved to and
loaded from archives Docker takes, with the same IDs. Images of other
platforms than the host's, arm64, arm, riscv64, ppc64le and s390x, run,
pull and build under QEMU, as on Docker Desktop, and 386 natively. FreeBSD
images run on FreeBSD's own kernel, with the host's folders, on networks
and volumes with Linux containers and in one compose project with them,
and are built from Dockerfiles, whose stages may be of either system. A
container's files
can be copied in and out, running or stopped, exported, listed as its
changes and committed to an image, and a container paused. Images are
built from Dockerfiles, as BuildKit builds them, each step in a guest of
its own, and pushed to registries. `runwhp compose` runs compose.yaml
projects as Docker Compose does, each container in a runwhp of its own,
with Docker's labels, healthchecks and filters. `runwhp docker-api` serves
Docker's Engine API, so that the docker CLI runs containers, builds and
pushes images, with BuildKit when buildx is installed, and manages
networks and volumes through runwhp, as do Docker Compose, Testcontainers,
Traefik, Docker's SDKs and Dev Containers; privileged containers run
Docker in Docker, BuildKit's own builders, systemd and Kubernetes, as kind
and Testcontainers' k3s run it; a container's process is PID 1, as on
Docker, and `--init` gives it Docker's docker-init; a
container can drive it too, through Docker's socket, as any named pipe of
the host can be bound into a container as a Unix socket. Stock
nerdctl runs Linux containers on it too, through a containerd of the
user's own and runwhp's containerd shim, unelevated.

See [status](docs/status.md) for details.

## Why not runhcs, HCS, or WSL

The first idea was a fork of `runhcs`. That is no longer the plan.

| Option | What it needs | Why it was set aside |
| --- | --- | --- |
| Fork `runhcs` | HCS, plus the Containers and Hyper-V features | Does not work out of the box on Home. Most of its code is Windows-container and HCS plumbing; the Linux path is a thin layer on top. Upstream's supported path is the containerd shim, not the `runhcs` CLI. |
| Call HCS directly, as WSL2 does | "Virtual Machine Platform" feature | HCS is present on Home, but creating a compute system is expected to need administrator rights or Hyper-V Administrators membership on every call. This was not tested here. |
| Run inside WSL2 | WSL installed | Works on Home and is what Docker Desktop and Podman do, but makes WSL a hard dependency. |
| Software emulation (QEMU TCG) | Nothing | Several times slower, and a large GPL dependency. Possible later fallback. |
| **WHP with our own VMM** | Windows hypervisor running | Works from a standard user process. More code to write, but all of it is ours. |

The reusable parts of hcsshim do not need a fork: `ext4/tar2ext4` is an
importable Go package that turns an OCI layer tar into an ext4 image without
administrator rights.

## Requirements

- x86-64 Windows with the Windows hypervisor running and WHP usable.
- No elevation at run time.

What was observed on the test machine (Windows 11 Home build 26300, AMD Ryzen 7
5700U, WSL2 already installed):

- `WHvGetCapability` reports the hypervisor present, and
  `WHvCreatePartition`, `WHvSetupPartition`, and `WHvCreateVirtualProcessor`
  all succeed from an unelevated process.
- The HCS and HNS services (`vmcompute`, `hns`) are running. `vmms.exe`, the
  Hyper-V management service, is absent.

The Windows Hypervisor Platform is an optional feature of Windows, which may
be off. Turning it on takes an administrator's consent and a restart, once;
setup offers to, and `runwhp check` says what a computer lacks: the feature,
virtualization in the firmware's settings, a restart that is due, or nested
virtualization, in a virtual machine. Without a hypervisor, commands that
need one say so before they download anything.

runwhp boots a kernel of its own, which its first `run` or `pull` fetches
from `ghcr.io/quasidock/runwhp-kernel` (about 8 MB). WSL is not needed.

## Installing

In PowerShell, for you alone, with no administrator's rights:

```powershell
irm https://github.com/quasidock/runwhp/releases/latest/download/install.ps1 | iex
runwhp run --rm alpine echo hello
```

The script downloads the release's zip, checks it against the release's
`SHA256SUMS`, and has the runwhp in it install itself. `runwhp-setup.exe`,
from the [releases](https://github.com/quasidock/runwhp/releases), is a
wizard that does the same. It is not signed, so Windows SmartScreen warns of
it as an unrecognized app when a browser downloaded it: "More info", then
"Run anyway". The zip can be unpacked by hand too, and used from where it is,
or installed with `runwhp setup`:

| Flag of `runwhp setup` | What it does |
| --- | --- |
| `--dir DIR` | Installs in `DIR`, on NTFS or ReFS, rather than in `%LOCALAPPDATA%\Programs\runwhp` |
| `--no-path` | Leaves your `PATH` as it is |
| `--enable`, `--no-enable` | Turns the Windows Hypervisor Platform on if it is off, or leaves it, rather than ask |

`install.ps1` takes the same, as `-Dir`, `-NoPath`, `-Enable` and `-NoEnable`,
and `-Version`, when it is run as its first lines say.

**Upgrading** is installing a newer release, any of the ways above, with
containers running or not. Each version has a folder of its own, so
containers go on with the files of the version that started them, restarts by
their policy included; `runwhp restart` moves one to the new version. The
daemon and the Engine API start again as the new version, which ends the
execs and attached clients that the API serves. A version's folder goes at
the next setup once nothing runs from it.

**Removing** it: in Settings, under Installed apps, or

```powershell
powershell -ExecutionPolicy Bypass -File $env:LOCALAPPDATA\Programs\runwhp\uninstall.ps1
```

This refuses while containers run, unless given `-Stop`. The store,
`%LOCALAPPDATA%\runwhp`, stays, with your images, containers and volumes;
`-Purge` deletes it too, after asking.

### Windows Defender

runwhp's programs are not signed yet, and Windows Defender has taken one for
malware: once, on the machine runwhp is developed on, it named `runwhp.exe`
`Behavior:Win32/Persistence.A!ml`, a guess of its machine learning's, right
after `runwhp daemon enable` had registered the daemon's scheduled task, and
quarantined both. Another antivirus may do as much.

`runwhp check` and `runwhp daemon status` say so when a file of runwhp's, or
the daemon's task, is gone. What Defender took is in Windows Security, under
Virus & threat protection, Protection history, where it can be restored;
installing runwhp again puts its files back, and `runwhp daemon enable` the
task. To know first that a file is runwhp's, compare it with the release's
`SHA256SUMS`, or ask GitHub who built it:

```powershell
gh attestation verify runwhp-windows-amd64.zip --repo quasidock/runwhp
```

If it happens to you, please [open an
issue](https://github.com/quasidock/runwhp/issues) with the name Defender gave
it, and report the file to Microsoft as [incorrectly
detected](https://www.microsoft.com/wdsi/filesubmission).

### Building

Build, from the repository root in PowerShell. This produces `out\runwhp.exe`,
`out\runwhp-compose.exe`, which runs `runwhp compose`, and the guest inits
`out\runwhp-init` and `out\runwhp-init-freebsd`, which must stay next to
them:

```powershell
.\build.ps1
```

[Releases](#releases) says how a release's files are built.

## Usage

An installed runwhp is on your `PATH`, as `runwhp`; the examples here run one
that was built:

```powershell
.\out\runwhp.exe run alpine:3.20 echo hello
.\out\runwhp.exe run -u nobody -e FOO=bar -w /tmp alpine:3.20 sh -c 'id; echo $FOO; pwd'
.\out\runwhp.exe run python:3.12-slim python3 -c 'print(1)'
.\out\runwhp.exe run -it alpine:3.20 sh
Get-Content data.csv | .\out\runwhp.exe run -i alpine:3.20 wc -l
.\out\runwhp.exe run alpine:3.20 sh -c 'apk add -q curl && curl -sI https://example.com'
.\out\runwhp.exe run -p 8080:80 nginx:alpine
.\out\runwhp.exe run --add-host host.docker.internal:host-gateway alpine:3.20 wget -qO- http://host.docker.internal:3000/
.\out\runwhp.exe run -v ${PWD}:/src -w /src alpine:3.20 ls -l
.\out\runwhp.exe run --mount type=bind,source=C:\data,target=/data,readonly alpine:3.20 du -sh /data
.\out\runwhp.exe run --cpus 8 -m 2g -v ${PWD}:/src -w /src golang:1.26 go build ./...
.\out\runwhp.exe run -v pgdata:/var/lib/postgresql/data -e POSTGRES_PASSWORD=pw -p 5432:5432 postgres:17
.\out\runwhp.exe run -v ${PWD}:/app -v /app/node_modules -w /app node:22 npm ci
.\out\runwhp.exe run --tmpfs /run --storage-opt size=200g debian:12 sh -c 'apt-get update && apt-get install -y build-essential'
.\out\runwhp.exe volume ls
.\out\runwhp.exe pull debian:12
```

Containers that outlive the command, in the background:

```powershell
.\out\runwhp.exe run -d --name web --restart always -p 8080:80 nginx:alpine
.\out\runwhp.exe logs -f web
.\out\runwhp.exe logs -t --since 10m -n 20 web
.\out\runwhp.exe exec -it web sh
.\out\runwhp.exe stop web
.\out\runwhp.exe start web
.\out\runwhp.exe ps -a
.\out\runwhp.exe inspect -f '{{.State.Status}} {{.NetworkSettings.IPAddress}}' web
.\out\runwhp.exe rm -f web
.\out\runwhp.exe run --rm alpine:3.20 echo gone afterwards
```

Keeping the store small:

```powershell
.\out\runwhp.exe images
.\out\runwhp.exe rmi python:3.12-slim
.\out\runwhp.exe system df -v
.\out\runwhp.exe container prune --filter until=24h
.\out\runwhp.exe system prune -a --filter label!=keep
```

Images in and out of the store:

```powershell
.\out\runwhp.exe save -o python.tar python:3.12-slim
.\out\runwhp.exe load -i python.tar
.\out\runwhp.exe tag python:3.12-slim mine/python:dev
.\out\runwhp.exe history python:3.12-slim
.\out\runwhp.exe import -c 'ENV GREETING=hi' rootfs.tar mine/rootfs:1
.\out\runwhp.exe build -t registry.example.com/mine/app:1 .
.\out\runwhp.exe push registry.example.com/mine/app:1
```

A project of several containers, from a compose.yaml:

```powershell
.\out\runwhp.exe compose up -d --wait
.\out\runwhp.exe compose ps
.\out\runwhp.exe compose logs -f web
.\out\runwhp.exe compose exec db psql -U postgres
.\out\runwhp.exe compose down -v
```

The docker CLI, through runwhp's Engine API; see [Docker Engine API](#docker-engine-api):

```powershell
.\out\runwhp.exe docker-api start
docker --context runwhp run --rm -it alpine:3.20 sh
```

A container's files:

```powershell
.\out\runwhp.exe cp web:/etc/nginx/nginx.conf .
.\out\runwhp.exe cp .\site web:/usr/share/nginx/html
.\out\runwhp.exe diff web
.\out\runwhp.exe commit -m 'with the site' web mine/web:1
.\out\runwhp.exe export -o web.tar web
.\out\runwhp.exe pause web
.\out\runwhp.exe unpause web
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `-d`, `--detach` | off | Run the container in the background and print its ID; see [Containers](#containers) |
| `--rm` | off | Remove the container when it stops. Without it, the container is kept, with its writable layer, until `runwhp delete` |
| `--restart` | `no` | Start the container again when its process ends: `on-failure[:N]` when it exits non-zero, at most N times, `always`, or `unless-stopped`, which differ only when [runwhp's daemon](#the-daemon) starts. Not with `--rm`; `update --restart` changes it; see **Restarting** under [Containers](#containers) |
| `--log-driver` | `local` | `local` keeps the container's output in its log; `none` keeps none. `json-file` is `local` under Docker's name, which the Engine API reports |
| `--log-opt` | `max-size=20m`, `max-file=5` | `max-size=SIZE` rotates the log as a file would grow past SIZE, `-1` never; `max-file=N` keeps N files, the one being written included; repeatable. See **Output** under [Containers](#containers) |
| `--name` | none | Name the container, as well as its 64-digit ID. Names are case-insensitive |
| `-l`, `--label` | the image's | `KEY=VALUE`, or `KEY` for an empty value: a label on the container, over the image's; repeatable. See **Labels and filters** under [Containers](#containers) |
| `--label-file` | | A file of `KEY=VALUE` lines, read as Docker's client reads one; repeatable |
| `--health-cmd` | the image's `HEALTHCHECK` | A command `/bin/sh` runs in the container to check its health; see **Healthchecks** under [Containers](#containers) |
| `--health-interval`, `--health-timeout`, `--health-start-period`, `--health-start-interval`, `--health-retries` | `30s`, `30s`, `0s`, `5s`, `3` | When and how long checks run, and how many failures in a row make the container unhealthy; durations such as `500ms` or `1m` |
| `--no-healthcheck` | off | Run no healthcheck, though the image has one |
| `--stop-signal` | the image's, else SIGTERM | The signal `stop` sends first |
| `--stop-timeout` | `10` | Seconds `stop` and `restart` wait before SIGKILL, unless `-t` says |
| `--privileged` | off | What Docker's `--privileged` gives that a guest of the container's own can: its cgroup at `/sys/fs/cgroup` read-write, with the cpu, cpuset, io, memory and pids controllers to delegate, as docker:dind and BuildKit use them; `/sys` read-write; and `/dev/fuse`, `/dev/net/tun` and `/dev/kmsg`; and every capability, CAP_SYS_BOOT too, with which a reboot ends the container, as in Docker. Not the guest's other devices, which are runwhp's. Its guest grows as any other's, and its `/proc/meminfo` shows `-m`, by which kubelet sizes its node; see [Memory](#memory). See **Cgroups** under [Containers](#containers) |
| `--cap-add`, `--cap-drop` | Docker's 14 capabilities | Add a capability to the container's, or take one away: `NET_ADMIN` or `ALL`, say; repeatable. See [Capabilities and limits](#capabilities-and-limits) |
| `--security-opt` | Docker's seccomp profile | `no-new-privileges[:true\|false]` keeps setuid programs from giving privileges; `seccomp=FILE` gives a seccomp profile of Docker's format, `seccomp=unconfined` none; `systempaths=unconfined` leaves `/proc` and `/sys` unmasked and writable; repeatable |
| `--device-cgroup-rule` | Docker's devices | `TYPE MAJOR:MINOR ACCESS`, `"c 10:229 rwm"` or `"b 7:* rw"` say: let the container make and open the devices it names; repeatable |
| `--read-only` | off | Make the container's root file system read-only, but for what is mounted in it |
| `--init` | off | Run Docker's docker-init as PID 1, at `/sbin/docker-init`, which runs the command, passes it the signals it gets and reaps what is left to it; see **PID 1** under [Containers](#containers) |
| `--shm-size` | `64m` | `/dev/shm`'s size |
| `--sysctl` | | `NAME=VALUE`: set a kernel parameter, any one; repeatable |
| `--ulimit` | | `NAME=SOFT[:HARD]`: a resource limit of the container's process and every `exec`, `nofile` say; `-1` is none; repeatable |
| `-i`, `--interactive` | off | Pass stdin to the container. Without it, the container reads `/dev/null`. In the background, without a file or pipe for stdin, the container's input is open to `attach` |
| `-t`, `--tty` | off | Run the container on a pseudo-terminal of the console's size, with stderr merged into stdout, which is the container's `/dev/console` too, as with runc. With `-i`, stdin must be a console, and keys go to the container raw. `-it` works as a shorthand |
| `--entrypoint` | image's | Replace the entrypoint; `""` removes it. Also drops the image's command, as in Docker |
| `-e`, `--env` | | `KEY=VALUE`, or `KEY` to copy it from the host; repeatable |
| `-w`, `--workdir` | image's, else `/` | Working directory; created if missing |
| `-u`, `--user` | image's, else root | `name`, `uid`, `name:group` or `uid:gid`, resolved against the image's `/etc/passwd` and `/etc/group` |
| `--group-add` | none | Another group for the container's process and every `exec`, whoever its user, by name or gid; repeatable |
| `-m`, `--memory` | half this machine's memory | The container's memory, from `128m` up to this machine's memory. A guest takes only the memory it touches, and on runwhp's kernel boots on less and grows; see [Memory](#memory) |
| `--cpus` | the host's, up to 4 | CPUs' worth of processor time, from `0.01` to the host's logical processors, at most 64: that many vCPUs, rounded up, and for a fraction a quota too. `--cpu-quota` and `--cpu-period` say it in microseconds |
| `--cpuset-cpus` | any | Host CPUs the guest's vCPUs run on, `0-3,6` say, numbered from 0 across the host's processor groups: a vCPU for each, unless `--cpus` asks fewer. See **CPU sets** under [Capabilities and limits](#capabilities-and-limits) |
| `--cpuset-mems` | any | NUMA nodes, checked against this machine's and refused with Docker's text if it has none so numbered; a guest's memory is not placed by node |
| `--pids-limit` | none | How many processes and threads the container may have at once; `0` and `-1` are no limit |
| `--hostname` | the ID's first 12 digits | Hostname, also in `/etc/hostname` and `/etc/hosts` |
| `--domainname` | none | The container's domain name, which `hostname -d` and `domainname` print; `/etc/hosts` gives the container's address `HOSTNAME.DOMAIN HOSTNAME`, as Docker's does |
| `--network`, `--net` | `user` | `user` gives the container a network of its own through runwhp; `none` leaves it only loopback; a network's name puts it on that network, with the containers there, as `name=NAME,alias=ALIAS,ip=ADDRESS` does with an alias and an address; repeatable for networks of the user's; `container:NAME` shares that container's network, in its guest. See **User-defined networks** and **Another container's network** under [Networking](#networking) |
| `--network-alias` | | Another name for the container on its first network; repeatable |
| `--link` | | `NAME[:ALIAS]`: ALIAS, or NAME without one, names container NAME for this container alone, on the networks of `network create`'s the two share; repeatable. Refused on runwhp's default network. See **Links** under [Networking](#user-defined-networks) |
| `--mac-address` | from the address | The container's MAC address on its first network, as `02:00:00:aa:bb:cc`; `--network name=NAME,mac-address=MAC` gives another network's. A container's IPv6 link-local address follows it |
| `--ip` | | The container's address on its first network |
| `--ip6` | | The container's IPv6 address on its first network, one made with `--ipv6` |
| `-p`, `--publish` | | `[IP:][HOSTPORT:]PORT[/tcp\|/udp]`: listen on the host and forward to the container's TCP or UDP port; repeatable. IP defaults to `RUNWHP_PUBLISH_ADDRESS`, `127.0.0.1` and `::1` unless set; without `HOSTPORT`, or with `0`, any free port is taken, which `port` shows |
| `-P`, `--publish-all` | | Publish every exposed TCP and UDP port, the image's `EXPOSE` and `--expose`'s, on a free host port of the default address |
| `--expose` | | `PORT[-PORT][/PROTO]`: a port the container listens on, published only by `-P`; repeatable |
| `--add-host` | | `NAME:IP` or `NAME=IP`, added to `/etc/hosts`; repeatable. `NAME:host-gateway` also lets the container reach the host's `127.0.0.1`, and `::1`, at that name |
| `--dns` | | A DNS server, IPv4 or IPv6: in `/etc/resolv.conf` on the default network; on a user-defined one, a server the embedded DNS asks for names that are not containers'. Repeatable. See **DNS** under [Networking](#networking) |
| `--dns-search` | | A search domain for `/etc/resolv.conf`, or `.` for none; repeatable |
| `--dns-option` | | A `/etc/resolv.conf` option, such as `ndots:2`; repeatable |
| `-v`, `--volume` | | `HOSTPATH:PATH[:ro][,delegated]`: bind a host directory or file at `PATH`; a missing `HOSTPATH` is made as a directory, and `delegated` lets the guest cache writes; see [Delegated mounts](#delegated-mounts). `NAME:PATH[:ro][,nocopy]`: mount the named volume `NAME`, made if missing. `PATH` alone: an anonymous volume, removed with the container. Repeatable. See [Host files](#host-files) and [Volumes](#volumes) |
| `--mount` | | Docker's long form of `-v` and `--tmpfs`: `type=bind,source=HOSTPATH,target=PATH[,readonly][,consistency=delegated]`, where `HOSTPATH` must exist; `type=volume[,source=NAME],target=PATH[,readonly][,volume-nocopy][,volume-opt=size=SIZE]`, and `volume-opt=` with [Docker's local driver options](#dockers-local-driver-options) for a volume it makes; `type=tmpfs,target=PATH[,tmpfs-size=SIZE][,tmpfs-mode=MODE]` |
| `--tmpfs` | | `PATH[:OPTIONS]`: mount a tmpfs, `noexec`, `nosuid` and `nodev` unless the options say `exec`, `suid` or `dev`; repeatable. See [Volumes](#volumes) |
| `--volumes-from` | | `CONTAINER[:ro\|:rw]`: mount CONTAINER's bind mounts and volumes where it mounts them, all read-only with `:ro`; not its tmpfs. `-v` and `--mount` win at the same path; repeatable. See **Another container's volumes** under [Volumes](#volumes) |
| `--storage-opt` | `size=64g` | `size=SIZE`: how large the container's writable layer may grow, `1g` to `16t`. See [Storage](#storage) |
| `--pull` | `missing` | When to pull the image: `missing`, `always` or `never`. `never` also keeps runwhp from fetching its kernel |
| `--platform` | the image's, or `DOCKER_DEFAULT_PLATFORM` | The image's platform, such as `linux/arm64`; see [Other platforms](#other-platforms) |
| `--kernel` | runwhp's own | bzImage to boot instead; see [Kernel](#kernel) |
| `--debug` | off | Kernel console, init's steps and VMM statistics on stderr |

Exit codes follow Docker: the container's own code, 128+N if a signal N killed
it, 125 if runwhp failed, 126 if the command cannot be run, 127 if it does not
exist, and 130 if runwhp stopped the VM after Ctrl+C. When runwhp fails after
the guest booted, it prints the last kernel console lines.

Ctrl+C and Ctrl+Break send SIGINT to the container's process group, as a
terminal would. The container's process is PID 1, which the kernel spares
any signal it does not handle, so one that does not trap SIGINT goes on, as
with Docker, while a shell's commands in its group take it. With `--init`,
docker-init passes SIGINT on, and a command that does not handle it exits
with 130. A second Ctrl+C stops the VM at once. With
`-it`, Ctrl+C is a key like any other, and the container's terminal turns it
into SIGINT. Closing the console window, logging off or shutting down sends
SIGTERM to the container's main process and stops the VM 10 seconds later.
While the guest is still booting, Ctrl+C stops the VM at once.

With `-i` and a console but no `-t`, the console edits each line before
sending it, ends lines with `\n`, and Ctrl+Z at the start of a line ends the
input, as usual on Windows.

Images, layers and runwhp's kernel are cached in `%LOCALAPPDATA%\runwhp`, or
in `RUNWHP_ROOT` when it is set. `runwhp pull` fetches the kernel as well as
the image, so a machine prepared with it can run that image offline.
Registry credentials come from Docker's configuration and credential helpers.
Images of other platforms run too; see [Other platforms](#other-platforms).
`runwhp images` lists what is cached,
and `rmi`, the prunes and `system df` keep it in check; see
[Cleaning up](#cleaning-up).

In Git Bash, set `MSYS_NO_PATHCONV=1`, or MSYS rewrites container paths such
as `/tmp` into Windows paths before runwhp sees them; then
`-v "$(pwd -W):/src"` binds the current directory. Under mintty, the
default Git Bash window, stdin is a pipe rather than a console, so `-it`
fails with "the input device is not a TTY"; prefix the command with
`winpty`. Pipes from MSYS programs into native ones are slow (about 8 MB/s
on the test machine), and stdin through `-i` is no exception.

### Containers

Every `runwhp run` makes a container: a record in the store's `containers`
directory holding its configuration, resolved when it was made, its state,
its name if it has one, and its writable layer. A container is named by
its ID, its name, or any unique prefix of its ID.

| Command | |
| --- | --- |
| `create [run flags] IMAGE [COMMAND...]` | Make a container and boot it, but hold its process until `start`; prints its ID |
| `start [-a [-i]] CONTAINER...` | Start a created container's process, or a stopped container again, in a new VM on the writable layer it left. A running one is left as it is. `-a` attaches to it from its first byte of output, `-i` to its input too; see **Attaching** below |
| `attach [--no-stdin] [--sig-proxy=false] [--detach-keys KEYS] CONTAINER` | Show a running container's output as it comes, and pass it input if it takes it; exit with its exit code, or 0 on detaching |
| `wait CONTAINER...` | Wait for containers to stop, and print their exit codes |
| `stop [-t SECONDS] CONTAINER...` | Send the container's stop signal, SIGTERM unless `--stop-signal` or the image names another, then SIGKILL after the timeout: its `--stop-timeout`, or 10 s |
| `restart [-t SECONDS] CONTAINER...` | `stop`, then `start` |
| `pause CONTAINER...`, `unpause CONTAINER...` | Freeze every process in a running container, and thaw them; see **Pausing** below |
| `kill [-a] CONTAINER [SIGNAL]` | Send a signal, by name or number, to the container's process, or with `-a` to every process in it. The default is SIGTERM, as with runc; Docker's `kill` sends SIGKILL. A created container ends without starting |
| `exec [-i] [-t] [-d] [-e] [-w] [-u] [--privileged] CONTAINER COMMAND...` | Run another command in a running container, in its PID and mount namespaces, held to the container's capabilities and limits; `--privileged` gives it every capability |
| `logs [-f] [-t] [-n N] [--since TIME] [--until TIME] CONTAINER` | Print a container's output as its log holds it: `-t` with the time each line was written, `-n` the last N lines, `--since` and `--until` the lines written in a window, given as a date and time, Unix seconds, or a duration before now such as `10m` |
| `ps [-a] [-q] [-n N] [-l] [-s] [--no-trunc] [-f FILTER]... [--format FORMAT]` | List running containers, or with `-a` every one, newest first, as Docker's `ps` lists them; `container ls` too. See **Docker's output** and **Labels and filters** below |
| `list [-q] [-f FILTER]... [--format table\|json]` | List every container, newest first, in runwhp's own table, with runc's states, or those that match Docker's filters |
| `inspect [--type TYPE] [-f FORMAT] [-s] NAME...` | Describe containers, images, volumes and networks as JSON, in Docker's shapes, looking each name up as Docker does: a container first, then an image, a network and a volume. `-f` is a Go template, `-s` adds a container's sizes; `container inspect` too |
| `state CONTAINER` | Describe a container as JSON: runc's fields (`ociVersion`, `id`, `status`, `pid`, `bundle`), then runwhp's own |
| `stats [-a] [--no-stream] [--no-trunc] [--format FORMAT] [CONTAINER...]` | Show what running containers use, or with `-a` every one, every second until Ctrl+C, or once with `--no-stream`; see [Memory](#memory) |
| `top CONTAINER [-ef\|aux]` | List a running or paused container's processes, as `ps -ef` or `ps aux` shows them, with the guest's PIDs: every process in the guest but runwhp's init, from the `/proc` init holds, so an image needs no `ps` |
| `port CONTAINER [PORT]` | List a running container's published ports as they were bound, or where one is |
| `rm [-f] [-v] [-l] CONTAINER...` | Remove containers, printing each name as Docker's `rm` does, with their writable layers and logs, and with `-v` their anonymous volumes, which otherwise stay until `volume prune`. A running one needs `-f`, which kills it first. runwhp's links go with their container, so `-l` answers as Docker 29's does for links on its user-defined networks; `container rm` too |
| `delete [-f] [-v] CONTAINER...` | `rm`, as runc names it, printing nothing |
| `rename CONTAINER NAME` | Rename a container |
| `update [--restart POLICY] [--cpus N] [--cpuset-cpus LIST] [--pids-limit N] [-m SIZE] CONTAINER...` | Change containers' restart policy, CPUs, CPU set, pids limit and memory; see **Restarting** and [Capabilities and limits](#capabilities-and-limits) |
| `info [-f FORMAT]`, `version [-f FORMAT]` | Describe runwhp and its store, as Docker's `info` and `version` do, with runwhp's own lines where Docker has none; `system info` too |
| `events [--since TIME] [--until TIME] [-f FILTER]... [--format FORMAT]` | Print containers' create, start, die, pause, unpause, rename, health and destroy events, as Docker's `events` prints them, until Ctrl+C or `--until`; `--since` replays them from the containers' states; `system events` too |

A container made without `--name` gets one, an adjective and a noun, as
Docker's do: `brisk_heron`.

**Docker's output.** Since iteration 54, the commands that have Docker's
names print what Docker 29's CLI prints, byte for byte where the store
holds the same: `ps`, `rm`, `inspect`, `images`, `stats`, `network ls`,
`volume ls`, `system df`, `info`, `version` and `events`, and the
`container`, `image`, `network`, `volume` and `system` groups' commands.
`--format` takes `table`, Docker's default; `json`, a JSON object a line,
as Docker's; `table TEMPLATE`; or any other Go template, with Docker's
fields and functions (`json`, `join`, `split`, `upper`, `lower`,
`title`, `truncate`, `pad`), and Docker's texts and exit codes for an
error in one. `inspect`'s are runwhp's Engine API's shapes. runwhp's own
fields stay as extra template fields: `images`' `.Pulled` and
`.Complete`, `system df`'s Kernels line. `list` and `state` keep runwhp's
own shapes and runc's states, for scripts that read them. Short flags
combine, as Docker's CLI takes them: `ps -aq`, `run -dit`, `logs -fn 10`.
Scripts that read the old `images`, `network ls`, `volume ls`, `stats` or
`system df` tables, or `runwhp image inspect`'s runwhp-only fields, read
`--format json` or a template instead.

```powershell
.\out\runwhp.exe ps -a --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
.\out\runwhp.exe images --format '{{.Repository}}:{{.Tag}} {{.Size}}'
.\out\runwhp.exe inspect -f '{{json .Config.Labels}}' web
.\out\runwhp.exe events --since 10m --filter event=die --format '{{.Actor.Attributes.name}} {{.Actor.Attributes.exitCode}}'
```

A created container's VM is booted as it is made, which takes its volumes'
disks, its published ports and its addresses. If a running container has one
of them, the new one stays `created` without a VM, and boots as it is
started, as when Docker Compose makes a service's new container before it
stops the old. A published port is the exception on a network of `network
create`'s: the container boots without it and takes it as it starts. If it
still cannot have what it needs, `start` says what holds it, and the
container stays created.

States are runc's: `creating`, `created`, `running` and `stopped`, and
runwhp's own `restarting`, for a container waiting to be started again by
its restart policy. Unlike with runc, a stopped container can be started
again. A paused container is `running`, and `state` says `paused`, as
`docker inspect` does.

**Pausing.** The container's process, and those `exec` starts, run in a
cgroup of their own in the guest, which `pause` freezes through
`cgroup.freeze`, and `unpause` thaws, each in a few tens of ms. init, which
stays outside it, goes on serving the host: the clock, `stats`, `logs`,
`cp`, `diff`, `export` and `commit` work on a paused container, and its
memory is reclaimed as an idle one's is. `exec`, `attach`, and `delete`
without `-f` are refused, with Docker's words, and `list` shows
`Up 3 minutes (Paused)`. `kill` thaws the container once its signal is
sent, so that the signal is taken, as `docker kill` does, and so `stop`,
`restart` and `delete -f` work as on a running one. A process that leaves
the cgroup, which a privileged container's root can do, is not paused.

**Cgroups.** The container sees that cgroup at `/sys/fs/cgroup`, as the
root of a cgroup namespace of its own, as Docker's containers see theirs:
read-only, or, with `--privileged`, read-write, with the cpu, cpuset, io,
memory and pids controllers enabled for it to delegate. Tools that run
containers in a container, docker:dind and BuildKit, then make cgroups of
their own below it, as on Docker; `pause` freezes those too. Once a
container has moved its processes into cgroups below its own, as those
tools do, an `exec`'s process starts in the container process's, as runc
starts one.

**PID 1.** The container's process is PID 1 of a PID namespace of its own,
in a mount namespace of its own whose `/proc` is that namespace's, with
Docker's masks: `echo $$` prints 1, and `ps` in the container, or in an
`exec`, shows only the container's processes. An `exec`, a healthcheck and
`cp`'s helpers join both namespaces, and a build step's shell is PID 1 too.
A container sharing another's network has a PID namespace of its own, and
the other does not see its processes. PID 1 keeps the kernel's rules, as
with Docker: a signal it has no handler for does nothing, `kill -9 $$` from
it included, so `stop` of a process that does not handle SIGTERM waits out
the timeout, 10 s unless `-t` says, and ends it with SIGKILL, 137. Orphans
go to PID 1, which reaps them or leaves them as zombies.

`--init`, as Docker's, makes PID 1 a docker-init: runwhp's guest init,
bound read-only at `/sbin/docker-init`, which runs `/sbin/docker-init --
COMMAND...` as tini does. It runs the command in a process group of its
own, the terminal's foreground one with `-t`, passes it the signals it gets,
reaps what is left to it, and exits as the command does, 128 and the
signal's number for a signal. A `stop` then ends a command that handles no
SIGTERM at once, with 143. It costs some 2.4 ms of a run. The Engine API's
`HostConfig.Init` and compose's `init: true` give it too.

Images that bring an init of their own boot as on Docker. systemd, as kind's
node image runs it privileged with `-t`, boots to `multi-user.target`,
writing its status to `/dev/console`, which with `-t` is the container's
terminal, as runc binds it; `stop` sends the image's stop signal,
SIGRTMIN+3, and systemd halts in under a second (0.85-0.89 s), ending the
container with 130. s6-overlay's `/init`, as linuxserver's images run it,
starts its services and stops them in some 3 s of its own, as on Docker.
A container with CAP_SYS_BOOT, given by `--cap-add SYS_BOOT`, `ALL` or
`--privileged`, ends as Docker's does on a reboot: `reboot -f` ends it
with 129, `halt -f` and `poweroff -f` with 130. Its VM is not rebooted, and
a container sharing its guest goes on.

**What changed in iteration 53.** A container's process shared the guest's
PID namespace and was never PID 1. As it is PID 1 now, these act as they do
with Docker:

| What changed | What gives the old behaviour back |
| --- | --- |
| `stop` of a process with no SIGTERM handler, `sleep` say, takes the timeout, 10 s, and ends 137 | `--init`, or a `trap` of TERM in a shell, or `--stop-timeout`, or `-t` on `stop` |
| `kill -9 $$`, or `kill` of PID 1 from an `exec`, does nothing | `--init` |
| Ctrl+C on a foreground run does nothing to a process with no SIGINT handler | `--init`, or Ctrl+C twice |
| `ps` in the container, or an `exec`'s, shows neither runwhp's init nor the processes of a container sharing its network | none, as with Docker |
| an orphan's zombie stays until PID 1 reaps it | `--init` |

**Who runs a container.** A container has a VM only while a runwhp process
runs it, holding the record's `lock` file exclusively; whether that file is
held is how other runwhps tell whether it runs. A foreground `run` runs its
own container, which ends with its terminal, as before. `create`, `run -d`
and `start` hand the container to a runwhp of its own, started detached
from the console, in a process group of its own and, where the caller's
job object allows, out of that job, so closing the terminal or the IDE
leaves it running. A session whose job does not let its processes leave
it, as some ssh servers and CI runners make, gets a warning, and its
containers end with it. Logging off [stops them](#the-daemon), unless
runwhp's daemon runs in a logon of its own: it then starts those
runwhps itself, in a logon of its own that outlives the session that asked
and its job. A container whose runwhp died
is recorded as stopped, with exit code 255, by whoever looks next; its
writable layer replays its journal when it starts again, keeping what the
container had synced. The runwhp running a container, in the foreground or
not, serves a named pipe, for this user only, on which `start`, `stop`,
`kill` and `exec` reach it.

**Output.** A container in the background writes its output to the files
the command that started it had for stdout and stderr, if they are files
(`runwhp run -d ... > out.log`), and otherwise to its log, which `logs`
prints, stdout to stdout and stderr to stderr. Pipes are not handed over:
capturing one, as `id=$(runwhp run -d ...)` does, would then wait for the
container to end. With `-i`, its stdin is the caller's if that is a file
or a pipe, and otherwise open to `attach`. With `-t`, its terminal is 24 by
80 until someone attaches. A container run in the foreground writes its
output to its log as well as to the terminal, unless it is run with
`--rm`, so `logs` works on every kept container; `--log-driver none` keeps
no log. runwhp's own messages about a container in the background go to
`runwhp.log` beside the log, kept to two files of 1 MiB.

**Logs.** A log records when each piece of output was written, by the
host's clock, and rotates as Docker's `local` driver does: once its file
would grow past 20 MB it is renamed `log.1`, the files before it moving up
one, and the fifth is dropped, so a container's log takes at most 100 MB;
`--log-opt max-size` and `max-file` change that. `logs -t` prints the time
each line was written, which is when its first byte was. Lines of stdout
and stderr are in the order runwhp received them, which, for writes
close together, need not be the order the container made them in.
`logs -f` follows the log from file to file as it rotates, and loses
output only if it falls more than the files kept behind. Logs written by
runwhp before iteration 13 have no times, and still print.

**What start uses.** A container's configuration is resolved when it is
made: the image's layers, the command and environment, `-e KEY` values,
bind sources as absolute paths, volumes, ports, the hostname, and a kernel
named with `--kernel` or `RUNWHP_KERNEL`. `start` uses that, not the
caller's directory or environment, and never pulls: a layer missing from
the store fails it. It binds the published ports again, failing if one is
taken, and makes missing bind directories again, as `-v` did. runwhp's own
kernel and `runwhp-init` are those of the runwhp that starts it. A created
container holds its RAM, volumes and ports until it is started or deleted.

**Attaching.** `runwhp attach` shows a running container's output from
then on, wherever else it goes: its log, its files, or the console of the
runwhp that runs it in the foreground. It exits with the container's exit
code once it stops. A container in the background run with `-i` and no
file or pipe for input takes the attached console's input: keys as they
are pressed with `-t`, lines without. `run -d -it` keeps a shell for
whoever attaches next, and `create -i` takes input once, so the first
attached input to end, as `start -ai` with a file does, ends the
container's. Ctrl+P Ctrl+Q, or `--detach-keys`, detach and leave it
running; without `-t`, Ctrl+C sends it SIGINT. Several runwhps can attach
at once, and the terminal takes the size of the last to change. A runwhp
attached to a container run in the foreground gets its output only. The
container's output waits for the slowest attached runwhp once 1 MiB is
queued for it, as Docker's waits for its attached clients, but goes to the
container's log, or the console of the runwhp running it, first; a VM
that stops leaves what it wrote last queued, rather than waiting, and the
attached get it however slowly they read, while the container can be started
again or removed. `start -a` boots a stopped container, attaches,
and only then starts its process, so its first output is not missed; it
takes one container, and its output also goes to the container's log. `wait` prints how containers ended, once they have.

```powershell
.\out\runwhp.exe run -dit --name dev alpine:3.20 sh
.\out\runwhp.exe attach dev       # Ctrl+P Ctrl+Q to leave it running
.\out\runwhp.exe wait dev
```

**exec.** `runwhp exec` runs a command in a running container, with the
container's environment, working directory and user unless `-e`, `-w` or
`-u` say otherwise; the working directory must exist. `-i`, `-t` and Ctrl+C
work as with `run`, and a second Ctrl+C kills the command; `-d` starts it
and returns. The command reaches a server in `runwhp-init` over a virtio
socket device, whose servers nothing inside the container can connect to;
the one port the host listens on, for [host pipes](#host-pipes), answers
init alone. When the
container's process exits, everything exec started is killed, and `exec`
exits with 137.

**Restarting.** `--restart` starts a container again when its process
ends, in a new VM on the writable layer it left: `on-failure` when it
exits other than 0, at most N times with `on-failure:N`, and `always` or
`unless-stopped` whatever it exits with; the last two differ only when
[runwhp's daemon](#the-daemon) starts, as Docker's do when its daemon
starts. The runwhp running the
container restarts it, after Docker's delays: 100 ms, doubling each time
up to a minute, and back to 100 ms once a run has lasted 10 seconds.
Meanwhile the container is `restarting`, which `list` shows as
`Restarting (CODE) ... ago`, with how many times it has been started again
in `state`'s `restartCount`. A container is not started again when:

- `stop`, `kill`, with any signal, or `delete -f` ended it, as with Docker;
- its first run never started its process: a port taken, say, fails
  `run`. Later boots that fail, the same port taken, are retried like a
  run that ended;
- the runwhp running it ends, killed or with the logon session, which also
  ends the container; [runwhp's daemon](#the-daemon), as it starts, starts
  it again.

While it waits, `start` leaves it be, `wait` waits for its next run to end,
`stop`, `kill` and `delete -f` end it for good, and `exec`, `attach` and
`delete` without `-f` refuse it. `restart` stops it and starts it again,
counting restarts from 0. A container run in the foreground with
`--restart` is handed over, as Docker's daemon keeps it: `run` exits with
the first run's exit code, and a runwhp in the background takes the
container over, with its lock, and starts it again, its output going to
the log, its `-i` input open to `attach`. A foreground run interrupted
with Ctrl+C, or ended with its console, is not handed over. Input from a
file or pipe goes to the first run only.

`runwhp update --restart POLICY CONTAINER...`, or `runwhp container update`,
changes containers' restart policy, as `docker update --restart` does: a
running container goes on, and the new policy decides what follows when
its process ends; one waiting to start again starts, or stops, by it. A
container run with `--rm` is refused, in Docker's words. `update` also
changes a container's [limits](#capabilities-and-limits).

**Healthchecks.** The runwhp running a container checks its health as
Docker's daemon does: the image's `HEALTHCHECK`, or `--health-cmd` and the
other `--health-*` flags over it, run in the container through the same
server `exec` uses. The first check comes an interval after the process
starts; while the container is `starting` within its start period, checks
come every start interval, and their failures do not count; after that,
every interval. A check that exits 0 makes the container `healthy`; as many
failures in a row as the retries make it `unhealthy`; a check that outruns
its timeout is killed and fails, with Docker's "Health check exceeded
timeout". `state` shows the check, and its health with the last five
results, each with up to 4096 bytes of output; `list` shows
`Up 3 minutes (healthy)`, `(unhealthy)` or `(health: starting)`, and
filters with `-f health=`. A paused container is not checked. A container
started again starts again as `starting`, keeping its last results, and a
stopped one keeps its last health. Being unhealthy restarts nothing, as with
Docker. A check costs the container's runwhp about 18 ms of CPU on the test
machine, guest included. Like `exec`, it needs vsock in the guest's kernel,
which runwhp's has.

```powershell
.\out\runwhp.exe run -d --name db --health-cmd 'pg_isready -U postgres' --health-interval 2s -e POSTGRES_PASSWORD=pw postgres:17
.\out\runwhp.exe list -f health=healthy
```

**Labels and filters.** A container has its image's labels, with
`--label-file`'s and `--label`'s over them, as Docker gives it; `state`
shows them, and `commit` writes them into the image. `ps -f` and `list -f`
take Docker's container filters: `id` (a prefix), `name` (a regular
expression), `label` (`KEY` or `KEY=VALUE`), `status` (`created`,
`running`, `paused`, `restarting`, `exited`), `health` (`starting`,
`healthy`, `unhealthy`, `none`), `network`, `ancestor` (the image, by name
or ID), `exited` (an exit code), `volume`, `before` and `since` (a
container, by name or whole ID: those made before or after it),
`publish` and `expose` (`PORT[/PROTO]` or a range, `8000-8080/udp` say:
running containers that publish or expose one, as Docker's match), and
`is-task` (`false` matches every container, `true` none, as Docker's
without a swarm). A key given more than once matches any of its values,
except `label`, which must match every one, and every key given must
match.

```powershell
.\out\runwhp.exe run -d --label tier=back --name api mine/api:1
.\out\runwhp.exe ps -f label=tier=back -f publish=8080
```

**Removing.** `--rm` removes a container when it stops, however it stops,
and such a container cannot be started again, nor given `--restart`. Other containers stay until
`rm`; in Git Bash, `runwhp rm $(runwhp ps -aq -f status=exited)` removes
every one that has exited.

### Capabilities and limits

**What changed in iteration 33.** A container had every capability but
SYS_BOOT. A new one has Docker's defaults, so what worked only for the others
now fails, as it does with Docker:

| What fails | What gives it back |
| --- | --- |
| `mount` | `--cap-add SYS_ADMIN` |
| `ip link`, `iptables` | `--cap-add NET_ADMIN` |
| `date -s` | `--cap-add SYS_TIME` |
| `strace -p` on another user's process | `--cap-add SYS_PTRACE` |
| `sysctl -w`, `drop_caches` | `--sysctl`, or `--security-opt systempaths=unconfined` |
| any of them | `--privileged` |

A container made before keeps what it had, until it is made again.

**What changed in iteration 34.** A container has Docker's seccomp profile and
device cgroup too, so what they refuse fails as it does with Docker:

| What fails | What gives it back |
| --- | --- |
| `unshare`, `keyctl`, `bpf`, `perf_event_open`, `add_key` | `--cap-add SYS_ADMIN` for `unshare`, `bpf` and `perf_event_open`, as Docker's profile has it; `--security-opt seccomp=unconfined` for all |
| `clone3` answers ENOSYS, and libc falls back to `clone` | the same |
| opening a node `mknod` made for a disk, `/dev/fuse` or `/dev/kmsg` | `--device-cgroup-rule "b 254:* rw"`, say |
| any of them | `--privileged` |

A container made by iteration 33's runwhp gets both at its next start, as
Docker applies its profile at each one; one made before keeps what it had. A
container *created* by an older runwhp, whose VM is already up, gets them once
it has stopped and started again.

**Capabilities.** The container's process, its `exec`s, its healthcheck and a
build's `RUN` steps have Docker's 14 by default: CHOWN, DAC_OVERRIDE, FOWNER,
FSETID, KILL, SETGID, SETUID, SETPCAP, NET_BIND_SERVICE, NET_RAW, SYS_CHROOT,
MKNOD, AUDIT_WRITE and SETFCAP. `--cap-add` and `--cap-drop` combine as
Docker's do: an added one wins over a dropped one, `--cap-add ALL` gives all but
those dropped, and `--cap-drop ALL` leaves those added. A user other than root
has none, but can use those of setuid programs and files, unless
`--security-opt no-new-privileges`. A privileged container has every one,
whatever these flags say. SYS_BOOT, given so, lets the container reboot, which
ends it, as in Docker, and not its VM; see **PID 1** under
[Containers](#containers). Without it, `reboot` fails with EPERM, from the
capability and from Docker's seccomp profile, which lets `reboot(2)` through
only for a container that has it, so an `exec --privileged` in one that does
not cannot reboot either.

**Masked paths.** `/proc/kcore`, `/proc/keys`, `/sys/firmware` and the others
Docker hides are hidden, and `/proc/sys`, `/proc/sysrq-trigger` and the others
it makes read-only are read-only. Without that, root could have the kernel run
a program with every capability, through `kernel.core_pattern`, whatever its
own are. There is no AppArmor profile: the guest has no AppArmor.

**Seccomp.** The container's process, its `exec`s, a privileged one too, as
Docker's, its healthcheck and a build's `RUN` steps are held to Docker's default
profile, resolved against the container's capabilities as Docker resolves it:
`--cap-add SYS_ADMIN` opens `unshare` and `mount`, say. The filter covers i386
system calls too, which 32-bit programs make. `--security-opt seccomp=FILE`
gives a profile of Docker's format instead, read by `run` as the docker CLI
reads it and kept in the container's record; `seccomp=unconfined` gives none.
A profile with `SCMP_ACT_NOTIFY` or a listener is refused. A privileged
container has none. Docker's profile allows what its newer kernels' system
calls are, which Docker's own libseccomp is too old to know: `uretprobe`,
`statmount`, `listmount`, `lsm_*` and the like work under runwhp, where Docker
refuses them.

**Devices.** A container may make any device node, but opens only Docker's
devices: `null`, `zero`, `full`, `random`, `urandom`, `tty`, `console`, `ptmx`,
the pseudo-terminals and `tun`. That keeps its root from reading or writing
its VM's disks through a node of its own. `--device-cgroup-rule` opens more, as
with Docker; a privileged container opens all. Docker in Docker and BuildKit
add their containers' rules beside these.

**The network.** As with Docker, a user other than root can listen on ports
below 1024, and ping.

**`--read-only`** holds for `/etc/hosts`, `/etc/hostname` and
`/etc/resolv.conf` too. `/dev`, `/dev/shm`, volumes, bind mounts and `--tmpfs`
stay writable, and `cp` copies into those alone.

**`--sysctl`** takes any parameter, `vm.max_map_count` included, where Docker
takes only those of a namespace: the kernel is the container's own. One that
cannot be set fails the start.

**`--ulimit`.** By default a process may open 1024 files, and up to 1,048,576 if
it asks, and there is no limit on processes. `--ulimit` costs nothing at start.

**CPUs and processes.** `--cpus 1.5` gives the guest 2 vCPUs, and the
container's processes together 1.5 CPUs' worth of time, as `cpu.max` on
their cgroup. `--pids-limit` is `pids.max` there. A kernel of yours without the
cgroup controller for one fails the start.

**CPU sets.** `--cpuset-cpus 2,5` gives the guest a vCPU for each CPU
named, 2 here, unless `--cpus` asks fewer, and has Windows run each vCPU's
thread on those CPUs alone, as Docker's cpuset has the container's
processes run on them; `nproc` in the container counts the vCPUs. Two
spinning vCPUs so pinned keep CPUs 2 and 5 busy, and the host's others at
their idle load. CPUs are numbered as Linux numbers a machine's, from 0,
across the host's processor groups in order; Docker's texts refuse one the
host does not have. Only the vCPUs are pinned: the threads of the
container's runwhp that serve its disks and network run anywhere, where
Docker's cpuset holds every process of the container. In the guest the
vCPUs are numbered from 0, so the container's `cpuset.cpus` does not name
the host's CPUs, and `cpuset.cpus.effective` is not there. `update
--cpuset-cpus` repins a running container's vCPUs at once: a set smaller
than they are also narrows the container's cgroup to as many vCPUs, and a
larger one lets them run on any CPU of it, keeping the VM's count until
the container starts again. A container on another's network shares its
guest, and its CPU set is refused.

**Busy containers.** A container that keeps about one of the host's CPUs
busy for half a second gives way to others: Windows runs its vCPUs one
priority step below the usual, until they are no longer busy. So another
container, or a program, starts at once beside it: beside 16 busy vCPUs a
container takes 0.25 s, where it took 2 to 4 s, and a FreeBSD one 0.55 s
rather than half a minute. A container alone on the machine is as fast as
ever. The cost is that programs of Windows's own go first: a build in a
container gets less of the machine while a native one uses every CPU. It is
slowed down, not starved, as one left with less than half a CPU for a second
has its usual priority again for a while. Containers that are starting, and
those whose volume others use through them, never give way. Set
`RUNWHP_CPU_PRIORITY=normal` where a container is started to have it compete
with everything as an equal.

**Changing them.** `update --cpus`, `update --cpuset-cpus` and `update --pids-limit` change a running or
paused container at once, and `update --memory` one whose guest grows, on
runwhp's own kernel; see [Memory](#memory). More CPUs
than its VM has, and the memory of another container, change a stopped or a
created one, and are refused for one that runs; then nothing changes, the
restart policy included.

```powershell
.\out\runwhp.exe run -d --name web --cap-drop ALL --cap-add NET_BIND_SERVICE `
    --security-opt no-new-privileges --read-only --tmpfs /tmp `
    --pids-limit 100 --cpus 0.5 -p 8080:80 my/web
.\out\runwhp.exe update --cpus 1 --pids-limit 200 web
```

### The daemon

Each container has a runwhp of its own, and no daemon holds them; but
Windows can start one runwhp for the store, its daemon, at boot and as you
log on, which starts containers as Docker's daemon does as it starts, and
runs containers in the background in a logon of its own, so that they
outlive yours:

```powershell
.\out\runwhp.exe daemon enable --docker-api
.\out\runwhp.exe run -d --restart unless-stopped --name web -p 8080:80 nginx:alpine
.\out\runwhp.exe daemon status
.\out\runwhp.exe daemon disable
```

**Enabling it.** `enable` registers a scheduled task of yours that starts
the daemon, and runs it at once. A task that runs whether or not you are
logged on, at boot and as you log on, in an S4U logon of its own, which
keeps no password and which a logoff does not end, can only be registered
by an administrator: UAC asks for consent once, and the daemon then runs
with UAC's filtered token, at medium integrity, as your unelevated
processes do, so that no container runs elevated. Declined, without an
administrator's rights, or with `--logon-only`, the task runs the daemon
as you log on, in your logon, and it ends as you log off, with the
containers it runs; those whose restart policy says so start again as you
log on. `--docker-api` has the daemon start the [Engine
API](#docker-engine-api) too, as `docker-api start` does, and
`--docker-engine` serve Docker's own pipe with it. `disable` stops the
daemon and removes its task, with UAC's consent again for the first kind;
containers, and the Engine API, keep running. `start` and `stop` start
its task now and stop it, and `status` says how it runs and whether
containers outlive a logoff. Its log is `daemon\daemon.log` in the store.
Each store has a daemon, and a task, of its own: `\runwhp\daemon`, and for
another `RUNWHP_ROOT`, `\runwhp\daemon-` and the store's hash.

**What it starts as it starts.** The containers that are not running and
whose restart policy says to, as Docker's daemon chooses them:

| Policy | Started when the daemon starts |
| --- | --- |
| `always` | always, even after `stop` |
| `unless-stopped` | unless `stop`, `kill` or `delete -f` ended it |
| `on-failure[:N]` | if it ended with a code other than 0, not by hand, within its N restarts |
| `no` | never |

A container that has never run, or was run with `--rm`, is not started. One
that a sign-out or a shutdown ended did not end by hand, so `always` and
`unless-stopped` start it again, and `on-failure` does unless it exited
with 0. The daemon starts four at a time; one that fails is logged, and the
others go on.

**Signing out and shutting down.** As Windows signs you out, restarts or
shuts down, containers are stopped, as Docker's daemon stops its own as it
ends: each gets its stop signal, and SIGKILL after its `--stop-timeout`, or
10 s, and is recorded with its own exit code, so that a database shuts down
cleanly. All of a store's are stopped at once, and then the servers of the
volumes they shared. The time Windows gives bounds it:

| Container | Stopped | At most |
| --- | --- | --- |
| in the background, in your session | at a sign-out, a restart or a shutdown | 20 s; Windows may show "Stopping container NAME", and forcing it on ends them at once |
| run by the daemon that outlives a logoff, in session 0 | at a restart or a shutdown; a sign-out leaves it running | 4 s, as Windows gives such processes about 6 s |
| in the foreground | as its console closes, through its stop signal | about 5 s |

Session 0's containers are stopped by the daemon, so only while it runs. A
container whose runwhp is killed, or that Windows ends first, is recorded
with exit code 255, and replays its journal as it starts again.
`RUNWHP_SHUTDOWN_STOP=0`, set where the container or the daemon is started,
leaves them to that.

**What it runs.** While the daemon runs, `run -d`, `create`, `start`,
`restart`, a foreground run's hand-over and `docker-api start` have the
daemon start the runwhp they want in the background, rather than start it
themselves: it is then in the daemon's logon, out of the session that
asked and of any job that keeps its processes in, as ssh servers and CI
runners make. The runwhp that asks hands the daemon the files its output
goes to, its input, and the pipe it hears back on, and gives it its
environment and directory, so that nothing else changes. The daemon
starts only runwhps that run a container, or the Engine API: it does not
run containers itself, each keeps its runwhp, and they outlive it.
`RUNWHP_DAEMON=0` starts them in the caller's session, as before. A
container binding a folder on a mapped network drive, or one `subst`
made, which only your logon has, is started there too, with a warning.

### Networking

Unless run with `--network none`, the container has one interface, `eth0`,
on a private network that exists only inside runwhp:

| Address | What it is |
| --- | --- |
| `10.0.2.15/24` | The container |
| `10.0.2.2` | The gateway, which is runwhp itself. With `--add-host NAME:host-gateway`, connections to it reach the host's `127.0.0.1`, or its `::1` for a port only `::1` or `::` listens on; without it they are refused |
| `10.0.2.3` | DNS, answered by runwhp |

runwhp ends the container's TCP connections and UDP flows itself and opens
the same connections from the host, as any program on the host would. The
container reaches whatever the host reaches, LAN and VPN included, and nothing
in the host's network configuration changes. Names resolve through Windows's
own resolver, so the hosts file, VPN DNS and per-domain DNS servers apply as
they do on the host. The default network is IPv4 only, as Docker's
default bridge is without `daemon.json`: AAAA queries get an empty
answer, which sends programs straight to IPv4. User-defined networks may
have IPv6 too, or alone: see **IPv6** under
[User-defined networks](#user-defined-networks).

The host's loopback is closed to the container unless `host-gateway` opens
it. A service that listens on all of the host's interfaces can still be
reached at the host's LAN address, as with Docker.

**Published ports.** `-p 8080:80` listens on the host's `127.0.0.1:8080`
and `[::1]:8080` and forwards each connection to port 80 in the container, which sees it
come from `10.0.2.2`. `-p 5353:53/udp` does the same for UDP: each client
of the host's port has a flow of its own to the container's, from the
gateway, which carries the container's answers back to that client and
ends after 60 s with nothing sent either way. A connection that arrives
before anything in the container listens on the port is accepted and
then closed, and a datagram lost, as with Docker.

`-p 80`, without a host port, takes any free one, as Docker's random host
ports do; `-P` publishes every TCP and UDP port the image exposes, or
`--expose` names, so. Each boot binds them anew, so a container started
again may get other ports; `runwhp port` and the Engine API's inspect give
those bound now, with their protocols.

A port published without an address listens on `127.0.0.1` and `::1`,
on one host port, so that a client that tries `localhost` as `::1` first,
as Python and .NET do, finds it at once; Docker's listens on every
address. A host without IPv6 listens on `127.0.0.1` alone.
`RUNWHP_PUBLISH_ADDRESS` names other addresses, separated by commas, as
Docker's daemon's `--ip` does: `0.0.0.0` for every IPv4 address, `::` for
every address; a user-defined network's `host_binding_ipv4` comes before
it. Listening on more than the loopback,
`-p 0.0.0.0:8080:80` included, has Windows Firewall ask, once for each
runwhp.exe, whether to allow it, and allowing it on public networks needs
an administrator. The setting is read by the process that makes the
container: `runwhp run` or `create`, `runwhp compose`, or the
`docker-api` server, which reads it as it starts. nerdctl gives runwhp
`0.0.0.0` for a port given without an address, as for one given with
it, so its containers listen on every IPv4 and IPv6 address either
way.

**DNS.** `--dns`, `--dns-search` and `--dns-option`, and compose's `dns`,
`dns_search` and `dns_opt`, set a container's `/etc/resolv.conf` as
Docker's do on its default bridge: the servers, reached from the host as
any other, the search domains, `.` for none, and the options, as given.
On a user-defined network the container keeps the embedded server, below,
which asks `--dns`'s servers for names that are not containers', from the
host, as Docker's does: a server at a loopback address, `127.0.0.1` or
`::1`, is the host's own, and one at the gateway, IPv4's or IPv6's, the
host's loopback, with `host-gateway`. IPv6 servers on the default
network are written as given, though the container has no IPv6 there,
as Docker writes them.

**ping.** An echo request to an address beyond the gateway is sent again
from the host, through Windows's ICMP helper, which needs no
administrator, and the reply comes back from where it went, as do the
"time exceeded" messages `traceroute -I` relies on. Other ICMP, and
traceroute's UDP probes, go no further than the gateway. What the
container may not reach, as for TCP and UDP, gets no reply.
Containers on a network of their own ping each other directly.

#### User-defined networks

The default network keeps every container alone, at the same address.
Containers on a network made with `runwhp network create` reach each
other, by name, alias or address, as on a Docker network:

```powershell
.\out\runwhp.exe network create app
.\out\runwhp.exe run -d --name db --network app -e POSTGRES_PASSWORD=pw postgres:17
.\out\runwhp.exe run -d --name web --network app --network-alias api -p 8080:8080 mine/web:1
.\out\runwhp.exe run --rm --network app alpine:3.20 sh -c 'nc -z db 5432 && wget -qO- http://api:8080/'
```

| Command | |
| --- | --- |
| `network create [OPTIONS] NAME` | Make a network, and print its ID. Options, as Docker's: `--subnet`, `--gateway`, `--ip-range`, `--aux-address NAME=IP`, `--ipv6`, `--ipv4=false`, `--internal`, `-o`/`--opt`, `--label`, `--ipam-opt` |
| `network ls [-q] [--no-trunc] [-f FILTER]... [--format FORMAT]` | List networks, as Docker's `network ls`: the user's, and the built-in `user`, `host` and `none`; or those that match `name`, `id`, `label`, `driver` or `type` (`custom` or `builtin`) |
| `network inspect [-f FORMAT] NETWORK...` | Describe networks as JSON, in the shape of `docker network inspect`, with the containers running on them |
| `network rm NETWORK...` | Remove networks no container is running on |
| `network prune [-f] [--filter FILTER]...` | Remove every network no container is running on, or those of them that match `until`, `label` and `label!`; `system prune` does too |
| `network connect [--alias NAME]... [--link NAME[:ALIAS]]... [--ip ADDRESS] [--ip6 ADDRESS] NETWORK CONTAINER` | Put a container on a network, at once if it runs |
| `network disconnect NETWORK CONTAINER` | Take a container off a network, at once if it runs |

`run` and `create` take `--network NAME` more than once, Docker's long
form `--network name=NAME,alias=ALIAS,ip=ADDRESS,ip6=ADDRESS,mac-address=MAC,link=NAME:ALIAS`, and
`--network-alias`, `--ip`, `--ip6`, `--mac-address` and `--link`, which go with the first network
named. Network names are letters, digits, `_`, `.` and `-`, starting with
a letter or digit, one character or more, as Docker's. `bridge` and `default`
are other names for `user`; a container is on `user` or `none`, or on
networks of the user's, not both.

**Addresses.** A network not given `--subnet` gets one from Docker's pools as it is made:
`172.18.0.0/16`, then `172.19.0.0/16` and on to `172.31.0.0/16`, then
`192.168.0.0/16` in `/20`s, past any the host's interfaces or other
networks are on. One given may overlap the host's interfaces, as
Docker's may, but not another network's. The gateway is `--gateway`, or
the first address of `--ip-range`, or of the subnet. A container leases
the lowest free address of the range, or the subnet, past the gateway and
`--aux-address`'s, as its VM boots, and gives it back as it stops, as
Docker hands addresses out, unless `--ip` asked for one anywhere in the
subnet; its MAC address is `02:42` and its address, as Docker's were, or
`--mac-address`'s, which any unicast address may be, as with Docker; peers
find it by ARP and neighbour discovery, and its link-local address
follows it. Two containers on one network may not have one MAC, which
Docker allows. A
container on more than one network has an interface on each, `eth0` for
the network whose name sorts first, and the others after it, or as
each network's `com.docker.network.container_iface_prefix` names them;
the default route and published ports go through the first network that
is not internal, as Docker routes them.

**Internal networks and options.** A network made with `--internal`
reaches nothing beyond its containers: no default route, no host,
host-gateway included, and no names but theirs, which runwhp's DNS
answers, as Docker's does. A container on it alone publishes no ports.
Of the bridge's `-o` options, `com.docker.network.driver.mtu` sets the
interfaces' MTU, from 68 to 65520; `com.docker.network.bridge.host_binding_ipv4`
where ports published without an address listen;
`com.docker.network.bridge.enable_icc=false` keeps the containers apart
but for their names; and `com.docker.network.container_iface_prefix`
names their interfaces. Those that would route containers' addresses
beyond the network, `enable_ip_masquerade=false`, `inhibit_ipv4=true`
and a `gateway_mode_ipv4` other than `nat`, are refused; others are kept
and change nothing, as Docker keeps keys it does not know.

**IPv6.** `network create --ipv6` makes a network IPv6 as well as IPv4,
as Docker 29's does, and `--ipv4=false --ipv6` IPv6 alone; Compose's
`enable_ipv6` and `enable_ipv4: false`, and the Engine API's
`EnableIPv6` and `EnableIPv4`, do the same. Its IPv6 subnet is a `/64`
given with `--subnet`, beside an IPv4 one, or the lowest free of a
unique local `/48`, `fdXX:XXXX:XXXX::/48`, chosen at random for the store
once, as Docker derives one from its engine's ID; `--gateway`,
`--ip-range` and `--aux-address` take IPv6 addresses in it. The gateway
is `::1` of the subnet, and containers lease the lowest free addresses
from `::2`, or `--ip6`'s, or Compose's `ipv6_address`. A container's
interface has its address, with no duplicate address detection, so that
it is usable at boot, a default route through the gateway, and a
link-local address of its MAC; `/etc/hosts` names the container at both
addresses, and an interface on a network without IPv6 has IPv6 turned
off, as Docker sets them. On an IPv6-only network a container has no
IPv4 address, and its MAC is `02:42` and the last 32 bits of its IPv6
address; an `--ip6` whose last 32 bits another container's has is
refused. `inspect` gives `GlobalIPv6Address`, `GlobalIPv6PrefixLen` and
`IPv6Gateway`, and `network inspect` both configurations and each
container's `IPv6Address`.

Containers on the network reach each other over IPv6 as over IPv4: TCP,
UDP and ICMPv6, by name, by address and at their link-local addresses,
once the kernel has checked those, about 2 s after boot, as with Docker.
runwhp's DNS answers AAAA questions for their names, and `ip6.arpa`
ones with `NAME.NETWORK`; a name with no address of the family asked
gets an empty answer, as Docker's does. `--internal` and
`enable_icc=false` hold for IPv6 as for IPv4. Beyond the network, a
container with IPv6 reaches IPv6 addresses through the host's sockets,
as it does IPv4 ones; the IPv6 gateway, with `host-gateway`, is the
host's loopback; `ping -6` beyond the gateway goes through Windows's
ICMPv6 helper, unelevated. AAAA answers for outside names go to
containers with IPv6 only while the host has a route to IPv6's internet,
which runwhp checks every 10 s, so that programs on a host without one,
as many are, do not try IPv6 first and wait; Docker answers them always.
The test machine has no IPv6 beyond its loopback, so IPv6 to the
internet is untested; the host's `::1` is.

A port published on a dual-stack container takes an IPv6 client to the
container's IPv6 address, and, should the container refuse it there, to
its IPv4 address, so that a server listening on `0.0.0.0` alone still
answers `[::1]`, which Docker's proxy closes; the host accepted the
client already, so it sees no difference. UDP takes the client's family,
with no second try. An IPv6-only container is reached over IPv6.
runwhp's default network, build steps and nerdctl's containers stay
IPv4.

**Names.** Each container's runwhp answers DNS at the gateway: the
names, aliases, 12-digit IDs and hostnames of the containers running on
its networks, in any case, alone or followed by a dot and the network's
name, then everything else through Windows's resolver, as on the default
network, or `--dns`'s servers. Addresses resolve back to `NAME.NETWORK`.
The container asks at `127.0.0.11`, as on Docker, where nginx's
`resolver 127.0.0.11` and programs told to ask there find it:
`/etc/resolv.conf` names it, with `options ndots:0`, and `/etc/hosts`
gives the container's hostname its addresses, as Docker's do. runwhp-init
serves it, passing each query to the gateway: it listens at ports of its
own, and has the kernel send what goes to `127.0.0.11:53`, UDP and TCP,
there, through a table of runwhp's own in nftables, as Docker does with
iptables, so that the container may serve port 53 itself and its own
iptables rules, Docker in Docker's included, leave the table alone. On a
kernel without nftables' NAT, resolv.conf names the gateway instead. The
host is `host-gateway`, `10.0.2.2`, on every network.

**Links.** `--link db:database` has the name `database` resolve to the
container `db`, for this container alone, on a network the two share, as
Docker's links do on its user-defined networks: other containers on the
network do not see it, and it resolves whenever `db` runs there, from
its address then, so a link to a container that is missing or stopped is
taken and resolves once it runs, as with Docker. `inspect` gives it under
the network, `NetworkSettings.Networks.NAME.Links`, as Docker's, and goes with the
container. The Engine API's
`HostConfig.Links` and an endpoint's `Links`, Docker Compose's `links`,
`external_links` and the links its `compose run` gives a one-off
container while its service runs, and runwhp compose's, take them. On
runwhp's default network, where each container is alone behind its own
address, a link is refused, pointing to `network create`; Docker's
default bridge still takes them, with a deprecation warning, and gives
them in `/etc/hosts`.

**How frames move.** A network has no switch. Each container's runwhp
routes its guest's frames for the others on the network straight to their
runwhps, over a named pipe each boot listens on, for this user only, and
answers its guest's ARP requests and IPv6 neighbour solicitations for
them itself; broadcasts and multicasts go to every container on the
network, but for duplicate address checks, router messages and multicast
listener reports, which go nowhere. Frames for the gateway,
DNS and everything outside go to the container's own network stack, as on
the default network, and so leave through the host's sockets. A container
finds the others through the store: its lease is a file under the
network, which its runwhp holds open as long as the VM runs, so a runwhp
that is killed leaves an address that the next container to boot takes.
TCP, UDP, ICMP and any other IP protocol, IPv4's or IPv6's, pass between
containers, from their own addresses. 200 MB crosses in about 0.15 s, and a ping takes
about 1 ms, the time to wake two guests rather than one; see
[Iteration 36 results](docs/status.md#iteration-36-results).

**Connecting.** `network connect` and `disconnect`, runwhp's, Docker's
and Compose's, change a running container's networks at once, paused or
not, as with Docker, in about 95 ms from the CLI. runwhp puts a network
device on the guest's PCI bus, and init has the kernel find it by
rescanning the bus, which needs no PCI hotplug in the kernel, so WSL's
kernel does it too; to leave, init has the kernel let go of the device
before runwhp takes it away. The new interface is named as Docker names
it, the lowest `eth` free, and `/etc/hosts` names the container at its
new address. The default route, the embedded DNS server's upstream and
the published ports follow the container's first network, by name, that
is not internal, as they do with Docker: off every such network the
container has neither route nor ports, and gets them back as it joins
one. A stopped container is changed for its next start, when its
interfaces are named in its networks' order again; a created one, whose
VM already waits to start, is booted again at once, in about 0.4 s; one
waiting to start again under its restart policy starts so. Off its last
network, a container has loopback alone, as with Docker. A container
keeps the names of its networks: one that was removed fails its start,
as with Docker. runwhp's default network keeps each container alone, so a
container on it cannot join another network as it runs: stop it first,
or create it on the network. One that is not running moves from the
default network to the one it joins, as Testcontainers for Node needs,
which creates a container on the default network and then connects it to
the network of its aliases; connecting one that is not running to the
default network changes nothing.

#### Another container's network

`run` and `create` with `--network container:NAME` give a container the
network of NAME, a container that runs, as Docker's do: its interfaces,
addresses, hostname, `/etc/hosts` and `resolv.conf`, and NAME's servers
on `localhost`. NAME's `network connect` and `disconnect` show in it at
once.

```powershell
.\out\runwhp.exe run -d --name web -p 8080:80 nginx:alpine
.\out\runwhp.exe run --rm --network container:web alpine:3.20 wget -qO- http://localhost/
```

A network namespace is one guest's, so the container runs in NAME's
guest, rather than booting its own: NAME's runwhp adds the container's
disks and shares to that guest, and NAME's init starts the container in
PID, mount, UTS, IPC and cgroup namespaces of its own. It keeps its own
runwhp, which records it, keeps its logs and restarts it, and boots no
VM, so it starts in about 190 ms where a container of its own takes
about 155. `exec`, `top`, `stats`, `logs`, `attach`, `cp`, `pause`,
`update`, `stop`, `kill`, `restart`, `wait` and `rm` work on it, and
`top` of NAME lists NAME's processes alone. With `-m` it has memory of its
own, which NAME's guest grows by; without it, it shares NAME's limit.
`--kernel` and `--module` do not apply to it.

As Docker refuses them, with Docker's words, it takes no `-p`, `-P`,
`--expose`, `--hostname`, `--dns`, `--add-host` or second network, and
`network connect` refuses it; a chain, `container:B` where B shares A's
network, has A's. NAME must run: a container started while NAME does
not fails, and one made with `create` stays Created.

Unlike Docker's, the container stops when NAME does, killed, with exit
code 137, as it lives in NAME's guest; Docker's goes on with loopback
alone. A container with a restart policy waits for NAME to run again
and joins its guest again, as does one the daemon starts; once NAME is
removed, it ends, as Docker's, with "No such container"; see
[Known gaps](docs/gaps.md).

Docker's Engine API takes `container:` mode too, so `docker run
--network container:NAME`, docker-py's `network_mode`, and Docker
Compose's `network_mode: service:NAME`, as VS Code's dev container
templates with a database use it, run so through runwhp. A start while
NAME does not run fails with Docker's words and status, leaving the
container Created, with exit code 128 and the error, as Docker's.
runwhp's own compose takes `network_mode: service:NAME` and
`container:NAME`; see **Compose**.

#### Host network

`run` and `create` with `--network host` put a container on the host's
network, as Docker Desktop's host networking does for TCP and UDP:

- each TCP port the container listens on, and each UDP port it binds to a
  port of its own choosing, is reached on the same port of the host,
  without `-p`, as soon as it listens, and is withdrawn once the last of
  the container's sockets on that port closes;
- the container's `localhost`, `127.0.0.0/8` and `::1`, reaches the
  host's loopback on every port the container does not listen on itself;
- so containers on the host network reach each other at `localhost`,
  through the host.

```powershell
.\out\runwhp.exe run -d --name web --network host python:3.12-slim python3 -m http.server 8000
curl.exe http://localhost:8000/
.\out\runwhp.exe run --rm --network host alpine:3.20 wget -qO- http://localhost:8000/
```

The ports are published where `-p` publishes them, on `127.0.0.1` and
`::1`, or on `RUNWHP_PUBLISH_ADDRESS`'s addresses, whichever address the
container listens on: `0.0.0.0`, `::`, or `127.0.0.1` alone, which init
forwards the host's connections to. They reach the container from
`10.0.2.2`, as a published port's do, about 0.7 ms after its `listen()`.

The rest is the default network's: `eth0`, at `10.0.2.15`, carries what
the container sends beyond the loopback, and `ip addr` shows it rather
than the host's interfaces, as a container on Docker Desktop's host
network sees the VM's. The hostname is the host's, or `--hostname`'s,
and `/etc/hosts` gives it at `127.0.1.1`, after Docker's `localhost`
lines and before `--add-host`'s; `/etc/resolv.conf` is the default
network's, or `--dns`'s. `-p` is discarded with Docker's warning,
"Published ports are discarded when using host network mode", and `-P`
and `--expose` change nothing, as with Docker. A second network,
`--network-alias`, `--ip`, `--ip6` and `--sysctl net.*` are refused with
Docker's words, as are `network connect` and `disconnect`. `inspect`
gives `HostConfig.NetworkMode` `host` and the `host` network with no
addresses, `port` prints nothing, and `network ls` and `network inspect
host` show the network and its containers, as Docker's do.

**Ports the host has.** A port the host already uses, through one of its
programs, another container on the host network, or a range Windows
reserves (`netsh int ipv4 show excludedportrange protocol=tcp`), stays the
container's own: its bind succeeds, and runwhp says why on stderr, or in
a detached container's `runwhp.log`: `host network: port 8000/tcp stays
the container's own: ...`. Docker on Linux fails the container's bind
instead. A container has at most 1024 ports published; the log says when
it reaches that, and later ones stay its own.

**How it works.** The guest's init attaches cgroup BPF programs, which
runwhp assembles itself, to the cgroup of the guest's containers, so the
processes `exec` starts and the containers of `--network
container:NAME` have them too. They tell init of each socket that
listens, or binds UDP to a port it chose, and of each that closes, and
init tells runwhp, which opens and closes the host's listeners. A
`connect()` or `sendmsg()` to a loopback address and a port nothing in
the container serves is sent to the gateway, `10.0.2.2`, and on to the
host's loopback, as `host-gateway` reaches it: to `::1` for a port only
`::1` serves on the host. `getpeername()` and a UDP reply's source give
the address the program asked for. A connection within the container
costs about 2 µs more than on the default network, and a request to the
host at `localhost` 0.1 ms more than one through `host-gateway`. A
container starts up to 2.5 ms later, while the programs attach. On a
kernel without cgroup BPF, given with `--kernel`, init reads
`/proc/net` for listening sockets every 250 ms instead, and the
container's loopback stays its own; runwhp's kernel and WSL's have it.

**Elsewhere.** Docker's Engine API takes `NetworkMode: "host"`, so
`docker run --network host`, docker-py's `network_mode="host"` and
Docker Compose's `network_mode: host` run through runwhp, as runwhp's own
compose does. A build's `RUN --network=host` reaches the host's loopback
too, and publishes nothing; see [Building images](#building-images).
nerdctl itself refuses `--network host` on Windows, so its containers
take `--network none --annotation io.runwhp.network=host`. See
[Known gaps](docs/gaps.md) for what differs from Docker Desktop.

### Host files

`-v HOSTPATH:PATH` makes a host directory or file appear at `PATH` in the
container. Changes either side makes show on the other.

- `HOSTPATH` is an absolute Windows path (`C:\src`, `C:/src`,
  `\\server\share\dir`), a path starting with a dot (`.`, `.\src`), which is
  relative to the current directory, or Git Bash's `/c/src`. A name without
  a path, such as `data`, names a volume; see [Volumes](#volumes).
- Two Linux paths name what the guest has, as kind and Testcontainers' k3s
  bind them from a Linux host: `/lib/modules`, or a path below it, is the
  guest kernel's modules, read-only, which runwhp's kernel builds in, so it
  is an empty directory named after the kernel's release; `/sys/fs/cgroup`
  is the container's own cgroup, as `--privileged` gives it, read-write
  unless `:ro`, and only it may be bound over `/sys/fs/cgroup`. Other Linux
  paths are refused.
- `-v` makes a missing `HOSTPATH` as a directory, as Docker does; `--mount`
  requires it to exist.
- `PATH` must be absolute, and cannot be `/` or lie under `/proc` or `/sys`.
  A missing `PATH` is made in the container; if it leads through a link in
  the image, such as alpine's `/var/run`, the mount goes where the link
  leads. Mounts inside mounts work whatever order they are given in. A file
  bound over one runwhp writes, such as `/etc/hosts`, wins.
- `:ro` makes the mount read-only, and `:rw`, the default, writable.
  `:delegated`, or `consistency=delegated` with `--mount`, lets the guest
  cache writes; see [Delegated mounts](#delegated-mounts). `z`, `Z`,
  `cached` and `consistent` are accepted and ignored. Options combine with
  commas, as in `:ro,z`.

**Owners and modes.** Windows has no Unix owners or modes. A file that has
never had them shows as belonging to the container's user, the one `-u` or
the image's `USER` names, with mode 755. A file Windows marks read-only
shows without write bits. Everything the container sets is kept: files it
makes belong to the process that made them, and `chmod`, `chown`, symlinks,
FIFOs, sockets and device nodes survive the run. runwhp stores them as WSL
does with its `metadata` mount option, in the extended attributes `$LXUID`,
`$LXGID`, `$LXMOD` and `$LXDEV` and in WSL's reparse points, so WSL shows
the same owners, modes and links. Taking away the owner's write bit also
marks the file read-only for Windows. On a volume without extended
attributes, such as FAT or some network shares, `chmod` and `chown` succeed
and change nothing.

The guest's kernel checks access by the owner and mode a file shows, so
only root and that owner can write a file Windows made, `chmod` it or set
its times; and git, root's too, takes a repository made on Windows only as
that owner. When the program that needs to is another user's, because it
runs as one of its own under a root entrypoint, or in an `exec -u`, the label
`io.runwhp.bind-owner` names the owner, as `-u` names a user. It is the
container's or its image's, and holds for all of the container's bind
mounts:

```powershell
.\out\runwhp.exe run -d -p 8080:80 -v ${PWD}:/var/www/html -l io.runwhp.bind-owner=www-data php:8-apache
```

A dev container's files belong to its `remoteUser`, with no label needed:
runwhp reads it from the `devcontainer.metadata` label of a container whose
own labels say Dev Containers made it. `io.runwhp.bind-owner` comes before
it, and empty, gives the files back to the container's user. The owner is
chosen as the container is made.

**Links.** A symlink made in the container is a WSL symlink, which Windows
programs do not follow. Windows symlinks and junctions show as symlinks: one
pointing into the same mount shows its container path, and any other its
Windows path, which leads nowhere in the container. runwhp never follows a
link on the host, so no link reaches outside what was mounted. Hard links
work within a mount.

**Names.** Lookups are case-insensitive, as on the host, unless the directory
has been made case-sensitive with `fsutil file setCaseSensitiveInfo`.
Listings show names as stored. Characters Windows forbids in names
(`\ : * ? " < > |`) are stored as WSL stores them, as U+F000 plus the
character.

**Caching.** The container caches names and attributes for a second, and file
contents until a file's size or modification time changes, so a change made
on the host shows within about a second, or at once to a file watcher; see
[Watching files](#watching-files).

Removing a file that is open works as on Linux: the name goes at once and
the open file stays readable. A rename replaces the target, even a read-only
one. File locks are kept in the guest and are invisible to host programs.

**Speed.** Each file the container makes, changes or removes is a request
to Windows, on the vCPU that asked. Extracting 10,000 small files with
`tar` takes about 13.6 s on an NTFS drive and 10.2 s on a Dev Drive, and
removing them about 3.4 and 2.3 s, nearly all of it Windows's own work,
with Defender scanning each new file; see
[Iteration 37 results](docs/status.md#iteration-37-results). A Dev Drive
is the quicker place for a workspace the container writes much in. To
spare the vCPU, runwhp answers some requests before Windows is done:

- A file the container closes is closed on the host a moment later.
- A file the container made and still holds open gets the owner, mode and
  times the container gives it as it is closed, in one call.
- While the folder watcher runs, a name looked up in a directory the
  container made is known missing without asking Windows, until another
  program changes the directory, and a directory's attributes are kept
  for a second.

The container sees no difference: a stat shows what it set, another open
of the file, a change to it or `fsync` writes what is pending first, and
moving a directory waits for the closes in flight. A Windows program can
see the difference for a few milliseconds (see [gaps](docs/gaps.md)). An
error in the work left for later is logged, as the container has had its
answer.

#### Watching files

A file saved on Windows raises inotify events in the container, as one
saved in the container would, so nodemon, vite's and webpack's hot reload,
`tsc --watch`, air, Go's fsnotify, Python's watchdog and `inotifywait` see
it without polling, and read what changed at once:

```powershell
.\out\runwhp.exe run -it -v ${PWD}:/app -w /app node:22-alpine npx nodemon index.js
```

The kernel's virtio-fs has no way for the host to tell a guest of a
change, and an invalidation would raise no event if it had. So the
container's runwhp watches each bind mount's directory with
`ReadDirectoryChangesW`, and sends what the host changes to runwhp-init, a
batch every 20 ms at most, on a vsock port of its own. Init makes each
change again, through the guest's own file system, from a thread of its
own, the replayer, whose requests runwhp answers as the change, made
already, would have them: a file made is shown missing until the replay
makes it, then as the host's; a write is an open, a truncate to the file's
size and a close, which raise `IN_OPEN`, `IN_MODIFY` and `IN_CLOSE_WRITE`,
and drop the guest's cached pages of the file; removals and renames are
the guest's unlink, rmdir and rename. Nothing on the host changes.

- **Only what is watched is replayed.** Init counts the inodes the
  container's processes watch, from their inotify descriptors, at most
  every 100 ms, and replays a change only if something watches the file,
  its directory or, for a rename, the one it left. A container that
  watches nothing replays nothing; an `npm install` on the host into
  `node_modules`, which watchers leave out, costs the container little.
- **The container's own changes come once.** Windows reports them too, as
  runwhp made them; runwhp notes what the container changes, and leaves
  out the records of it, so a watcher that writes into what it watches,
  a `dist` directory say, does not loop.
- **How late.** An event comes about 22 ms after the host's change, nearly
  all of it the 20 ms the watcher waits for the rest of a change, as an
  editor's save is several; 10,000 files made at once are replayed at
  about 700 a second. See [Iteration 28
  results](docs/status.md#iteration-28-results).
- **What Windows tells.** On NTFS a move to another directory is a rename,
  as on Linux. ReFS gives less: a move there is a removal and a creation, a
  rename over another file the other's removal and a write, and a removal
  of a directory a program had open as it went is never reported, which
  runwhp makes up for when it sees the directory gone, but not for a file
  removed so. A change Windows
  loses for having too many to keep at once is lost to the container too.
- `RUNWHP_WATCH=0`, in the environment of the runwhp that runs the
  container, turns it off. A directory bound in is held open by the
  watcher while the container runs, so Windows refuses to rename the
  directory it is in.

#### Delegated mounts

Each `write()` to a bind mount reaches the host as it is made, which costs
a program writing in small pieces dearly: about 100 µs a write on the test
machine. `-v C:\out:/out:delegated` lets the guest gather writes in its page
cache, as it does for its own disks, and send them in large pieces: when a
file is closed or synced, when the guest's kernel writes back dirty pages,
which it does within about 30 seconds, and when the container stops.
Writing 200 MB in 820-byte pieces took 1.2 s on a delegated mount, against
22-28 s on an ordinary one, but large writes followed by an `fsync` take
about twice as long, since they go through the page cache first. The
guest then trusts what it has cached:

- A host program sees the container's writes to a file only once the
  container closes or syncs it.
- A container stopped hard, by a second Ctrl+C or a killed runwhp, loses
  what it had not written back.
- The guest keeps its own idea of the size and times of files it has
  cached, so a host program's change to a file the container has used may
  go unseen there, and the container's later writes can overwrite it.

Delegate trees the container owns while it runs, such as build output,
caches and installed dependencies, not files edited on the host at the same
time. A read-only mount is never delegated. Delegated mounts are served by a
second virtio-fs device, one more of those a guest has room for; see
[Known gaps](docs/gaps.md).

#### Host pipes

A named pipe of the host bound into a container is a Unix socket there, and
each connection made to it reaches the pipe:

```powershell
# Docker's socket: the docker CLI in a container drives runwhp's Engine API
.\out\runwhp.exe docker-api start
.\out\runwhp.exe run --rm -v /var/run/docker.sock:/var/run/docker.sock docker:cli docker ps
# any named pipe, such as OpenSSH's agent's
.\out\runwhp.exe run --rm -v //./pipe/openssh-ssh-agent:/run/ssh.sock -e SSH_AUTH_SOCK=/run/ssh.sock alpine:3.20 sh -c 'apk add -q openssh-client && ssh-add -l'
```

- The source is `//./pipe/NAME` or `\\.\pipe\NAME`, with `-v` or
  `--mount type=bind` (or `type=npipe`, as Docker names a pipe's mount).
- Docker's own socket, `/var/run/docker.sock`, or `//var/run/docker.sock` as
  Docker Desktop and Git Bash spell it, means runwhp's Engine API: for a
  container the API makes, the pipe of the server that made it; for `run`,
  `create` and `compose`, the store's API pipe, `\\.\pipe\runwhp_engine`.
  It is never Docker Desktop's: to reach that, bind
  `//./pipe/docker_engine`. In Git Bash, write `//var/run/docker.sock` or
  set `MSYS_NO_PATHCONV=1`, or Git Bash turns the path into a Windows one.
- What nothing serves yet is warned of, and the container is made: its
  connections fail until something does.
- The socket belongs to root, with mode 0660, as Docker's own does. A user
  other than root reaches it through a proxy of root's, as Dev Containers'
  docker-outside-of-docker runs one.

init listens on the socket, in a file of its own bound over the mount point,
and carries each connection over the virtio socket device to the
container's runwhp, which connects to the pipe and passes bytes both ways.
A half-close goes through where the pipe is in message mode, as Docker's
and runwhp's API pipes are, so a client can end its request and read the
answer. init opens each connection with a token the container cannot read,
so the host's side answers init's connections alone.

### Memory

A container's guest has the memory `-m` gives it, half this machine's by
default, but takes from Windows only what it touches: runwhp commits and
maps guest RAM 2 MiB at a time, the first time the guest or a device uses
it, rather than all of it when the VM starts. Task Manager's commit size
for the container's `runwhp.exe` shows what it has taken.

- **A guest grows as it needs memory.** The guest's kernel describes every
  page of the RAM it boots with, in 1/64 of it, which the container holds
  for as long as it runs. So on runwhp's own kernel, a container with
  512 MiB or more boots on 256 MiB, and runwhp plugs the rest into it
  through a virtio-mem device as it needs it. init holds the container's
  `memory.max` at `-m`, as Docker does, and its `memory.high` a little
  under what the guest has: as the container crosses it, the kernel
  throttles it for a moment and runwhp plugs a quarter more, 256 MiB at
  least. Linux counts page cache as available, so a container that reads
  back more files than its guest holds would cross `memory.high` again and
  again without growing; init therefore reports how fast the container
  refaults pages it has just lost, and at 4 MiB a second or more the guest
  grows on a crossing whatever is available, and is not counted idle.
  Once the guest has had more than half its memory available for
  30 s, runwhp unplugs all but what it uses and a quarter more.
  With this machine's default of 7852 MiB, an idle alpine holds 88 MiB
  rather than 284, an idle postgres 160 rather than 437, and ten idle
  services of a compose project 1235 MiB rather than 3317. Since
  iteration 56 a privileged container's guest grows too, as Kubernetes'
  nodes, Docker in Docker and BuildKit's own builders run in such
  containers: kubelet sizes its node by the MemTotal it finds as it
  starts, which is `-m` (see below). An idle privileged alpine holds
  92 MiB rather than 252, and one that has read 1.5 GB 239 MiB rather
  than 1.62 GiB, as the guest reclaims its cache as it reads rather than
  keeping it until it is idle. A guest on another kernel, a volume
  server's and a helper's boot with all their memory, as does every guest
  with `RUNWHP_VIRTIO_MEM=0`. `RUNWHP_VIRTIO_MEM=1` lets a guest on
  another kernel that has virtio-mem grow. `update -m` changes the memory
  of a running container whose guest grows.
- **What a container sees of its memory.** In a container whose guest
  grows, `/proc/meminfo` shows the container's memory, not what its guest
  has at the moment: MemTotal is `-m`; MemFree what the container's cgroup
  does not use of it; MemAvailable that and the cgroup's page cache, less
  shared memory, and reclaimable slab; CommitLimit half of `-m`; the
  cache, LRU, anonymous, mapped, Shmem, dirty, slab, stack, page table and
  huge page lines its cgroup's `memory.stat`; Buffers and SwapCached 0;
  and the rest the guest's, in the kernel's format. init serves the file
  through FUSE and mounts it over the container's `/proc/meminfo`, as
  LXCFS does on Linux, so execs see it, and `free`, `top` and kubelet
  read it. A container on another's network sees its own `-m`, or its
  host's without one. Programs that ask the kernel instead, through
  `sysinfo(2)` or glibc's `sysconf(_SC_PHYS_PAGES)`, as busybox's `free`
  does for its total, and a `/proc` mounted in the container, such as a
  pod's, still see what the guest has; see [gaps](docs/gaps.md). Reading
  the file takes about 40 us, against 10 for the kernel's. A guest that
  does not grow keeps the kernel's file, which shows about `-m` already,
  as does every guest with `RUNWHP_MEMINFO=0`.
- **Image layers are read from the host's page cache.** On runwhp's own
  kernel, an image whose layers come to 2 GiB or less is memory to its
  guest rather than a disk: runwhp maps each layer file's view, read-only,
  into a virtio-pmem device's region of the guest's physical memory, and
  init mounts the layers with ext4's DAX, which reads them in place. So
  every guest of an image reads the same pages of the host's file cache,
  and none keeps a copy: ten idle `node:22-alpine` containers commit
  1088 MiB together rather than 1349 with the layers on a disk, and take
  about 18 % less of the host's memory, shared pages included; ten
  `python:3.12-slim` ones commit 1243 rather than 1423; and reading every
  file of `kindest/node` takes 0.42 s rather than 0.98, and 1.2 s rather
  than 6.2 when the host has none of it cached. A container whose memory is its
  own gains little or nothing: ten idle `postgres:17-alpine` commit
  1768 MiB rather than 1746, and a `go build` of runwhp in `golang:1.26`,
  which reads 116 MiB of the image's layers, peaks at 1012 MiB rather than
  1034, in the same 36 s. The guest's kernel describes the region's pages
  as it does its RAM's, in 1/64 of it, 12.5 MiB a GiB of layers, and an
  image of 1.8 GiB starts about 6 ms later than on a disk; bigger images
  stay disks. Windows maps the region 2 MiB at a time, as the guest first
  touches it; after the guest boots runwhp reads in what it touched, and
  what earlier runs of the same layers touched while booting it maps and
  reads in ahead. The shared pages are in no runwhp's commit, which is
  `HOST MEM` in `stats`, but they are in each one's working set in Task
  Manager. Containers of one image so share the memory of its layers, as
  Docker's containers share one page cache on Linux, and a container can
  learn by cache timing what code and data of the image another uses, as
  between VMs whose memory is deduplicated; `RUNWHP_LAYER_DAX=0` keeps
  the layers a disk, and `1` makes them memory on any kernel that has
  virtio-pmem and DAX. Windows refuses to delete a layer file a container
  maps, and runwhp deletes no layer a container uses.
- **Start-up.** Describing pages costs about 8 ms of start-up per GiB the
  guest boots with. A container with the default memory runs `true` in
  about 180 ms, one with `-m 512m` in about the same. Iteration 8, which
  committed all of a 512 MiB guest up front, took about 265 ms.
- **Above 4 GiB.** Guest RAM runs up to the device windows at 3.25 GiB
  and goes on from 4 GiB, as on a PC.
- **What the guest frees goes back.** The guest's kernel reports RAM it
  has had free for two seconds to a virtio memory balloon, in blocks of
  2 MiB, and runwhp gives it back to Windows: 3 GiB a guest frees is back
  within about 15 s. The guest takes it again by touching it. A block is
  reported only once all of it is free, and pages the guest keeps, its own
  kernel's especially, end up scattered over the RAM it has used, so some
  of what it frees stays with it. runwhp's kernel compacts its memory once
  each idle round, which gathers most of that into whole blocks: 180 s
  after a `go build` of runwhp, its container holds 221 MiB rather than
  1376.
- **What a container uses.** `runwhp stats` shows, for each running
  container, its processors' time as a share of one (`200%` is two vCPUs
  kept busy), what its guest uses of its memory (all but what Linux counts
  as available), what its runwhp holds of this machine's (`HOST MEM`, the
  process's commit, guest RAM included, the layers' pages it maps from the
  host's file cache not), the network and disk bytes it has
  moved, and its processes' threads. The guest's numbers come from
  runwhp's init, the rest from runwhp itself.
- **An idle guest gives back its page cache.** Files a container reads or
  writes stay cached in its guest's RAM, as on any Linux. Once the guest
  has kept its processors idle, below 5% of one, for 30 s, runwhp's
  init reclaims a quarter of that cache every 5 s, and at least 64 MiB,
  down to 32 MiB, through the memory cgroup's `memory.reclaim`, and the
  balloon gives what that frees back to Windows. Reading the files again
  costs little, since the layers, the writable layer and volumes are files
  the host caches too. Becoming busy again stops it. `RUNWHP_RECLAIM_IDLE`
  sets the idle time in seconds; `0` turns it off.

### Storage

Whatever the container writes outside its mounts goes to its writable layer:
a sparse file holding an ext4 file system, `rw.ext4` in the container's
directory, made when the container first boots and kept until it is
deleted. With `--rm` it is a scratch disk instead, in the store's `scratch`
directory, made for the run and deleted when it ends; Windows deletes it
even when runwhp is killed, and the next run removes one the machine
stopped under.

- The writable layer is limited by its disk's size, 64 GiB unless
  `--storage-opt size=` says otherwise, and by the host's free space, not by
  `--memory`. A full host disk shows in the container as I/O errors.
- The file takes only what is written. Space the container frees goes back
  to the host during the run: the guest discards the blocks, and runwhp
  punches them out of the file. NTFS does this in 64 KiB units, ReFS in
  clusters.
- A kept writable layer has a journal, and `fsync` in it waits for the
  host's disk, as it would under Docker. Before the VM resets, init freezes
  it, as it does each volume, which leaves it clean. A scratch disk has no
  journal, and `fsync` there returns without waiting for the host's disk,
  since nothing there outlives the run. Either is formatted in a few ms
  while the kernel loads; deleting a scratch disk takes about 4 ms at exit.
- runwhp binds `/etc/hostname`, `/etc/hosts` and `/etc/resolv.conf` over
  the image's, as Docker does, so they are no part of a container's
  changes. They can be edited in place, but not replaced: `sed -i` on them
  fails. A mount of the user's own at one of those paths wins.
- The mount points init makes for itself, `/proc`, `/sys`, `/dev` and those
  three files, go in a layer of their own when the image lacks them, as in
  Docker's init layer: a tmpfs between the image's layers and the writable
  one, so they are not the container's changes either. Its directories
  take the image's mode, owner and times. A container kept from before
  iteration 15 has them in its writable layer already, and `diff` shows
  them. Mount points of the container's own mounts and its working
  directory go in the writable layer, as with Docker.
- On a store whose volume has no sparse files, such as FAT or exFAT, runwhp
  says so and keeps the writable layer in guest memory, so a stopped
  container loses its changes.

### Container files

`cp`, `export`, `diff` and `commit` reach a container's files as Docker's
do, whether it is running, created, paused or stopped.

- **How they reach them.** init serves the container's files on a vsock
  port of its own, from the moment its root is ready, so a created
  container is served too; the runwhp running the container passes the
  connection on. A stopped container's files are served by a guest booted
  for the purpose with its storage: its layers, its writable layer, its
  volumes and its bind mounts, with the container's own kernel, modules and
  init, but no network and no process, in 256 MiB and two vCPUs. It is
  ready about 0.1 s after the command starts, and on its way out freezes
  what it wrote, as a container's guest does. Meanwhile the command holds
  the container's lock: a `start` is refused, saying the container is
  busy, and another `cp` waits its turn.
- **cp** follows `docker cp`: its client side is the Docker CLI's, through
  github.com/moby/go-archive, and init's side follows Docker's daemon. A
  path in the container resolves as the container sees it, its mounts
  included: symlinks before the last element are followed within its root,
  and the last element is followed only with `-L`. Files copied in keep
  the tar's owner, which is root for files from Windows, with the modes
  go-archive gives Windows files, or, with `-a`, belong to the container's
  user. A symlink copied out to Windows needs the right to make one,
  Developer Mode or an administrator, as with Docker's CLI. Without a
  console on stdout it prints nothing; with one, `Successfully copied`
  and the size. Errors are Docker's words. Copied out, directories and
  plain files are made by runwhp's own extraction, which keeps a handle
  on each directory and makes files relative to it, eight at a time;
  anything else, and any name in the way of something, is left to
  go-archive, so the result and the refusals are go-archive's.
- **export** writes the overlay alone, without what is mounted in it, as
  `docker export` does: the image's files, the container's changes, the
  init layer's mount points, and the directories of volumes, but not their
  files.
- **diff** reads the writable layer alone, so its cost is that of the
  changes, not of the image, as Docker's overlay2 does on a kernel without
  `redirect_dir`, which runwhp's lacks. It lists what Docker's does: a path
  added, changed or deleted, and every directory above a change; not a
  directory whose times alone changed, nor a volume's files. Docker lists
  them in no particular order; runwhp sorts them.
- **commit** pauses a running container while it reads the writable
  layer, unless `-p=false`, and makes an image of the container's image
  with that layer on top, as an image layer's tar, whiteouts included. A
  container that changed nothing adds no layer, as with Docker. Its
  configuration is the image's with the container's over it: command and
  entrypoint, environment, working directory, user, hostname, published
  ports and anonymous volumes, then `-c` changes, which `import` takes too.
  Its history adds the container's command, `-a`'s author and `-m`'s
  comment. Like a tagged or loaded image, it has no registry digest; `save`
  fetches the tar metadata of base layers pulled before iteration 14
  through any image in the store that has them and came from a registry. A
  container records its image's ID and keeps that image's configuration in
  the store, so it can be committed after its image is removed. Containers
  made before iteration 15 record their command whole: their commits have
  it as `Cmd`, with no entrypoint.

| Command | |
| --- | --- |
| `cp [-a] [-L] [-q] CONTAINER:SRC DEST\|-` | Copy a container's file or directory to Windows, or as a tar to stdout. `container cp` too |
| `cp [-a] [-L] [-q] SRC\|- CONTAINER:DEST` | Copy a file or directory into a container, or a tar from stdin into a directory of it |
| `export [-o FILE] CONTAINER` | Write the container's root file system to a tar, to stdout unless `-o`; refuses a console. `container export` too |
| `diff CONTAINER` | List the container's changes: `A`dded, `C`hanged, `D`eleted. `container diff` too |
| `commit [-a AUTHOR] [-c CHANGE]... [-m MESSAGE] [-p=false] CONTAINER [REPOSITORY[:TAG]]` | Make an image of the container's changes, and print its ID. `container commit` too |

### Volumes

`-v NAME:PATH` mounts the named volume `NAME`, making it if there is none.
`runwhp volume create NAME` makes one ahead of time, of another size than
the default 64 GiB with `--opt size=`, labelled with `--label`, which
`volume inspect` shows and `volume ls -f label=` filters on, as `name`,
`driver` and `dangling` do. A volume is a directory in the
store's `volumes` directory holding a sparse ext4 disk image, `disk.ext4`,
which the container gets as a disk of its own; or, made with the options
of Docker's local driver, a host folder or a tmpfs: see [Docker's local
driver options](#dockers-local-driver-options).

- **Filled from the image.** A new volume mounted where the image has files
  gets a copy of them, as with Docker: owners, modes, times, links, device
  nodes and extended attributes, and the directory's own owner and mode. The
  copy is made while the volume is empty, from the image alone, before
  anything is mounted. `nocopy` (`-v NAME:PATH:nocopy`, or `volume-nocopy`
  with `--mount`) leaves it empty. The container sees the file system's
  `_data` directory, so `lost+found` never shows.
- **Alone, or shared.** A container alone on a volume has its disk: its
  runwhp opens the disk image exclusively and gives it to the guest, at the
  guest's own disk speed. Any number of containers can use a volume at
  once, as with Docker: a container started while another runs with the
  volume's disk is served the volume by that container's guest, and when
  that container ends, a guest of the volume's own, its server, takes the
  others' sessions up and serves them until the last goes; then the next
  container alone on the volume has its disk again. See [Shared
  volumes](#shared-volumes). One container can mount a volume at
  several paths. `volume rm` and `volume prune` leave alone a volume that a
  container mounts, running or stopped, as Docker does.
- **Kept safe.** The file system has a journal. When the container ends,
  init freezes it, which writes everything back and leaves it clean, before
  the VM resets. A VM stopped at once, by a second Ctrl+C, the 10-second
  timeout or a killed runwhp, leaves its journal to be replayed on the next
  mount, and what the container had synced is there. `fsync` in a volume
  waits for the host's disk.
- **Space.** The image takes what is written, about 3 MiB when new on NTFS,
  which allocates sparse files 64 KiB at a time, and gives back what the
  container deletes. Its size is a limit, and cannot be changed yet.
- **From Windows** a volume is a disk image, not a folder. WSL can read one
  that no container is using: `wsl -u root mount -o loop,ro,noload` its
  `disk.ext4` on a directory.

`-v PATH` alone, or `--mount type=volume` without a source, makes an
**anonymous volume** for the path it is
mounted on: a volume as any other, filled from the image in the same way,
with 64 hexadecimal digits for a name. `postgres` or `redis` run without
`-v` keeps its data there. Under a bind mount, as in
`-v .:/app -v /app/node_modules`, it keeps that directory off the host.

Anonymous volumes live as Docker's do. They stay through `stop` and
`start`, and through `delete`, unless it is given `-v`; `volume prune`
removes those no container mounts, running or stopped. A container made
again by `compose up`, runwhp's or Docker's, takes over the old one's. One
mounted by its name, with `-v NAME:PATH`, is not the container's to
remove. With `--rm` they are directories in the container's writable layer
instead, which cost nothing to make and go with it, and so is a `VOLUME`
the guest has no device left for, with a warning.

**Another container's volumes.** `--volumes-from SRC` mounts what SRC
mounts, where it mounts it: its bind mounts, read-only ones staying
read-only, its named and anonymous volumes, and its sockets and pipes, but
not its tmpfs, as Docker's does. `:ro` makes them all read-only, `:rw`
keeps SRC's modes; `-v` and `--mount` at the same path win, and a chain of
them works. `inspect` gives SRC in `HostConfig.VolumesFrom`, and the
copies in `Mounts`. The data-container pattern works:

```powershell
.\out\runwhp.exe create -v /data --name data alpine:3.20
.\out\runwhp.exe run --rm --volumes-from data alpine:3.20 sh -c 'echo hi > /data/x'
```

A volume SRC uses alone is SRC's guest's disk. If SRC runs, its guest
serves the volume to the container, as Docker shares it; if SRC is created
and never started, SRC's waiting VM boots again onto the volume's server.
A `--rm` container's anonymous volumes are directories in its writable
layer, and refused. Compose's `volumes_from`,
with a service or `container:NAME`, takes them too.

A `VOLUME` below a directory you mount is mounted over it, as in Docker.
With `postgres:16`, whose `VOLUME` is `/var/lib/postgresql/data`, mount your
volume on that path, not on `/var/lib/postgresql`. **Upgrading:** runwhp
ignored `VOLUME` until iteration 30, so data that such a container wrote to
your volume's `data` directory is hidden under the anonymous volume of the
next container you make, not gone: mount the volume on the `VOLUME`'s own
path. A container made before keeps its mounts and its anonymous
directories as they were, and what is in those is not carried over when it
is made again.

`--tmpfs PATH[:OPTIONS]` mounts a tmpfs with mode 1777, `noexec`, `nosuid`
and `nodev`, unless the options say otherwise with `mode=`, `exec`, `suid`
or `dev`. `ro`, `size`, `uid`, `gid` and `nr_inodes` are taken as tmpfs
takes them. What it holds counts against `--memory`.

| `runwhp volume` | |
| --- | --- |
| `create [-o size=SIZE] [-o shared=true] [-o type=TYPE -o o=OPTS -o device=DEVICE] [NAME]` | Make a volume, from `1g` to `16t`; without a name, an anonymous one; shared from the start with `shared=true`; a host folder or a tmpfs with [Docker's local driver options](#dockers-local-driver-options) |
| `ls [-q] [-f FILTER]... [--format FORMAT]` | List volumes, as Docker's `volume ls` does, or those that match `name`, `label`, `driver` or `dangling` |
| `inspect [-f FORMAT] NAME...` | Describe volumes as JSON, in Docker's shape, with runwhp's own fields in `Status`: the size limit (`Size`), what it takes on disk (`OnDisk`), whether a container is using it (`InUse`), whether it is shared for good (`Shared`) or while its server runs (`Served`), the running container whose guest serves it (`ServedBy`), and the containers it serves (`Containers`) |
| `rm NAME...` | Remove volumes and all they hold |
| `prune [-a] [-f] [--filter FILTER]...` | Remove the anonymous volumes no container uses, or with `-a` every volume none uses, or those of them that match `label` and `label!`, after asking unless `-f` |

#### Docker's local driver options

`volume create -o`, the Engine API's `DriverOpts`, `--mount`'s
`volume-opt=` (and the API's `VolumeOptions.DriverConfig`) and compose's
`driver_opts`, runwhp's and Docker Compose's, take the options of Docker's
local driver beside runwhp's `size` and `shared`, checked as Docker checks
them, in its words: `type`, `o` and `device`. Of the types, runwhp takes
two, which have no disk image:

- **A host folder:** `type=none,o=bind,device=PATH`, `PATH` an absolute
  Windows path. Each container using the volume has the folder as a bind
  mount, at once with any others; it is filled from the image while it is
  empty, as a new volume is, and read-only with `o=bind,ro`. The folder is
  checked as a container starts, as Docker checks it at mount: a missing
  or relative one fails the start, as Docker's does, so give compose an
  absolute `device`, as Docker Compose passes `./data` unchanged. `volume
  rm` leaves the folder and its files; `inspect` shows the options as given
  and the folder as `Mountpoint` and as the mount's `Source`.
- **A tmpfs:** `type=tmpfs,device=tmpfs[,o=OPTIONS]`, `OPTIONS` as tmpfs
  takes them: `size`, `mode`, `uid`, `gid`, `nr_inodes`. A guest of the
  volume's own holds the tmpfs and serves it to every container using it,
  as a shared volume's server serves its disk; the directory containers
  see has mode 1777 and root's owner unless `o` says otherwise, as
  Docker's. The guest has the tmpfs's size and 256 MiB, or 1 GiB, half of
  which tmpfs takes at most, without a size. It stops as the last
  container using the volume does, and the files go with it, as Docker
  unmounts it; so a start on it boots that guest, about 90 ms more.
  Files there move at a shared volume's speed, not memory's: use `--tmpfs`
  for a container's own.

Other types, NFS's and CIFS's among them, are refused. `system df` leaves
these volumes out, as Docker's does.

#### Shared volumes

Any number of containers can use a volume at once, as with Docker:

```powershell
.\out\runwhp.exe volume create --opt shared=true pgdata
.\out\runwhp.exe run -d --name db -v pgdata:/var/lib/postgresql/data postgres:17
.\out\runwhp.exe run --rm -v pgdata:/data alpine:3.20 du -sh /data
```

A volume's disk can be in one VM only. A volume containers use at once is
therefore served by a guest of its own, the volume's server, in a runwhp of
its own: the server's guest mounts the disk's ext4 file system, and each
container's runwhp passes its guest's file requests to it, from virtio-fs
through memory the two share, each container a session of its own. So the containers
see one file system, with what Linux keeps in one: names that differ in
case alone, extended attributes, owners and modes, hard links, special
files, and locks, `flock(2)`'s and POSIX's, which hold between containers
as between processes, so that SQLite, say, can have writers in two
containers.

- **When a volume is shared.** A container alone on a volume has its disk.
  When containers need it at once:
  - **A running container serves it.** A container started while another
    runs with the volume's disk, or a `cp` into one made meanwhile, is
    served the volume by that container's guest, through its runwhp, on
    the volume's pipe; `volume inspect` names it in `ServedBy`, and
    `volume rm` says it is in use. The holder's processes keep the disk's
    speed. What they change, the others see at their next request, as
    they cache nothing of it past an open, and no inotify event; what the
    others change, the holder sees at once, events included. Locks hold
    between all of them.
  - **The holder hands on.** When that container ends, by `stop`, `kill`,
    its process's exit, `restart` or `--rm`, its init stops taking the
    others' requests, lets those it took finish, and hands their sessions
    to the volume's own server, which boots as the disk is let go: their
    open files, locks and directories' places go with them, and their
    runwhps send again what was not answered, so a process writing in a
    loop sees no error and loses no write. On the test machine, its
    longest wait is about 0.15 s, and the holder's stop takes 25 ms more.
    The volume is marked `Served` until its server stops, idle; then the
    next container alone on it has its disk again. A container that
    started again, as `restart` does, is the server's client meanwhile.
  - **compose** shares a volume two services mount, or a service with
    replicas, before it makes their containers, for good. A running
    container of the project's that has the volume's disk, as `up
    --scale` finds the first replica, is started again.
  - A container made while a created container, whose process has not
    started, has the volume's disk boots that one again onto the volume's
    server, as `network connect` boots a created container again, and the
    volume is `Served` while its server runs. Docker Compose through the
    [Engine API](#docker-engine-api), which makes a project's containers
    before starting any, shares so. One only created while a running
    container has the volume waits for its start, and shares nothing.
  - `volume create --opt shared=true`, `--mount volume-opt=shared=true`,
    compose's `driver_opts: {shared: "true"}` and the API's driver option
    `shared` share a volume from the start, for good.

  The BuildKit builder's volume is never shared: its overlayfs cannot have
  its upper layer on a shared volume. A volume shared for good cannot be
  made a container's alone again, but by making it anew; one shared before
  iteration 55 by a running container's refusal stays so.
- **How requests travel.** The guest that serves a volume, the volume's own
  or a running container's, shares 64 MiB of memory with the runwhps of the
  containers it serves, of which each container's session takes one: a ring
  each way. The vCPU that made a request writes it there and looks for the
  answer, and init in the serving guest looks for the request, so while
  both are at work a request takes no system call, no other process and no
  other thread. A side that has found nothing for a while sleeps, having
  said so in the memory, and is woken with a byte through the volume's
  named pipe and the guest's vsock, whose end also ends the session.
  - The memory is Windows's page file's, committed as it is used. The
    serving guest finds it as a virtio-pmem device with a small ext4 file
    system, as Linux gives a program no simpler way to a range of physical
    memory without a driver: init mounts it with DAX, nowhere that a
    container sees, and maps a file of it for each session. A container's
    guest gets the device as its container is first asked to serve.
  - No container's guest sees it, but for a privileged one that serves its
    own volume; its runwhp alone does, and checks what it reads there.
  - Where there is none to share, the frames go through the pipe, as before
    iteration 58, several times slower: on a kernel other than runwhp's,
    with a runwhp from before, once some 60 containers use the volume at
    once, or with `RUNWHP_VOLUME_SHM=0`. A container's `--debug` log says
    `through shared memory` of each volume where it is so.
- **The server.** The first container to need it starts it, which adds
  about 0.1 s to its start, and it stops 10 seconds after the last container's guest
  stops, freezing the file system first, as a container's guest freezes
  its volumes. Its guest has 1 GiB, which it takes from Windows only as it
  uses it, mostly for the volume's page cache, and gives back as a
  container's guest does, and two vCPUs. After each request, it keeps its
  vCPUs from halting for 500 µs, busy at the lowest priority there is,
  which anything else preempts: a request that comes meanwhile, as the
  next one of a container working on the volume usually does, finds a
  vCPU running, which takes it about 50 µs sooner than one that halted
  wakes. An idle volume costs nothing. It logs to `server.log`, beside
  the volume's disk. `RUNWHP_VOLUME_GRACE`, `RUNWHP_VOLUME_MEMORY` (MiB),
  `RUNWHP_VOLUME_CPUS` and `RUNWHP_VOLUME_SPIN_US` (0 to halt at once)
  change its grace, memory, vCPUs and spinning.
- **What a container sees of another's changes.** Everything, at once, as
  in one kernel: a write is the volume's as soon as it returns, a file
  another container makes, removes or replaces is seen so at the next
  look, and a file's size and times are the volume's. Yet a container
  caches what it is given, as it would a volume of its own: the server
  leases it, for a second, the names it looks up and the attributes it is
  given, and lets it keep a file's pages across opens. Before another
  container's change returns, the server recalls what it makes wrong from
  every container holding it, and waits for each to drop it:
  - a container's init runs four breakers, threads whose `stat` of a name
    or a file the server answers so that the kernel drops what it cached:
    the name, which the kernel looks up again, or the file's attributes,
    and, if its content changed, its pages, mapped ones included;
  - a recall takes no lock in the container's kernel that a request
    waiting at the server could hold, but a directory's, shared, as a
    name is looked up again; one that cannot be made in time, the
    container paused or busy past it, ends with its lease, so a change
    waits a second at most, and a container whose recalls keep running
    out is leased nothing for half a minute;
  - what was recalled is leased to nobody for two seconds: containers
    working on the same files at once, as two SQLite writers do, ask the
    server each time, as before, and cost at most a recall a while;
  - a directory's own attributes are recalled when they change, but not
    as names in it come and go: its times, size and link count may be a
    second old in another container.

  A directory's listing is cached until a name in it comes or goes. The
  kernel asks the server as it opens a directory, which answers whether the
  listing it has is still right, so no change waits for it to be recalled.

  `RUNWHP_VOLUME_CACHE_MS`, read by the runwhp that starts the server,
  sets how long leases last, and 0 leases nothing. inotify's watchers see
  the others' changes too, as with host changes to a bind mount: the
  server tells each container of what the others change, a batch every
  20 ms, and the container's init replays it; see [Watching
  files](#watching-files).
- **What it costs.** On the test machine a request takes about 0.02 ms,
  and one that changes something 0.07, against nothing at all on a volume a
  container has alone, whose requests its own kernel serves. What a
  container caches costs nothing: a `stat`, a path's elements, a read of a
  page it has. Making a file takes about 0.3 ms and removing one 0.15, so
  unpacking an archive or installing dependencies is about three times
  as fast as on a bind mount, and still far slower than on a volume a
  container has alone: `tar -x` of 10,000 files takes 6.6 s, against
  0.3. See [Iteration 58 results](docs/status.md#iteration-58-results).

### Cleaning up

Images, their layers and runwhp's kernels stay in the store until they are
removed, and so do containers, unless run with `--rm`, and volumes.
`runwhp images` lists the images, `rmi` removes them, `system df` shows
what everything takes and what pruning would free, and the prunes remove
what nothing uses. Every prune asks before it removes anything, unless
given `-f`, and prints what it removed as Docker's prunes print it.

- **Filters.** `--filter`, repeatable, keeps a prune to what matches, with
  Docker's keys, texts and refusals. `until=TIME`, a date and time (local
  without a zone), Unix seconds or a duration before now such as `24h`,
  keeps containers, images, networks and build cache made before then:
  an image by its `Created`, as Docker's classic store compares it.
  `label=KEY`, `label=KEY=VALUE`, `label!=KEY` and `label!=KEY=VALUE` take
  containers, images, networks and volumes by their labels; volumes take
  no `until`, as Docker's do. `system prune` gives each kind the filters
  it takes, refuses `until` with `--volumes` as Docker does, and removes
  no kernels when filtered. A filtered image prune removes only the
  layers of the images it removes, not every layer nothing lists;
  `builder prune` takes `--keep-storage` (`--reserved-space`),
  `--max-used-space` and `--min-free-space`, freeing the cache used
  longest ago first.

- **What keeps a layer.** Images share layers, and so do the containers
  made from them. A layer stays while an image record or a container lists
  it, stopped containers included. A container boots from the layers it
  was made with, never from its image's record, so it keeps them when its
  image is removed with `rmi -f` or pulled again to a new digest; they go
  with the container.
- **Dangling** means the layers nothing lists, which pulling an image
  again leaves behind, images whose layers are gone, and untagged images
  no container uses: those loaded or imported without a name, listed as
  `<none>:<none>`. runwhp keeps a record for each reference, so pulling
  or tagging another image under a name leaves none.
  `image prune` removes what dangles; with `-a`, it removes every image no
  container was made from.
- **Image IDs** are configuration digests, as Docker shows them, and an
  image can be named by a unique prefix of one. An image's SIZE is that of
  its ext4 layers, which is not Docker's.
- **Containers.** `container prune` removes stopped containers and created
  ones; a created container's VM, waiting to start, is stopped first, as
  `delete` stops it.
- **Kernels.** `system prune` removes every kernel but the one this runwhp
  boots and any a container was given from the store with `--kernel`. A
  runwhp of another version that boots one of those fetches it again.
- **Volumes.** `volume prune` and `system prune --volumes` remove the
  anonymous volumes no container uses, running or not, and what is in them.
  Only `volume prune -a` removes named ones. `container prune` keeps the
  anonymous volumes of what it removes, as `delete` does.
- **Prunes while runwhp pulls and runs.** A pull holds the store's lock
  until its image is recorded, and a run or create until its container
  is, so that no prune removes layers one has stored or resolved but not
  yet recorded. A prune or `rmi` waits for them, and says so. A layer a
  running guest has open is never removed.

| Command | |
| --- | --- |
| `images [-a] [-q] [--digests] [--no-trunc] [-f FILTER]... [--format FORMAT] [REPOSITORY[:TAG]]` | List images, newest first, as Docker 29's `images` does: by default its newer view, a row a name with its disk use, and with `--format table`, `-q`, `--digests` or `--no-trunc` its older table. `-f` takes `reference`, `dangling`, `label`, `before`, `since` and `until`; `image ls` too |
| `image inspect [-f FORMAT] IMAGE...` | Describe images as JSON, in the shape of `docker image inspect` |
| `rmi [-f] IMAGE...` | Remove images, by reference, ID or ID prefix, and their layers nothing else lists. Without `-f`, refuses an image a container was made from, and an ID several references name; `image rm` too |
| `image prune [-a] [-f] [--filter FILTER]...` | Remove dangling images and layers, or with `-a` every image no container uses, of those that match |
| `container prune [-f] [--filter FILTER]...` | Remove stopped and created containers, of those that match |
| `builder prune [-a] [-f] [--filter FILTER]... [--keep-storage SIZE]` | Remove build cache no image uses, or with `-a` all of it, of what matches, or until what is left fits |
| `system df [-v] [--format FORMAT]` | Show what images, containers, volumes and kernels take, and what pruning would free, as Docker's `system df` with a Kernels line; with `-v`, each of them |
| `system prune [-a] [--volumes] [-f] [--filter FILTER]...` | Remove stopped and created containers, networks no container runs on, dangling images (with `-a`, unused ones), old kernels, temporary files, build cache, and with `--volumes` unused anonymous volumes |

### Images in and out

Images leave the store in archives that Docker, Podman and runwhp load,
and come into it from them, keeping their IDs, as well as by `pull`.

- **What the store keeps.** A layer is kept as an ext4 image, which
  guests attach, and, beside it, its tar's own metadata in tar-split's
  format, as Docker keeps it: every byte of the tar but its files'
  contents, a few tenths of a percent of its size. The two give the tar
  back byte for byte. Each image's configuration is kept too, as the
  registry or the archive gave it, in the store's `blobs` directory.
  Layers pulled before iteration 14 have no metadata.
- **save** writes images as Docker 29's `docker save` does: an OCI image
  layout, with each layer as a plain tar named by its diffID, and
  Docker's `manifest.json` beside it, which older Docker, Podman and
  go-containerregistry read. It rebuilds each layer's tar from its
  metadata and its files, which it reads in a guest it boots for the
  purpose, with the layers attached read-only, about 0.2 s before the
  first byte; every layer must hash to its diffID, or `save` fails. The
  blobs are Docker's, byte for byte: alpine:3.20's layer, configuration
  and manifest are those Docker 29 writes. A layer pulled before
  iteration 14 gets its metadata from the registry it came from, read
  once more and not kept, and `save` says so. An image named by
  reference is saved under it; by ID, without a name; a repository
  without a tag saves every tag of it. A save holds the store's lock, so
  prunes wait for it.
- **load** takes such archives, from a file or from stdin, which it keeps
  in the store's `tmp` first: Docker's `manifest.json`, or an OCI image
  layout alone, as skopeo and buildah write it, with layers plain or
  compressed with gzip or zstd. Images keep their IDs, and come with their
  layers' metadata, so they can be saved again as they were. Images of
  any linux platform are taken: of an index of several, `--platform`'s,
  else the host's, else the first; with `--platform`, an archive without
  that platform loads nothing, as Docker's does.
- **import** makes an image of one layer from a tar of a root file system,
  plain or compressed with gzip, zstd or bzip2, as `docker import` does:
  `-c` takes Dockerfile instructions for its configuration (`CMD`,
  `ENTRYPOINT`, `ENV`, `EXPOSE`, `LABEL`, `ONBUILD`, `STOPSIGNAL`, `USER`,
  `VOLUME` and `WORKDIR`), `-m` its history's comment, and `--platform`
  the image's platform, linux/amd64 by default.
- **Names.** An image tagged, loaded or imported has no registry digest,
  so `images --digests` shows `<none>`, as Docker does. One loaded or
  imported without a name is listed as `<none>:<none>`, and named by its
  ID, which `run` takes as Docker's does.
- **history** shows how an image was built, from its configuration,
  newest step first, with Docker's size for each step's layer: what its
  files take once unpacked, symlinks counting their targets' length. A
  layer pulled before iteration 14 shows its ext4 image's size instead.

- **push** writes an image to its registry as `docker push` does with
  Docker's classic store: a Docker v2 schema 2 manifest, indented as
  Docker writes it, gzip layers, and the configuration blob as it is, so
  the image keeps its ID and `docker pull` gives it back. The store keeps
  no compressed layers, so push rebuilds each from its metadata and files,
  as `save` does, in a guest booted for the purpose, gzips it and uploads
  it, three at a time while the next is rebuilt. Before that, it asks the
  registry for the blobs it remembers the layer by: those a pull
  downloaded and a push uploaded, with their registry and repository,
  kept beside the layer as `<hex>.sources.json`. A blob the repository has
  is not uploaded, `Layer already exists`, and one in another repository
  of the same registry is mounted from it, `Mounted from`, as Docker
  does, so a pulled image pushed back keeps its digests, and a second
  push of an image takes about 0.1 s. The pushed digest is
  kept, and `image inspect` lists it in `RepoDigests`. Credentials are
  those `docker login` stored; a registry on localhost, a loopback or a
  private address, or a `.local` name is spoken to over plain HTTP, as
  pulls do.


| Command | |
| --- | --- |
| `save [-o FILE] IMAGE...` | Write images to an archive, to stdout unless `-o`; refuses a console. `image save` too |
| `load [-i FILE] [-q] [--platform P]` | Load the images in an archive, from stdin unless `-i`; `-q` prints only what was loaded, `--platform` which image of an index. `image load` too |
| `import [-c CHANGE]... [-m MESSAGE] [--platform P] FILE\|- [REPOSITORY[:TAG]]` | Make an image of one layer from a root file system's tar, and print its ID. `image import` too |
| `tag SOURCE TARGET` | Name an image anew, replacing what TARGET named. `image tag` too |
| `history [-H=false] [--no-trunc] [-q] [--format table\|json] IMAGE` | Show how an image was built. `image history` too |
| `push [-a] [-q] NAME[:TAG]` | Push an image to its registry; `-a` every tag of the repository. `image push` too |

### Other platforms

`run`, `create` and `pull` take `--platform`, or `DOCKER_DEFAULT_PLATFORM`,
as Docker's do, and run images of these platforms:

| Platform | How it runs |
| --- | --- |
| `linux/amd64` | Natively |
| `linux/386` | Natively, through the kernel's 32-bit support |
| `linux/arm64`, `linux/arm/v7`, `linux/arm/v6`, `linux/riscv64`, `linux/ppc64le`, `linux/s390x` | Under QEMU's user-mode emulation |
| `freebsd/amd64` | On FreeBSD's own kernel: see [FreeBSD containers](#freebsd-containers) |

```
runwhp run --rm --platform linux/arm64 alpine uname -m
```

- **One platform per tag**, as in Docker's own image store: `pull
  --platform linux/arm64 alpine` makes `alpine` the arm64 image. A run
  that asks for another platform than its tag's image's pulls the one
  asked, or with `--pull never` fails with Docker's words; a run that
  asks for none, of an image of another platform than the host's, warns
  as Docker does. A platform the image lacks fails as Docker's pull does.
- **The emulators** are QEMU 10.2.3's, as
  [tonistiigi/binfmt](https://github.com/tonistiigi/binfmt) builds them,
  pinned by digest (`qemu-v10.2.3-68`). The first container that needs
  them fetches them from Docker Hub, 30 MB, in about 6.5 s, and the store
  keeps them beside its kernels, 78 MB; `pull --platform` fetches them
  too, so that the machine can then run offline. `RUNWHP_EMULATOR` names
  a mirror's repository that holds the same image, or another image by
  digest. `system prune` removes emulators other than those in use, as it
  removes kernels. QEMU is GPL-2.0 licensed: runwhp fetches the binaries
  tonistiigi/binfmt publishes, and ships none.
- **In the guest**, a container of another platform gets the emulators as
  a read-only disk, and its init registers them with the kernel's
  `binfmt_misc`, flags `POCF`, before the container starts, so that none
  is among the container's files. `exec`, healthchecks and restarts run
  emulated too. An emulated program runs about 11 times slower than a
  native one, as under Docker Desktop's QEMU; `run --rm` takes about
  16 ms more. A container of another platform in an amd64 container's
  network, `--network container:NAME`, registers its own platform's
  emulator in NAME's guest.
- **Building.** `build --platform P` builds P's image: `RUN` steps of a
  stage of P run emulated, `FROM --platform=$BUILDPLATFORM` stages
  natively, and `TARGETPLATFORM`, `BUILDPLATFORM` and the rest are
  BuildKit's. A base of another platform than its tag's image's is kept
  apart, unlisted, so that the tag stays the image pulled, and `builder
  prune -a` removes it. Several platforms are refused, as buildx's docker
  driver refuses them with Docker's own store. Compose's `platform:` and
  a `build.platforms` of one platform work as Docker Compose's.
- **buildx's** builder lists the emulated platforms, and BuildKit runs
  their steps through its own emulators. A build of several platforms
  pushes an index of all of them; the store keeps one, the host's, else
  the first, and the progress says which.

### FreeBSD containers

runwhp runs FreeBSD's OCI images too, each container in a guest that boots
FreeBSD 15.2's own kernel. This is newer than the rest, and does less.

```powershell
.\out\runwhp.exe run -it --platform freebsd/amd64 ghcr.io/freebsd/freebsd-notoolchain:15.2 sh
.\out\runwhp.exe run --rm -v ${PWD}:/src -w /src --platform freebsd/amd64 ghcr.io/freebsd/freebsd-toolchain:15.2 make
.\out\runwhp.exe run -d --name db -v pgdata:/var/db -p 5432:5432 --platform freebsd/amd64 my/freebsd-postgres
.\out\runwhp.exe exec -it db sh
.\out\runwhp.exe build --platform freebsd/amd64 -t my/app .
```

`--platform` is needed only to pull: an image that is there runs without it.
In a compose.yaml it is a service's `platform: freebsd/amd64`, beside Linux
services or not.

- **What works** is a container's whole life: its streams, terminal and exit
  codes, `-u`, `-w`, `-e`, `--group-add` and the hostname options, `run -d`,
  `logs`, `attach`, `exec`, healthchecks, `stop`, `kill`, `start`, `restart`,
  restart policies and runwhp's daemon, `stats`, `top`, `ps`, `inspect` and
  events; the default network and user-defined ones, with DNS, aliases,
  links, IPv6, ping, `--add-host` and `-p`, or `--network none`, and
  joining and leaving networks while it runs; the host's folders and files;
  `--tmpfs`; volumes; `-m`, whole CPUs in `--cpus`, and `--cpuset-cpus`;
  `--read-only`, and `--ulimit`, but for the limits Linux alone has; `cp`,
  `export`, `diff` and `commit`, `pause`, and `update`. The Engine API and
  compose make them as they make Linux ones. The images are built, listed,
  tagged, saved, loaded, pushed and removed as others are.
- **What does not** is refused, by name, rather than ignored: the host's
  sockets and pipes, `--network host` and `container:NAME`, `--privileged`,
  `--cap-add` and `--cap-drop`, `--security-opt`, `--sysctl`,
  `--pids-limit`, `--shm-size`, `--storage-opt`, `--volumes-from`, and a
  fraction of a CPU.
- **Building.** `runwhp build --platform freebsd/amd64`, compose's builds and
  `docker build` with `DOCKER_BUILDKIT=0` run a Dockerfile's steps in FreeBSD
  guests, at about 0.5 s for one that does nothing. Stages of both systems
  mix, so a program can be compiled on Linux and copied into a FreeBSD
  image:

  ```dockerfile
  FROM --platform=linux/amd64 golang:1.26 AS build
  WORKDIR /src
  COPY . .
  RUN GOOS=freebsd CGO_ENABLED=0 go build -o /app .

  FROM ghcr.io/freebsd/freebsd-runtime:15.2
  COPY --from=build /app /usr/local/bin/app
  RUN app --version
  CMD ["app"]
  ```

  `RUN` takes `cache`, `tmpfs`, `secret` and read-only `bind` mounts, the
  last from the build context or another FreeBSD stage, but no `ssh` ones,
  `--network=host` or `--security=insecure`. BuildKit, which buildx uses,
  runs its steps on Linux: there a FreeBSD image can only be copied into,
  and `RUN` is refused. A step has 2 GiB of memory unless `--memory` says
  otherwise. `pkg` takes two minutes to make its catalogue the first time;
  cache mounts keep it from one build to the next:

  ```dockerfile
  RUN --mount=type=cache,target=/var/db/pkg/repos \
      --mount=type=cache,target=/var/cache/pkg pkg install -y nginx
  ```
- **Host folders** (`-v HOSTPATH:PATH`, compose's `configs` and `secrets`,
  and volumes that are host folders) are as a Linux container's are: a
  folder or a file, read-only or not, whose files without an owner of their
  own are the container's user's. What a Windows program changes wakes the
  container's watchers, kqueue's and inotify's, about 25 ms on. They are
  about as fast: `tar -x` of 2,000 files takes 2.2 s, against 3.5 in a Linux
  container, and reading them 0.6 s, against 0.3.
- **`--init`** changes nothing, as there is nothing left for it to do: a
  process in a jail is not PID 1, so signals act on it as on any, and
  runwhp's init reaps what is left behind.
- **`pause`** stops the container's processes by a signal, SIGSTOP, as
  FreeBSD has no freezer: a program that watches its children for that sees
  it.
- **Memory** is 2 GiB without `-m`, as the guest can neither grow nor give
  back what it once used. The host gives only what the guest touches: an idle
  container commits about 185 MiB.
- **The first run of an image** unpacks its layers into one file system, UFS,
  which its containers then share, unwritten: 1.3 s for `freebsd-runtime`,
  3 s for the larger `freebsd-notoolchain`. It counts with the images in
  `system df`, and goes with the image. After that, `run --rm` takes about
  0.25 s.
- **Volumes** are of two kinds. One that `-v NAME:/path` makes for a FreeBSD
  container, or `runwhp volume create -o type=ufs [-o size=SIZE] NAME`, is a
  disk with FreeBSD's file system: the fastest, and one FreeBSD container's
  at a time. So is one that `volume create NAME` or a compose made, if a
  FreeBSD container is the first to use it, unless another container is made
  with it before that one starts, as when a compose project's services share
  it. Any other volume is one for several containers at once, of either
  system: one made with `--opt shared=true`, a tmpfs one, and one that Linux
  containers use. Another guest serves a FreeBSD container its files, and it
  reads and writes them there, so that it sees at once what the others do;
  `fcntl` locks hold between them all, and `flock` ones within a container.
- **Space** that a container frees in a volume, or among its own files, goes
  back to the host about a second later.
- **On a volume that is a disk,** a file a program has synced
  is there after runwhp or the container is killed; if Windows itself stops,
  about the last second may be lost, as FreeBSD's UFS never has its disk
  flush, and runwhp does so a second after a write.
- **Isolation.** The guest is the boundary with the host, as for Linux. In
  it, the container is a jail inside another that has its network, which it
  uses but cannot change, and it sees the devices Docker shows and no more.
  Its root may do in the guest what a jail's may, so there is nothing like
  Docker's capabilities to add or drop.

How it works: FreeBSD has no drivers for virtio-fs, vsock or virtio-mem, and
its virtio console loses input when it is behind. So the container's root is
a disk, on which its writes go to a file of their own, and streams, `exec`
and control messages are TCP connections over a second network device, which
stays with init and ends in a small network stack in runwhp. FreeBSD's
fusefs hands init the requests for the host's folders, and for volumes that
other guests serve. Init puts each in memory that it shares with runwhp and
writes to an I/O port, and runwhp has answered as that ends; nullfs shows
each folder where the container has it. `RUNWHP_FREEBSD_SLOTS=0`, set where
the container is started, has them go over the network device instead.

What a container changed, for `diff` and `commit`, init finds by comparing
its files with the image's, which the guest has as another disk: UFS gives a
file a new time with every change. An image's root may lie over that of the
image it was built from, with what its own layers change, and the disk a
build's step leaves is the root of the next. Init, for FreeBSD, is
[`guest/init-freebsd`](guest/init-freebsd).

### Building images

`runwhp build` builds an image from a Dockerfile, as `docker build` does
with BuildKit, Docker 29's builder, and records it in the store:

```powershell
.\out\runwhp.exe build -t app:1 .
.\out\runwhp.exe build -f build\Dockerfile --target release --build-arg VERSION=1.2 -t app:1.2 .
Get-Content Dockerfile | .\out\runwhp.exe build -t app:stdin -
.\out\runwhp.exe build --secret id=npm,src=$HOME\.npmrc -t web:1 .
.\out\runwhp.exe build --ssh default=$HOME\.ssh\id_ed25519 -t private:1 .
.\out\runwhp.exe build --build-context shared=..\shared --build-context base=docker-image://alpine:3.20 -t app:2 .
.\out\runwhp.exe build -t tool:1 "https://github.com/OWNER/REPO.git#v1.0:docker"
.\out\runwhp.exe build --target bin -o dist .
.\out\runwhp.exe build --cache-from ghcr.io/OWNER/app:cache --cache-to type=registry,ref=ghcr.io/OWNER/app:cache,mode=max -t app:3 .
.\out\runwhp.exe builder prune -a
```

- **How it runs.** The Dockerfile is parsed by BuildKit's own parser, and
  dispatched as BuildKit dispatches it: the same stages, argument scopes,
  configuration and history, down to each entry's `created by` and
  BuildKit's comment, and the same rules for when those entries are
  dated. Each step that changes files boots a guest of its own on the
  layers below it, as Docker's classic builder ran each in a container,
  and its changes become the step's layer. A `RUN`'s guest runs the
  command, with the network unless `--network none`, as the image's user,
  in its working directory, with the hostname `buildkitsandbox`, and then
  reads back what it changed. `COPY` and `ADD` put the files into a guest
  that reads its changes back. Every other instruction changes only the
  configuration, and boots nothing.
- **Stages** are built only if the target needs them, each once the
  stages it is built on and copies from are, and those that need nothing
  of each other at once. A process runs one guest at a time, so a stage
  built beside another runs its guests in a worker, `runwhp
  __build-worker`, a process of runwhp's own that ends with the build;
  the build keeps the cache, the layers and the files. There are at most
  `RUNWHP_BUILD_WORKERS` processes in all, by default a quarter of the
  processors, from 1 to 4; `1` builds one stage at a time. `COPY --from`
  reads its files from a guest of the source stage's on another process
  while its own step's guest boots, or, when no process is free, from one
  booted first, kept on the host. A build's image and layers do not depend
  on how its stages were scheduled.
- **The cache.** A step that has run before with the same inputs is not
  run again: its key is its parent's, the instruction as expanded, the
  arguments, environment, user, working directory and mounts in effect,
  and, for `COPY` and `ADD`, what the files hold, their names, modes and
  links, but not their times, as BuildKit's. A step's layer keeps the
  time it was first made, so building again from the cache gives the same
  image, with the same ID. `--no-cache` runs every step. The cache's
  entries keep their layers from prunes; `builder prune` removes the
  entries no image uses, and with `-a` all of them, and `system prune`
  does as much. `system df` counts them.
- **Caches elsewhere.** `--cache-to` writes the results of a build's
  steps, and their layers, to a registry or a directory, and
  `--cache-from` reads them in a build on another machine, or in CI: a
  step found there is not run, and the image built is the same, with the
  same ID. Only the layers a step or the image needs are fetched, so
  neither a stage whose steps are all cached nor its base image is.
  `mode=min`, the default, holds the image's own layers, and `mode=max`
  those of every step; a build that needs a layer the cache does not hold
  starts over, and runs the steps that make it. Neither holds base
  images, which come from their own registries. `type=inline`, or the
  build argument `BUILDKIT_INLINE_CACHE=1`, puts the results in the image
  itself, for `--cache-from IMAGE` once it is pushed. A cache that cannot
  be read is said so and passed over; one that cannot be written fails
  the build, unless `ignore-error=true`. The format is runwhp's own, not
  BuildKit's: neither reads the other's. Whoever can write a cache can put
  files into the images built from it, so read only those you trust, as
  with BuildKit's.
- **The frontend** is built in. A `# syntax=` line that names
  `docker/dockerfile`, of any tag and from any registry, is taken as it;
  another frontend is refused, as only BuildKit can run it: use `docker
  buildx build` through the [Engine API](#docker-engine-api).
- **WORKDIR** makes its directory, as the user in effect, in the stage's
  next step that boots a guest, or in one more step at the stage's end,
  rather than in a layer of its own, as BuildKit does, and its history
  entry is empty, as the classic builder's was; the files in the image
  are the same.
- **Files from Windows.** The build context is a directory, less what its
  `.dockerignore` excludes, or `Dockerfile.dockerignore` beside the
  Dockerfile. Its files arrive as BuildKit's client sends them from
  Windows: owned by root, with the times they have, directories and files
  `0755` and read-only files `0555`; symlinks as they are, with Developer
  Mode, and junctions refused, as BuildKit refuses them.
- **COPY and ADD** follow BuildKit's rules: directories copied by their
  contents, wildcards, destinations made with their parents, a directory
  that is there keeping its mode and owner, `--chown` by name or number,
  resolved in the image's own `/etc/passwd` and `/etc/group`, `--chmod` in
  octal or chmod's symbolic form, `--exclude`, `--parents`, `--link`,
  `--from` a stage or an image, and heredocs. `ADD` unpacks a local tar,
  plain or compressed with gzip, zstd or bzip2, and fetches a URL,
  checked with `--checksum`, from the host, as BuildKit's daemon fetches
  it.
- **RUN** takes BuildKit's heredocs, `--network=none`, `--network=host`,
  which reaches the host's loopback at `localhost`, as on the
  [host network](#host-network), once `--allow network.host` or
  `--network host` grants it, as BuildKit has it, and these mounts:
  - `type=cache`, a volume of its own per id, kept in the build cache and
    given to one step at a time: another step that mounts it, of this
    build or another, waits, and says so, or with `sharing=private` takes
    a volume of its own; with `from=`, a new volume starts as a copy of
    that directory of a stage, an image or a context, for this build;
  - `type=tmpfs`;
  - `type=bind` of a directory or file of the context, or with `from=`
    of a stage, an image or a named context, read-only, or with `rw`
    taking writes that the step alone sees;
  - `type=secret`, from `--secret`'s file or environment variable, as a
    file or with `env=` as a variable, in no layer and no history;
  - `type=ssh`, an SSH agent from `--ssh`, as a socket at
    `/run/buildkit/ssh_agent.N` or `target=`, with `SSH_AUTH_SOCK` set to
    the first; one whose id was not given is left out, unless
    `required=true`.

  Mount points are left out of the step's layer, as BuildKit leaves
  them, and a step whose mount's source changes runs again.
- **SSH agents.** `--ssh default` forwards the agent at
  `SSH_AUTH_SOCK`, which must be a named pipe, not MSYS's or Cygwin's
  Unix socket, or without it OpenSSH for Windows's
  `\\.\pipe\openssh-ssh-agent`; `--ssh ID=PIPE` another agent's pipe;
  and `--ssh ID=KEY[,KEY]` key files, which runwhp serves from an agent
  of its own on a pipe only the user can open, for the build's length.
  A key with a passphrase is refused: add it to an agent.
- **Named contexts.** `--build-context NAME=VALUE` gives a stage, an
  image or a `--from` of that name something else: a directory, less its
  own `.dockerignore`; `docker-image://REF`; or a git or URL context. It
  wins over a stage of the same name, as with BuildKit; a directory as
  `FROM` is an image of one layer.
- **Git and URL contexts.** PATH, and a named context, may be a git
  repository, `https://…/REPO.git`, `git@HOST:REPO`, `ssh://`, `git://`, or
  `github.com/OWNER/REPO`, with `#REF:SUBDIR` or `?ref=REF&subdir=DIR`.
  runwhp clones it with the `git` on PATH, shallow where the server
  allows, with its submodules, into the store's `tmp`, and builds from the
  checkout with git's modes and symlinks, without `.git` unless
  `BUILDKIT_CONTEXT_KEEP_GIT_DIR=1` or `keep-git-dir=true`. `-f` is read
  in the subdir. Another URL is fetched: a tar, plain or compressed, is
  the context, with its owners; anything else is the Dockerfile, with an
  empty context.
- **Output** is BuildKit's plain progress, on stderr, each step's output
  timed from its start, then the image's ID; `-q` prints only the ID.
  Linter warnings follow, as Docker prints them. Ctrl+C stops the step
  under way, and the build exits 130; the steps done stay in the cache.
- **Exporting files.** `-o DIR` or `-o type=local,dest=DIR` writes the
  target's files to a directory of Windows, and `-o type=tar,dest=FILE`
  to a tar, `-o -` to stdout, rather than recording an image, as BuildKit
  does: a `FROM scratch` stage of a program and its files gives just
  those. Add `-o type=image` to record the image too.

| Flag | Meaning |
| --- | --- |
| `-t`, `--tag NAME` | Name the image; repeatable. Without one, the image is untagged, listed as `<none>` |
| `-f`, `--file FILE` | The Dockerfile; `PATH\Dockerfile` by default, `-` for stdin |
| `--build-arg K[=V]` | A build argument; `K` alone takes it from the environment |
| `--target STAGE` | Build that stage, and what it needs |
| `--no-cache`, `--pull` | Run every step; pull every `FROM` image again |
| `-q`, `--iidfile FILE` | Print only the ID; write it to FILE |
| `--network default\|host\|none` | `RUN` steps' network: runwhp's own, the host's for every step, as `RUN --network=host` has it, or none |
| `--allow network.host` | Let `RUN --network=host` steps have the host's network; `security.insecure` is taken too, though runwhp runs `RUN --security=insecure` without it |
| `--add-host NAME:IP` | An `/etc/hosts` entry for `RUN` steps; `host-gateway` reaches the host |
| `--label K=V` | A label on the image |
| `--secret id=ID[,src=FILE\|,env=VAR]` | A secret for `RUN --mount=type=secret` |
| `--ssh ID[=PIPE\|KEY[,KEY]]` | An SSH agent for `RUN --mount=type=ssh`; `default` alone is the user's agent |
| `--build-context NAME=DIR\|docker-image://REF\|URL` | A named context, for `FROM`, `COPY --from` and `RUN --mount from=` |
| `-o`, `--output DIR\|-\|type=local,dest=DIR\|type=tar[,dest=FILE]\|type=image` | Export the target's files rather than record an image; repeatable |
| `--cache-from REF\|type=registry,ref=REF\|type=local,src=DIR[,tag=TAG]` | Read steps' results from a cache `--cache-to` wrote, or an image with an inline one; repeatable |
| `--cache-to type=registry,ref=REF\|type=local,dest=DIR[,tag=TAG]\|type=inline` | Write the build's cache there, with `mode=min` or `max`, and `ignore-error=true`; repeatable |
| `--platform P` | The image's platform, the host's or `DOCKER_DEFAULT_PLATFORM`'s by default; one only. See [Other platforms](#other-platforms) |
| `-m`, `--memory`, `--cpus` | Each `RUN` guest's memory and vCPUs, as `run` takes them |

| Command | |
| --- | --- |
| `build [flags] PATH\|URL\|-` | Build an image. `image build` too |
| `builder prune [-a] [-f]` | Remove the build cache no image uses, or all of it and its cache mounts |

### Compose

`runwhp compose` runs a compose.yaml project as Docker Compose does:

```powershell
.\out\runwhp.exe compose up -d --wait
.\out\runwhp.exe compose ps
.\out\runwhp.exe compose logs -f
.\out\runwhp.exe compose exec web sh
.\out\runwhp.exe compose run --rm app npm test
.\out\runwhp.exe compose down -v
```

```yaml
services:
  db:
    image: postgres:17
    environment: {POSTGRES_PASSWORD: pw}
    healthcheck:
      test: ["CMD", "pg_isready", "-U", "postgres"]
      interval: 2s
    volumes: [pgdata:/var/lib/postgresql/data]
  app:
    build: ./app
    depends_on: {db: {condition: service_healthy}}
    environment: {DATABASE_URL: "postgres://postgres:pw@db/postgres"}
  web:
    image: nginx:alpine
    ports: ["8080:80"]
    depends_on: [app]
volumes:
  pgdata: {}
```

**The model.** There is no daemon. `runwhp compose` runs
`runwhp-compose.exe`, built from the same code with compose-go, whose
dependencies take some 8 ms to start that no other runwhp process should
pay, as Docker's CLI runs its compose plugin. Each container runs in a
runwhp.exe of its own in the background, as `run -d` runs one, and `compose` finds the
project's containers, networks and volumes again by their labels, Docker
Compose's own: `com.docker.compose.project`, `.service`,
`.container-number`, `.config-hash` and the rest, which `list -f label=`
and `state` show. Containers are named `PROJECT-SERVICE-N`, networks
`PROJECT_NAME`, volumes `PROJECT_NAME`, and built images `PROJECT-SERVICE`,
as Docker Compose names them. A service's containers join the project's
networks with the service's name as an alias, so they reach each other by
it, through the networks of [User-defined networks](#user-defined-networks);
a scaled service's name resolves to every replica. A volume two services
mount, or a scaled service, is shared before their containers are made;
see [Shared volumes](#shared-volumes).

compose-go, the library Docker Compose reads compose files with, reads the
project: the compose.yaml, compose.yml, docker-compose.yaml or
docker-compose.yml in this directory or the nearest above it, or `-f`'s or
`COMPOSE_FILE`'s, merged; `.env` or `--env-file`; interpolation, `extends`,
`include` and profiles (`--profile`, `COMPOSE_PROFILES`). The project's name
is `-p`'s, `COMPOSE_PROJECT_NAME`'s, the files' `name:`, or the directory's,
lowercased. `-f oci://REPO[:TAG]`, and an `include:` of one, reads a
project `publish` pushed; see **Publishing projects**.

| Command | |
| --- | --- |
| `up [-d] [--build] [--no-build] [--pull P] [--force-recreate] [--no-recreate] [--no-deps] [--no-start] [--remove-orphans] [--scale S=N]... [--wait] [--wait-timeout S] [--abort-on-container-exit] [--exit-code-from S] [--attach S]... [--no-attach S]... [--attach-dependencies] [-w] [-t S] [--no-log-prefix] [--no-color] [--timestamps] [-V] [SERVICE...]` | Build and pull what is missing, make the networks and volumes, create each service's containers in dependency order, and start them, each once what it `depends_on` is started, healthy or completed successfully. Without `-d`, follow their output, `NAME  \| line`, until they stop or Ctrl+C stops them, a second Ctrl+C killing them: the services named, or all, `--attach`'s alone, all but `--no-attach`'s, or with what they depend on too. Containers made or started again meanwhile, by `up`, `restart` or `watch`, are followed too, with Docker Compose's lines: `NAME exited with code 0 (restarting)`, `NAME has been recreated`. `-w` watches as `watch` does, beside. A container made again keeps its anonymous volumes; `-V` gives it new ones |
| `watch [--no-up] [--prune] [--quiet] [SERVICE...]` | `up -d` the services, unless `--no-up`, then act on their `develop.watch` rules as files change; see **Watching for changes** |
| `down [-v] [--rmi local\|all] [--remove-orphans] [-t S]` | Stop the containers, dependents first, and remove them and the networks the project made; `-v` its volumes and its containers' anonymous ones too, `--rmi` its images |
| `create`, `start`, `stop [-t S]`, `restart [-t S]`, `kill [-s SIG]`, `pause`, `unpause`, `rm [-f] [-s] [-v]` | As their Docker Compose namesakes, on the services named or all. `restart` restarts service by service in dependency order, with the services that depend on those named with `restart: true`, as Docker Compose's; `start` and `stop` take the services in a named one's network too, as below |
| `ps [-a] [-q] [--services] [--status S] [--no-trunc] [--format FORMAT] [SERVICE...]` | List the project's containers, running ones without `-a`; `--format` is `table`, `json` or a Go template, as Docker Compose's |
| `logs [-f] [-t] [-n N] [--since T] [--until T] [--index N] [--no-color] [--no-log-prefix] [SERVICE...]` | Print their output, each line after its container's name |
| `exec [-d] [-T] [-e] [-u] [-w] [--index N] SERVICE COMMAND...` | Run a command in a service's running container, with a terminal when stdin is a console, unless `-T` |
| `run [--rm] [-d] [-T] [--no-deps] [--build] [--name N] [--entrypoint E] [-e] [-l] [-u] [-w] [-v] [-p] [-P] SERVICE [COMMAND...]` | Start what the service depends on, then run a one-off container of it, `PROJECT-SERVICE-run-HEX`, in the foreground, or in the background with `-d` |
| `build [--no-cache] [--pull] [SERVICE...]` | Build the images of services with a `build:` section at once, as `build` builds them, with one set of workers: a step several services share runs once, a service built `FROM` another's image, or copying from it, waits for it, and the first to fail stops the rest |
| `pull [SERVICE...]`, `push [SERVICE...]` | Pull the services' images, four at a time; push those built for them |
| `config [-q] [--services] [--volumes] [--networks] [--images] [--format yaml\|json]` | Print the project as compose-go reads it |
| `scale [--no-deps] SERVICE=N...` | `up -d` those services alone with as many replicas, and what they depend on unless `--no-deps`, the other services' containers left as they are |
| `top [SERVICE...]`, `stats [-a] [--no-stream] [--no-trunc] [--aggregate] [--all-projects] [--format FORMAT] [SERVICE]` | As `top` and `stats` on the services' running containers, or all with `-a`; `--aggregate` sums each project, `--all-projects` takes every project's |
| `cp [-a] [-L] [--all] [--index N] SERVICE:SRC DEST`, `cp ... SRC\|- SERVICE:DEST` | As `cp`: from a service's container, its first unless `--index`; to every one of its containers unless `--index`, one-offs too with `--all` |
| `attach [--index N] [--detach-keys K] [--no-stdin] [--sig-proxy=false] SERVICE`, `export [--index N] [-o FILE] SERVICE`, `commit [--index N] [-a] [-c] [-m] [-p] SERVICE [REPO[:TAG]]` | As `attach`, `export` and `commit` on one of the service's containers |
| `wait [--down-project] SERVICE...` | Wait for the services' containers to stop and print each one's exit code; with `--down-project`, `down` the project once the first stops, and exit with its code |
| `volumes [-q] [--format FORMAT] [SERVICE...]` | List the project's volumes, or those the services' containers mount |
| `events [--json] [--since T] [--until T] [SERVICE...]` | Follow the project's containers' create, start, die, pause, unpause, rename, health and destroy events, as Docker Compose prints them; `--since` replays them from the containers' states, `--until` ends |
| `publish [--with-env] [--resolve-image-digests] [--oci-version 1.0\|1.1] [--app] [-y] REPO[:TAG]` | Push the project to a registry as an OCI artifact; see **Publishing projects** |
| `images`, `port SERVICE PORT`, `ls [-a] [-q]`, `version` | As Docker Compose's |

Without a compose file, `-p NAME` lets `ps`, `logs`, `start`, `stop`,
`restart`, `kill`, `pause`, `unpause`, `rm` and `down` work on a project's
containers by their labels. Progress goes to stderr as Docker Compose writes
it when its output is not a console, a line each:
` Container app-web-1  Started `.

**Changes.** `up` makes again a container whose service changed, as the
`config-hash` label tells, or whose image did, and leaves the others, as
Docker Compose does; `--force-recreate` and `--no-recreate` say otherwise.
A container made again is made first, as Docker Compose's is, under
`ID12_NAME`, its VM booted, then the old one is stopped and removed, and
the new one renamed and started: a service publishing a port is down for
about 50 ms. A runwhp volume and address are one VM's at a time, so a
container with volumes or an `ipv4_address` or `ipv6_address`, or in another's network, is
stopped first, then renamed aside, made anew and removed, and is down for
its new VM's boot too, about 0.6 s. The services that depend on one made
again with `restart: true` are stopped before it and started after it.
Containers of services the project no longer has are warned of, and
`--remove-orphans` removes them.

**Watching for changes.** `watch`, and `up --watch`, act on the services'
`develop.watch` rules as Docker Compose 5's do, with its lines:

```yaml
services:
  web:
    build: .
    develop:
      watch:
        - {path: ./src, target: /app/src, action: sync, ignore: ["*.tmp"]}
        - {path: ./package.json, action: rebuild}
        - {path: ./conf, target: /etc/app, action: sync+restart}
        - {path: ./schema, target: /app/schema, action: sync+exec, exec: {command: [./migrate]}}
```

Changes are gathered until none has come for 500 ms, then each service's
rules act, one service at a time. `sync` deletes what went with `rm -rf`
in each of the service's containers, then copies in what changed, as the
Engine API's archive upload does, root's and mode 0755, as Docker Compose
on Windows sends them: a one-file change is in the container 510 ms after
it is written, and 1,000 new files 130 ms after the 500. `restart`,
`sync+restart` and `sync+exec` restart the containers or run `exec` in
them after. `rebuild` builds the image and makes the service's containers
again, alone, in 0.17 s after the 500 for a one-`RUN` change; `--prune`
removes the layers only the old image had. `initial_sync` copies every
file the rules take as `watch` starts. Editors' swap and backup files,
`.git`, and the build context's `.dockerignore` are left out, then
`ignore`'s patterns, and `include` keeps only what it matches. The
directories are watched as bind mounts are, with `ReadDirectoryChangesW`,
so Windows refuses to rename the directory above one while `watch` runs.

**Publishing projects.** `publish` pushes the project's compose files,
and with `--with-env` its env files, as Docker Compose 5's `publish`
pushes them: an OCI 1.1 artifact of type
`application/vnd.docker.compose.project`, or a 1.0 manifest where the
registry refuses that, or as `--oci-version` says, one layer a file in the
order and with the annotations Docker Compose gives them, so that either
reads what the other pushed:

```powershell
.\out\runwhp.exe compose publish --with-env registry.example.com/team/app:1.0
.\out\runwhp.exe compose -f oci://registry.example.com/team/app:1.0 up -d
```

As Docker Compose's, it refuses a project with a local `include`, or with
`env_file` or env vars without `--with-env`, it asks before pushing bind
mounts or what looks like a secret, and `-y` answers yes. `--resolve-image-digests`
pins each image to its digest; `--app` pushes too an index naming the
artifact and its images. Services with a `build:` and an `image` are pushed
first, as `push` pushes them. Credentials are `docker login`'s; a registry
on this machine is spoken to in plain HTTP, or any with
`--insecure-registry`. `-f oci://` fetches the artifact, and caches each
digest under the store's `compose\oci`; a tag is looked up again each time.
`up` and `run` of a project from a registry show where it is stored and the
variables it takes, and ask before going on, as Docker Compose's do, unless
`up -y`.

**Shared networks.** A service with `network_mode: service:NAME` runs in
the guest of NAME's first container, as `--network container:` does, and
is made and started after NAME, as compose-go has it depend on NAME. As
Docker Compose does, it is made again when NAME's container is, stopped
first, and `restart` of NAME restarts it after. As it ends with NAME's
guest, where Docker's goes on with loopback alone, `up`, `start` and
`stop` of NAME take it too, stopping it first and starting it after,
which Docker Compose's do not.

**What a service may ask for.**

| | |
| --- | --- |
| Taken as `run` takes it | `image`, `build`, `command`, `privileged`, `entrypoint`, `environment`, `env_file`, `ports` (TCP and UDP, on `RUNWHP_PUBLISH_ADDRESS` or 127.0.0.1 and ::1 unless an address is given, as `-p`, on a free host port without one), `expose`, `extra_hosts`, `dns`, `dns_search`, `dns_opt`, `networks` with `aliases`, `ipv4_address` and `ipv6_address`, a network's `ipam` config, `enable_ipv6`, `enable_ipv4`, `internal` and `driver_opts` as `network create` takes them, `links` and `external_links` (as `--link`), `volumes_from` (a service's first container, or `container:NAME`), a volume's `driver_opts` ([Docker's local driver options](#dockers-local-driver-options), and `shared`), `mac_address`, a network's `mac_address`, `cpuset`, `domainname`, `volumes` (bind, named, anonymous, tmpfs; `consistency: delegated` for [Delegated mounts](#delegated-mounts)), `tmpfs`, `secrets` and `configs` from files (bound read-only), `use_api_socket` (Docker's socket, reaching the store's Engine API, and the docker CLI's credentials, as Docker Compose gives them), `restart`, `deploy.restart_policy`, `deploy.replicas`, `scale`, `cap_add`, `cap_drop`, `security_opt` (as `--security-opt`, a seccomp profile's file read in the project's directory, as Docker Compose reads it; AppArmor profiles are warned of), `device_cgroup_rules`, `read_only`, `init`, `shm_size`, `sysctls`, `ulimits`, `group_add`, `mem_limit`, `cpus`, `cpu_quota` and `cpu_period`, `pids_limit`, `deploy.resources.limits`, `healthcheck`, `depends_on`, `network_mode: service:NAME` and `container:NAME` (as `--network container:`, NAME's first container's network for a service), `network_mode: host` (as `--network host`, with `ports` discarded, as Docker Compose warns), build `network: host` and `entitlements: [network.host]` (as `build --network host` and `--allow network.host`), build `cache_from` and `cache_to` (as `build` takes them, directories relative to the project's; a `cache_from` of another type is ignored, with a warning), `hostname`, `user`, `working_dir`, `tty`, `stdin_open`, `stop_signal`, `stop_grace_period`, `labels`, `logging` (`local`, `json-file` and `none`; `max-size` and `max-file`), `pull_policy`, `platform` (as `--platform`, `DOCKER_DEFAULT_PLATFORM` from the project's environment included), build `platforms` of one platform, `storage_opt: size`, `attach`, `develop.watch`, `profiles`, `extends`, `include` |
| Refused, before anything is made | `network_mode` other than `none`, `bridge`, `host`, `service:` and `container:`; `devices`, `gpus`, `ipc`, `pid` and `uts` of other containers or the host; SCTP ports; link-local addresses; network drivers other than `bridge` and IPAM drivers other than `default`; volume drivers but `local`, and `driver_opts` but the local driver's `type` (`none` with `o=bind`, or `tmpfs`), `o` and `device`, and `shared`; secrets and configs other than from files; build `cache_to` of types other than `registry`, `local` and `inline`; lifecycle hooks, `provider`, `models` and `jobs` |
| Ignored, with a warning | AppArmor profiles in `security_opt`, `userns_mode`, the `oom_*`, the CPU shares and real-time settings, `blkio_config`, `mem_reservation`, `memswap_limit`, `deploy.resources.reservations`, other log drivers and build `privileged` |

Containers run on runwhp's kernel, or `RUNWHP_KERNEL`'s, never with
`--module`, and with half this machine's memory and up to 4 vCPUs unless a
service says otherwise, as `run`'s do.

### Docker Engine API

`runwhp docker-api start` serves Docker's Engine API, so that the docker
CLI, and other clients of Docker's API, run containers through runwhp:

```powershell
.\out\runwhp.exe docker-api start
docker --context runwhp run --rm alpine:3.20 echo hello
docker context use runwhp
docker run -d --name web -p 8080:80 nginx:alpine
docker build -t mine/app:1 .
docker compose up -d   # with Docker Compose's plugin; see Docker's tools below
.\out\runwhp.exe docker-api status
.\out\runwhp.exe docker-api stop
```

**The model.** There is still no daemon that holds containers. `start`
runs a runwhp in the background, as `run -d` runs a container's, that
serves the API on a named pipe of runwhp's own, `\\.\pipe\runwhp_engine`,
or for a store other than the default one, `RUNWHP_ROOT`'s, a pipe with
the store's hash in its name. It writes a docker context for the pipe,
named `runwhp` (or with the same hash), into the docker CLI's
configuration, `%USERPROFILE%\.docker` or `DOCKER_CONFIG`, and leaves the
current context as it is; `DOCKER_HOST=npipe:////./pipe/runwhp_engine` works
as well. Only with `start --docker-engine` does it serve Docker's own
pipe, `\\.\pipe\docker_engine`, too, where tools find Docker Desktop when
given no context or `DOCKER_HOST`; it refuses to if something else serves
it. Only the user and SYSTEM can connect. The server translates each request onto what
runwhp's own commands do, on the same store: each container runs in a
runwhp of its own, as `run -d`'s does, so the API and runwhp's commands see
the same containers, images, networks and volumes, and containers outlive
the server; `stop` ends it, leaving them running, and `start` serves them
again. Its log is `docker-api\server.log` in the store; `start --debug`
adds create requests' bodies. [`runwhp daemon enable
--docker-api`](#the-daemon) has Windows start it at boot and as you log
on, and it then outlives a logoff, with its containers.

It answers API versions 1.40 to 1.56, those of Docker 29, with Docker's
types (`github.com/moby/moby/api`), headers, errors and statuses.
`/version` and `/info` give the engine's version as 29.9.0, the Docker
release whose API it serves, as clients such as Testcontainers for Java
check it; runwhp's own is a component in `/version`. The
docker CLI 29.9, Docker's static `docker.exe` for Windows, is what is
tested, end to end: `run` (attached, `-d`, `-i`, `-t`, `--rm`),
`create`, `start [-a]`, `stop`, `restart`, `kill`, `pause`, `unpause`,
`rename`, `rm`, `wait`, `ps` with Docker's filters, `inspect`, `logs [-f]`,
`attach` with detach keys, `exec [-i] [-t] [-d]`, `cp`, `diff`, `export`,
`commit`, `stats`, `top`, `port`, `events`, `pull`, `images`,
`image inspect`, `history`, `tag`, `rmi`, `save`, `load`, `import`,
`build`, `push`, `login`, `network`, `volume`, `system df`,
`system prune`, `info` and `version`. So are Docker Compose, Docker's Go
and Python SDKs, Testcontainers for Go, Java and Node, Traefik and the
Dev Containers CLI: see [Docker's tools](#dockers-tools).

**Creating a container.** A create request becomes what `run` would make
of the same flags, with `run`'s checks; what runwhp cannot do as asked is
refused before anything is made, naming the flags, and what it leaves out
without changing what the container does is warned of, as the docker CLI
prints a create's warnings:

| | |
| --- | --- |
| Taken | image, command, `--entrypoint`, `-e`, `-w`, `-u`, `--group-add`, `--cap-add`, `--cap-drop`, `--read-only`, `--shm-size`, `--sysctl`, `--ulimit`, `--hostname`, `--domainname`, `--link` and an endpoint's `Links` on a user-defined network, `--volumes-from`, `--mac-address` (`Config.MacAddress` and an endpoint's `MacAddress`), `--cpuset-cpus` and `--cpuset-mems`, `-i`, `-t`, `-l`, `--stop-signal`, `--stop-timeout`, the `--health-*` flags, `-m`, `--cpus`, `--cpu-quota` and `--cpu-period`, `--pids-limit`, `--network` (Docker's `bridge` and `default` are runwhp's default network, and `host` the [host network](#host-network)) with `--network-alias`, `--ip` and `--ip6`, `-p`, TCP and UDP (on the server's `RUNWHP_PUBLISH_ADDRESS`, or 127.0.0.1 and ::1, unless an address is given; without a host port, or with `0`, on a free one), `-P` and `--expose`, `--add-host`, `--dns`, `--dns-search` and `--dns-option`, `-v`, `--mount` (Docker's socket and named pipes as [host pipes](#host-pipes)), `--tmpfs`, anonymous volumes, `volume create -o` with [Docker's local driver options](#dockers-local-driver-options), `--restart`, `--rm`, `--privileged`, `--security-opt no-new-privileges` and `systempaths=unconfined`, `seccomp=` with a profile's JSON (as the docker CLI sends a file's), `builtin` or `unconfined`, `label=...` (SELinux's, which change nothing), and `apparmor=unconfined` (the container has no AppArmor), `--device-cgroup-rule`, `exec --privileged`, `update` of the restart policy, CPUs, CPU set, pids limit and memory, `--log-driver json-file` (Docker's default, and the API's: runwhp's own log under Docker's name), `local` or `none` with `--log-opt`, `--storage-opt size` |
| Refused | `--device`, `--gpus`, `--pid`, `--ipc`, `--uts` and `--userns` of the host, `--link` on runwhp's default network, volume drivers but `local`, and its types but `none` (with `o=bind`) and `tmpfs`, `--security-opt` with an AppArmor profile, or a seccomp profile with `SCMP_ACT_NOTIFY`, `--runtime` other than runwhp, SCTP ports, `--link-local-ip`, relative bind paths |
| Warned of | `--oom-score-adj`, `--memory-swap`, `--cpu-shares`, `--blkio-weight`, `--cgroupns` |

A missing image is a 404, as Docker's daemon answers it, and the docker CLI
pulls it and asks again, so `docker run` pulls as it does against Docker. A
bare `-e KEY` is the client's to resolve, and one it did not is dropped.
An `--add-host` for `host.testcontainers.internal`, which Testcontainers'
`exposeHostPorts` points at its sshd container, reaches the host's
loopback instead, as `host-gateway` does: on runwhp's default network, the
sshd container's address is every container's own.
Containers boot runwhp's kernel, or the server's `RUNWHP_KERNEL`, never
with `--module`. A created container's VM is already booted, as runwhp's
`create` boots one, where Docker's created containers take nothing; if a
running container has the volume, port or address it needs, it boots as it
is started. `rm -v` removes anonymous volumes, and `volume prune` those
unused, as with Docker.

**Streams.** Attaches and execs take the connection over, as Docker's do,
and carry the container's output in Docker's multiplexed framing, which is
the log's, unless it has a terminal; the pipe is in message mode, as
Docker's is, so that a client's half-close ends the container's input. With
a terminal, the detach keys, Ctrl+P Ctrl+Q unless the client says, detach,
as Docker's daemon does. Execs live in the server: one made, started and
inspected by the API ends with the server, as do attaches and log follows;
the containers do not, nor do execs started with `-d`, whose inspect says
when and how they ended while the server runs. An archive put into a
container may be compressed, as Docker's daemon takes it. Stats come from the container's runwhp each second,
with `system_cpu_usage` worked out so that the CPU percentage the docker
CLI shows is runwhp's own.

**Events.** The server reports what its requests did, and watches the
store's containers, every second, or every 250 ms while a client follows
`/events`, so that what runwhp's own commands, compose, and restart policies
do shows too: created, started, died, paused, unpaused, renamed, health
changed and destroyed. A stop through the API adds a kill with the stop
signal and a stop, and a restart a restart, as Docker's daemon gives them.
It keeps the last 1024 events for `--since`.

**What boots a guest.** A process runs one guest at a time, and the server
none: a build, a save, a push, and the files of a stopped container, for
`cp`, `diff`, `export` and `commit`, run in a `runwhp __api-job` of its own,
which ends with the server. A running container's files are reached through
its runwhp, in the server.

**Images.** Pulls report Docker's progress, from the layers runwhp fetches
and converts: `Pulling fs layer`, `Downloading`, `Pull complete`, or
`Already exists`. A client's credentials, its `X-Registry-Auth`, go with its
pull or push; `docker login` checks them against the registry, then stores
them in Docker's `config.json`, where runwhp's own pulls and pushes find
them too. Without buildx, `docker build` uses the classic builder's
endpoint: the docker CLI sends the context, which a job extracts and
builds as `runwhp build` does, and gets the same image ID, or sends a git
or URL context as `remote`, which runwhp fetches; with buildx, it
builds with BuildKit. `GET /distribution/NAME/json`, the SDKs'
distribution inspect, looks an image up in its registry without pulling it.

**BuildKit.** With the buildx plugin installed, as Docker Desktop installs
it, `docker build`, `docker buildx build`, `docker compose build`, which
runs `buildx bake`, and Dev Containers build with BuildKit, through
buildx's docker driver, as against Docker. The API serves `/grpc` and
`/session` as Docker's daemon does for it, and carries each connection to
BuildKit v0.35.0's daemon in the builder, a privileged container of the
server's, `runwhp_buildkit`:

- **The builder** is made from `moby/buildkit:v0.35.0`, pinned by digest,
  for its runc, git and emulators, and runs runwhp's own build of BuildKit's
  daemon, `runwhp-buildkitd`, from beside runwhp.exe. The server makes and
  starts it at the first build, pulling its image the first time, and
  stops it as it stops; it boots again at the next build, on
  the same cache. It is the server's, as Docker's BuildKit is no container:
  `docker ps`, `runwhp list`, events and prunes leave it out, though `logs`,
  `inspect` and `exec` take its name.
- **The cache** is BuildKit's own, on the volume `runwhp_buildkit`, sparse,
  with BuildKit's default limits for the room free on the store's disk as
  the builder starts, at most half of it and 100 GB. It is not `runwhp
  build`'s: `docker buildx du` and `docker buildx prune`, or `docker
  builder prune` with buildx, are BuildKit's; `system df`, and `builder
  prune` without buildx, the classic builder's.
- **Images built** go to runwhp's store, as with Docker: the default output
  and `--load` load the image, its layers uncompressed, through the API, and
  `--iidfile` and `--metadata-file` give its ID in the store, its config's
  digest. `--push`, `--output type=local|tar|oci|docker`, the registry
  cache, secrets, `RUN --mount=type=cache` and `type=bind,from=`,
  `--network=none` and builds at once are tested, and work as BuildKit's
  do; ssh mounts and `# syntax=` frontends are untried. The builder lists
  the platforms its BuildKit emulates, and runs their steps through its
  own emulators; of a build of several platforms, pushed as an index of
  all, the store keeps the host's image, else the first, and the
  progress says which. A `--load` of several is buildx's to refuse.
- **FROM** finds an image in runwhp's store first, built, loaded or
  pulled, if it is of the platform being built, as Docker's BuildKit finds
  Docker's, unless `--pull`, and fetches
  it into BuildKit's content store, through `save`, the first time a build
  uses it; a FROM missing from the store is pulled from its registry by
  BuildKit.
- **RUN** has the builder's network, runwhp's own, with
  `host.docker.internal` reaching the host, and `--add-host
  NAME:host-gateway` the host's loopback.

buildx's docker-container driver works too, its builder a privileged
`moby/buildkit` container of its own, as does Docker in Docker, `docker:dind`
with `--privileged`.

#### Docker's tools

These run through the API as they do against Docker, each tested end to
end. Each finds the API through `DOCKER_HOST`, the docker CLI's current
context, or, with `docker-api start --docker-engine`, Docker's own pipe:

| Tool | Tested | What to know |
| --- | --- | --- |
| buildx | 0.39.0 | Put `docker-buildx.exe` in `%USERPROFILE%\.docker\cli-plugins`, or in `DOCKER_CONFIG`'s. Its default builder is the API's, with the docker driver; see **BuildKit** above |
| Docker Compose, the plugin | 5.7.1 | Put `docker-compose.exe` in `%USERPROFILE%\.docker\cli-plugins` as `docker-compose.exe`, or in `DOCKER_CONFIG`'s. With buildx it builds through `buildx bake`, with BuildKit; without, with the classic builder, saying so. `ports: ["80"]` gets a free host port. `use_api_socket` reaches the API, with the docker CLI's credentials. A project it makes shows in `runwhp compose ps`, and the reverse |
| testcontainers-go | 0.45.0 | Its reaper, Ryuk 0.14.0, runs as with Docker: it binds the pipe testcontainers-go reached the API on as Docker's socket, which reaches the API from its container as a [host pipe](#host-pipes), and removes the containers, networks, volumes and images a session left once it ends. It reads `DOCKER_HOST`, or `tc.host` in `~/.testcontainers.properties`, or finds `docker_engine` with `--docker-engine`, not docker contexts. Its modules, wait strategies, files and networks work |
| Testcontainers for Java | 2.0.5, with JDK 21 and Maven 3.9 | docker-java reaches the API through `DOCKER_HOST`, such as `npipe:////./pipe/runwhp_engine`, or `docker.host` in `~/.testcontainers.properties`, or finds `docker_engine` with `--docker-engine`; not docker contexts. Found on `docker_engine`, it records `docker.client.strategy` in `~/.testcontainers.properties`, as it does with Docker Desktop; through `DOCKER_HOST` it writes nothing. Ryuk runs as with testcontainers-go, and the start-up checks pass. `exposeHostPorts` works, its containers reaching the host's port directly. The PostgreSQL, MySQL and Kafka modules, waits, copies, binds, tmpfs, networks with aliases, images from a Dockerfile and log consumers work |
| Testcontainers for Node | 12.2.3, with Node 26 | It finds the API on Docker's own pipe alone: start it with `--docker-engine`. Its URL parser drops the `.` of `npipe:////./pipe/NAME`, so a `DOCKER_HOST` naming runwhp's pipe fails, and `tc.host` takes TCP alone. Ryuk, `exposeHostPorts`, network aliases, and the PostgreSQL, MySQL, Kafka (Confluent's image) and Redis modules work |
| Traefik's Docker provider | Traefik 3.8.2 | Bind Docker's socket into its container, `-v /var/run/docker.sock:/var/run/docker.sock`, or `//var/run/...` in Git Bash. It routes to labelled containers as they start, stop and turn healthy, through the docker CLI, Docker Compose or runwhp's compose, whose containers' socket is the store's own API, which must be serving (`runwhp docker-api start`). On several networks, set `providers.docker.network`. As with Docker, Traefik lists the containers before it follows events, and misses one that starts in between, until another event comes: with compose, `depends_on` has Traefik start after them |
| Docker's Go SDK, `github.com/moby/moby/client` | v0.6.2 | `client.FromEnv` reads `DOCKER_HOST`, not contexts |
| docker-py | 7.2.0, with pywin32 | `docker.from_env()` reads `DOCKER_HOST`, or since 7.2 the current context. `containers.run` gives a run's output, as the API reports runwhp's log as `json-file` |
| Dev Containers | the CLI 0.90.0, which VS Code's extension bundles | From an image, a Dockerfile with features, built with BuildKit when buildx is installed and with the classic builder otherwise, or a compose file. The `docker-outside-of-docker` feature works: the dev container's docker drives runwhp's API, its user's through the feature's proxy. In VS Code, point the extension at runwhp with `docker.context`, or start the API with `--docker-engine`. Dev containers mounting one volume share it, as Docker's do. The workspace's files belong to the `remoteUser`, as on a Linux host, unless Windows or a container gave them another owner; see [Host files](#host-files) |

Testcontainers for .NET and Python, and Docker's other SDKs, are untried.

#### Kubernetes

Kubernetes runs in containers on runwhp as it does on Docker, each node a
privileged container, through the API:

| Tool | Tested | What to know |
| --- | --- | --- |
| kind | 0.33.0, with its default node image, `kindest/node:v1.37.0`, and kubectl 1.37.4 | `kind.exe` drives the docker CLI, which must be on `PATH` and reach runwhp's API, through `DOCKER_HOST` or its context. A cluster of one node or of several is made, its nodes turn Ready, and CoreDNS answers Service names and outside ones. `kind load docker-image` puts an image of runwhp's store into the nodes, for pods with `imagePullPolicy: Never`; `extraPortMappings` reach a NodePort from the host, and `kubectl port-forward` works; pods reach each other and a ClusterIP Service across nodes, and kindnet enforces NetworkPolicies. `kind delete cluster` leaves no container or volume, but the `kind` network, as on Docker |
| Testcontainers' k3s module | Java's `K3sContainer`, of Testcontainers 2.0.5, with fabric8's client 7.9.1; Go's `modules/k3s`, of testcontainers-go 0.45.0; `rancher/k3s:v1.37.4-k3s1` | The server starts, its node turns Ready, and a client from the kubeconfig it gives reads and writes the API. Go's `LoadImages` puts an image of runwhp's store into the node, and a pod runs it. k3s pulls its packaged components and the pause image from Docker Hub as it starts: the tests turn them off with `--disable=traefik,coredns,metrics-server,local-storage --disable-helm-controller`, and load the pause image, so as not to run into its pull limit |

A single-node kind cluster is made in about 15 s and Ready in about 30,
as on WSL's Docker on this machine (15 and 31 s), and deleted in 0.7 s
rather than 1.3; two nodes take about 20 s and 32 s. Each node's guest
boots on 256 MiB and grows, kubelet finding the node's memory, `-m` or
half the machine's, in `/proc/meminfo`, and the nodes read
`kindest/node`'s layers from the host's page cache, one copy for all of
them (see [Memory](#memory)). Two minutes after it is Ready, an idle
single-node cluster holds 1110 MiB of the host's commit, against 2672
when nodes booted with all their memory, and one of three nodes
1835 MiB, against 4419, and the clusters come up 1 to 6 % later than
those did. The e2e tests ask for 5 GiB free for two nodes.

kube-proxy, kindnet, flannel and k3s's network policies need netfilter
matches and targets, conntrack labels, ipsets and VXLAN, which runwhp's
kernel has built in since 6.18.64-5. A kernel that has them as modules,
such as WSL's, cannot load them, since the guest has no module files.
k3d, minikube and LoadBalancer services, as cloud-provider-kind gives them,
are untried.

### nerdctl and containerd

runwhp is also a containerd runtime: stock nerdctl, through a containerd of
the user's own, runs Linux containers on it, unelevated. `runwhp
containerd` starts that containerd, already set up, and prints what
nerdctl needs:

```powershell
runwhp containerd
# in another terminal, with the nerdctl.toml lines it printed:
nerdctl run --rm --runtime io.containerd.runwhp.v1 --platform linux/amd64 --network none alpine echo hello
```

containerd 2.4 and nerdctl 2.4 must be installed, `containerd.exe` on
PATH or given with `--containerd`. runwhp works with neither unless asked.

- **What runs.** containerd runs runwhp's shim,
  `containerd-shim-runwhp-v1.exe`, which is among the files of a release and
  of a build, for each task of the runtime `io.containerd.runwhp.v1`. The
  shim is the task's VMM: it boots the container's VM, as runwhp does,
  in its own process, which outlives containerd, and serves containerd the
  task API. `nerdctl run`, `create`, `start`, `stop`, `kill`, `rm`, `ps`,
  `logs`, `exec`, `wait`, `pause`, `unpause` and `inspect` work as with any
  runtime, with input (`-i`) and, run detached, a terminal (`-t`), whose
  size the shim passes on. Containers survive `runwhp containerd` ending,
  and containerd finds them again when it starts.
- **Images and snapshots.** nerdctl pulls images into containerd's own
  store. Each layer is converted to an ext4 image, `layer.vhd`, by
  containerd's LCOW differ, which uses the same converter as runwhp, and
  kept by runwhp's snapshotter, containerd's LCOW snapshotter served by the
  shim beside containerd. It differs in two ways: a view of an image has no
  mounts, since nerdctl mounts one on the host for every container, which
  Windows cannot do with Linux layers; and a container's snapshot holds
  runwhp's writable layer, `rw.ext4`, which outlives the task, so
  `nerdctl start` keeps what a stopped container wrote. These layers are
  not runwhp's: `runwhp images` does not list them, and `runwhp pull` does
  not share them.
- **The spec.** nerdctl on Windows writes a Linux image's spec with
  memory and CPUs in its Windows section, destinations as Windows paths and
  no hostname but in an annotation; the shim reads it that way, and reads a
  Linux spec, as ctr writes one, too. `--memory` is the container's
  memory, which its guest grows to and its `/proc/meminfo` shows, and its
  layers are read from the host's page cache, as runwhp's own containers'
  are (see [Memory](#memory)); `--cpus` counts vCPUs, rounded up, with no
  quota; without them, runwhp's defaults apply. nerdctl on Windows sends
  none of its Linux options: `--privileged`, `--cap-*`, `--security-opt`,
  `--ulimit`, `--sysctl`, `--pids-limit` and `--device-cgroup-rule` reach
  no runtime, so a container has Docker's defaults, the seccomp profile
  and the device cgroup among them; `--read-only` does reach the shim, and
  holds.
  `--annotation io.runwhp.privileged=true` runs a container unconfined, as
  `--privileged` would. A Linux spec, as
  ctr writes one, is followed as runc would follow it: its capabilities,
  seccomp profile (or none), device rules, no_new_privs, rlimits, kernel
  parameters, masked and read-only paths, pids limit, and CPU quota as a
  fraction. `-u` takes a name, or a uid with a group:
  containerd resolves a uid alone through a host mount of the image, which
  fails.
- **The network.** nerdctl's own networks need HNS, which needs an
  administrator, so runs say `--network none`, and every container gets
  runwhp's network anyway, with nerdctl's `-p` ports published on the host
  as `runwhp run -p` publishes them, TCP and UDP, on `0.0.0.0` and `::`
  unless an address is given, `RUNWHP_PUBLISH_ADDRESS` or not. `--annotation io.runwhp.network=none` leaves a container
  with loopback alone, and `io.runwhp.network=host` puts it on the
  [host network](#host-network), with no `-p`: nerdctl refuses its own
  `--network host` on Windows. `--add-host NAME:host-gateway` reaches the host's
  loopback with `host_gateway_ip = '10.0.2.2'` in nerdctl.toml.
- **Mounts.** nerdctl on Windows takes `-v` destinations as Windows paths:
  `-v C:\src:C:\data` mounts `C:\src` at `/data`, the drive letter
  dropped. Bind mounts, named volumes and an image's VOLUMEs are host
  directories, shared as bind mounts are, their owner
  `--annotation io.runwhp.bind-owner=USER`'s; a volume is filled from the
  image while it is empty, as Docker fills one. `--mount` and `--tmpfs`
  are not on nerdctl for Windows.
- **Output.** A foreground run's output goes to nerdctl's pipes; `run -d`'s
  to nerdctl's logging binary, which keeps the log `nerdctl logs` reads,
  started by the shim as containerd's logging protocol has it. nerdctl
  keeps no log of a foreground run on Windows.

`runwhp containerd` keeps everything in one directory,
`%LOCALAPPDATA%\runwhp\containerd` unless `--dir` says, on NTFS:
containerd's root and state, which it makes itself first, since
containerd run unelevated makes them for Administrators and SYSTEM alone
and locks itself out; the snapshots; the shims' containers, in a runwhp
store of their own that runwhp's prunes leave alone; the generated
`config.toml`; and `containerd.log`. The configuration disables CRI and the
CimFS snapshotters, which cannot start unelevated, and points containerd at
runwhp's snapshotter. containerd and the snapshotter run in a job that ends
with `runwhp containerd`; the shims leave it.

| Command | |
| --- | --- |
| `containerd [--address PIPE] [--dir DIR] [--containerd EXE] [--debug]` | Run a containerd of your own for nerdctl until Ctrl+C, at `\\.\pipe\containerd-runwhp` unless `--address` names another pipe; `--debug` also prints its log |

### Kernel

runwhp boots unmodified upstream Linux, currently 6.18.64 (a longterm
release), built for it with everything built in and no modules. The
configuration, [`kernel/runwhp.config`](kernel/runwhp.config), applies over
`allnoconfig`, so anything it does not name stays off, and has five groups:

| Group | What |
| --- | --- |
| Booting on runwhp's VMM | Hyper-V clock and APIC enlightenments without VMBus, ACPI, PCI with MSI-X and its configuration space in memory, virtio over PCI (and over mmio, for runwhps of before iteration 31), the COM1 console, an uncompressed initramfs |
| runwhp-init | ext4, overlayfs, tmpfs with xattrs, devtmpfs, virtio block, console and network devices, IPv4, IPv6 and Unix sockets |
| Containers | Namespaces, cgroup v2 controllers, seccomp, BPF, IPv6, 32-bit binaries, `binfmt_misc`, FUSE, TUN, veth, bridges, nftables and iptables (both over nftables and legacy) |
| Kubernetes in containers | What kube-proxy, kindnet, flannel and k3s use, since 6.18.64-5: the iptables matches and targets they add rules with (comment, statistic, multiport, physdev, limit, pkttype, connmark, connlabel, nfacct, REDIRECT, REJECT, NFLOG, NFQUEUE, the raw table), conntrack's netlink and labels, nftables' reject, numgen, fib, queue and limit, ipsets of the hash types and their match, and VXLAN |
| Later work | Host file sharing: virtio-fs, which bind mounts now use, and 9p, which nothing uses yet; vsock, which `runwhp exec` uses; the virtio balloon with free page reporting, which gives back the memory a guest frees; virtio-mem, memory hot-plug and compaction, for guests that boot small and grow; since 6.18.64-6, virtio-pmem, NVDIMM regions with page structures and ext4's DAX, through which a guest reads image layers from the host's page cache |

CPU vulnerability mitigations stay at upstream's defaults. The kernel is
LZ4-compressed, which decompresses fastest. To boot sooner it has no virtual
terminal or VGA console, as COM1 is the console, and it initialises most of
memory's page structures after boot. Turning the terminal off takes
`CONFIG_EXPERT`, which lets `allnoconfig` turn off options upstream keeps
on, so `runwhp.config` names those too.

**Where it comes from.** CI publishes each build to
`ghcr.io/quasidock/runwhp-kernel` as an OCI artifact, tagged with the
upstream version and a build revision (`6.18.64-2`).
[`internal/kernel/pin.go`](internal/kernel/pin.go) names the build this
runwhp boots by its manifest digest, which stands in for a signature: runwhp
fetches only that digest and checks every byte against it. The first `run`
or `pull` downloads the bzImage, anonymously, into
`kernels\sha256\<digest>\bzImage` in the store, and it is never fetched
again. `--pull never` does not fetch it at all.

**Another kernel.** `--kernel PATH`, or the `RUNWHP_KERNEL` environment
variable, boots any other bzImage. The WSL kernel builds `virtio_blk` as a
module, which runwhp then has to load from its initramfs; copy it out of a WSL
distro and pass it with the development flag `--module`:

```powershell
wsl -e sh -c 'cp /lib/modules/$(uname -r)/kernel/drivers/block/virtio_blk.ko /mnt/c/temp/'
.\out\runwhp.exe run --kernel 'C:\Program Files\WSL\tools\kernel' --module C:\temp\virtio_blk.ko alpine:3.20 uname -r
```

`runwhp exec` needs vsock too, which the WSL kernel also builds as
modules: pass `vmw_vsock_virtio_transport_common.ko` and
`vmw_vsock_virtio_transport.ko`, from its `kernel/net/vmw_vsock`, the same
way.

**Building it.** [`kernel/Dockerfile`](kernel/Dockerfile) builds the kernel
from kernel.org's tarball, checked against the checksum in kernel.org's
signed `sha256sums.asc`, in a Debian image pinned by digest whose packages
come from a fixed `snapshot.debian.org` date, with the build's timestamp,
user and host fixed. The same inputs should give the same bzImage. Locally
it needs Docker inside WSL:

```powershell
.\kernel\build.ps1                  # out\kernel\bzImage, in a few minutes
$env:RUNWHP_KERNEL = "$PWD\out\kernel\bzImage"   # boot it instead of the pinned one
```

[`kernel/full.config`](kernel/full.config) records the configuration
`runwhp.config` resolves to, and the build fails if they disagree, so every
consequence of a change, or of a new upstream release, shows in review.
`.\kernel\build.ps1 -Target config` regenerates it. The build also fails if a
setting in `runwhp.config` does not survive, which is how Kconfig reports a
missing dependency or a renamed option: it does not.

**Publishing it.** [`.github/workflows/kernel.yml`](.github/workflows/kernel.yml)
builds the kernel for every pull request that touches it, and publishes it
from `main`. A tag never moves: if it already names a different build, the
job fails, and `KERNEL_REVISION` in the Dockerfile has to go up. Rerunning it
on an unchanged build publishes nothing. To move runwhp to a new build, copy
the tag and digest from the job's summary into `pin.go`. A new package on
ghcr.io starts private, and runwhp pulls anonymously, so the package has to
be made public once in its settings; the job checks for that.

**Source.** Besides the bzImage, the artifact carries the kernel's
`.config`, a tar of `kernel/`, and kernel.org's tarball, so the source of
the binary is published with it, as GPLv2 asks. runwhp downloads only the
bzImage.

#### FreeBSD's kernel

A FreeBSD container's guest boots the GENERIC kernel of FreeBSD 15.2 as its
release has it, byte for byte, tuned by the settings it is started with
alone. runwhp uses two of its modules too, fusefs and nullfs, for the host's
folders, and the release's `/rescue` program, to make and check file
systems. All come from `ghcr.io/quasidock/runwhp-freebsd`, pinned by digest
in [`internal/kernel/pin.go`](internal/kernel/pin.go) as runwhp's own kernel
is, 52 MB unpacked, which the first FreeBSD container, or `pull` of a FreeBSD
image, fetches: FreeBSD's own server drops a release as it goes out of
support.

[`freebsd/release`](freebsd/release) names the release and the checksums of
its files, [`freebsd/fetch.sh`](freebsd/fetch.sh) downloads, checks and
unpacks them, and
[`.github/workflows/freebsd.yml`](.github/workflows/freebsd.yml) publishes
them from `main`, with the release's source and its COPYRIGHT. The digest is
the same wherever it is built. `RUNWHP_FREEBSD` names a folder with the files,
as `fetch.sh` leaves it, to use instead:

```sh
sh freebsd/fetch.sh out/freebsd-release
RUNWHP_FREEBSD='E:\runwhp\out\freebsd-release' out/runwhp.exe run --platform freebsd/amd64 ...
```

### How a run works

1. The image's layers are pulled and each one is converted to an ext4 image
   with `tar2ext4`, with OCI whiteouts turned into overlayfs whiteouts. Layers
   are cached by diffID and verified against it; empty layers are skipped.
   From before it resolves the image until its container is recorded,
   runwhp holds the store's lock shared, so that no prune removes the
   layers it is about to use.
2. runwhp records the container in the store, takes its lock and serves
   its pipe; for `create`, `run -d` and `start`, a runwhp of its own does
   this and what follows, detached from the caller. From its start, on
   goroutines of its own, runwhp makes the guest ready beside that work: it
   loads its kernel from the store, fetching it first if this is the first
   run, creates the hypervisor's partition, reserves guest RAM, creates the
   vCPUs, places the kernel and archives `runwhp-init` and any modules. Once
   the container is recorded, its JSON spec is archived after them, as a
   second archive, which the kernel unpacks after the first. No vCPU runs
   before the container is recorded and locked. runwhp's own kernel boots
   without its decompressor: the first boot unpacks the bzImage's LZ4
   payload, once, into `kernels\sha256\<digest>\vmlinux` beside it, and
   each boot reads that ELF's segments into guest RAM and starts it at its
   64-bit entry; any other kernel boots as a bzImage.
   Meanwhile it opens the writable layer: the container's `rw.ext4`, made
   the first time with a journal, or with `--rm` a scratch disk made for
   the run. Either is a sparse file holding an ext4 file system runwhp
   formats itself, writing a few hundred KiB of it.
3. The guest gets the vCPUs `--cpus` asks for, each run by a thread of its
   own. runwhp starts only the first. The others wait until the guest's
   kernel starts them with INIT and SIPI, which the hypervisor's local APIC
   emulation delivers, as it does every interrupt between processors.
   runwhp describes the vCPUs to the guest, in ACPI's MADT and in CPUID, as
   single-threaded cores of one package that share their last-level cache.
   Guest RAM is reserved, in one span of runwhp's address
   space with the device hole left out, but nothing of it is committed:
   each 2 MiB of it is committed, mapped into the guest and populated the
   first time runwhp's loader, a device or the guest touches it, the last
   as an exit for an unmapped address, after which the instruction runs
   again. A boot profile in the store, `boot\prefault-<hash>` for each
   kernel, initramfs size, memory and vCPU count, names the chunks boots
   touch before their process starts, and a goroutine maps those ahead of
   the guest, so that a boot takes few such exits. A chunk joins it once
   two boots in a row have touched it, and leaves it when a boot leaves it
   unwritten, as its zeros show. Each access to a device's registers is an exit to runwhp, on the
   vCPU's thread; the guest's kernel makes them with plain movs, which
   runwhp decodes itself, from the instruction bytes the exit carries.
   Anything else goes to `WinHvEmulation.dll`, several times slower.
   The devices are functions of PCI bus 0, which ACPI declares: slot 0 is a
   host bridge, and runwhp gives each device one block of registers, which
   the guest cannot move. The guest has the bus's configuration space mapped
   read-only, so only its writes to it exit. A device interrupts by MSI-X,
   the vCPU the guest's kernel chose for the vector, and the guest neither
   reads nor acknowledges a status: a small request costs one exit.
4. The guest gets one multiport virtio console, with ports named `stdout`,
   `stderr`, `stdin` and `control`; a virtio socket device; a virtio
   memory balloon; a virtio network device, unless `--network none`; a
   virtio-fs device, with bind mounts, and a second for delegated ones; one
   read-only virtio-blk disk for the image's layers, serial `layers`, whose
   bytes runwhp makes up as they are read: a GPT disk whose partition i+1
   is layer i's ext4 file, on a 1 MiB boundary, with zeros between, or with
   `RUNWHP_LAYER_DISK=0` one disk per layer, or on runwhp's own kernel,
   for layers of 2 GiB or less, a virtio-pmem device instead: the same
   disk as read-only memory past the hot-plug region, each layer file's
   view mapped where its partition starts and the table and gaps from a
   buffer of runwhp's, 2 MiB at a time as the guest first touches it, all
   of which init mounts with DAX (see [Memory](#memory)); the writable
   layer; and one disk per named volume. Every device offers
   notification suppression
   (`VIRTIO_RING_F_EVENT_IDX`): the guest asks for interrupts only once it
   has taken what it had, and runwhp for notifications only once it has run
   out of buffers, so a guest refills its receive queues without an exit.
   The layers, the writable layer, volumes and bind mounts have a queue for
   each vCPU, up to 16, each with a vector that interrupts that vCPU: the
   answer comes to the vCPU that asked, which needs no waking. The other
   devices have one.
   Each disk's
   serial number names it, so init does not depend on probe order. The vCPU
   that submits disk requests serves the first itself, without holding the
   device, and goroutines serve any others, up to 16 at a time per disk,
   all through overlapped I/O; requests complete in whatever order they
   finish.
   Each port's output is written to the host by a goroutine of its own, and
   input is delivered to the guest from another, so no vCPU ever waits on
   the host's console or pipes.
5. The network device's far end is a user-mode TCP/IP stack inside runwhp,
   gVisor's netstack. Frames the guest sends are copied out on the thread
   of the vCPU that sent them and processed on other goroutines; frames for
   the guest go into receive buffers it has posted, or wait in a bounded
   backlog. The link's MTU is 65520, so bulk data crosses in few, large
   frames, and neither side computes TCP and UDP checksums: the guest sends
   frames with them left partial, and frames for it come marked valid,
   since every frame ends in the stack. The stack takes packets for any
   address, and for each new TCP connection or UDP flow it opens a host
   socket to the same destination and copies between the two; an echo
   request beyond it goes out through Windows's ICMP helper, and its reply
   is written to the guest from where it came. Published ports are host
   listeners, TCP, or sockets, UDP, whose connections and flows the stack
   opens towards the guest.
6. The virtio-fs device's far end is a FUSE server inside runwhp, which
   serves every mount at once: its root, which only init sees, holds them as
   entries `0`, `1`, and so on. The vCPU that submits requests serves the
   first itself, as for disks, and goroutines any others, up to 16 at a
   time, through Windows' native API; requests complete in whatever order
   they finish. A request about a file Windows may have to fetch first, such
   as a OneDrive placeholder, always goes to a goroutine. A read or write
   carries up to 512 KiB. Delegated mounts have a FUSE server of their own,
   whose connection takes the kernel's writeback cache.
7. `runwhp-init` mounts the layers' partitions, 16 at a time, with RCU's
   grace periods expedited until the container's cgroup is made, under an
   overlay whose upper layer is on
   the writable layer, adds `/proc`, `/sys`, a minimal `/dev` and a
   hostname, configures `eth0` when there is a network, resolves the
   container's user, mounts the virtio-fs device, tells it who owns host
   files without an owner, mounts each volume's file system, and fills new
   volumes from the image. Then, parents first, it binds each share, each
   volume's `_data` and each anonymous volume onto its target, mounts each
   tmpfs, and binds its own `/etc/hostname`, `/etc/hosts` and, with a
   network, `/etc/resolv.conf` over the image's, having started, on a
   user-defined network, the embedded DNS server at 127.0.0.11. It moves the overlay over
   the initramfs as the root, as `switch_root` does, which leaves the
   virtio-fs root and the volumes' file systems out of the container's
   reach. For `create` it then says it is ready and waits to be started.
   It clones the process into PID and mount namespaces of its own, where
   the process mounts that PID namespace's `/proc`, with Docker's masks
   over it, and runs it in the root, and starts serving `runwhp exec`, whose
   processes join both namespaces. The process's stdin, stdout and stderr are
   pipes, or with `-t` a pseudo-terminal from the container's own devpts,
   and init relays them to and from the ports. A port can be open only once
   at a time, so handing the process the ports themselves would break
   `/dev/stdout` and similar paths.
8. The `control` port carries JSON lines both ways: signals, terminal sizes,
   requests for statistics, the order to start and the host's time from
   the host; from init, when the container is ready, when the process has
   started, the statistics asked for, and how the process ended. The
   kernel boots with the CMOS stub's whole seconds, so runwhp sends its
   time as init opens the control port, every minute after that
   (`RUNWHP_CLOCK_SYNC=SECONDS` changes it, and 0 turns it off), and as
   Windows resumes from sleep; it reads the clock as the message leaves,
   which then takes about 0.3 ms to arrive. Init steps the guest's clock
   by more than 20 ms off, slews it within that, and leaves it within
   1 ms, and starts the container's process only once the first time has
   come, waiting up to 500 ms for it. A container's `reboot`, from a PID
   namespace below init's, ends that namespace's PID 1 and never reaches
   init, which takes and drops any signal sent to it, so only init resets
   the machine; the ACPI tables also offer a power-off, which stops the VM
   as a reset does. While the process
   runs, init gives page cache back once the guest is idle, and the
   balloon hands the guest's free page reports to runwhp, which gives
   those chunks back to Windows. When the process
   exits, init kills whatever is left, `runwhp exec`'s processes included,
   tells the host so, waits for the last output to reach the ports for as
   long as it moves, freezes each volume's file system, and a kept writable
   layer's, which writes it back and empties its journal, and writes back
   the bind mounts' file systems, but not a scratch disk's, which is about
   to be thrown away. Then it reports how the process ended, as final: the
   host stops the machine as it reads that, rather than waiting for the
   guest's kernel to reset it. runwhp deletes the partition and frees guest
   RAM on goroutines, beside closing the writable layer and removing a
   `--rm` container, and waits for that before it exits or boots the
   container again. A removed `--rm` container's directory goes to the
   store's `tmp`, which the next runwhp to sweep the store empties as it
   works.
9. `runwhp exec` asks the container's runwhp, on its pipe, to connect it
   to init's exec server, on vsock port 1024; runwhp dials it over the
   virtio socket device and passes bytes both ways without reading them.
   One connection carries the request, signals, terminal sizes and how the
   command ended, and one more each stream: stdin, stdout and stderr, or
   stdout alone with a terminal. Each connection has its own flow control,
   so a slow reader holds up only its own stream. Init runs the command
   with the container's environment, working directory and user unless
   told otherwise; a reaper of its own hands every exit status to whoever
   started the process.
10. While the container runs, its runwhp watches the bind mounts' host
    directories, and hears from shared volumes' servers of what other
    containers change, and sends the changes to init on vsock port 1030.
    Init, which claimed the replayer's role on each of those file systems
    before the container's process started, replays those something
    watches; see [Watching files](#watching-files). What the servers
    recall of what the container caches of them comes on port 1031, to
    init's breakers, which claimed their role then too; see [Shared
    volumes](#shared-volumes).

`RUNWHP_TRACE=boot` prints where a foreground run's time went, on stderr:
when each step of the store's work, the guest's preparation, the boot,
init's own steps, the run and the teardown began and how long it took, on
one clock from the process's start, and then the VM's exits, as `--debug`
prints them but without the kernel console's log, which would slow the boot
it times. With it, or with `--debug`, `RUNWHP_KERNEL_ARGS` adds to the
kernel's command line, such as `initcall_debug`.

`RUNWHP_TRACE=net` writes a container's network counters, once a second
while they change and once more at the end, to `PID-net.log` in
`RUNWHP_TRACE_DIR`, or `%TMP%\runwhp-trace`: for each interface, the
device's frames, notifications, interrupts and time each way and its
backlog's most bytes; the stack's frames, queue and drops; and on a
user-defined network, the links' records, flushes and drops and the
router's counts. `RUNWHP_TRACE=net:pprof` also profiles the process's CPU
while the network is open, into `PID-net.pprof`. `RUNWHP_TRACE=fs` times
what a container's bind mounts are asked and the Windows calls they make,
and writes, as they close, how many of each there were and their mean,
median, 90th and 99th percentiles, with how many changes the folder
watcher saw and how many of those were the container's own, and how many
lookups and directory attributes were answered without Windows, to
`PID-fs.log` in the same folder. `RUNWHP_TRACE=build` prints, as a build
ends, a row for each step on stderr: how long its cache lookup and store,
a `COPY --from`'s preparation, the step guest's writable layer, boot,
fill, process and close, and the import of its layer took, and the
totals; the boot trace of each step guest follows with `boot`.
`RUNWHP_TRACE` takes a comma-separated list, such as `boot,net`.

The runwhp of a container in the background looks at its guest every 5 s,
and writes a record to the container's `runwhp.log`, at most three times,
when something stalls: a vCPU in one exit for 5 s, a disk or a bind mount
that has requests out and has answered none for 10 s, or a look that comes
2 s late as the host gave runwhp no processor. The record says which it
was, what each vCPU and device is doing, how busy the host is and how much
memory it has left, and where every goroutine stands. With
`RUNWHP_STALL_DIR`, each record goes to a file of its own in that folder
too, which stays when the container is removed. A lock some process waits
for, and time the computer sleeps, do not count; a cloud file Windows takes
long to fetch does.

### The boundary

A container's guest is not trusted: its kernel is taken to be the
container's to do with as it likes, though it takes a hole in Linux, or
`--privileged`, to get there. What the guest sends is all the host acts on,
and each part of it is checked as it is taken in:

- **Devices.** A ring, a descriptor or a request in the guest's memory is
  read once and then checked, addresses against the guest's RAM and lengths
  against the longest a driver sends. A queue takes no more requests than it
  has descriptors for, and what waits for a guest that takes nothing is
  bounded, so a guest can neither have runwhp hold memory without end nor
  keep its container from being stopped.
- **Bind mounts.** The guest names a file by its directory and one name,
  never by a path, and Windows refuses any path with a link on the way. So
  a junction that leads out of the folder, even one moved into the place of
  a directory as it is being used, leads the container nowhere.
- **Networks.** Frames are read by the host's own stack, gVisor's, or by the
  router of a user-defined network, and reach only what those let through.
- **Messages.** What init and the host tell each other are lines of JSON, of
  at most 128 MiB, and frames of at most half a MiB. A port the guest asks
  to publish is published only on the host network, and a host pipe is
  reached only through a mount that names it.

A guest that breaks these rules loses the request, the connection, or at
worst its own container. What it can reach by design is in
[gaps](docs/gaps.md): the CPU time and memory the container is given, the
files of its bind mounts, the memory it shares with a volume's clients, and
the timing of layers that containers of one image share. A runwhp has all
of its user's rights, so one that a guest did take over would have them too.

`test/fuzz.sh` fuzzes all of this, for as long as it is told to:

```sh
test/fuzz.sh 10m            # each target, four at a time
test/fuzz.sh 1h FuzzDevice  # one
```

An input that fails is kept in the package's `testdata/fuzz`, where `go
test` runs it from then on. The `test` workflow runs the script each
night.

### Code layout

| Path | Contents |
| --- | --- |
| [`cmd/runwhp`](cmd/runwhp) | Command line; built with `-tags compose`, `runwhp-compose.exe`, which `runwhp compose` runs |
| [`cmd/containerd-shim-runwhp-v1`](cmd/containerd-shim-runwhp-v1) | The containerd shim, and runwhp's snapshotter |
| [`internal/ocispec`](internal/ocispec) | An OCI runtime spec, as nerdctl writes one on Windows or ctr one for Linux, turned into a container's configuration |
| [`internal/vmm`](internal/vmm) | Running a container's VM: its devices and storage, the guest's boot, the supervisor that holds the container and serves its pipe, attached clients and pause, the host pipes its sockets reach, a container that runs in another's guest and the guest's side of hosting it, and the helper guests that read image layers and stopped containers' files |
| [`internal/whp`](internal/whp) | Bindings for `WinHvPlatform.dll` and `WinHvEmulation.dll` |
| [`internal/vm`](internal/vm) | Partition setup, guest memory committed as it is touched, vCPU loops, decoding of device register accesses, processor topology, the PCI bus, serial port, RTC stub, I/O APIC |
| [`internal/boot`](internal/boot) | Kernel loader, page tables, ACPI tables, initramfs builder. Builds on any OS |
| [`internal/virtio`](internal/virtio) | virtio devices as PCI functions with MSI-X: block device, multiport console, network device, file system device, socket device, memory balloon. Builds on any OS |
| [`internal/netstack`](internal/netstack) | The host end of the container's network: gVisor's netstack, TCP and UDP forwarding, DNS, published ports. Builds on any OS |
| [`internal/netswitch`](internal/netswitch) | User-defined networks without a switch: each guest's frames routed to the others' VMMs, ARP and names answered for them, and the links between VMMs. Builds on any OS |
| [`internal/network`](internal/network) | User-defined networks in the store: subnets, address leases held by the runwhps running containers, what each knows of the others, and their pipes |
| [`internal/compose`](internal/compose) | compose.yaml projects, read with compose-go: services turned into what `run` takes, refused or warned of where runwhp cannot do as they ask, and named, labelled and hashed as Docker Compose does. Builds on any OS |
| [`internal/dockerapi`](internal/dockerapi) | The Engine API's parts that need no Windows: API versions, Docker's filters and JSON message streams, stats as Docker gives them, and the events found by comparing containers' states, with their broker. Builds on any OS; the server itself, its endpoints and jobs are `cmd/runwhp`'s `dockerapi*` files |
| [`internal/fuse`](internal/fuse) | The FUSE protocol as virtio-fs speaks it, served from a file system interface, and carried over a stream between processes and guests, with runwhp's notes of changes and recalls; the replayer's and breakers' roles, the replayer's intents, leases, and a trace of each forwarded request's hops. Builds on any OS |
| [`internal/disk`](internal/disk) | The files behind virtual disks: overlapped I/O from many goroutines, sparse files, freeing ranges, exclusive and delete-on-close opens |
| [`internal/ext4`](internal/ext4) | Makes empty ext4 file systems as mke2fs would, and reads back whether one was left clean. Builds on any OS |
| [`internal/volume`](internal/volume) | Named volumes in the store: names, making, listing and removing them, sharing them, and the pipe of a shared volume's server |
| [`internal/container`](internal/container) | Containers in the store: records, names, locks, state, restart policies, logs, written, rotated and read with their times, and the pipe of the runwhp running one, whose attach requests carry frames in the framing of logs before iteration 13 |
| [`internal/hostfs`](internal/hostfs) | The host end of bind mounts: Windows files served as that file system, with WSL's metadata; the watcher of the host's changes, and the answers to their replay |
| [`internal/volfs`](internal/volfs) | A shared volume's file system as its server's guest serves it to containers: a passthrough of a Linux directory over FUSE, with its locks and extended attributes, each session's notes of the others' changes, and their replay, and the leases of what each may cache, recalled before another's change |
| [`internal/winpipe`](internal/winpipe) | Named pipes whose reads and writes wait on the calling thread, rather than through a completion port and a goroutine of its own, as go-winio's do: a shared volume's connections |
| [`internal/image`](internal/image), [`internal/layer`](internal/layer) | Registry pulls, image records and configuration blobs, layer conversion and cache with each layer's tar metadata, image archives read and written, imports, commits and Dockerfile changes, pushes, and listing and removing them |
| [`internal/build`](internal/build), [`internal/buildcache`](internal/buildcache) | The Dockerfile builder: stages, arguments, history and configuration as BuildKit's, the build context and `.dockerignore`, COPY's rules, RUN's heredocs and mounts, the step cache's keys and entries, the guests that run steps, and the schedule of stages built at once, on the build's process and its workers |
| [`internal/rootfs`](internal/rootfs) | The host's client of init's root file server, which cp, export, diff, commit and build reach guests' files through |
| [`internal/gc`](internal/gc) | What in the store is in use: which images and containers list each layer, which volumes and kernels are used; removals planned from that, and the store lock that keeps pulls and runs from racing them |
| [`internal/storefile`](internal/storefile) | Reading and replacing records while other runwhps read them |
| [`internal/kernel`](internal/kernel) | The kernel artifact's format, the pinned build, and fetching it into the store |
| [`kernel`](kernel) | The kernel's configuration and build; [`kernel/push`](kernel/push) publishes it |
| [`internal/install`](internal/install), [`internal/selfexe`](internal/selfexe) | Where runwhp is installed: its versions, the link on `PATH`, checksums, the user's `PATH` and Installed apps; and which version's files a running program goes by |
| [`internal/hostcheck`](internal/hostcheck) | Whether the computer can run guests, and why not |
| [`release`](release) | What builds, installs, tries and removes a release |
| [`internal/hosttest`](internal/hosttest) | What tests of the host share: a removal of a file that ReFS reports for certain |
| [`internal/guestspec`](internal/guestspec) | The contract between host and guest: the spec, control messages and events, exec's and the file servers' protocols |
| [`internal/passwd`](internal/passwd) | User and group resolution |
| [`internal/ctrllink`](internal/ctrllink), [`internal/iso9660`](internal/iso9660), [`internal/bsdroot`](internal/bsdroot), [`internal/ufs`](internal/ufs) | For FreeBSD's guests: the network link that carries streams and messages, a writer of the disk they boot from, the names of images' roots, and what runwhp reads and sets in a UFS file system. Build on any OS |
| [`internal/guestproc`](internal/guestproc) | What the guests' inits share: starting and reaping processes, their streams and terminals, exec's server, `/etc/hosts` and the clock. Builds on Linux and FreeBSD |
| [`internal/guestfiles`](internal/guestfiles), [`internal/replay`](internal/replay) | More of it: the server of a container's files behind `cp`, `export`, `diff` and `commit`, and what makes a host change once more for the container's watchers. Build on Linux and FreeBSD |
| [`guest/init-freebsd`](guest/init-freebsd) | `runwhp-init-freebsd`, PID 1 in a FreeBSD container's guest: its root and volumes, the host's folders, its jails and devices, its networks, its process and exec's, and the unpacking of an image's layers |
| [`freebsd`](freebsd) | The FreeBSD release whose kernel runwhp boots, and what fetches it |
| [`guest/buildkitd`](guest/buildkitd) | `runwhp-buildkitd`, BuildKit's daemon as the Engine API's builder runs it, a module of its own: the OCI worker, its gRPC and sessions over vsock, the moby exporter that loads images into runwhp's store, and runwhp's store as BuildKit's image store, through the API |
| [`guest/init`](guest/init) | `runwhp-init`, PID 1 in the guest: the container's root, its init layer, mounts and cgroup, its process and exec's, the sockets that reach the host's pipes, the server of its files, written and read as go-archive does, and of image layers' files a guest booted for save runs, the replayer of changes made elsewhere, the breakers that recall what the container caches of its shared volumes, a shared volume's server, and the member init of a container that shares another's network, which that one's init starts |
| [`test/e2e`](test/e2e) | End-to-end tests against WHP, sockcat, locker, watcher and coherence, a Unix socket client, a lock tool, an inotify watcher and a checker of what one container sees of another's changes, which they build for the guest, `matrix.sh`, which runs them in each configuration, `internal/e2etime`, which summarises their times, and `internal/hostperf`, which samples the host meanwhile |
| [`test/fuzz.sh`](test/fuzz.sh) | Fuzzes what a guest can send the host; see [The boundary](#the-boundary) |

`go test ./...` runs the unit tests, on Windows; the `test` workflow runs
those that need no Windows on Linux, on each push. The end-to-end tests
need a build, WHP and network access, and run with `RUNWHP_E2E=1`:

```powershell
$env:RUNWHP_E2E = '1'; go test -count=1 -parallel 8 ./test/e2e
```

They boot whatever runwhp would: the pinned kernel, or the one
`RUNWHP_KERNEL` names. `RUNWHP_E2E_RUN_FLAGS` adds flags, separated by
semicolons, to every `runwhp run`, such as `--kernel` and `--module` for the
WSL kernel; tests of runwhp's own kernel are then skipped.

Most tests run in parallel, `-parallel` at a time, which Go sets to the
machine's processors unless told: on the test machine's 16 threads, 6 at
a time was slower than 8, and 12 no faster. Those that time what they
test, measure the machine's CPU, memory or bandwidth, or look at what is
global to the user's store or the machine, run first, one at a time.
`RUNWHP_E2E_SERIAL=1` runs every test alone.

A runwhp the tests wait on that has not ended in 10 minutes, or
`RUNWHP_E2E_CMD_TIMEOUT`, fails its test with what it wrote so far, and
leaves a minidump of its threads and handles in `out\e2e-hangs`, rather
than holding the run up for the binary's timeout. A run in which a runwhp
or the shim crashed fails, whatever its tests say, and names each crash's
time, exception and command line; Windows's dump of it, and the records of
guests that stalled, are in `out\e2e-hangs` too.

`test/e2e/matrix.sh`, from Git Bash, builds the tests once and runs them
in each configuration, the default, `--cpus=1`, `--cpus=16` and WSL's
kernel, keeping go test's JSON for each in `out\e2e`, with how busy the
host was all along in `host.csv`, and prints each run's time, its serial
and parallel phases and its slowest tests:

```sh
RUNWHP_E2E_WSL_FLAGS='--kernel=...;--module=...' test/e2e/matrix.sh
```

`RUNWHP_E2E_CONFIGS` picks configurations, `RUNWHP_E2E_PARALLEL` sets
`-parallel`, 8 unless set, `RUNWHP_E2E_TMP` puts the tests' stores
elsewhere, nerdctl's tests then running apart with the TMP the script was
given, and `RUNWHP_E2E_BASE` compares each run with an earlier one's
JSON. Arguments go to the test binary, as `-test.run=Volume`.

TestDaemonEnable and TestInstallDaemon each register a real scheduled task,
for a store of their own, and remove it: they run only with `RUNWHP_E2E_DAEMON_TASK=1`, the
logon-only task, or `s4u`, the task that outlives a logoff, for which UAC
asks consent twice, to register it and to remove it.

### Releases

`release/build.sh` builds a release from a commit: the six files a runwhp is
made of, with the licences of what they link and `SHA256SUMS`, in
`runwhp-windows-amd64.zip`. It runs from Git Bash or on Linux, and the same
commit gives the same bytes on both, so that anyone can check a release
against its source:

```sh
git clone --branch v0.63.0 https://github.com/quasidock/runwhp && cd runwhp
sh release/build.sh out/release && sha256sum out/release/runwhp-windows-amd64.zip
```

The `release` workflow does so for a tag, `v` and the version in
`cmd/runwhp/dockerapi_windows.go`, or that with `-rc.N`; makes
`runwhp-setup.exe` of the same files, with Inno Setup and `release/setup.iss`;
tries both on a clean Windows with `release/try.ps1`, in Windows PowerShell
and PowerShell 7: installs, runs, upgrades and removes them; attests them; and
puts them in a draft, which a person publishes. Each push that touches what a
release is made of does all but the last two.

What is installed, under `%LOCALAPPDATA%\Programs\runwhp`:

| Path | Contents |
| --- | --- |
| `bin\runwhp.exe` | What is on `PATH`, and in the daemon's task: a hard link to the `runwhp.exe` of the version in use |
| `versions\0.63.0\` | A version's files |
| `uninstall.ps1` | Removes all of it, with `runwhp setup --remove` |

A runwhp looks for its other files beside the file it runs, not beside the
name it was started by, which another version may have by then.

### Code signing policy

runwhp's programs are not signed yet. Until they are, a release's
`SHA256SUMS`, GitHub's attestation of who built it, and a build of one's own
from the same commit are what tell a real one.

- **What is released** is built by the `release` workflow, on GitHub's
  machines, from a commit of this repository. Nothing built elsewhere is
  published.
- **Committers and reviewers:** the [members of
  quasidock](https://github.com/orgs/quasidock/people). Changes by others are
  reviewed before they are merged.
- **Approvers:** the owners of quasidock. One of them looks at each release's
  draft and publishes it by hand.
- **Privacy:** runwhp sends nothing about you or your computer to anyone, and
  does not look for updates. It talks to the registries whose images you name,
  and, as you first use what needs them, fetches its kernels from `ghcr.io`,
  and QEMU's emulators and BuildKit from Docker Hub. What a container sends is
  up to what runs in it.
- **Your system:** setup changes your `PATH` and the list of Installed apps,
  and turns the Windows Hypervisor Platform on only once you have agreed.
  `runwhp daemon enable` registers a scheduled task. Removing runwhp undoes
  all but the Windows feature.

## Open questions

- containerd and nerdctl can drive runwhp now, through its shim and
  snapshotter. Whether runwhp's own command line should also take OCI
  bundles, as runc's does, is still open; and whether nerdctl should run
  Linux containers on Windows without the flags it needs today
  (`--runtime`, `--platform`, `--network none`) is nerdctl's to settle.
- Now that Docker Compose works through the API, should it take over from
  `runwhp compose`? And should `docker-api start` offer `runwhp daemon
  enable --docker-api`, which starts the API at boot and logon?
- A shared volume's request now costs about 0.02 ms, and what is left of
  `tar -x` on one is the number of requests, about eight a file, and the
  server's own file system. Bind mounts keep the owner, mode and times tar
  sets on a file it has just made until it closes it; should a shared
  volume's containers do so too, though another may then see them late?
- A container's watchers see host changes because init replays each one
  through the guest's file system, with the server answering for changes
  made already. A notification queue in the kernel's virtio-fs, as has been
  proposed upstream, with invalidations that raise inotify events, would
  do it more simply, but it is not merged, and runwhp boots an unmodified
  kernel. Should runwhp carry a patch for it, as its kernel's only one?
- What protection does the guest kernel owe a container from itself? The VM
  is the boundary with the host, and the container is the guest's only
  tenant, so KASLR is off; CPU mitigations are on, at a cost to system
  calls that has not been measured.
