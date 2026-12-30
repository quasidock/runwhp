# Known gaps

- `attach` to a container run in the foreground shows its output, but
  cannot type into it: its input belongs to the runwhp that runs it. An
  attached runwhp that stops reading holds the container's output up, as
  with Docker, `runwhp attach` included, until the container's process has
  ended.
- Without runwhp's daemon, restart policies end with the runwhp running
  the container: a logoff, or killing that runwhp, ends the container for
  good, and nothing starts it again. With the daemon as you log on, which
  `daemon enable --logon-only` registers, a logoff still ends it, and it
  starts again as you log on. Only the daemon that runs whether or not you
  are logged on, which an administrator registers, through UAC, has
  containers outlive a logoff; a standard user cannot have it.
- A shutdown gives containers less time than Docker's daemon does: at most
  20 s in a user's session, and 4 s in session 0, where Windows gave a probe
  6.7 s and 7.0 s. A container that needs longer is killed. In session 0
  only the daemon is told, so a container there is not stopped if the daemon
  has been. A foreground run's container has about 5 s, and counts as
  stopped by hand. nerdctl's containers are not stopped, but end with their
  shims. Of the check with Windows itself on 2026-12-03, only a restart with
  a container in the user's session passed. The sign-out was not tested, as
  Windows Defender had by then most likely ended the container's runwhp (see
  the next item); and at the restart, the daemon in session 0 was told, but
  had no container to stop. Neither Windows's Fast Startup, which hibernates
  session 0, nor an Engine API server's own end has been tested: the test
  machine has no hibernation.
- Windows Defender flagged `runwhp.exe` as `Behavior:Win32/Persistence.A!ml`
  right after `daemon enable` on the test machine, and quarantined it and the
  scheduled task. `runwhp check` and `daemon status` say so when either is
  gone, and the README what to do; nothing keeps it from happening again, as
  releases are not signed.
- runwhp has no command that upgrades it, and does not look for newer
  releases: installing one is the upgrade. There is no package for winget or
  Scoop, and no runwhp for Windows on Arm.
- Turning the Windows Hypervisor Platform on was not tried here with a real
  administrator's consent, nor followed through a restart: the test machine
  has it on, and so have GitHub's runners. What a computer without it is told
  was tried only with a build that takes it to be off.
- While setup gives `bin\runwhp.exe` to another version, there is no such file
  for about 0.1 ms, and a runwhp started just then is not found.
- An upgrade restarts the Engine API, which ends its execs, attached clients
  and builder. The servers of shared volumes stay the old version's for as
  long as they have a client, and so does the old version's folder. A daemon
  or an Engine API of another store, or on a pipe of its own, is left running
  the old version, and `daemon serve` run by hand is too.
- runwhp is installed for one user, on NTFS or ReFS, as its place on PATH is a
  hard link; on FAT and exFAT setup fails, saying so.
- Without its `runwhp.exe`, as when an antivirus took it, `uninstall.ps1`
  leaves the daemon's scheduled task, and names it.
- The daemon was not running two minutes after the restart that followed, with
  nothing in its log. The cause is not known; iteration 27's check of the same
  passed.
- The daemon starts containers four at a time, in no order: not as their
  links or compose's `depends_on` would have them, as Docker's does with
  links.
- While the daemon runs, a container that binds a folder on a mapped
  network drive, or a drive `subst` made, is started in the session that
  asked, as without the daemon, as only that logon has the drive. A UNC
  path works from the daemon's.
- The daemon's task names the `runwhp.exe` it was enabled with, or for an
  installed runwhp the one on `PATH`, whichever version's that is: a runwhp
  moved elsewhere needs `daemon enable` again. The daemon holds that
  `runwhp.exe` open, as a container in the background does.
- The daemon that runs whether or not you are logged on runs in an S4U
  logon, which has no access to the network as you, nor to what Windows
  keeps for you with your password, Credential Manager's secrets among
  them: a pull by the Engine API it started, with credentials docker
  login keeps there, is untried. A container's runwhp never pulls.
- A newer runwhp's `system prune` can remove the kernel an older runwhp's
  container is waiting to restart on; it then fails to boot, and is
  tried again every minute.
- Logs are not compressed, and take no `--details`. A `logs -f` that falls
  more files behind than the log keeps loses what was rotated away, and
  says nothing of it. stdout and stderr are interleaved in the order
  runwhp received them, which, for writes close together, may not be the
  order the container made them in.
- A foreground `run` ends with its terminal. A container in the background
  outlives the terminal; without runwhp's daemon, it does not outlive a
  logoff, which ends it as killing its runwhp would, nor a session whose
  job object keeps its processes in, as some ssh servers and CI runners
  do. Whether it outlives closing Windows
  Terminal, VS Code or mintty has been checked only with a pseudo console
  closed under it.
- A container run with `--rm` cannot be restarted, nor given `--restart`.
- A container handed over to restart, after a foreground `run`, is served
  by no runwhp for a moment: commands sent to it wait while its lock is
  held, but a `wait` already waiting on the foreground runwhp loses its
  answer, and waits 10 s for the container to stop before failing.
- A container in the background holds `runwhp.exe` open, so a build of
  runwhp has to move it aside, as `build.ps1` does.
- Keeping a record makes `run alpine:3.20 true` about 10 ms slower with
  `--rm`, and about 35 ms slower for a kept container, whose writable layer
  is frozen at the end, than in iteration 7; the vsock device is about 5 ms
  of it.
- `runwhp exec`, and host pipes, need vsock in the guest's kernel.
  runwhp's has it; WSL's builds it as modules, which have to be passed
  with `--module`.
- Volumes cannot be resized. `runwhp volume` cannot copy files in or out:
  `cp` reaches a volume only through a container that mounts it.
- A volume a running container has the disk of is served to the others
  by its guest, uncached: they cache nothing of it past an open, nor its
  directories' listings, so each of their requests is a round trip, about
  0.02 ms, and `tar -x` of 10,000 files takes them 9.5 s, against 6.6
  through a server. The holder's changes raise no inotify event in them.
  The others' changes do in the holder, as in one kernel.
- When that holder ends, its clients' sessions move to the volume's own
  server: a file they hold open that was removed (an orphan) cannot be
  reopened there, and answers ESTALE; a lock request that was waiting is
  asked again. A holder killed outright, its runwhp or VM gone, hands
  nothing on: its clients get I/O errors from the volume until each starts
  again, as when a server dies. A volume the guest of a `container:NAME`
  member has is refused to other containers, as before.
- Each request to a shared volume goes to another guest, about 0.02 ms on
  the test machine, and 0.07 for a change, against none to a volume a
  container has alone: `ls -lR` of 10,000 files takes 0.35 s and `tar -x` of
  them 6.6 s, against 0.03 and 0.3. 200 MB are written and synced in 0.77 s,
  against 0.5, the data being copied from the container's guest to the
  server's.
- Those are a shared volume's times through memory. Its requests go
  through a pipe, at 0.15 ms and more each, as they did before iteration
  58, on a kernel other than runwhp's, and for containers past about the
  60th that uses the volume at once. A privileged container that serves its
  volume to others can find the memory they share, as `/dev/pmem1` once it
  makes the node, and read or garble their requests; it has the volume's
  disk already, and their runwhps end a stream that makes no sense.
- A program that keeps a directory of a shared volume open and starts its
  listing again with `rewinddir` may miss, for up to a second, names
  another container has made or removed since. One that opens the
  directory again does not.
- What a container caches of a shared volume, but for listings, is recalled
  before another container's change to it returns, and the change waits for
  it: before iteration 58, 3.5 ms at p50 and 10 ms at p99 when two
  containers work in one directory at once, the object then going to nobody for two seconds. A recall that
  cannot be made in time, its guest starved of the host's CPU, or a lock
  its kernel needs held longer, waits out the container's lease, a
  second. A file removed
  that two containers hold open is reached by no name: what one caches of
  it lasts until its lease ends, a second after the other's change, as
  do a directory's times, size and link count, which names coming and
  going in it do not recall. atime is not kept as Linux would.
- A shared volume's server, and a running container's guest serving its
  volume, keep their vCPUs busy for 500 µs after each request, at the
  lowest priority: a container asking every millisecond or so keeps two
  of the host's cores busy for as long as it does, or the holder's
  guest's every vCPU. The first 100 µs of it, 50 in a holder's guest, are
  at the usual priority, on one vCPU, and a container's vCPU that waits
  for a reply stays busy for up to 200 µs.
- A container sees other containers' writes to a shared volume through
  shared memory mappings only once they sync them, and no inotify event
  for them. The events for their other changes come in batches, every
  20 ms at most, tens of milliseconds after the change.
- A volume shared with `shared=true`, by compose's pre-sharing, or before
  iteration 55 by a running container's refusal, stays shared: it cannot be
  made a container's alone again but by making it anew. One shared since,
  as a holder hands it on or a created holder boots again onto its server,
  is a container's alone again once its server stops, idle.
- A tmpfs volume's files are in its own guest's memory, served through
  FUSE as a shared volume is: `tar -x` of 10,000 files into one takes 7.5 s,
  against 0.5 s into `--tmpfs`, and 200 MB move at 450-900 MB/s. Without a
  size in its `o`, it holds at most 512 MiB, half its guest's memory,
  where Docker's holds half the host's. Every start on one when no other
  container uses it boots that guest, about 90 ms.
- A bind-backed volume's folder is a bind mount's share: its files have
  the owner and modes a bind mount's have, not those of a Linux host's, and a
  folder removed while a container runs is found missing only at the next
  start. Its `device` must be an absolute Windows path, and `o` takes only
  `bind`, `rbind`, `ro` and `rw`.
- When a shared volume's server dies, its containers get I/O errors from
  the volume until each starts again, which starts a new server: the
  server's nodes and files were their sessions', and are not taken up
  again.
- A lock request on a shared volume that waits cannot be interrupted: the
  kernel's virtio-fs sends no interrupts, so a process waiting on `fcntl`'s
  `F_SETLKW` or `flock` waits until it gets the lock or its container
  stops. Deadlocks between containers are not detected, and `F_GETLK`
  gives no process for a lock another holds. POSIX ACLs are kept, but only
  mode bits are enforced.
- The first container to use a shared volume waits for its server to
  boot, about 0.1 s more than its own start.
- The anonymous volumes of a `--rm` container are directories in its
  writable layer, with no name: `volume ls` and `inspect` show none, and no
  other container can mount them. So is an image's `VOLUME` once a guest has
  no device left for it.
- Each anonymous volume takes one of the guest's devices and about 20 ms of
  the container's making, where Docker's are directories. A container made
  before iteration 30 keeps its anonymous volumes in its writable layer, and
  they are not carried over as compose makes it again.
- A full host disk shows in the container as I/O errors on the writable layer
  or a volume.
- Every `write()` to a bind mount is a request to the host, about
  90-110 µs each on the test machine, so a program writing in small pieces
  is slow there, unless the mount is delegated; see
  [Iteration 10 results](status.md#iteration-10-results). Making files is
  slow too, at about 1.35 ms each on NTFS and 1.0 on a Dev Drive, and
  removing them at 0.34 and 0.23 ms, nearly all of it in Windows itself,
  delegated or not; see
  [Iteration 37 results](status.md#iteration-37-results).
- A file the container closes on a bind mount is closed on the host a
  moment later, a few milliseconds when the container writes many, and a
  file it made gets its owner, mode and times then: a Windows program
  looking at once may find it still open, with the time it was written,
  or not read-only yet, and cannot rename a directory it lies in until
  then. Within the container nothing shows it.
- Windows refuses to move a directory with a file under it open: the
  container's move of one is tried again for 2 s, for files it has just
  closed, and then fails with `EACCES` if it still holds one open, where
  Linux moves it.
- While the folder watcher runs, a name the container looks up in a
  directory it made is known missing without asking Windows, and a
  directory's attributes are kept for a second: a file a Windows program
  puts there shows once the watcher tells of it, about 20 ms on, where
  before a lookup found it at once.
- A delegated bind mount's writes reach the host late, are lost if the
  container is stopped hard, and can overwrite host changes to files the
  container has cached; see [Delegated mounts](../README.md#delegated-mounts).
  Large writes followed by an `fsync` take about twice as long on one,
  copied into the guest's page cache first.
- Host changes in bind mounts raise inotify events only as init replays
  them, in batches, about 22 ms after the change, and at about 700 files a
  second when the host makes many at once; see [Watching
  files](../README.md#watching-files). Only what something in the
  container watches as the batch comes is replayed: files the host makes in
  a directory a moment after it made the directory, before a watcher
  watched it, raise nothing, and the watcher reads the directory, as on
  Linux. Only what Windows reports is: on ReFS, a move is a removal and a
  creation, and a rename over a file the file's removal and a write; a
  change to a file's attributes alone is a write; extended attributes
  raise nothing; and changes Windows loses, having too many to keep at
  once, are lost. ReFS, a Dev Drive's file system, never reports that a
  file was deleted if another program had it open just then, as a virus
  scanner may for a moment after it is written: it lost all of 45 such
  deletions, and about 5 in 1,000 of files just written, beside a build.
  Neither inotify nor `compose watch` learns of those; NTFS reports them
  all. A host change to a name within 2 s of the container's
  own, or to a file while the container writes to it, is taken as the
  container's and raises nothing.
- While a container runs, each directory it binds is held open by its
  watcher, so Windows refuses to rename the directory above it.
- A bind mount that is not on a drive letter, but on a network path or a
  volume mounted in a folder, holds its folder open while the container
  runs: if the host removes that folder and makes it again, the container
  does not find the new one. Volumes mounted in folders are tried only
  through their `\\?\Volume{GUID}` names.
- A container can use more of the host's memory than its `-m`, up to what
  its guest may grow to, if it takes over its guest's kernel: that kernel
  is asked to leave alone the memory it has given back or not yet been
  given, and Windows is not asked to hold it to that.
- Extended attributes cannot be set in bind mounts, and file locks are not
  shared with host programs.
- The kernel's first fetch needs ghcr.io, unless `--kernel` names one. A new
  kernel build reaches runwhp only when someone moves the pin in
  `internal/kernel/pin.go`, and the pinned digest is the only check on it:
  builds are not signed.
- A guest has room for 100 devices with one vCPU, 133 with two, 160 with
  four and 188 with sixteen, as Linux runs out of interrupt vectors. The
  console, the vsock device, the balloon, the writable layer, each network,
  bind mounts, delegated ones and each volume are one each, and an image's
  layers one in all, as partitions of one disk. An image has at most 255
  non-empty layers, the most partitions Linux reads on a disk, where
  Docker's most is 127. With `RUNWHP_LAYER_DISK=0`, each layer is a device
  of its own, as before iteration 41, and an image of 127 layers needs two
  vCPUs.
- A kernel given with `--kernel` needs virtio over PCI, MSI and PCI's
  memory-mapped configuration built in (`CONFIG_VIRTIO_PCI`,
  `CONFIG_PCI_MSI`, `CONFIG_PCI_MMCONFIG`), as runwhp's has from 6.18.64-2
  on and WSL's does. There is no virtio-mmio any more.
- Booting takes longer with each device, as Linux scans the bus and sizes
  each one's registers: some 6 ms more than over virtio-mmio with the usual
  six devices. Each layer is an ext4 mount besides: 50 layers add 23 ms to
  a boot, mounted 16 at a time.
- The default network is IPv4 only, as Docker's default bridge is
  without `daemon.json`: only user-defined networks made with `--ipv6`
  have IPv6. Build steps and nerdctl's containers are IPv4 only too.
- IPv6 beyond the host is untested: the test machine, and its WSL, have
  no IPv6 but loopback and link-local. The unit tests reach outside IPv6
  addresses through a fake dialer, and e2e reaches the host's `::1`.
- AAAA answers for outside names go to a container with IPv6 only while
  the host has a route to IPv6's internet, checked by a UDP connect and
  kept 10 s; Docker forwards AAAA questions always, IPv4-only containers'
  too. A host that gains or loses IPv6 is noticed within 10 s.
- `host-gateway` in `--add-host` is `10.0.2.2` on every network, as
  Docker's is the IPv4 gateway, so a container on an IPv6-only network
  reaches the host at its network's IPv6 gateway, not by that name.
- A container's link-local address is the kernel's to check for
  duplicates, as with Docker, which takes about 2 s after boot or a
  connect; until then it neither sends from it nor takes packets for it.
  Its global address is usable at once.
- A port published on a dual-stack container takes an IPv6 client to the
  container's IPv6 address and, refused there, to its IPv4 address, where
  Docker's proxy closes it; a UDP port takes the client's family, with no
  second try.
- `ping -6` beyond the gateway fails at once on a host with no IPv6
  route: Windows's helper answers that the network is unreachable, which
  the container gets as ICMPv6's destination unreachable.
- Of ICMP, only echo requests go beyond the gateway, sent again from the
  host, so `ping` and `traceroute -I` work, but traceroute's UDP probes,
  whose TTL the host's sockets do not keep, and other ICMP stop there. A
  ping waits on a thread of its own, and a container has at most 64 out
  at once.
- A port published without an address listens on 127.0.0.1 and ::1, or
  on `RUNWHP_PUBLISH_ADDRESS`'s addresses, or its network's
  `host_binding_ipv4`, where Docker's listens on every IPv4 and IPv6
  address; a container started again may get another random port, as
  with Docker. SCTP ports cannot be published. A UDP port's datagrams come
  to the container from the gateway, as a TCP port's connections do, not
  from their client's address, and a client's flow ends after 60 s with
  nothing sent; at most 1024 clients a port have flows at once.
- nerdctl's containers listen on every IPv4 and IPv6 address for a port
  given without one: nerdctl says `0.0.0.0` either way, which runwhp
  cannot tell from one given, so `RUNWHP_PUBLISH_ADDRESS` does not apply
  to them, and a port given `0.0.0.0` listens on `::` too.
- In a guest's first second, a connection the container closes first, made
  from a source port it chose itself, keeps that port for 60 s: connecting
  from it again gives `EADDRNOTAVAIL`. Linux reuses such a port only once
  its uptime counts a whole second, and no Docker host is that young. Ports
  the kernel picks are not affected.
- A transfer between two containers on a user-defined network stalled once,
  unexplained: 200 MB took 59.7 s where it takes about 0.5, in
  TestUserNetworkThroughput during iteration 32, with no other test running.
  It went on by itself, about when the guests had run for 60 s, the period of
  both the host's clock message and an idle link's end. None of some 2,800
  more transfers stalled: 1,800 with three pairs of guests at once, each under
  about 6 s, and 1,018 one at a time, each under 1.2 s. Neither iteration 31's
  MSI-X nor an older bug is ruled out. In iteration 36, none of 2,000 more,
  one at a time, took over 1 s, and none of 1,000 beside other loaded
  guests over 8 s; the stall it found and fixed was in the stack, which
  transfers between containers do not pass. In iteration 59, none of 4,622
  in an hour, with three pairs of guests and two busy ones, took over 7.1 s.
- Now and then, about 3 times in 100, a transfer of 200 MB between two
  containers takes 0.6-0.9 s rather than 0.15: the receiving guest keeps
  its window at 84 KiB, under two segments, for the whole transfer, with no
  loss.
- At 16 vCPUs, under the e2e matrix's load, a container filling 2 GiB
  of tmpfs in a guest that boots on 256 MiB was killed twice in nine
  of iteration 42's matrices. Iteration 43's reproducer,
  `TestMemoryPluggedStress`, killed 2 of its first 20 fills beside two
  guests keeping 16 vCPUs busy, and none of 93 with `--debug`, whose
  console output slows the guests. Logged without `--debug`, each kill
  was the guest's own OOM killer, for one of four reasons, now fixed: a
  crossing of `memory.high` while a plug was on its way was dropped; the
  kernel keeps back from the container's pages part of each zone under
  the one memory is plugged into, 58 MiB at 1.9 GiB, which `memory.high`
  was not held under; a writer goes about 3 % past `memory.high` before
  the kernel holds it, more than the 128 MiB of headroom left; and a
  writer starved of the host's processors let the guest seem idle, so
  the host unplugged under it, and init, which read the guest's memory
  every 10 s, left `memory.high` over what it then had. Since, none of 60
  fills was killed. A container whose fill outruns the plugs can still
  be throttled for a while, and one that is idle for 30 s and then fills
  memory faster than the guest grows waits for it. The `memmap_on_memory`
  suspect is gone: virtio-mem does not use it.
- Twice under that load, a 16-vCPU container took 10 minutes and more to
  start, until the test gave up on it. The first time, with `--debug`,
  one vCPU waited for the others to answer an IPI, and fast MMIO exits
  took 316 ms on average, as if one took minutes; the second time, without
  it, the container's runwhp had not got as far as the guest. Iteration 59
  found why guests of 16 vCPUs that boot at once stood still for a minute
  and more, and fixed it; whether these were the same is not known. None of
  4,593 starts beside two busy guests took over 10 s.
- A container of many vCPUs starts slowly while programs of Windows's own
  keep every processor of the host busy: one of 16 takes about 7 s beside 20
  busy threads, and one of one vCPU 1.4, where they take 0.3 and 0.2 on an
  idle host. Beside busy containers they no longer do, since those give way,
  their vCPUs' threads one step below normal priority; but then containers
  wait whenever the user's own programs keep the host busy, and one that
  gets less than half a processor so competes as an equal for half a second
  in every one and a half. `RUNWHP_CPU_PRIORITY=normal` turns it off. A
  container is found busy up to 1.5 s after it begins to be.
- The runwhp of a container in the background watches its guest for as long
  as it runs, and writes down where everything stood when a vCPU, a disk or
  a bind mount is stuck, or the host gives it no processor; see
  [How a run works](../README.md#how-a-run-works). It does not watch the
  console's or the network's queues, nor containers in the foreground, and
  does not tell a guest whose kernel waits for its own vCPUs, as in the
  stall above, from a busy one.
- A `--rm` container whose runwhp died is removed, with its anonymous
  volumes, only when something lists the containers.
- A runwhp at 16 vCPUs broke, or never ended, a few times in the e2e
  matrices of iterations 36 to 57, each time once its guest had stopped or
  as it did. One cause is known, and fixed in iteration 59: runwhp could
  still be cancelling its vCPUs as it deleted their partition, which damages
  the process's heap. Provoked, that ended every process with
  `STATUS_HEAP_CORRUPTION`, `0xC0000374`, as a `build` had ended in
  iteration 51; the dump of a background container's runwhp in iteration
  57's matrix shows an access violation as `closesocket` frees memory, with
  the partition being deleted on another thread, which fits it; and 2,000
  teardowns at 16 vCPUs are clean since. The others left too little to say
  that they were the same: an access violation in `RtlFreeHeap` within
  `ExitProcess` in iteration 44, and two runwhps that never came back from
  `ExitProcess`, in iterations 36 and 49, one of which spun a core until
  Windows restarted. runwhp and the containerd shim have ended with
  `TerminateProcess` since iteration 49, which takes no such path. The e2e
  tests keep a dump of a runwhp that crashes or does not end, in
  `out/e2e-hangs`, and since iteration 59 a crash fails the run.
- A running container joins and leaves networks only if it started on a
  user-defined network: one that started off every network, after a
  `network disconnect` while it was stopped, is refused until it is
  restarted. Each network joined while a container runs takes a PCI slot
  of its own, of the 31 a guest has, where those it boots with share
  slots eight to one. `--sysctl`s naming an interface are not applied to
  an interface joined while the container runs. A device init may still
  hold after a change failed, as when it did not answer, stays on the
  guest's bus, unused, until the container stops. A random host port is
  bound anew, perhaps elsewhere, when a container that had no network
  beyond its containers joins one again.
- `network create` takes no driver but `bridge` and no IPAM driver but
  `default`, and one subnet of each family. Of the bridge's options it honours the MTU,
  `host_binding_ipv4`, `enable_icc` and `container_iface_prefix`, and
  refuses those that would route containers' addresses beyond their
  networks: `enable_ip_masquerade=false`, `inhibit_ipv4=true`, which
  Docker takes with `--ipv6`, and a `gateway_mode_ipv4` other than `nat`;
  IPv6's `gateway_mode_ipv6` is kept and changes nothing. Others, `bridge.name` among them,
  and `--ipam-opt`'s, are kept and change nothing, as Docker keeps keys it
  does not know. A subnet given may overlap the host's interfaces, as
  Docker's may, and hides the host's addresses there from the network's
  containers; one runwhp chooses, as a network is made, may be hidden in
  part by a host route that comes later. `--ip` needs no `--subnet`,
  where Docker's does. Containers on an internal network still reach
  their gateway's DNS, which answers their names alone.
- There is no `--link-local-ip` or `gw-priority`. `--link` is refused on
  runwhp's default network, where each container is alone, while Docker's
  default bridge still takes it, with a deprecation warning, and writes
  the link in `/etc/hosts`. Two containers on one network may not have
  one MAC address, which Docker allows. A container on runwhp's default network cannot join
  another as it runs, as one on Docker's `bridge` can. One that is not
  running moves from the default network to the one it joins, where
  Docker's would be on both, and connecting one that is not running to
  the default network changes nothing, where Docker adds `bridge` to one
  on other networks. MAC addresses not given come from the
  containers' addresses, where Docker 29's are random, and the interface
  that sorts first by its network's name is always `eth0`.
- On the host network, a port the host already uses stays the
  container's own, and the container's bind succeeds, where Docker on
  Linux fails it with `EADDRINUSE`; runwhp's log says why. Two
  containers on the host network may so listen on one port, and only the
  first is the host's. A connect to `localhost` made just before the
  container's own server listens on that port goes to the host's, where
  Linux refuses it.
- On the host network, a server listening on `::1` alone is not reached
  from the host: the host's connections come over IPv4, and init
  forwards them to `127.0.0.1` alone. A datagram sent to `::1` with
  `sendto()` on an unconnected socket stays in the container, as Linux
  refuses a BPF program's rewrite of it to an IPv4-mapped address;
  connected UDP sockets and `::ffff:127.0.0.1` reach the host. An
  `IPV6_V6ONLY` socket's connect to `::1`, with nothing in the container
  on the port, fails with `ENETUNREACH`.
- On the host network, a container with `CAP_SYS_ADMIN`, as `--privileged`
  gives it, can reach the cgroup BPF programs' maps through `bpf()`, and
  so change what is published and where its loopback goes; one with
  `CAP_NET_ADMIN` can remove the nftables table through which the host
  reaches its servers on `127.0.0.1` alone.
- On a kernel without cgroup BPF, given with `--kernel`, the host network
  publishes a port up to 250 ms after the container listens, as init
  reads `/proc/net` for it, and the container's `localhost` stays its
  own. `/proc/net` does not tell a UDP server's socket from a client's,
  so a UDP port bound within `ip_local_port_range` is taken for a
  client's, and not published.
- Without `--add-host`, Docker on Linux gives a host-network container the
  host's own `/etc/hosts`; runwhp gives the one Docker makes with
  `--add-host`: its `localhost` lines, the hostname at `127.0.1.1`, and
  the extra lines.
- The guest's netfilter tracks a connection for two minutes after it
  closes, once nftables' NAT is in use: on a user-defined network, for
  its DNS, and on the host network, for a server on `127.0.0.1` alone.
  The table holds 262,144; past that, new connections are dropped, as on
  Linux.
- nerdctl's containers, and build steps, cannot join a user-defined
  network.
- `--network container:NAME` runs the container in NAME's guest, which
  differs from Docker's in these ways:
  - It stops when NAME does, killed, with exit code 137, where Docker's
    goes on with loopback alone; one with a restart policy waits for NAME
    and joins it again, where Docker's is not restarted, and stays on
    loopback, until it is restarted by hand. So Docker Compose's `stop`
    and `start` of NAME, which leave such a service alone, leave it
    stopped; runwhp's compose's `up`, `start` and `stop` of NAME take
    the services in its network too, where Docker Compose's do not.
  - Its disks and shares take PCI slots of NAME's guest, which has 30
    free: two for its image and its writable layer, and one for each
    bind-mount share and volume. A container that would need more than
    are free is refused, naming NAME.
  - Without `-m` it shares NAME's memory limit rather than having none, and
    in a guest that does not grow, as on another kernel, `-m` limits it
    within NAME's memory rather than adding to it.
  - A chain, `container:B` where B shares A's, records A's ID rather than
    B's.
  - Its init logs to NAME's guest's console, each line starting
    `runwhp-init m1:`, with its index, so its `--debug` output is in
    NAME's runwhp's log.
- DNS on a user-defined network answers at `127.0.0.11` through a table
  of runwhp's own in nftables, which a container's root with CAP_NET_ADMIN
  can remove, as `nft flush ruleset` does; resolv.conf then names a server that does not
  answer. Docker's rules in a container's namespace can be removed so
  too. On a kernel without nftables' NAT, resolv.conf names the gateway,
  as before iteration 26. Answers live 60 s, not 600. A name no container
  has goes to Windows's resolver, which takes about 2.7 s to give up on a
  single-label one, or to `--dns`'s servers.
- `--dns`'s servers on a user-defined network are asked from the host, so
  one at another container's address, which the host cannot reach, is
  left out, with a line in the log; the host's hosts file still answers
  first, as Go's resolver reads it. A server that does not answer costs
  its first lookup the resolver's 5 s, before the next is asked.
- Network names are case-insensitive, as container names are, where
  Docker's are not. Networks belong to a store: containers run with
  different `RUNWHP_ROOT`s do not meet.
- A ping between containers takes about 1 ms, where Docker's takes 0.1 ms:
  each wakes two guests. For up to 2 s after a container stops, the others
  may still find its address, and their frames for it are dropped, as is the
  first a peer sends one that has left a network and joined it again; and
  for up to 2 s after one starts, a name or alias others already find
  elsewhere, a scaled service's say, may be answered without it.
- `compose up` makes a container's replacement first, as Docker Compose
  does, but for a container with volumes, an `ipv4_address` or
  `ipv6_address`, or in
  another's network: as a volume and an address are one VM's at a time,
  it stops that one first, and the service is down for the new VM's boot
  too, about 0.6 s rather than 50 ms. On the default network, a new
  container whose port the old one holds waits for its start to boot, and
  so is down as long.
- `compose` takes no volume driver option but `shared` and the local
  driver's `type`, `o` and `device` for a host folder or a tmpfs; NFS and
  CIFS volumes are refused.
- `compose` publishes ports on 127.0.0.1, or `RUNWHP_PUBLISH_ADDRESS`,
  unless an address is given, where Docker publishes them on every
  address.
- `compose build` orders services by the images their Dockerfiles name,
  which Docker Compose's bake does not, and fails on a store without them;
  an image that only a base image's `ONBUILD` trigger names is not seen,
  and must be built before.
- There is no animated progress: compose writes Docker Compose's plain
  progress lines, as it does when its output is not a console.
- `compose ps --format json` gives a container's labels sorted by key,
  where Docker Compose gives them in no set order.
- `compose events` reads the containers' states from the store every
  200 ms, where Docker Compose follows the engine's events: it shows no
  exec, kill, attach, commit or export events, a pause and unpause both
  within one poll can go unseen, and `--since` replays only what the
  containers still in the store show. The Engine API's events, which the
  plugin's `events` reads, do show them.
- `compose publish` looks for secrets in the env vars it would push with
  the keyword rules of DefangLabs' detector, Docker Compose's, but does not
  scan the compose files' other contents for them as Docker Compose does.
- `compose watch` copies files in as root's with mode 0755, as Docker
  Compose on Windows does, where on Linux it keeps their owners and modes.
  `--prune` removes the layers only the replaced image had, after the new
  container is made, as runwhp keeps no dangling image to remove. While it
  runs, each directory it watches is held open, so Windows refuses to
  rename the directory above it.
- A foreground `compose run` of a service with `use_api_socket` gets
  Docker's socket but not the docker CLI's credentials, which `up` and
  `run -d` copy into the container before starting it: a foreground run
  boots its container itself.
- `compose` reads compose files with compose-go v2.16.2; Docker Compose
  5.8 has v2.17.0, which needs a newer Go than runwhp's.
- Attached `compose up` aligns its containers' names to the longest,
  where Docker Compose 5 leaves them as they come. Of a
  container that another `compose` makes again, it may leave out the old
  one's exit line, which it does not see before the old one goes: it
  looks at the store every 200 ms.
  `compose logs -f` follows the containers there were when it started.
  `--timestamps` prints UTC times, where Docker Compose's are local.
- `compose`'s containers boot runwhp's kernel, or `RUNWHP_KERNEL`'s, never
  with `--module`.
- `docker start -a` of a container that has stopped is refused, "unable to
  upgrade to tcp, received 409", though Docker does it: the CLI attaches
  first, and the Engine API attaches to no stopped container. `docker start`
  works, as does `start -a` of a created container, and runwhp's own of both.
- The Engine API is tested with the docker CLI 29, Docker Compose 5.7,
  testcontainers-go 0.45, Testcontainers for Java 2.0 and for Node 12.2,
  Traefik 3.8, Docker's Go SDK, docker-py 7.2 and the Dev Containers CLI
  0.90, VS Code's own code; VS Code itself only by hand. Testcontainers
  for .NET and Python, and Docker's other SDKs, are untried.
- Testcontainers for Node finds the API on `docker_engine` alone, which
  `docker-api start --docker-engine` serves: its URL parser drops the `.`
  of `npipe:////./pipe/NAME`, so a `DOCKER_HOST` naming runwhp's pipe
  fails.
- `host.testcontainers.internal`, which Testcontainers' `exposeHostPorts`
  points at its sshd container, is the host's loopback, as
  `host-gateway` is: a container reaches the host's port directly, and
  the sshd container forwards nothing. A port the host serves on another
  address alone is not reached.
- Kubernetes in containers is tested with kind 0.33 and Testcontainers' k3s
  module, Java's 2.0.5 and Go's 0.45, alone. k3d, minikube, LoadBalancer
  services, as cloud-provider-kind gives them, and an IPv6 or dual-stack
  kind cluster are untried.
- Kubernetes needs runwhp's own kernel, from 6.18.64-5: a kernel that has
  the netfilter matches, conntrack labels, ipsets and VXLAN kube-proxy,
  kindnet, flannel and k3s use as modules, as WSL's has them, cannot load
  them, since the guest has no module files, so the e2e tests of kind and
  k3s skip on it.
- k3s pulls its packaged components, CoreDNS, Traefik, metrics-server,
  local-path and the helm controller's images, and the pause image, from
  Docker Hub as it starts. The e2e tests turn them off and load the pause
  image from runwhp's store, so as not to run into Docker Hub's pull limit;
  a mirror in k3s's `registries.yaml` is untried.
- Each node of a cluster is a privileged container, whose guest boots on
  256 MiB and grows, as any container's does, with kubelet finding `-m` in
  its `/proc/meminfo`. A node is plugged more only as it crosses
  memory.high, a little under what it has, so a cluster comes up a little
  slower than one whose nodes booted with all their memory: a single node
  was created in 14.1 s and Ready in 30.8, against 13.5 and 28.9.
  Pods' `/proc` is their own, and their `/proc/meminfo` the guest
  kernel's, showing what the guest has at the moment, where Docker's show
  the host's; so are the containers' of Docker in Docker.
- `/version` and `/info` give the engine's version as Docker 29.9.0's,
  whose API runwhp serves, for clients that check it; runwhp's own is a
  component in `/version`.
- Only named pipes of the host reach a guest, not Windows's Unix sockets,
  and only through a container's mounts and a build step's ssh mounts:
  nerdctl's containers have none. OpenSSH's agent's pipe is untried.
- A client in a container gives the API paths of its own in its binds,
  which the API reads as the host's, as Docker Desktop does: `docker run
  -v $PWD:/src` from a container binds nothing the container has.
- A pipe in byte mode, as OpenSSH's agent's is, carries no half-close: a
  client that ends its request with one waits for the pipe's server to
  answer or close. Docker's and runwhp's API pipes are in message mode.
- A socket belongs to root, with mode 0660: another user reaches it with
  `--group-add 0`, or through a proxy of root's, as Dev Containers'
  docker-outside-of-docker runs one. Its mount point is made in the
  writable layer, as a bind mount's is, so `diff` and `commit` show an
  empty file there.
- Host files with no owner of their own belong to one user, and only they
  and root can write them: a container whose programs run as several other
  users, or as one that no label names, cannot have them all write to a
  bind mount, as Docker Desktop lets them. The owner is one for all of a
  container's bind mounts.
- A dev container's files are its `remoteUser`'s only if its own labels say
  Dev Containers made it, as the CLI's and VS Code's do. One whose features
  were built with an `--id-label` of the user's own does not say so, nor may
  those of other tools: they need `io.runwhp.bind-owner`. So does a
  `remoteUser` with a variable in it. A dev container made before iteration
  32 has to be rebuilt.
- What a container made in the workspace as root, before iteration 32 say,
  stays root's, as on Linux, until it is given away with `chown`. Root's git
  in a dev container takes the workspace for another user's, and refuses
  it without a `safe.directory`.
- The API serves its own pipe, `\\.\pipe\runwhp_engine`, and Docker's
  `docker_engine` only when started with `--docker-engine`; without it,
  tools that take no docker context, testcontainers-go and Docker's Go
  SDK among them, need `DOCKER_HOST`. Without runwhp's daemon, it runs
  until `docker-api stop`, a logoff, or the end of a session whose job
  object keeps its processes in; `daemon enable --docker-api` has Windows
  start it.
- A container's runwhp stays until each client attached to it has read its
  output, or gone, even after the container has stopped or been removed: a
  client that never reads keeps it. A foreground run lets go of an attached
  runwhp that takes nothing for 5 s after the container has ended, without
  the rest of its output, which the log has.
- Execs, attaches, log follows and event streams the API serves end with
  the server; the containers do not, nor the processes of execs started
  with `-d`, though their inspect no longer learns how they end.
- The API's BuildKit keeps a cache of its own, apart from `runwhp
  build`'s: an image built by one is built again by the other. `system df`
  and `builder prune` without buildx count only the classic builder's;
  `docker buildx du` and `prune` BuildKit's, and only while the builder
  runs, as they start it.
- An image built with BuildKit crosses into runwhp's store whole, its
  layers uncompressed, as a load, and a FROM from the store crosses back
  through `save`, about 0.2 s before the first byte, the first time a
  build uses it: where Docker's BuildKit and its images share one store,
  here they are two.
- The builder is one per store's API server, a guest with the host's
  logical processors and half its memory, for every build at once: Docker's
  BuildKit is its daemon's. Its first build pulls `moby/buildkit` from
  Docker Hub, and boots it, a few seconds; an idle builder holds what its
  page cache keeps, until the server stops.
- The builder's cache limits are set from the room free on the store's
  disk as the builder starts, and do not follow it as it changes.
- A FROM image in runwhp's store wins over its registry, as with Docker,
  even when the registry has a newer one, unless `--pull`; a store's
  image of another platform than the one being built is not found, and
  BuildKit pulls it. As the platform reaches the store only as BuildKit
  resolves a FROM's metadata, LLB that names a store's image without the
  Dockerfile frontend gets it whatever its platform.
- Of a build of several platforms, the store keeps one image, the host's,
  else the first, as it holds one platform per tag; ssh mounts and
  `# syntax=` frontends are untried.
- A privileged container has no CAP_SYS_BOOT, none of the guest's devices
  but FUSE, TUN and the kernel log, and no host devices or `--device`: the
  VM is the container's, not the host's.
- There is no AppArmor profile, as the guest has no AppArmor:
  `--security-opt apparmor=PROFILE` is refused, and compose's warned of.
- A seccomp profile with `SCMP_ACT_NOTIFY` or a listener is refused: there
  is no agent to answer it.
- `RUN --security=insecure` runs held to Docker's profile and devices, as
  every other step; BuildKit's own runs it unconfined, as `--privileged`.
- Docker's profile names system calls newer than Docker's own libseccomp
  knows, which Docker therefore refuses: `uretprobe`, and those numbered 457
  to 466, `statmount`, `listmount`, the `lsm_*` calls, `mseal` and the
  `*xattrat` calls. runwhp follows the profile, so those it allows work here
  and fail under Docker, and those it does not name answer EPERM where Docker
  answers ENOSYS.
- A container made before iteration 33 keeps every capability but CAP_SYS_BOOT,
  unmasked paths, no seccomp profile and every device, until it is made
  again. One created by an older runwhp, its VM already up, gets the profile
  and the device cgroup once it has stopped and started again.
- A boot maps ahead the guest RAM its profile names, all of it at once, so a
  guest's commit reaches what its boot needs at the start of the boot rather
  than over it. The profile follows what boots write, but a boot that
  touches chunks the last did not commits a few MiB more than it needs.
- runwhp's kernel initialises most page structures after boot, which commits
  about 4 MiB more with 16 vCPUs (236-252 MiB of a 7852 MiB guest, against
  236-242 MiB).
- A kernel other than runwhp's probes only virtio's drivers asynchronously,
  as WSL's 6.6 panics now and then when the serial port's two drivers probe
  it at once; runwhp's probes all of them so.
- A `--rm` container's files stay in the store's `tmp` until the next runwhp
  sweeps the store, and take their space until then.
- In a privileged `exec`, `/proc/self` names a process the container's
  `/proc` does not have, so `grep x /proc/self/status` fails there; it did in
  iteration 33 too.
- `update` cannot give a running container more CPUs than its VM has, nor
  change the memory of one on another kernel than runwhp's, whose guest
  boots with all its memory.
- nerdctl on Windows sends none of its Linux options to the shim: its
  `--privileged`, `--cap-*`, `--security-opt`, `--ulimit`, `--sysctl`,
  `--pids-limit` and `--device-cgroup-rule` change nothing, and a container
  has Docker's defaults, unless annotated `io.runwhp.privileged=true`,
  which runs it unconfined: nothing between the two. `--read-only` holds. A Linux spec, as ctr writes one, is followed instead, and so is an
  exec's process, its capabilities and no_new_privs; nerdctl's `exec
  --privileged` sets neither, so it runs as the container's processes do.
- The API reports runwhp's own log as `json-file`, Docker's default, as
  docker-py looks for it; it is not Docker's JSON-lines file, so tools
  that read Docker's log files themselves, rather than through the API,
  find nothing.
- Docker Compose and `runwhp compose` hash a service's configuration
  with compose-go versions of their own, which may hash it differently:
  a project brought up by one may be made again by the other's `up`.
- `top` lists the guest's processes, with the guest's PIDs, where
  Docker's lists the host's, and takes `ps` options `-ef` and `aux`
  alone. It runs no `ps`: init reads its `/proc`.
- The API's `update` changes a restart policy, CPUs, a CPU set, a pids limit
  and memory, and refuses a quota of -1. The API has no image search,
  `attach/ws`, checkpoints, plugins or swarm. A classic build, as
  `docker build` makes without buildx, refuses secrets, ssh and
  `--output`; with buildx, BuildKit takes them. Its `--cache-from` reads
  images with runwhp's inline cache, not the layers of any image, as
  Docker's classic builder does.
- A container made without a name, before iteration 21, goes by its short
  ID. One-character names are refused, as Docker 29 refuses them.
- `docker stop` and `docker wait --condition` on a created container
  answer as Docker's do, but the container's VM, already booted, stays up
  until it is started or removed.
- Events about containers that other runwhps change come up to a second
  late, 250 ms while a client follows them, and a container made and
  removed between two looks, by runwhp's own commands, shows no events.
- The API's `system df` gives Docker 29's usage objects and the older
  lists, but not the kernels runwhp's own `system df` counts. Its stats
  give a container's memory used and cached, not the guest's other cgroup
  figures, nor the pids limit.
- The API answers every version from 1.40 to 1.56 with 1.56's shapes; a
  client of an older version may find fields it does not know.
- A healthcheck runs through `exec`'s server, so it needs vsock in the
  guest's kernel, as `exec` does. Each check's result is written to the
  container's state file.
- The network device has one queue pair and no segmentation offload, which
  the link's 65520-byte MTU makes up for in part: 200 MB crosses in about
  0.12 s out of the container, 0.17 s into it and 0.15 s to another
  container on the test machine. A guest's network goes no faster than
  about 1.6 GB/s however many streams, vCPUs or interfaces it has: 4
  streams at once take as long as 4 one after another, so more queues would
  not help.
- A build cache entry has no labels, so a `label` filter on a build prune
  matches none, and `label!` every one. A filtered image prune removes the
  layers of the images it removes and leaves the other layers nothing
  lists, which an unfiltered one removes. `runwhp events`, as Docker's
  CLI, ignores filter keys it does not know, where the API refuses them.
  runwhp has no `login` of its own: `pull` and `push`
  use the credentials `docker login` stored, through Docker's daemon or
  runwhp's Engine API. There is no
  `--insecure-registry`: only registries on localhost, a loopback or a
  private address, or a `.local` name are spoken to over plain HTTP.
- `build` boots a guest for each step that changes files, about 0.1 s a
  step on the test machine, where BuildKit starts a container; a stage's
  steps do not share one. A process runs one guest at a time, so stages
  built at once each take a worker process, which starts in about 80 ms,
  and when none is free `COPY --from` reads its files from a guest of
  their own first and spools them.
- The directories a step makes or changes, a heredoc's file and a
  whiteout keep in the layer the second the step ran, so building the same
  Dockerfile again with `--no-cache`, even with `SOURCE_DATE_EPOCH`, gives
  another image ID if a step leaves one of them, rather than setting its
  time.
- `WORKDIR` makes its directory in the stage's next step that boots a
  guest, not in a layer of its own as BuildKit does, so an image has
  fewer layers than BuildKit's, and its history marks `WORKDIR` empty.
- A `RUN --mount=type=cache` volume is given to one step at a time, so
  `sharing=shared`, the default, waits as `locked` does, where BuildKit
  runs such steps at once; steps that would wait for one another, as a
  server and its client, need `sharing=private` or one step. A `RUN --mount=type=bind` of the
  context, or of a named directory context, shows files `.dockerignore`
  excludes; one of a git or URL context shows its files as Windows holds
  them, without git's modes and symlinks or a tarball's owners, which
  `COPY` keeps.
- `build` takes no `--ulimit` or `--shm-size`, and no `# syntax=` frontend
  but Dockerfile's, whose tag it does not heed: the parser is BuildKit
  0.35.0's. Its steps boot runwhp's kernel, or `RUNWHP_KERNEL`'s, never
  with `--module`.
- A build cache kept elsewhere is in runwhp's own format: runwhp reads no
  cache BuildKit wrote, nor BuildKit one of runwhp's. Its types are
  `registry`, `local` and `inline`, not `gha`, `s3` or `azblob`, and its
  layers gzipped. A `local` cache keeps the blobs of caches written over,
  as BuildKit's does. A cache holds no base image's layers, so a build
  from it needs the base images' registries as well, and one of
  `mode=min` whose earlier stage changed starts over to run the steps
  whose layers it lacks. `ADD` of a URL whose server gives no
  Last-Modified is never cached, there or in the store.
- `--build-context` takes no `oci-layout://`. A directory as `FROM` gives
  history `local source for NAME` and then the steps, where Docker 29's
  BuildKit misaligns them, giving the directory's layer the first step's entry.
- `--ssh default` takes an agent's named pipe, `SSH_AUTH_SOCK`'s or
  OpenSSH's for Windows (untried), or key files; an `SSH_AUTH_SOCK` that
  is a Unix socket, as MSYS's and Git Bash's `ssh-agent` give, is
  refused, as is a key with a passphrase. runwhp serves key files from an
  agent of its own on a pipe only the user can open.
- Git contexts need `git` on PATH, Git for Windows's and MSYS2's tried. A clone checks
  files out with `core.autocrlf` and `core.symlinks` off, and takes modes
  and symlinks from git's index, so a repository's files are git's
  whatever the user's settings; the API's classic build, which gives
  Docker's legacy builder's 0666, gives git's modes too. A git URL over
  plain HTTP that serves no shallow fetch is fetched whole.
- `--output` exports to a directory, a tar file or stdout. A local export
  skips FIFOs and devices, which Windows cannot hold, where BuildKit's
  keeps a FIFO; its files' owners are the user's, as BuildKit's are the
  caller's. `type=image` and `type=docker` record the image as a build
  without `-o` does, ignoring their other attributes, such as `name=` and
  `push=`; `type=oci`, `type=registry` and `type=cacheonly` are refused.
  The API refuses `outputs`, as Docker's classic builder does.
- A container's root shows a `lost+found`, from the ext4 file systems
  of runwhp's layers, where Docker's shows none; a build's `--output`
  leaves it out.
- A RUN step's environment has `HOSTNAME`, which init sets and BuildKit
  does not.
- `push` rebuilds and gzips a layer when no compressed blob runwhp
  remembers for it is in the registry: a layer is remembered by the blobs
  a pull downloaded or a push uploaded, with their registry and
  repository, and push asks the target repository for one, then mounts
  one from another repository of the same registry. So a layer pushed to
  a registry it was not pulled from or pushed to is recompressed, and
  gets a digest of its own, as do the layers of an image built,
  committed, loaded or imported, on their first push. A layer pulled
  before iteration 41 is remembered from its next pull or push; one the
  store had already when an image was pulled, only if its blob's digest
  was remembered already.
- A prune waits for a build or a push to finish.
- `cp`, `export`, `diff` and `commit` on a stopped container boot a guest
  with its storage, about 0.1 s, and hold its lock meanwhile: a `start`
  then is refused as busy, rather than waiting, and `delete` says the
  container is running.
- A container kept from before iteration 15 has the mount points init made
  for it in its writable layer, `/etc/resolv.conf` for alpine with a
  network, say, and `diff` and `commit` show them. Its command is recorded
  whole, so its commit has it as `Cmd`, without an entrypoint.
- `diff` lists changes sorted by path, where Docker's order is a map's.
  Like Docker's overlay2 without `redirect_dir`, it reads a directory the
  container made again as changed, not as deleted and added.
- `cp` resolves a path's symlinks in the container, then opens what they
  lead to: a container changing its files meanwhile can redirect it within
  its own root, as with Docker. A tar copied in that names a path through a
  symlink pointing outside the destination is refused.
- A symlink copied out to Windows needs Developer Mode or an administrator,
  as with Docker's CLI on Windows. Files copied in from Windows are root's,
  0755 for files and directories alike, as go-archive makes them.
- A container's root can move its processes out of the container's cgroup,
  and they are then not paused.
- `commit` writes the container's configuration as go-containerregistry
  writes Docker's, with no `container_config`, no `Domainname` and no
  attach flags. A container made before iteration 19 has no labels of its
  own, and its commit keeps its image's.
- `save` reads layers in a guest it boots for the purpose, about 0.2 s
  before the first byte, and needs vsock in its kernel: runwhp's has it,
  and `save` boots runwhp's, or `RUNWHP_KERNEL`, never `--module`. Layers
  pulled before iteration 14 have no tar metadata, and `save` fetches it
  from the registry they came from, reading each such layer once more,
  through the image's own record or, for an image tagged, committed or
  loaded, any image in the store that has the layer and came from a
  registry; without one, it cannot get it.
- `save` writes about 130 MB/s, for reasons not yet known: a guest four
  times as large does no better.
- A layer whose tar names a file twice, or holds a GNU sparse file,
  cannot be rebuilt byte for byte, and `save` fails on it; none of the
  images checked has either. One whose tar replaces a directory with a
  file, or a file with a directory, fails the pull: tar2ext4 refuses it.
- `load` takes one image of a multi-platform index, `--platform`'s, else
  the host's, else the first; Docker's own store does the same. `import`
  takes no xz and no URL.
- Images of other platforms:
  - The store holds one platform per tag, as Docker's own store does, not
    the containerd store's several. A pull of another platform replaces
    the tag's image, which Docker keeps as `<none>`, and runwhp drops, as
    any pull that moves a tag does.
  - An amd64 container cannot run another platform's programs, where Docker
    Desktop's handlers, registered in its whole VM, let any container run
    them: the emulators go only to the guests of containers of an image
    of another platform, and to the guest whose network such a container
    joins.
  - `tonistiigi/binfmt --install` in a privileged container registers
    handlers in that container's own guest only.
  - arm/v6 runs on QEMU's default ARM CPU, so `uname -m` is `armv7l`, as
    under Docker Desktop's QEMU.
  - The emulators come from Docker Hub on first use, as the kernel does,
    unless `RUNWHP_EMULATOR` names a mirror; with `--pull never`, a run
    that needs them fails if they were never fetched.
  - The emulators take one of a guest's layers, so an image of another
    platform has room for one layer fewer than a native one.
  - The legacy build API, `DOCKER_BUILDKIT=0`, builds a local FROM for the
    platform asked, where Docker's classic builder builds it for the
    image's own.
  - nerdctl's `--platform` is left as it was: linux/amd64 only.
- FreeBSD containers:
  - What they do not take is refused by name; the README lists it. nerdctl
    with FreeBSD images is untried.
  - Listing a host folder of 2,000 files with `ls -lR` takes 0.11 s, against
    0.06 in a Linux container, and writing 200 MB there 0.6 s against 0.3: a
    request of FreeBSD's fusefs carries at most 128 KiB, and it asks for
    each file's attributes by itself. A thread of init's looks for the next
    request for 0.2 ms after each, and a processor of the guest's waits in
    runwhp while the host's file system answers one, as in a Linux guest.
  - `diff` finds a changed file by its change time, and reads no contents, so
    a file that was opened and written with what it held counts as changed.
    Flags that `chflags` sets are in no layer: an image committed or built
    has them only in the store that made it, until its root is made anew.
    Extended attributes of FreeBSD's `system` names, ACLs among them, are in
    none either.
  - A build's steps run in FreeBSD guests even where they only copy files,
    so the first of them needs its base image's root, 1.3 s or more once.
    BuildKit's builder cannot run a FreeBSD step.
  - A FreeBSD container reads and writes a volume that another guest serves
    there, each time, and caches nothing of it but the pages of a file it
    maps or runs, until that is next opened. `flock` locks, which `lockf(1)`
    takes, hold within one container alone, as FreeBSD's kernel does not ask
    for them. It finds the end of a file before it appends to it, so what
    two containers append at the same moment may overwrite each other. What
    other containers change raises no events in it. A disk of FreeBSD's own
    is not served to others while a container has it.
  - A file a program in the container has open, and has read, cannot be
    replaced by a rename on the host until the program closes it, as Windows
    refuses that for any open file. One that is only watched can, a tenth of
    a second after it was opened.
  - A host file a container's program has open and then closed is opened
    anew if another process, which inherited it, goes on using it. If the
    host has replaced or removed the file meanwhile, that process gets
    `ESTALE`, where on Linux it goes on with the old one.
  - The host's changes are replayed for the container's watchers whenever
    one of its processes has a kqueue, though it may be for its connections
    alone, as a web server's is: runwhp does not look at what a kqueue
    watches, which FreeBSD 15 can list. That costs a few requests a change.
  - A program sees its children stopped as `pause` stops the container, if
    it asks to, and a process that is waiting for its disk stops only once
    it has it.
  - DNS on a user-defined network is asked at the network's gateway, which
    `/etc/resolv.conf` names, not at 127.0.0.11. `netstat -r` in a container
    leaves the default route out, as a jail may not see it.
  - A volume that `volume create`, or a compose, made for nobody in
    particular is FreeBSD's once its first FreeBSD container has started,
    though its options do not say so; nothing makes it Linux's again.
  - The kernel is 15.2-RELEASE's, with none of the security patches issued
    for it since: a new build of runwhp's artifact has to bring them, and
    `freebsd-update` in a container does not touch it. Images of 14.3 and
    15.0 run on it; those of a newer release may not.
  - The first `pkg install` in a container takes about two minutes, a minute
    and a half of it `pkg`'s own work on an index of every package's files,
    which it has no setting to leave out. In a build, a cache mount keeps it:
    see [FreeBSD containers](../README.md#freebsd-containers).
  - FreeBSD's UFS never has its disk flush. runwhp flushes a volume's, and
    a kept container's, a second after a write, so if Windows itself stops,
    what was synced in about the last second may be lost, and as the disk
    may then have later writes without earlier ones, `fsck_ffs` may have to
    drop files. This was not tried with a real stop of Windows. A killed
    runwhp loses nothing: Windows has its writes.
  - Making and removing files is slow on a volume or a kept container, as
    each writes its directory at once: 10,000 new files take 3.3 s, where
    a Linux volume takes 0.1. With soft updates they took 0.25, but files
    whose data was synced lost their names when runwhp was killed.
  - What a container deletes gives its space back in whole 64 KiB, aligned:
    small files among others that stay give back nothing until those go too,
    and what was freed of such a cluster is forgotten as the container
    stops. A container kept from before iteration 62 gives nothing back.
  - A root and a volume have 64 GiB unless a volume is given `size`, and
    room for one file per 32 KiB, 2 million in 64 GiB.
  - The first start after a kill checks the file system, 0.75 s in all, and
    about 2.4 s when the image's root is not in Windows's cache.
  - Many started at once start slowly, as each boot flushes the TLBs of all
    its processors some hundred times and waits for the last of them: 12 at
    once, of 4 vCPUs, take 2.7 s against 0.8 of Linux, 24 take 8.7 against
    2.2, and 24 of 16 vCPUs 30 against 8. One alone takes 0.3 s.
  - One started beside containers that keep all the host's processors busy
    takes 0.55 s, as those give way. Beside programs of Windows's own that
    do, it was not measured, and may take the half a minute it took beside
    containers before.
- An image tagged, loaded or imported has no registry digest, as with
  Docker; one loaded or imported without a name is listed as
  `<none>:<none>` and `image prune` removes it unless a container uses
  it.
- `history` gives a layer pulled before iteration 14 its ext4 image's
  size, not Docker's.
- An image's SIZE is that of its ext4 layers, as the store holds them,
  so it differs from Docker's for the same image.
- `system prune` removes every kernel but the one this runwhp boots, so
  a runwhp of another version sharing the store fetches its kernel again.
- `cp`, `export` and `diff` of a created container that waits for a port
  or address a running one has fail, saying what holds it, where Docker's
  work; one that waits for a volume another runs with is served it by that
  container's guest.
- `container prune` stops the VMs of created containers to remove them,
  since a created container's VM is already booted.
- Nothing is pruned on its own: the store grows until a prune or `rmi`.
- Interrupts are edge-triggered only; level-triggered lines and EOI tracking
  are not implemented.
- `top` lists a container's processes with the guest's PIDs, as `docker
  top` lists them with the host's, from runwhp's init, which a container's
  PID namespace does not see.
- `--cgroupns host`, the Engine API's `CgroupnsMode: host`, is warned of:
  the container's cgroup namespace is always its own, rooted at its own
  cgroup, as runwhp's init holds the guest's root. kind and Testcontainers'
  k3s module work with that.
- `--cpuset-cpus` pins the guest's vCPUs, not the threads of the
  container's runwhp that serve its disks and network, which Docker's
  cpuset would hold to the set with the rest of the container. In the
  guest the vCPUs are numbered from 0: `cpuset.cpus` names those, and
  appears only once `update` narrows the set, and there is no
  `cpuset.cpus.effective`. `--cpus` below the set's size gives fewer vCPUs,
  so `--cpus 1 --cpuset-cpus 2,5` has `nproc` print 1, where Docker's
  prints 2, with a quota of one CPU. `update` to a larger set lets the
  vCPUs run on any CPU of it but keeps their number until the container
  starts again, where Docker's grows at once. A container on another's
  network shares its guest, and is refused a set. `--cpuset-mems` is
  checked, not applied: a guest's memory is not placed by NUMA node.
- `--volumes-from` refuses a `--rm` source's anonymous volumes, which are
  directories in its writable layer. The API's inspect gives the copied bind mounts in
  `HostConfig.Binds` beside the container's own, where Docker's lists them
  in `Mounts` alone.
- A new container's writable layer, an ext4 file system of its own, takes
  about 520 kB before anything is written, which `ps -s` and inspect's
  `SizeRw` show, where Docker's shows 0B. `images`' newer view prints no
  colours on a console, where Docker's does.
- `runwhp events`, as the API's, reads the containers' states from the
  store every 200 ms: it gives no `kill` or `stop` events, only the `die`
  that follows, and nothing for a change undone between two looks.
- Commands with Docker's names print Docker's output: scripts that read
  iteration 53's `images`, `stats`, `network ls`, `volume ls` or `system
  df` tables read `--format json` or a template now. `stats` of a named
  container that is not running prints a row of zeros, as Docker's does,
  where it printed nothing. Docker's templates made runwhp's binary
  5.8 MB larger, 34.5 MB, as text/template keeps the methods of every type
  a template may reach.
- The network, the console and the vsock device have one virtqueue, or
  one each way, which every vCPU shares, and whose interrupt comes to one
  vCPU, so the network gains nothing from more vCPUs. The disk of an
  image's layers has a queue for each vCPU, up to 16, as the writable
  layer does.
- Device register accesses other than plain movs, which Linux does not
  make, still go through `WinHvEmulation.dll`, several times slower.
- 200 MB of console output takes either about 1.0 s or about 1.75 s, run to
  run, for reasons not yet known.
- A guest gives back only the RAM it has free in whole, aligned 2 MiB
  blocks. runwhp's kernel compacts its memory once each idle round, which
  gathers most of what a build frees into such blocks, but not the pages
  compaction cannot move, the kernel's own, which stay scattered over the
  RAM the guest booted with. A guest on another kernel without
  compaction keeps more: after a `go build` in a 4 GiB guest freed its
  memory, about 600 MiB of it stayed with the guest.
- `runwhp stats` keeps no history, and shows only running containers.
- A guest gives back its page cache only once it is idle, and gradually:
  a busy container keeps what it has cached, and an idle one keeps 32 MiB.
  A guest that grows is not plugged more for its cache, which memory.high
  holds to what the guest has: a container that reads more files than
  that reads them again from the host, which caches them too.
- A guest that hands the balloon RAM it still uses can make its own VMM
  fault on it, and end its own container.
- A guest's kernel describes all the RAM it boots with, in 1/64 of it,
  which its container holds for as long as it runs, and the memory it has
  plugged while that is plugged. A guest that grows boots on 256 MiB; one
  on another kernel, a volume server's and a helper's boot with all their
  memory: 16 MiB for a volume server's 1 GiB.
- In a container whose guest grows, `/proc/meminfo` shows `-m`, but
  `sysinfo(2)` still gives what the guest has at the moment, 256 MiB at
  first: busybox's `free` takes its total, used and free from it and its
  available from `/proc/meminfo`, and so shows less total than available,
  and glibc's `sysconf(_SC_PHYS_PAGES)`, Python's
  `os.sysconf('SC_PHYS_PAGES')` among its callers, sizes a program small.
  Docker's containers see the host's memory there, which is no better a
  guide. A privileged container that unmounts the view, or mounts a
  `/proc` of its own, sees the guest kernel's file.
- Image layers are read from the host's page cache only on runwhp's own
  kernel, only when they come to 2 GiB or less, and only in the
  container's own guest: a bigger image's, and the layers of a container
  on another's network, which its host's guest takes as a disk added
  while it runs, are read through a disk, and each guest caches what it
  reads of them again. `RUNWHP_LAYER_DAX=1` maps a bigger image's too,
  whose page structures then cost each of its containers 1/64 of its
  layers, 32 MiB for 2 GiB, for as long as it runs.
- The guests of one image map the same physical pages of its layers, as
  Docker's containers on Linux share one page cache, so the CPU cache
  timing channels of shared memory, such as Flush+Reload, which memory
  deduplication between VMs opens too, reach from one container to
  another: a container can learn at cache-line grain what code and data
  of the image another uses. `RUNWHP_LAYER_DAX=0` gives each guest copies
  of its own. The host caches the layer files once either way, which
  tells by timing only whether a block was read lately.
- A layer file a running container maps cannot be deleted or renamed:
  Windows refuses it, and MSYS's `rm` says "Device or resource busy".
  runwhp keeps every layer a container uses, through `rmi -f` and the
  prunes too, so only something outside runwhp meets this.
- A privileged container can make `/dev/pmem0` writable again, which init
  makes read-only, and write to the layers' memory; runwhp then stops its
  guest, "the guest wrote to read-only memory", exit 125, rather than the
  write failing.
- A runwhp's commit, `HOST MEM` in `stats`, leaves out the layer pages its
  guest maps from the host's cache, which Task Manager counts in the
  working set of every runwhp that maps them. The host keeps them once,
  in its file cache, and can drop them when it needs memory.
- A container whose memory is its own gains nothing from the layers being
  read in place, and pays for their page structures: ten idle
  `postgres:17-alpine` containers commit 1768 MiB, against 1746 with the
  layers on a disk.
- A guest that grows is plugged more only as its container crosses
  memory.high, a little under what it has, and is throttled until the
  memory comes, about 0.15 s for each step of 256 MiB or a quarter of what
  is plugged. A container that fills memory faster than that runs slower
  than one whose guest booted with it all: a 3 GB tmpfs fill goes at 1.8
  GB/s rather than 1.9-2.0.
- The guest's clock follows the host's, but only every minute and when
  Windows resumes: a container that sets its own clock, with CAP_SYS_TIME,
  has it put back.
  The resume hook is untested: the test machine's Modern Standby never
  paused a container, and it has no other sleep state.
- With `RUNWHP_CLOCK_SYNC=0`, the guest keeps the CMOS stub's whole
  seconds, up to a second behind the host's clock.
- String port I/O is not handled and stops the VMM with an error.
- The end-to-end tests run only by hand. GitHub's hosted `windows-2025`
  runners do have a hypervisor, as of 30 December 2026, though GitHub does not
  promise it: the `release` workflow runs containers there.
- `cp` of many small files out to Windows takes about 0.9 ms a file, 9.1 s
  for 10,000 on E: (ReFS) and 11.1 s on C:, nearly all of it Defender
  scanning each new file as runwhp closes it, one at a time, however many
  threads close them. Where Defender does not scan runwhp, it extracts the
  same tar in 1.9 s. GNU tar's 2.7 s, given here before, was that of a
  process Defender excluded by name on the machine measured. `docker cp`
  extracts in docker.exe, through go-archive, and is unchanged.
- nerdctl runs Linux containers on runwhp only when told to, every time:
  `--runtime io.containerd.runwhp.v1 --platform linux/amd64 --network
  none`, as nerdctl.toml has no setting for the runtime or the platform.
- nerdctl's own networks, `nat` and CNI's, need HNS and an administrator,
  so its containers run with `--network none`, and get runwhp's network
  anyway, unless annotated `io.runwhp.network=none`. They cannot reach
  each other by name, and nerdctl on Windows has no `-P`, nor `-p` without
  a host port.
- nerdctl on Windows takes `-v` destinations as Windows paths only: the
  shim drops the drive letter, so `C:\data` and `D:\data` are both `/data`.
  It has no `--mount` or `--tmpfs`.
- `nerdctl run -u UID` without a group fails: containerd reads the image's
  `/etc/passwd` through a mount on the host, which Windows cannot make of
  a Linux layer. `-u NAME` and `-u UID:GID` work.
- `nerdctl run -it`, `exec -it` and `attach` need a console, and have not
  been tried in one; `-d -t` has. nerdctl keeps no log of a foreground run
  on Windows, and refuses `-d -i` without `-t`.
- nerdctl's `commit` needs a differ that compares snapshots, which LCOW's
  lacks; its `cp` and `export` are not built for Windows; `stats` gets no
  numbers from the shim, which runwhp's `stats` would give, and nerdctl on
  Windows shows none anyway; `top` lists the shim's pid; `compose` and
  `--restart` are untried.
- A layer pulled by nerdctl is kept by containerd, as containerd's LCOW
  differ converts it, and not by runwhp: `runwhp images` does not list it,
  `runwhp pull` does not share it, and `save` could not rebuild its tar.
  Its ext4 image is at most 128 GiB.
- runwhp's snapshotter gives views no mounts, so no other client of it can
  read an image's files through one.
- `runwhp containerd` runs in the foreground, and nothing starts it at
  logon. Containers outlive it; ended, they wait for it to start again to
  be removed. With its root on a ReFS volume, runwhp's snapshotter exits
  before it serves, for reasons not yet known; on NTFS, as under
  `%LOCALAPPDATA%` by default, it runs.
- The shim boots runwhp's kernel, or `RUNWHP_KERNEL`'s, never with
  `--module`, so not WSL's.
- The shim's containers are records in a runwhp store of their own, which
  `runwhp list` shows with `RUNWHP_ROOT` set to it; runwhp's commands there
  are untried.
