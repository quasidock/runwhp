# Findings

- **Hyper-V enlightenments are required.** With `-hv=false` the kernel cannot
  calibrate its clock, because there is no PIT, HPET, or ACPI timer, and it
  never reaches userspace. With them on, Linux reads the TSC and APIC timer
  frequencies from the hypervisor and needs no legacy timer hardware at all.
- **Devices have to be described through ACPI.** The WSL kernel is built
  without MP-table parsing and without command-line virtio-mmio devices. A
  small ACPI bytecode builder is enough; the alternative is virtio over PCI.
- **The I/O APIC is ours to emulate.** WHP emulates only the local APIC.
  Edge-triggered delivery through `WHvRequestInterrupt` was sufficient for the
  serial port and virtio-blk.
- **`WinHvEmulation.dll` removes the need for an x86 decoder.** Its callbacks
  work from Go through `syscall.NewCallback`. Each memory-mapped access costs
  several round trips, so a real runtime would want a fast path for the common
  instructions.
- **Linux 6.6 reads the CMOS clock even when ACPI says there is none.** Without
  a stub it retries for over a second during boot.
- **Hardware-reduced ACPI without EFI reboots through BIOS real mode.** The
  kernel then executes whatever is in low memory. Passing `reboot=acpi` makes
  it use the reset register instead.
- **The WSL kernel is the wrong kernel to ship.** `virtio_blk` and the virtio
  vsock transport are modules, and the configuration carries much that a
  container guest does not need. Iteration 4 replaced it.
- **Linux 6.18 needs PCI support for ACPI.** Built without `CONFIG_PCI`,
  ACPICA fails to load the tables ("AE_BAD_PARAMETER, During Region
  initialization"), no device appears, and init never reports back. With PCI
  built in, `pci=off` keeps the kernel from probing a bus that is not there.
- **6.18 still reads the CMOS clock** under hardware-reduced ACPI, without an
  RTC driver, so the VMM's stub still sets the wall clock.
- **On AMD Zen, 6.18 reads the FCH at `0xfed80000`** to report why the
  machine last reset. The VMM ignores the unbacked page and the kernel
  carries on.
- **A chrooted process cannot create user namespaces.** The kernel refuses
  `unshare(CLONE_NEWUSER)` when the caller's root is not its mount
  namespace's root, and `pivot_root` fails the same way, so container tools
  inside the container broke. runwhp-init now makes the overlay the real
  root, as `switch_root` does, instead of starting the process in a chroot.
- **LZ4 boots fastest**, even though it makes the largest kernel; see
  [Iteration 4 results](status.md#iteration-4-results).
- **A missing virtio shared memory region must read as length -1.** The WSL
  kernel, built with FUSE DAX, asks a virtio-fs device for its DAX window.
  The transport answered 0, so the kernel tried to reserve an empty region at
  address 0, failed with EBUSY, and dropped the device. runwhp's kernel has
  no DAX and never asked.
- **NT checks the alignment of what it fills in.** A Go byte array has none,
  and `NtQueryInformationFile` then fails with
  `STATUS_DATATYPE_MISALIGNMENT`, which at first looked like a file system
  without WSL's metadata. Every buffer runwhp hands to NT is now 8-byte
  aligned.
- **ReFS file ids are 128 bits.** The 64-bit id a stat reports is a packed
  form, which matches what `FILE_ID_BOTH_DIR_INFO` listings report, but not
  the 128-bit ids of `FILE_ID_EXTD_DIR_INFO` listings, whose low halves are
  small and repeat across directories.
- **An unelevated process can do what WSL does.** It can set WSL's reparse
  points and extended attributes, and delete and rename with POSIX
  semantics, on NTFS and on ReFS alike.
- **`NtQueryInformationByName` stats without opening.** On NTFS it is five
  times faster than an open, a query and a close. It does not follow a link,
  and with `FileStatLxInformation` it returns WSL's metadata too.
- **WHP starts secondary processors itself.** With the local APIC emulated
  by the hypervisor, every vCPU but the first starts out suspended: it
  waits inside `WHvRunVirtualProcessor` until the guest sends it INIT and
  SIPI, then starts in the guest's real-mode trampoline, all without an
  exit to the VMM. runwhp sets `StartupSuspend` in
  `WHvRegisterInternalActivityState` all the same, rather than rely on
  that. Taking a CPU offline and back works the same way. Each vCPU's APIC
  id is its index.
- **WHP leaves the processor topology to the VMM.** It answers CPUID's
  topology leaves (0xB, the core count in 0x80000008, and the sharing of
  the L3 cache) as if every vCPU were a package of its own. Linux then gave
  each CPU a last-level cache to itself, and each secondary CPU calibrated
  its delay loop from scratch, because it had no sibling to copy it from:
  `calibrate_delay_direct()` failed under the hypervisor, and 15 CPUs took
  1.24 s to come up. `WHvPartitionPropertyCodeCpuidResultList2` now
  describes one package of single-threaded cores sharing the L3; it takes
  per-VP entries only once the VPs exist, and fails `WHvSetupPartition`
  with `HV_STATUS_INVALID_VP_INDEX` before. 16 CPUs come up in 12 ms.
- **Hyper-V's paravirtual TLB flushes and IPIs bring nothing measurable
  here.** Asked for `TbFlushHypercalls`, `SyntheticClusterIpi` and
  `ExtendedProcessorMasks`, WHP recommends them to the guest, and Linux
  switches to hypercalls for remote TLB flushes and IPIs. But the build and
  the hashes above ran no faster, compared run for run, so runwhp leaves
  them off.
- **Halted processors never exit.** With the hypervisor's local APIC,
  `hlt` does not exit to the VMM even with interrupts disabled, so the VMM
  cannot tell a guest that halted for good, as after `halt -f`, from an
  idle one.
- **hcsshim's `tar2ext4` cannot make a writable disk.** Every file system it
  writes is marked read-only (`RO_COMPAT_READONLY`), has no journal, uses
  `sparse_super2`, which online resize refuses, and holds only as many
  inodes as its content needs: 16 per group when empty. runwhp formats its
  writable disks itself, as mke2fs would, and `e2fsck -fn` passes them.
- **A new ext4 file system is mostly holes.** With group descriptor
  checksums, groups can be marked as having uninitialized bitmaps and
  zeroed inode tables, and the kernel works them out instead of reading
  them; since holes in a sparse file read as zeros, that is true of every
  inode table. Formatting 64 GiB writes 373 KiB. Without the zeroed flag the
  kernel's lazy init would write 1 GiB of inode tables.
- **`os.File` runs positional I/O one request at a time on Windows.** Its
  `ReadAt` and `WriteAt` hold a lock for the whole call, and a handle opened
  for synchronous I/O makes Windows serialize requests on it as well. With
  an overlapped handle and an event per request, four goroutines read
  cached 4 KiB blocks 1.5 times as fast as one, where `os.File` gets
  1.6 times slower.
- **NTFS gives a sparse file's space back in 64 KiB units, ReFS per
  cluster.** `FSCTL_SET_ZERO_DATA` on a 4 KiB range of a sparse file on NTFS
  frees nothing; on ReFS, with 4 KiB clusters, it frees the range. NTFS also
  allocates 64 KiB at a time, so a new 64 GiB volume, whose metadata is
  scattered over a few dozen places, takes about 3 MiB there. runwhp asks
  the guest to discard in 64 KiB units.
- **Deleting a sparse file takes about 4 ms** on both NTFS and ReFS, even
  when little of it was written: most of what the scratch disk adds to a
  run.
- **Windows deletes a delete-on-close file when the process holding it is
  killed**, and will not rename a directory holding a file open without
  `FILE_SHARE_DELETE`. The first makes a killed runwhp leave no scratch
  disk behind, the second lets `volume rm` move a volume aside whole or
  find it in use, with no lock files.
- **Freezing a journaled ext4 file system leaves it clean** without
  unmounting it: `FIFREEZE` writes back its data, empties its journal and
  clears `needs_recovery`, whoever still has it mounted. Unmounting cannot
  be counted on in a container, which may have copied its mounts into
  namespaces of its own.
- **Handing every disk request to another thread made a single reader 40%
  slower.** The vCPU halts while it waits, and waking it for the
  completion, as well as the thread that does the I/O, cost about 86 µs
  per request: reading the Go toolchain out of an image took 5.0-5.3 s
  instead of 3.4-3.9 s. Workers spinning for the next request made it
  worse. Serving the first request of each notification on the vCPU that
  sent it, after letting go of the device's lock, brought one reader back
  to 3.8-4.1 s and made four readers faster than either.
- **A freeze waits for three RCU grace periods**, one per level it freezes,
  and in an idle guest each takes tens of milliseconds: a volume added
  about 60 ms to a run. Init asks for expedited grace periods just before
  freezing, once the container is gone, and a volume adds 10-20 ms.
- **Debian's images already skip most fsyncs.** Their dpkg is configured
  with `force-unsafe-io`, so overlayfs's `volatile`, which drops the
  writable layer's syncs, gains only about 5% on `apt-get install`.
- **Windows will not replace a file someone has open, unless they share
  delete and the rename has POSIX semantics.** `os.Rename`, `MoveFileEx`
  underneath, fails with access denied over a file another process has
  open, whether or not that process shares delete. A rename through
  `FileRenameInfoEx` with `POSIX_SEMANTICS` and `REPLACE_IF_EXISTS`
  succeeds if the reader opened with `FILE_SHARE_DELETE`, which `os.Open`
  does not ask for, and fails with a sharing violation otherwise; both on
  NTFS and on ReFS. runwhp reads container records sharing delete, and
  replaces them with a POSIX rename.
- **A reservation is only as good as what it points at.** Container names
  are files in the store's `names` directory, made with exclusive
  creation. With the name taken before its container's record was in
  place, another runwhp found a name pointing at nothing and took it as
  abandoned: on ReFS, two of eight concurrent creates got the same name.
  runwhp now reserves a name once the record exists, and writes the name's
  file aside and hard-links it into place, so that no one reads it empty.
- **Leaving a job object needs the job's leave.** A process started with
  `CREATE_BREAKAWAY_FROM_JOB` from a job without `BREAKAWAY_OK` fails to
  start with access denied, and without the flag it dies when a
  kill-on-close job is closed. With `BREAKAWAY_OK` the flag is enough, and
  with `SILENT_BREAKAWAY_OK` every child leaves the job unasked. runwhp
  asks to break away, and starts the background runwhp inside the job,
  with a warning, when it may not. Starting it, until it reports on an
  inherited pipe, takes about 12 ms.
- **go-winio's dial sleeps 10 ms when the pipe is busy.** `DialPipe`
  retries `ERROR_PIPE_BUSY` every 10 ms, and a listener makes its next
  instance only once the previous one is accepted, so a dial right after
  another can cost 10 ms. Against a server that is ready, a dial and one
  request take about 100 µs, and a request on an open connection 25 µs.
- **Closing a pseudo console twice corrupts the heap.** A second
  `ClosePseudoConsole` of the same handle ended the process with
  `STATUS_HEAP_CORRUPTION`.
- **Keeping a record is cheaper on ReFS, removing one cheaper on NTFS.**
  Making a container's record, a few small files written in the store's
  `tmp` directory and renamed into place, takes 3-5 ms on NTFS and 1-3 ms
  on ReFS; replacing its state 1-3 ms and 0.5-1 ms; removing it 2-3 ms and
  6-8 ms.
- **Linux takes a virtio socket device described in ACPI like any other.**
  The guest's virtio-mmio driver binds its vsock transport to a device
  with ID 19 and a `guest_cid` in its configuration, with no feature bits
  offered: stream sockets are then assumed. WSL's kernel builds that
  transport as modules, `vmw_vsock_virtio_transport_common.ko` and
  `vmw_vsock_virtio_transport.ko`, and their names sort against their
  order of loading, so init tries modules that failed again for as long as
  others load.
- **The hypervisor fills in its page tables one page at a time.** A guest's
  first touch of each 4 KiB page of RAM traps into the hypervisor, which
  then maps it, at about 7.6 µs a page on the test machine, whether or not
  the host already has the page. Linux writes a page descriptor for every
  page of RAM as it boots, 1/64 of it, so an 8 GiB guest spent 250 ms on
  that alone. `WHvAdviseGpaRange` with its populate advice fills in a
  range at once: about 0.2 ms for 2 MiB, mostly zeroing it, and the same
  boot step took 22 ms. runwhp populates each 2 MiB chunk as it maps it.
- **Mapping guest memory costs by its size.** `WHvMapGpaRange` took about
  18 ms per GiB, so mapping 8 GiB before the guest started took 140 ms.
- **An access to an unmapped address always reaches the VMM.** With guest
  RAM reserved but neither committed nor mapped, every first touch of a
  chunk exits as a memory access; committing, mapping and populating the
  chunk and running the instruction again is all it takes. The Hyper-V
  pages the guest's kernel places in its RAM, the hypercall page and the
  reference TSC page, work wherever they land.
- **Decommitting behind a live mapping needs a populate to undo.** With
  `GpaAccessFaultExit` set, a guest touching a page whose host memory was
  decommitted while its chunk stayed mapped exits as a memory access.
  Committing the page again was not enough: the guest faulted again at the
  same address until the page was also populated. That would let runwhp
  give back free blocks smaller than a chunk, but each 4 KiB page the
  guest then touched again faulted, at about 0.45 ms each, so runwhp gives
  back whole chunks only.
- **Two more steps wait for RCU grace periods.** Mounting the cgroup
  hierarchy waited 13-16 ms for one, and the balloon's driver about as
  long as the kernel shut it down, unregistering free page reporting.
  Expedited, each takes well under a millisecond. Expediting grace periods
  for the whole of init's setup was no faster than for those two steps.
- **With RAM above 4 GiB, Linux sets aside bounce buffers.** x86 zeroes
  64 MiB of them at boot for devices that cannot reach high memory.
  No runwhp device needs them, and `swiotlb=noforce` keeps them away.
- **virtio-mmio numbers only the queues a driver uses.** With free page
  reporting the only balloon feature, Linux sets up the inflate, deflate
  and reporting queues as 0, 1 and 2, skipping the statistics and hinting
  queues without leaving gaps.
- **Free page reporting reports in rounds.** Two seconds after RAM is
  freed, the guest's kernel reports free blocks of the reporting order or
  larger, 32 to a request, and only part of what is free each round: 3 GiB
  a guest freed came back in seven rounds over about 14 s. Without huge
  pages, the default order is the page block's, 4 MiB here; runwhp asks
  for 2 MiB, its own unit, which left a little less behind.
- **What the guest keeps ends up everywhere it has been.** After a 4-vCPU
  `go build` in a 4 GiB guest, with its page cache dropped, the guest had
  4 GiB free but runwhp still held about 870 MiB, against 230 MiB before
  the build: some 400 MiB of the guest's free RAM was in blocks smaller
  than 2 MiB, with the pages it kept, mostly its kernel's own, scattered
  over every chunk the build had used. Compaction, built into a test
  kernel and run once the guest was idle, moved little: kernel pages do
  not move.
- **Go's monotonic clock steps by about 100 µs on Windows.** Of a million
  pairs of `time.Now()` calls, all but eleven read the same time, and the
  smallest step was 96 µs. `QueryPerformanceCounter` counts in 100 ns and
  costs about 60 ns a call, so runwhp times exits with it.
- **WinHvEmulation spends most of an MMIO exit translating an address.**
  For each access it emulated, it read 31 registers (0.5 µs), wrote 18
  (0.4 µs) and translated the instruction's virtual address (4-7 µs),
  around a device access of 1.3 µs: 10 µs an exit at boot, 15-20 µs under
  I/O. Every access the guest's kernel made, in a boot and under I/O, was a
  plain mov between a register and memory (`89`, `8B`, `8A`, some with REX),
  whose bytes come with the exit, and decoding it in Go takes one or two
  register calls: 2.3 µs an exit.
- **A network frame over several receive buffers has to arrive whole.**
  With mergeable buffers, the first buffer's header says how many the frame
  takes. runwhp published each buffer as it filled it, and a guest polling
  the ring on another vCPU could find the first before the rest; Linux then
  drops the frame ("buffers missing", counted as a length error on eth0).
  About 120 frames of 200 MB were lost so, and the host's stack retransmitted
  them, with backoff: downloads through host-gateway took 0.7-6.6 s, and
  once stalled for minutes. Published together, they take 0.6-0.75 s.
- **Most of a small FUSE request was the vCPU waiting to be woken.** Of
  about 190 µs per 820-byte write to a bind mount, Windows took 18 µs and
  the three MMIO exits, through the emulator, 55 µs. Serving the request on
  the vCPU that sent it, as blk does, took the write to about 140 µs, the
  fast path to about 100 µs, and the rest of this iteration's changes to
  about 85 µs.
- **EVENT_IDX matters for the network, not the console.** With it, a
  200 MB upload took 30-45% fewer interrupts and a download 60% fewer, and
  the guest no longer notified the device each time it posted receive
  buffers (256 times a boot before). Console output made as many exits
  either way; it takes either about 1.0 s or about 1.75 s for 200 MB,
  run to run, with or without it.
- **Checksum offload is worth little with 64 KiB frames.** With the
  guest leaving its checksums partial and the stack trusting them, a
  200 MB upload took 0.37-0.39 s instead of 0.41-0.59 s and a little less
  system time in the guest; a download took as long. gVisor decides for
  each packet whether to compute a checksum, from the link's capabilities,
  so they can follow the guest's driver.
- **FUSE's writeback cache gathers small writes as a disk would.** On a
  delegated bind mount, 20 MB written in 820-byte pieces went to the host
  as 44 FUSE writes, with 13 setattrs for the times, and took 0.13 s
  instead of 2.4 s. The kernel then trusts its own size and times for the
  files it caches: after the host replaced a file the container had read,
  the container still read the old contents, and its append wrote back the
  whole page over the host's change. A file left open reached the host
  within a few seconds, well before the 30 s the kernel allows.
- **The container could end its own VM.** It runs as root with every
  capability, in init's PID namespace. `reboot -f` reset the VM with no
  exit status, and `halt -f` and `poweroff -f` left it running until
  Ctrl+C, the second because the ACPI tables offered no power-off.
  busybox's `reboot` without `-f`, like `kill -TERM 1`, signals PID 1: Go
  then ended init, and the kernel panicked; `halt` sends SIGUSR1, which
  Go ignores when nothing listens. Dropping CAP_SYS_BOOT from init's
  bounding set, on every thread with `AllThreadsSyscall`, keeps it from
  every process init starts while init keeps it for its own reset.
- **Hardware-reduced ACPI powers off through two FADT registers and
  `\_S5`.** With the sleep control and status registers in the FADT and an
  `\_S5` package in the DSDT, the kernel reports `ACPI: PM: (supports S0
  S5)` and `poweroff -f` writes SLP_EN with sleep type 5 to the control
  register. The kernel then also prepares S5 before every reset, which
  costs about a millisecond.
- **The guest's clock starts 0-1 s behind and stays there.** The kernel
  reads the CMOS stub once, in whole seconds, so a guest's offset from the
  host is a sawtooth over the second it booted in: -0.94 to +0.10 s over
  eight runs. Idle for 45 minutes, it moved by no more than the 100 ms an
  `exec` takes to read it: the reference TSC page keeps time with the
  host's.
- **A time stamped as the console takes it arrives in under 0.5 ms.** Over
  120 messages a second apart, init found the host's time 0.01-0.47 ms
  ahead of its own, idle and with four vCPUs busy alike, after the first
  step at boot. Init leaves offsets under 1 ms alone, and slews up to
  20 ms, what the kernel's 500 ppm makes up within a minute.
- **`ADJ_NANO` is sticky.** Stepping the clock with `ADJ_SETOFFSET |
  ADJ_NANO` sets `STA_NANO` in the kernel's status, and from then on
  every `adjtimex` caller gets nanoseconds in `tv_usec`; busybox's
  `adjtimex` printed `tv_usec: 678660900`. Init steps in microseconds.
- **Modern Standby here does not pause a container.** The test machine
  offers only S0 low power idle, network connected, and no hibernation.
  It entered Modern Standby on its own twice while containers ran, for
  20 minutes and then for hours, but nothing stopped: a detached
  process logged every 30 s throughout, Windows' unbiased interrupt
  time, which leaves out sleep, kept pace with its interrupt time, and a
  guest's clock stayed where it was against the host's. No suspend or
  resume notification came through
  `PowerRegisterSuspendResumeNotification` either. A real suspend, and
  so the resume hook, could not be tried here.
- **Windows corrects its own clock, and a guest left alone does not
  follow.** The Time Service stepped the host's clock back 1.286 s
  against time.windows.com; iteration 10's guest, 0.2 s behind before,
  was 1.1 s ahead from then on, while one syncing every minute stayed
  within 50 ms.
- **A layer a guest has open cannot be removed, or moved aside.** Guests
  open layers for reading, shared only with readers, and `os.Remove` and
  `os.Rename` of one then fail with a sharing violation, on NTFS and on
  ReFS alike, while the guest carries on. A prune relies on it: it never
  has to know which layers running guests hold, and skips any it cannot
  remove.
- **`LockFileEx` is a cheap store-wide lock.** Opening the store's lock
  file, locking a byte of it shared, unlocking and closing it took about
  0.1-0.14 ms on NTFS and 21 µs on ReFS, averaged over 1,000. Any number of
  processes hold it shared at once; an exclusive lock waits for them all,
  and is granted the moment the last holder is killed: Windows releases a
  process's locks however it ends.
- **Without that lock, a prune races pulls and runs.** With the shared
  holds taken out, `image prune` in a loop removed the layers of an image
  being pulled, between their conversion and its record, both times, and
  `image prune -a` broke one or two of twelve runs pulling the image it
  removed. With them, neither happened.
- **An image record's configuration is not the blob.** Records are written
  with `json.MarshalIndent`, which re-indents an embedded raw message, so
  the configuration's hash is not its digest, and not the image ID Docker
  shows: Docker 29.10's ID for `alpine:3.20` is the configuration's
  digest, `bf8527eb`. Compacting the record's copy gave it back for
  `alpine:3.20` and `python:3.12-slim`, but would not for a configuration
  with characters JSON escapes for HTML, so a pull now records the digest
  the manifest names.
- **Layer files are not sparse.** tar2ext4 writes every block, so the 54
  layers in the test machine's store took the 2.3 GB on disk their sizes
  say.
- **Pulls of one image at once collided.** Every pull wrote its record to
  the same temporary file, and readers did not share delete; eight
  goroutines recording one image while others read it failed 64 of 80
  writes. Image records are now written as container records are.
- **The end-to-end tests had filled the test machine's store.** Of its 147
  image records, 137 were images two tests served from registries of their
  own on a random port, one record per run. And Docker Hub allows 100
  anonymous pulls an hour, which the new tests, each pulling into a store
  of its own, used up within a few runs; they now pull from a registry in
  the test process, fed once from Docker Hub.
- **A log can be rotated under its readers.** A file a reader holds open
  through `storefile.Open`, which shares delete, can be renamed, renamed
  again and removed, on NTFS and on ReFS: the name goes at once, and the
  reader goes on reading what it had to its end. Rotation needs no help
  from `logs -f`.
- **A lock can be handed to another process.** Made inheritable and passed
  in a child's handle list, the handle of a container's lock, opened with
  no sharing, keeps the container locked after the parent closes its own
  and exits, and nobody else can take it until the child lets it go.
- **Docker 29.10's own rules settled the edge cases.** `logs -t` prints
  nine digits of fraction; `--tail` counts the lines of both streams, a
  last line without its newline included; `wait` on a restarting
  container waits for its next run to end; `start` of one does nothing;
  and a container sent `kill -s HUP`, which it trapped, then exiting by
  itself later, was not restarted: any kill counts as stopping it by
  hand. `--rm` with `--restart` exits 125.
- **A rotated log can start in the middle of a line.** With a million
  numbered lines rotated at 1 MiB, `logs` began with the end of a line
  whose start was in the file dropped. A file's header now says which
  streams it starts in the middle of a line of, and a reader starting
  there skips to the next line.
- **The guest's process could beat the clock.** On iteration 12's build,
  with one vCPU, the guest's clock was more than 50 ms off the host's as
  the process read it in 1 of 50 runs: init set it on another goroutine,
  and nothing waited for it. Init now waits for the host's first time,
  which comes as it opens the control port, and was off in none of 100.
- **Writing a line at a time is slow.** `logs` wrote each line of a log
  with a write of its own, and formatted each line's time: 89 MB of short
  lines took 4.0 s to print, 12.4 s with `-t`. Buffered, 0.46 s and
  0.56 s.
- **50 boots in one process leak nothing measurable.** A container
  restarted every 10 ms, `true` in a 512 MiB guest, left its runwhp with
  206 handles and 112 MiB committed after 10 restarts, and 212 handles and
  94 MiB after 50.
- **tar-split gives layers back byte for byte from what ext4 keeps.** The
  layers of alpine:3.20, busybox:1.36, debian:12, nginx:alpine,
  postgres:17, node:22, golang:1.26 and python:3.12-slim, 44 in all,
  rebuilt from their tars' metadata and their files, looked up by name as
  tar2ext4 stores them (`path.Clean("/"+name)`, the last entry for a name
  winning), hashed to their diffIDs, padding after the end-of-archive
  marker included; no layer named a file twice. The metadata, gzipped,
  is 0.1-0.4% of a large layer's tar, a few hundred bytes for a small
  one: 2.0 MB for node:22's 1.16 GB, 326 KB for python:3.12-slim's
  124 MB. tar2ext4 writes regular files' contents as the tar holds them,
  and Go's tar reader, which it uses, expands GNU sparse files, which
  would not rebuild; none of these images has one.
- **In series, keeping the metadata made pulls 35% slower.** tar-split
  passes the tar on through a pipe of its own while it parses it, so
  converting, hashing and parsing took turns: pulling golang:1.26 from a
  local registry took 4.6-4.7 s instead of 3.3-3.5. Fed the same 1 MiB
  chunks on goroutines of their own, they run at once, and the pull
  takes 2.7-3.3 s, decompressing included.
- **Docker 29.10's save is an OCI layout plus manifest.json.** With the
  overlay2 store, as WSL's Docker has it, IDs are configuration digests,
  as runwhp's are. The archive holds each layer as a plain tar named by
  its diffID, the configuration, an OCI manifest, index.json, with
  containerd's name and the tag as annotations, manifest.json with
  `LayerSources`, oci-layout, repositories, and a legacy v1 JSON blob no
  loader needs. A repository given without a tag saves every tag of it;
  an image given by ID is saved with `RepoTags: null` and loads as
  `Loaded image ID: sha256:...`. `import` prints the new ID, its history
  says `Imported from -`, `-c RUN` is refused as "not a valid change
  command", and `docker tag` gives the new name no digest in
  `images --digests`.
- **runwhp's save gives Docker's blobs.** Saving alpine:3.20 gave the
  same layer, configuration and OCI manifest, byte for byte, as Docker
  29's save of it, and Docker loaded runwhp's archives of alpine and
  python:3.12-slim with their IDs and ran them; runwhp loaded Docker's
  with Docker's IDs.
- **Docker's layer size counts symlinks.** Docker sizes a layer by walking
  its directory, so a symlink adds the length of its target: alpine's
  layer is 7807582 bytes to Docker, and 7802737 summing its files. runwhp
  reads the targets from the tar's headers in the metadata.
- **A record's configuration can be compacted back to its blob**, for
  alpine and the other registry images on the test machine, which have
  compact, unescaped configurations. But a record written before this
  iteration lacks its layers' metadata too, which only the registry can
  give, so save fetches the blob with them rather than trust a
  reconstruction.
- **Docker 29.10's diff, on WSL, is its naive diff.** WSL's kernel has
  `redirect_dir`, so overlay2 compares the container's root with its
  image's, walking both, and lists the changes in a map's order. It lists
  the mount points of volumes and the working directory (`A /data`,
  `A /anon`, `A /newdir`), but not `/proc`, `/sys`, `/dev`, the `/etc`
  files it binds or `.dockerenv`, which its init layer holds. A directory
  whose times alone changed is not listed (`touch /root`), though it is
  copied up and goes into a commit's layer; one deleted and made again is
  `C`, with its new files `A`.
- **Docker's commit keeps the container's whole configuration**: hostname,
  attach flags, environment, command and entrypoint, working directory,
  user, labels, exposed ports, anonymous volumes and stop signal, as
  `config`, and before `-c` changes as `container_config`, beside the
  container's ID. Its history entry's `created_by` is the command without
  the entrypoint, with `-a`'s author and `-m`'s comment. A container that
  changed nothing gets no layer, and an `empty_layer` entry. An anonymous
  volume's directory goes into the layer, its files do not. `commit` prints
  the new ID; untagged, the image is `<none>`.
- **Docker's cp, from a console-less caller, says nothing**: `quiet` is
  whether stdout is a terminal. Files copied in keep the tar's owners
  unless `-a` gives them the container's user's. A copy onto a symlink in
  the container follows it. A read-only volume refuses with `mounted volume
  is marked read-only`, a missing source with `Could not find the file
  /nope in container NAME`, and a file named as a directory with `lstat
  /d/f1/: not a directory`. A stopped container's volumes and bind mounts
  are copied into and out of.
- **Docker's pause thaws on kill.** `kill -s TERM` on a paused container
  delivers the signal and the container exits; `exec`, `attach` and `rm`
  without `-f` are refused while it is paused, and `ps` shows `Up 1 second
  (Paused)`.
- **go-archive would grow init by 1.42 MB**, to 4.19 MB from 2.77 MB, with
  `TarWithOptions`, `Untar`, `TarResourceRebase` and `ChangesDirs` linked:
  its tars always pass through its compression, zstd, bzip2 and gzip, and
  its logging brings logrus. A run of alpine's `true` took 183-193 ms
  with it, against 182-216 ms without, over eight runs. Init writes and
  reads tars itself instead, as go-archive does, byte for byte; its tests
  check it against go-archive.
- **A volatile overlay leaves its mark when unmounted cleanly**:
  `work/incompat/volatile/dirty` stays, and overlayfs refuses to mount on
  that work directory again until it is removed.
- **What lands in the writable layer today**: for alpine with a network,
  `/etc/resolv.conf`, which alpine lacks; for busybox, `/etc/hostname`,
  `/etc/hosts`, `/etc/resolv.conf`, `/proc` and `/sys`; with volumes and a
  working directory, their mount points, as with Docker. The upper
  directory itself carries `trusted.overlay.uuid` and, once something is
  copied up, `trusted.overlay.impure`.
- **cgroup v2's freezer freezes a busy shell loop in about 13 ms**, in a
  WSL Docker container; a process started with `CLONE_INTO_CGROUP`, as Go
  does with `SysProcAttr.UseCgroupFD`, lands in the cgroup at once.
- **Docker loads runwhp's commits.** An image committed from an alpine
  container and saved by runwhp loaded into Docker 29.10 with runwhp's ID,
  ran, and showed the commit in its history; the save fetched the tar
  metadata of alpine's layer, pulled before iteration 14, through alpine's
  record.
- **containerd 2.4.2 run unelevated locks itself out of a root it makes.**
  It makes `root` and `state` for Administrators and SYSTEM alone, which an
  unelevated user's token cannot open, and every plugin then fails with
  "Access is denied"; directories made beforehand keep the ACL they
  inherit, and work. The CimFS snapshotter fails to start unelevated,
  formatting its scratch disk needing a privilege, and its failure fails
  the metadata store and everything on it; with it disabled, containerd
  starts in 0.02 s.
- **containerd's LCOW pieces need no privilege.** Its windows-lcow differ
  converts a layer with hcsshim's tar2ext4, as runwhp does, into an ext4
  image with a VHD footer, `layer.vhd`, and grants the Virtual Machines
  group read access, which the file's owner may. Its snapshotter makes a
  container's `sandbox.vhdx` by copying `scratch.vhdx` from its root, and
  only when that is missing runs runhcs, which needs an administrator; an
  empty one serves. runwhp boots the layer images as they are: alpine and
  two layers converted so, one with a whiteout and one with an opaque
  directory, read as runwhp's own conversions do.
- **nerdctl 2.4.2 mounts every image it runs on the host**, a view of its
  snapshot, with `mount.All`, which on Windows takes Windows layers alone:
  windows-lcow's mount fails there, and an empty list of mounts passes.
  containerd 2.4.2, deleting a task's bundle, unmounts its `rootfs`
  directory with bindfilter, which an unelevated process may not call,
  unless the directory is missing; and renaming the bundle fails while a
  process has it as its working directory.
- **nerdctl's spec for a Linux image on Windows** has the process as for
  Linux, a numeric user, the image's PATH and an empty `HOSTNAME` without
  `--hostname`, but memory and CPUs in `windows.resources`, no `linux`
  section, `-v` destinations as `C:\data` and an image's VOLUME as `\data`,
  and the hostname, the network and the mounts' kinds in annotations.
  `-p` with `--network none` lands in `network-config.json` in the
  container's state directory, with `0.0.0.0` when no address is given.
  nerdctl dedupes a `-v` on an image's VOLUME by destination, which on
  Windows it writes two ways, and so asks for both. `run -d` logs through
  `binary:///…/nerdctl.exe?_NERDCTL_INTERNAL_LOGGING=…`; foreground runs and
  exec give named pipes nerdctl serves. containerd asks a shim `-info` for
  the deprecated `runtime-allow-mounts` annotation, and logs an error if
  it gets no RuntimeInfo.
- **Linking containerd's API costs runwhp.exe 10.6 MB and no time.** With
  ttrpc and the task and event APIs it grows 8.6 MB, to 29.2 MB, from
  their generated gRPC code; with the LCOW snapshotter and gRPC's server,
  10.6 MB. `list -q` started in 35-39 ms either way, and `run --rm alpine
  true` took 175-225 ms. The shim is a binary of its own, so runwhp.exe
  stays as it was.
- **BuildKit's Dockerfile packages cost runwhp.exe half a megabyte.**
  Its parser, instructions, shell and linter packages, from buildkit
  v0.35.0, added 447 KB, and no measurable time to `list -q` or `run`;
  the module brought grpc 1.85.0, x/sys 0.50.0 and patch releases of
  ttrpc, klauspost/compress and x/net, under which the shim and its
  nerdctl tests are unchanged.
- **How Docker 29's BuildKit writes an image**, over a corpus in
  `out/check17/df`. Each history entry has the comment
  `buildkit.dockerfile.v0`; RUN, COPY and ADD entries end in
  ` # buildkit`, and RUN's list every argument in scope, as
  `RUN |2 A=1 B=bee /bin/sh -c ...`, proxy arguments a stage declares
  included; COPY's leave out `--from`, `--link` and `--checksum`.
  WORKDIR is a layer, its directory owned by the user then in effect. A
  layer's entry is dated when that layer was first made, so even
  `--no-cache` gave the same image ID; an entry with no layer takes the
  first new layer's time, or the time of the layer before it. RUN steps
  have the hostname `buildkitsandbox`, and their layers no mount points,
  hosts or resolv.conf. A cache mount starts 0755 and root's, or as its
  `uid`, `gid` and `mode` say.
- **BuildKit's COPY into a tree that is there** makes missing parents
  0755, owned as `--chown` says, and dated now; leaves a directory that
  is there its mode and owner, giving it the source's time; follows a
  symlinked source and a symlinked destination; takes `--chown=1000` as
  1000:1000, and a name from the image's own passwd and group files;
  refuses names with `--link`; keeps owners copying `--from` another
  stage, but not on the destination directory itself; and unpacks ADD's
  tars with their owners, unless `--chown`. A URL lands 0600, dated by
  `Last-Modified`.
- **BuildKit's client sends files from Windows** owned by root, 0755,
  read-only ones 0555, with their times, hidden ones too, symlinks as
  symlinks, and refuses a junction: "invalid file request".
- **A process runs one WHP partition with memory at a time.** A second
  partition, made while the first runs, fails to map its memory:
  `WHvMapGpaRange` returns HRESULT 0xC0370008 at its first chunk. So a
  build cannot read another stage's guest while its step's guest runs,
  and COPY --from spools what it copies first.
- **klauspost's gzip at its default level** compresses an 81 MB layer of
  python:3.12-slim to 39.3% at 113 MB/s, against compress/gzip's 38.0%
  at 40 MB/s, about as fast as save rebuilds a layer; push uses it.
- **How Docker 29's user-defined networks behave**, recorded in WSL:
  subnets from 172.18.0.0/16 on, past those in use; addresses handed out
  lowest free first as containers start, and given back as they stop;
  random MAC addresses. Only running containers keep a network from being
  removed, and one whose network is gone fails its start with "network ID
  not found". The embedded DNS at 127.0.0.11 answers a container's name in
  any case, its aliases, its 12-digit ID, its hostname and NAME.NETWORK,
  every holder of a shared alias, and PTR as NAME.NETWORK., with a TTL of
  600; resolv.conf has `options ndots:0`, and /etc/hosts names the
  container at each of its addresses. A container on two networks routes
  through the one whose name sorts first, though which is `eth0` varies.
  `network connect` works on a created container, and twice is no error;
  `--ip` outside the subnet and on `bridge`, aliases on `bridge`, `bridge`
  or `none` with a network of the user's, and connecting a `none`
  container are refused, with the texts runwhp now gives. Broadcasts reach
  the other containers, and a ping between two takes 0.1 ms.
- **Named pipes carry frames between processes at GB/s when writes are
  batched.** Between two Go processes with go-winio, frames of 1514 bytes
  went at 2.9-4.0 GB/s through a 256 KiB buffered writer and 0.6 GB/s a
  write each, 66-byte ones at 7-9 million a second and 0.6 million; 64 KiB
  frames at 3.5-5.7 GB/s and 1.5-2.4 GB/s. Message mode was no faster
  than byte mode, and 1 MiB pipe buffers helped only unbatched large
  frames. A 100-byte round trip took 30-40 µs. Go's monotonic clock on
  Windows ticks every 0.5 ms, so times shorter than that are measured over
  many rounds.
- **Linux names virtio-mmio network devices in the order they are
  given**, eth0 first, on runwhp's kernel and WSL's alike, and three of
  them cost nothing measurable at boot: init configures each by its MAC.
- **virtio-net's header must travel with a frame between guests.** A
  Linux guest that takes `VIRTIO_NET_F_CSUM` leaves TCP and UDP checksums
  partial, the pseudo-header's sum in the field, with `NEEDS_CSUM` and
  where to finish it in the header; runwhp dropped the header, which the
  host's stack never needed. A frame for another guest goes with the
  header's flags, to a guest that takes `GUEST_CSUM` as they are, and to
  one that does not finished by the device.
- **WSL's vEthernet sits in 172.20.48.0/20 on the test machine**, and the
  Wi-Fi in 192.168.2.0/24: the pools those overlap, 172.20.0.0/16 and
  192.168.0.0/20, are skipped, as a subnet over the host's would hide its
  network from the containers.
- **A file held open without FILE_SHARE_DELETE is a lease that dies with
  its process.** Opening it for DELETE fails with a sharing violation
  while its holder lives, and succeeds once it has gone, however it went,
  while readers that share delete can read it all along. An endpoint's
  address so goes back to the network the moment its runwhp is killed.
- **How Docker Compose 5.8 runs a project**, recorded with Docker 29.10 in
  WSL. Progress goes to stderr, a line each when it is not a console, with
  a space before and after: ` Container c19-db-1 Started `. up creates
  every container in dependency order, then starts them, printing
  `Waiting` and `Healthy` for each `service_healthy` dependency on every
  up. Containers are labelled with the project, the service, a container
  number, `oneoff`, a `config-hash` of the service less its build, scale,
  pull policy, profiles and dependencies, the image's ID, `depends_on` as
  `name:condition:restart`, the working directory, the config files and
  Compose's version; networks and volumes with their key, the project and
  a hash. A service's containers are aliased by the service's name; a
  one-off, `PROJECT-SERVICE-run-HEX`, by its own name only, with a 64-digit
  slug label. A network or volume of that name made outside compose is
  used, with a warning, and `down -v` skips such a volume. Attached up
  prints `Attaching to a-1, bb-1`, each line as `NAME  | line` padded to
  the longest name, a container's stderr to its own stderr, and
  `\r\e[Kbb-1 exited with code 3` as each stops; Ctrl+C gives exit 130,
  `--abort-on-container-exit` the exiting container's code, and an up of
  services that all exit gives 0. `logs -f` keeps following after the
  containers stop. Error texts, column layouts and project-name
  normalisation (lowercase, other characters dropped) are in
  `out/check19/notes.md`, which the tests follow.
- **Docker 29's healthchecks**: failures in the start period do not count
  while the container is starting, and checks then come every start
  interval; one success makes it healthy, and from unhealthy too; after the
  start period, as many failures in a row as the retries make it unhealthy,
  and the streak keeps counting. The last five results are kept, each with
  4096 bytes of output and `...`; a check past its timeout has exit -1 and
  `Health check exceeded timeout (1s): ` with what it wrote. A paused
  container is not checked, and `ps` shows `(Paused)` instead of its
  health; a restart starts again as `starting` with the results kept, and
  a stopped container keeps its last health.
- **Docker's ps filters**: values of a key are alternatives, except
  `label`, whose values must all match; `name` is a regular expression,
  case-sensitive; there is no `label!=`. `--label-file` is an env file: a
  key's leading spaces dropped, its value kept as written, a key alone
  taken from the environment or left out.
- **compose-go v2.17.0**, which Docker Compose 5.8 links, needs Go
  1.26.11, and was 10 days old; v2.16.2 needs Go 1.24, and differs in its
  dependencies only. It adds 2.86 MB to runwhp.exe. It reads Windows bind
  sources as they are, absolute or made absolute against the project
  directory, keeps `consistency: delegated` from the long syntax but drops
  `:delegated` from the short one, reads a one-letter volume name such as
  `v:/v` as a drive, and makes a range of ports single ones.
- **An exec round trip costs about 5 ms beyond starting runwhp**, whose
  start takes about 61 ms: `exec CONTAINER true` from the command line
  took 61-78 ms, and each cost the container's runwhp about 18 ms of CPU,
  the guest's included. A healthcheck every second so costs about 2% of
  a core.
- **Booting containers at once scales**: 8 `run -d` at once took 0.58-0.61 s
  against 1.46-1.50 s one after another, 5 took 0.41 s against 0.93-0.96 s,
  with no failures, and 8 at the default memory 0.90 s. The image store
  takes pulls from several goroutines, the same image twice included.
- **compose-go would slow every runwhp's start by 8 ms.** Its JSON Schema
  library, santhosh-tekuri/jsonschema/v6, compiles five drafts'
  metaschemas in a package init, 5.9 ms by `GODEBUG=inittrace=1`, and the
  larger binary loads slower: `runwhp help` took 44 ms against 36, and
  `run -d`, which starts two runwhps, 15-20 ms more. compose so runs in
  runwhp-compose.exe, the same command line built with `-tags compose`,
  whose containers' runwhps are runwhp.exe; it costs compose about 25 ms.
- **The docker CLI 29 against a pipe of runwhp's own**: Docker's static
  `docker.exe` 29.9.3 speaks API 1.56, Moby's `github.com/moby/moby/api`
  v1.56.1, so it negotiates nothing; Docker 29.10's daemon speaks 1.57,
  down to 1.40. A `/_ping` answering `Builder-Version: 1` and a CLI with
  no buildx give `docker build` the classic builder's endpoint, with a
  deprecation warning, and the context as a tar.
- **Hijacked streams over a named pipe need message mode.** The docker CLI
  half-closes its end once its input ends, and at once when it gives
  none; go-winio carries a half-close only on a message-mode pipe, as
  dockerd serves `docker_engine`, where a byte-mode pipe would end the
  connection. A server that took that half-close for the client leaving
  lost every attached run's output.
- **Docker 29's waits and names**: `wait?condition=not-running` on a
  created container answers 0 at once, and `next-exit` waits for its next
  run, on an exited container too; a container named with one character
  is refused (`name must be at least 2 characters`); a missing container
  is `No such container: NAME`, 404.
- **Docker 29's `/system/df`** gives both the usage objects of API 1.52
  (`ImageUsage`, `ContainerUsage`, `VolumeUsage`, `BuildCacheUsage`) and
  the lists they replaced (`LayersSize`, `Images`, ...), whatever the
  version asked; a build cache record's `Parents` key is spelt
  `" Parents"`.
- **The docker CLI's `images --filter reference=`** lists a row for each
  name and each repository digest the daemon gives an image, so a daemon
  must narrow both to those that match, as Docker's does.
- **A process with no console that starts a console program makes
  Windows give the program a console of its own**, unless it is started
  with `CREATE_NO_WINDOW` or `DETACHED_PROCESS`: about 300 ms each on the
  test machine. runwhp's background processes are detached, so every
  console program they start needs one of those flags.
- **docker.exe 29.9 takes 93-94 ms to start**, printing its version and
  connecting to nothing, which is most of what any docker command
  through runwhp's API costs beyond runwhp's own.
- **How Docker Compose 5.7 chooses its builder**: it asks the docker CLI
  whether BuildKit is on, which it is unless `DOCKER_BUILDKIT=0`, a
  daemon's `/_ping` says `Builder-Version: 1` *and* its OS type is
  windows; for a Linux daemon such as runwhp's it is on. It then looks
  for the buildx plugin, and without it warns that it falls back to the
  classic builder, which `/build` serves; with it, it runs `buildx bake`,
  which needs BuildKit's `/session` and `/grpc`. Its classic builds read
  the image's ID from the stream's `aux` message.
- **Random host ports, as each client asks**: Docker Compose (`ports:
  ["80"]`), Testcontainers for Java and .NET, and docker-py send
  `HostPort: ""`; testcontainers-go sends `"0"`; none sends
  `PublishAllPorts`. testcontainers-go publishes the image's
  `ExposedPorts` when given none, and reads the port bound from
  `NetworkSettings.Ports`, never `HostConfig.PortBindings`, which Docker
  29 leaves as asked. Docker 29 binds a random port on `0.0.0.0` and `::`
  alike, at the same number.
- **Testcontainers copies files into a created container, gzipped**:
  `PUT /containers/{id}/archive` with a gzip-compressed tar, before
  start, which Docker's daemon decompresses.
- **A container's pipe cannot carry a half-close**: it is a byte-mode
  pipe, so the end of a tar sent through it reaches init only as the
  tar's own end marker. A tar that ended early, as a gzipped one read
  plain does, left init waiting for the rest; the host now reads the tar
  as it sends it.
- **docker-py's `containers.run()` without `detach`** returns the
  container's output only if its inspect's `HostConfig.LogConfig.Type`
  is `json-file` or `journald`; otherwise it returns `None`, having read
  nothing.
- **Who finds the API how**: the docker CLI, Docker Compose, docker-py
  7.2 and Testcontainers for .NET follow the docker CLI's current
  context; testcontainers-go, Testcontainers for Java and Docker's Go SDK
  read only `DOCKER_HOST`, or their own settings, else Docker's
  `\.\pipe\docker_engine`. The Dev Containers CLI resolves the context
  itself and passes `DOCKER_CONTEXT` to every docker command.
- **Dev Containers' CLI** waits for its container with `docker events
  --filter event=start`, then keeps a `docker exec -i ... /bin/sh` open
  as a shell server; it checks `docker buildx version` and, without
  buildx, builds features with two classic `docker build`s, the second
  multi-stage with `ARG` before `FROM`.
- **Docker 29's events of a stop**: `kill` with signal 15, another with 9
  if the timeout passes, `stop`, then `die`; a restart's `die` carries
  `restarting: true`, and `start` and `restart` follow.
- **alpine:3.20's busybox has no `httpd`**; its `nc -lk -p PORT -e cat
  FILE` serves a file to every connection.
- **Which socket testcontainers-go binds into Ryuk**: Docker's own
  `//var/run/docker.sock` only when `/info` says `OperatingSystem: "Docker
  Desktop"`; for any other daemon, the path of the pipe it reached the
  daemon on, `npipe://` taken off, as in `//./pipe/runwhp_engine`, unless
  `TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE` says otherwise. Ryuk 0.14.0
  itself only pings, lists containers, networks, volumes and images by the
  session's labels, and removes them: containers with `force` and `v`,
  volumes with `force`, images with `noprune` false. It prunes nothing,
  and skips what was made after it began reaping.
- **testcontainers-go labels the volumes it mounts** through the mount's
  `VolumeOptions.Labels`, and Ryuk finds them by those labels: a daemon
  that makes the volume without them leaves it behind.
- **Docker Compose's `use_api_socket`** binds
  `/var/run/docker.sock:/var/run/docker.sock:rw`, whatever the daemon's
  socket; with credentials stored, it adds `DOCKER_CONFIG=/run/secrets/docker`
  to the container's environment and puts `run/secrets/docker/config.json`,
  the credentials as `auths`, into the created container with `PUT
  /archive` before starting it; with none, it does neither.
- **Dev Containers' docker-outside-of-docker 1.10** binds
  `/var/run/docker.sock` to `/var/run/docker-host.sock` with `--mount`,
  asks `--security-opt label=disable`, and for a non-root user runs
  `socat` as root, through sudo, to a socket at `/var/run/docker.sock`
  that user can open. The CLI passes mount sources as written.
- **Microsoft's devcontainers/base images list an empty layer**, the
  1024 zero bytes of an empty tar, whose diffID is
  `sha256:5f70bf18…`, which a store need not hold.
- **A half-close crosses a pipe in message mode only**: go-winio's
  `CloseWrite` writes a zero-length message, which its reader returns as
  end of file. Carried from a guest's `shutdown(SHUT_WR)`, through vsock's
  `SHUTDOWN` with its send flag, to `CloseWrite` on the pipe, and back
  the same way, a docker CLI in a container ends an attach's input as on
  the host.
- **`os.Stat` of a named pipe does not connect to it**: one that does not
  exist gives "cannot find the file", and one that does, busy or not,
  another error, so it tells them apart without taking an instance.
- **buildx's docker driver**, v0.39.0, is the default builder of a docker
  context only if a `POST /grpc` with `Upgrade: h2c` is answered 101 at
  once: it probes it, and otherwise makes a builder of its own with the
  docker-container driver, `buildx_buildkit_default`, a privileged
  `moby/buildkit:buildx-stable-1` container, and remembers that in
  `DOCKER_CONFIG\buildx`. It then dials `/grpc` for BuildKit's control and
  gateway APIs, one HTTP/2 connection for every call, and `/session` for
  each build's session, with `X-Docker-Expose-Session-*` headers that
  BuildKit's session manager takes as they are, the session's gRPC
  methods among them.
- **What buildx asks of Docker's BuildKit**: the default output, and
  `--load`, become the `moby` exporter, which BuildKit's own daemon has
  not, `--push` the same with `push=true`, which buildx expects it to
  push itself once the worker has a `org.mobyproject.buildkit.worker.snapshotter`
  label, as the OCI worker's has; that label also turns on the OCI and
  docker exporters, cache export and multi-platform builds. Every build
  asks `image-resolve-mode=PreferLocal`, so that FROM finds the daemon's
  images first, unless `--pull`.
- **BuildKit's worker has an image store hook**, `WorkerOpt.ImageStore`,
  that its resolver asks before a registry in PreferLocal mode, by
  `name:tag`, trusting the target it gets: an image of runwhp's store,
  imported into BuildKit's content store from the API's save, under a
  lease, serves a FROM with no registry.
- **BuildKit's image exporter, with `store=false`**, commits the image
  and hands back a descriptor whose lease holds the image's content, and
  pushes from its finalize step: an exporter wrapping it can write the
  image elsewhere as it likes. containerd's archive exporter writes an
  OCI layout with each name as `io.containerd.image.name`, which runwhp's
  load reads.
- **Nested cgroups**: once a container enables controllers in its own
  cgroup's `cgroup.subtree_control`, as docker:dind's entrypoint and
  BuildKit with `BUILDKIT_SETUP_CGROUPV2_ROOT=1` do after moving their
  processes into a child, `clone3(CLONE_INTO_CGROUP)` into it fails with
  EBUSY, and an exec has to go into a leaf, as runc puts one into the
  container process's cgroup. Go's `Unshareflags` unshare after the clone
  into the cgroup, so a cgroup namespace unshared there is rooted at it.
- **docker:dind 29.10 and moby/buildkit 0.35.0 run in a runwhp guest**
  with only the container's cgroup read-write and its controllers
  delegated: runc's seccomp profile, device eBPF filter and namespaces
  need nothing else of the guest's kernel, and dockerd picks overlayfs
  and cgroup v2 on a volume.
- **virtio-fs keeps a guest's file locks to itself unless the server
  takes them.** Linux 6.18's FUSE forwards `fcntl` and `flock` locks once
  INIT grants `FUSE_POSIX_LOCKS` and `FUSE_FLOCK_LOCKS`, `flock`'s as
  whole-file locks owned by the open file with `FUSE_LK_FLOCK`, and then
  keeps none of its own: a lock request answered ENOSYS fails, rather than
  falling back. It marks a lock to the end of the file with `OFFSET_MAX`,
  2^63-1, and takes a GETLK answer ending past it for an I/O error.
  virtio-fs sends no interrupts (`virtio_fs_send_interrupt` is a TODO), so
  a waiting `F_SETLKW` cannot be interrupted, and a server must not let
  waiting requests use up what serves the others. virtio-fs mounts with
  `default_permissions`, so the guest's kernel checks access before a
  request leaves it, and turns `syncfs` on.
- **A FUSE server that keeps extended attributes doubles the cost of every
  write**, unless it takes `FUSE_HANDLE_KILLPRIV_V2`: before each write the
  kernel asks whether the file has a `security.capability` attribute to
  drop, unless the super block has `SB_NOSEC`, which only
  `HANDLE_KILLPRIV_V2` sets. With it, the kernel asks once per file, and
  tells the server to clear setuid and setgid itself, with flags on WRITE,
  on an OPEN that truncates, and on SETATTR, which the kernel takes at any
  protocol minor from 6. virtiofsd keeps extended attributes off by
  default, likely for this.
- **A guest can serve another guest's files over FUSE as virtiofsd
  does**, from a descriptor per node, `O_PATH` and never followed, making
  each call relative to one: files removed while open stay readable, and
  nothing leads out of the directory. Making files as the caller, on a
  thread whose fsuid and fsgid are the caller's, drops the thread's
  `CAP_DAC_OVERRIDE` and the rest of the file system's capabilities, which
  a per-thread `capset` raises again; giving root's ids back raises them
  too. POSIX locks of many owners map onto open file description locks,
  one descriptor for each owner and file.
- **What a request to a shared volume costs is threads handing it on**,
  not serving it: GETATTR from the host straight to the volume's server
  process and its guest and back takes about 260 µs, of which the pipe
  between the processes is about 35 µs and the guest's file system about
  12 µs; from a container's guest, about 450-500 µs. Each hop hands the
  request to another thread, through a pipe's completion port, a
  goroutine, an interrupt into a halted vCPU, or a guest's workqueue, at
  tens of microseconds apiece on Windows, where a bind mount serves its
  request on the vCPU that sent it. A vCPU that waits a while for its
  reply, rather than halting, saves 5-10 %; a server guest of one vCPU
  about 15 %.
- **Guests sharing files over FUSE must cache nothing to stay coherent.**
  With the second of names and attributes a bind mount's guest keeps, two
  SQLite writers in two containers failed with disk I/O errors in two runs
  of three: SQLite removes its journal and makes it again with each
  transaction, and a guest that still had the old name opened the removed
  file, which the server, holding a descriptor of it, served. Without
  caching, every path element is a LOOKUP and every `stat` a GETATTR,
  usually both, since attributes a LOOKUP brings are stale at once; with
  `AUTO_INVAL_DATA`, every read of a cached page asks for the file's
  attributes first, which is what keeps a page another guest wrote from
  being read stale. The kernel counts timeouts in jiffies, 4 ms at the
  guest kernel's default 250 Hz, and rounds any timeout up to one, so the
  smallest cache short of none is a 4 ms window. Unless they recall what
  they cache before each other's changes return, as below.
- **Where a shared volume's 450 µs went, hop by hop.** Both runwhps marked
  each request's stages with the host's performance counter, one clock
  for both processes (RUNWHP_FUSE_TRACE). Of a GETATTR's 325 µs from the
  container's queue to its vCPU let go, at p50, the server's guest took
  161: woken from a halt, the vsock worker's hand-off, Go's poller, a
  goroutine per request and a writer goroutine, then the vsock worker
  again; serving the request took 10. Each other hop was a hand-off
  between threads, 15-28 µs each: to the writer goroutine, through
  go-winio's completion port and its goroutine on each side of the pipe,
  through the server's copying goroutines, and to the vCPU waiting for
  the reply, through a goroutine of its own. The 115 µs more that `lat`
  measures in the container is its own kernel's: the syscall, and the
  virtio-fs completion's worker.
- **go-winio waits on a completion port for every pipe, in a goroutine of
  its own**, and treats any OVERLAPPED that completes on the port as one of
  its operations, so no other code may do overlapped I/O on its handles.
  A handle opened for overlapped I/O but tied to no port, with an event
  per direction, made once, which the calling thread waits on, reads a
  reply about 13 µs sooner each way: winpipe.
- **A halted WHP vCPU costs about 50-60 µs to wake for a request**, and a
  host's interrupt request returns sooner for a running one, 6 µs rather
  than 15. `idle=poll` in the server's guest took a GETATTR from 120 µs in
  it to 56, but keeps a core busy for as long as the server runs. Polling
  for the next request in the reading thread did not help: the kernel did
  not preempt it for the vsock worker that had the request, which waited
  until the polling gave up. A thread at SCHED_IDLE, which any other that
  wakes preempts at once, busy only for a while after each request, did
  as well as `idle=poll`: 59-62 µs, and nothing when idle. It must spin on
  every vCPU, as the worker and the reader run where the interrupt or
  wakeup lands, and spin with PAUSE, which spares the core's other
  hyperthread. Small writes went 1.7 times as fast, and reads 1.3; four
  containers making files at once took 10 % less time rather than more.
  A server guest of one vCPU was 20 % slower with four containers making
  files at once, and no faster once both spun.
- **A guest's FUSE cache can be recalled from outside it, on an
  unmodified kernel, without taking locks a waiting request could hold.**
  A thread whose requests the server knows does a `statx` with
  `AT_STATX_FORCE_SYNC`, which always sends GETATTR and takes no inode
  lock. To drop a name gone wrong, the server answers that GETATTR of the
  file the guest knew with ESTALE: `vfs_statx` retries with
  `LOOKUP_REVAL`, `fuse_dentry_revalidate` then looks every element up
  again, and drops the dentry that now leads elsewhere, or nowhere; a
  process that has the old file open still reads it, and a directory
  renamed under a working directory follows it, once its new name is
  looked up. The lookup again takes the parent's lock, shared, after the
  dentry is dropped, so it can wait for a request holding the parent
  exclusively, a create say, at the server: a guest needs several such
  threads. To drop a file's attributes, the server answers them as they
  are, uncached; to drop its pages, with an mtime a nanosecond off:
  `AUTO_INVAL_DATA` then invalidates them, mapped ones included, whatever
  the change did to the size and mtime, raising no inotify event, on 6.18
  and on WSL's 6.6. An open without `FOPEN_KEEP_CACHE` drops them too,
  but raises `IN_OPEN` and, on 6.6, waits on a page a write in flight has
  locked. While a write that extends the file is in flight
  (`FUSE_I_SIZE_UNSTABLE`), the kernel ignores the attributes, and drops
  nothing, until the write's own completion invalidates them.
- **A read invalidates atime** (`fuse_invalidate_atime`), so a `stat`
  after a read asks the server however long the attributes may be
  cached, as it does on bind mounts; so does a directory's after a
  listing. Listing a directory is OPENDIR, two READDIRs and a RELEASEDIR
  each time: the kernel caches no directory's content without
  `FOPEN_CACHE_DIR`, which a change elsewhere would need recalling too.
- **A container's own namespace can redirect 127.0.0.11 with nftables
  alone.** runwhp's kernel has `NFT_NAT` and conntrack but no `REDIRECT`;
  a nat chain on the output hook, at -100 (nftables's `dstnat`), DNATs
  127.0.0.11:53 to 127.0.0.11 at another port, and conntrack un-NATs the
  replies, with no rule for them, as Docker's DOCKER_OUTPUT does. The
  batch, a table, its chain and two rules, is a single netlink message to
  `NETLINK_NETFILTER`, built from x/sys's constants, which alpine's
  `nft list ruleset` reads back as `ip daddr 127.0.0.11 udp dport 53 dnat
  to 127.0.0.11:38214`. Setting it up and binding the two listeners takes
  1.2 ms on runwhp's kernel and 1.6 ms on WSL's 6.6, which has it all too;
  started beside the interfaces' setup, it costs a boot nothing
  measurable. A container that binds 0.0.0.0:53, UDP and TCP, still
  resolves through 127.0.0.11, and dockerd's iptables in docker:dind,
  whose tables are its own, leave the table alone.
- **gVisor answers no echo request for an address it does not have**, even
  on a promiscuous NIC that spoofs: it hands the request to the ICMP
  transport's default handler, which runs only if the ICMPv4 transport is
  registered, and answers it itself afterwards only if the handler returns
  false, for its own addresses alone. A handler that returns true for
  those too silences the gateway. `WritePacketToRemote` writes an IPv4
  packet from any source to a link address, through the stack's own
  output, so a reply joins the other frames for the guest.
- **IcmpSendEcho2 pings from an unelevated process**, at ping.exe's
  latency, sub-millisecond to the host's own address and 3.7 ms to the
  router; one handle serves 16 calls at once. With a TTL of 1, it returns
  status 11013 and the address of the router where the TTL ran out, which
  is what traceroute needs. The host's own LAN address answers with
  Windows Firewall on, so a ping needs no internet to be tested.
- **Go's UDP sockets on Windows ignore port unreachable**, with
  `SIO_UDP_CONNRESET` off, so a published UDP port's socket is not
  disturbed by a client that has gone, and a DNS server that is not there
  costs Go's resolver its full 5 s timeout rather than failing at once.
- **Go's resolver on Windows takes a dialler of the caller's** with
  `PreferGo`: it then reads the hosts file first and asks whatever the
  dialler connects to, framing DNS for UDP only on a `net.PacketConn`.
- **busybox's `nc -lu -e` answers nothing, and its `nslookup` does not fall
  back**: `nc` with `-e` connects to a UDP client and runs the program,
  whose output never reaches the client, while `nc -lu` fed from a pipe
  does; and `nslookup NAME`, given a search domain, asks only for
  NAME.DOMAIN, where musl's resolver, as `getent` and `ping` use it, asks
  for NAME too.
- **Docker writes resolv.conf from --dns's flags so**, recorded with Docker
  29.10 in WSL: on a user-defined network, `nameserver 127.0.0.11`, the
  search domains, and the options with `ndots:0` after them unless they
  set ndots, while the servers become the embedded server's; on the
  default bridge, all three as given. `--dns-search .` writes no search
  line, and inspect keeps it as `["."]`; `Dns` is null when unset, the
  others empty lists. nerdctl's `network-config.json` names a UDP port's
  protocol `udp`, and gives `0.0.0.0` for a port with no address.
- **Only an administrator registers a task that runs whether or not its
  user is logged on.** `schtasks /create` of an S4U task, one that keeps
  no password, fails with "Access is denied" from an unelevated process,
  even an administrator's with UAC's filtered token, and works elevated;
  `schtasks /run` of it then works unelevated. A task's XML must be
  UTF-16, with a byte order mark: UTF-8 fails with "The task XML is
  malformed ... unable to switch the encoding".
- **An administrator's S4U task runs with their whole token**, at high
  integrity with Administrators enabled, whatever its `RunLevel` asks,
  in session 0, in a BATCH logon of its own, with its own logon ID, as a
  child of the Schedule service. It has the user's profile, so
  `%LOCALAPPDATA%` and the default store are the user's. Its job lets
  children leave it silently (`SILENT_BREAKAWAY_OK`) and does not kill them
  as it closes, so what the task starts outlives it. `CreateRestrictedToken`
  with `LUA_TOKEN`, medium integrity, and a default DACL and owner of the
  user's make UAC's filtered token from it, which a process may start a
  process with unprivileged: Administrators deny-only, medium integrity,
  the same session and logon. Under that token `QueryDosDevice` gives
  nothing for the local drives, though they are there and work.
- **A process started with another as its parent takes that process's
  token and job, but its creator's session.** With
  `PROC_THREAD_ATTRIBUTE_PARENT_PROCESS`, Go's `SysProcAttr.ParentProcess`,
  an interactive process started a child of the daemon's in session 1,
  with the daemon's BATCH logon: so runwhp's daemon starts the runwhps
  itself, from handles the asker duplicates into it. Opening a high
  integrity process for that from a medium one fails, as integrity
  levels keep a medium process from writing to a higher one. Starting
  either way took about 22 ms, the child's own start included.
- **Go starts a command once**, even when starting it failed: `Start`
  again on the same `exec.Cmd` returns "exec: already started". runwhp's
  retry without `CREATE_BREAKAWAY_FROM_JOB`, for a job that lets nothing
  leave it, used the command that had failed, and so never started a
  container, a shared volume's server or the shim's task from such a job.
- **Docker's daemon starts, as it starts, what its restart manager would
  restart** (moby's `restore`): `AutoRestart && ShouldRestart() &&
  HasBeenStartedBefore`. `always` ignores a stop by hand, `unless-stopped`
  does not, and `on-failure` needs a non-zero exit within its maximum;
  a container whose task was found dead gets exit code 255 when containerd
  has none.
- **A guest's own requests can raise the inotify events of a change made
  elsewhere.** The kernel's virtio-fs has no notification queue, and its
  FUSE invalidations raise no fsnotify event, but a process in the guest
  making the change again does: mknod, mkdir, symlink, unlink, rmdir,
  rename, and an open for writing, a truncate and a close, each raise what
  Linux raises for them, on runwhp's kernel 6.18 and on WSL's 6.6, through
  a mount the container bound read-only too, as the superblock stays
  writable. The file system has only to recognize the requests, whose
  header carries the calling thread's id in the mounter's pid namespace,
  and answer them as the change, made already, would have them. Every
  open the replayer's thread makes is answered so, so it must make no
  other. A truncate's reply gives the kernel the file's new times without
  its comparing them, so a same-size edit would stay cached for good: the
  replayer's open drops the pages.
- **`/proc/PID/fdinfo` of an inotify descriptor lists each watch's inode
  and device**, `inotify wd:1 ino:HEX sdev:HEX ...`, the device in the
  kernel's encoding, `MAJOR<<20 | MINOR`. Reading every process's took
  0.3 ms with 60 processes and about 4 ms with 250 holding 1,200
  descriptors.
- **ReFS gives no extended change records.**
  `ReadDirectoryChangesExW(ReadDirectoryNotifyExtendedInformation)` fails
  there with `ERROR_INVALID_FUNCTION`; NTFS gives each record's file id,
  its directory's, size, times and attributes. On both, a move to another
  directory is the old name removed and the new added, a rename within one
  the old renamed and the new; a directory is modified as its entries
  change. ReFS records a rename over a file as the source removed and the
  target modified, and one that changes case alone as the old renamed and
  the new modified; NTFS as the old removed, then renamed. Both reported
  10,000 files made at once, three records a file on NTFS, with no
  overflow, into a 64 KiB buffer; the first record of a write came 0.5 ms
  after it on NTFS, less on ReFS.
- **What a process learns of Windows ending its session,** by a probe on
  Windows 11 26300, through a sign-out, a restart and a shutdown:
  - In a user's session, a detached process with a top-level window, never
    shown, got `WM_QUERYENDSESSION` and `WM_ENDSESSION` 3 ms apart, 0.1-0.2
    s after the shutdown was asked for, and was let sleep 25 s in the second,
    having called `ShutdownBlockReasonCreate`. Processes are told in turn: a
    console process at the same shutdown level heard only as the first
    returned, and had 5 s.
  - In session 0, from an S4U task, windows got nothing. A process with a
    console got `CTRL_SHUTDOWN_EVENT`, 0.35 s after the user's logoff, and
    ran 7.0 s and 6.7 s more, until the kernel went; it got nothing as the
    user signed out. Started with `CREATE_NO_WINDOW`, it has a console;
    detached, it has none.
  - `EvtSubscribe` on the System log, as an unelevated user, delivered none
    of the events 1074 and 1075 that were written, and fails at boot, before
    the event log serves.
  - `shutdown /s /t 60` sends nothing until the minute is up, so
    `shutdown /a` has nothing to undo.
- **An attached client's output was lost by a deadline, not by load.** A
  background runwhp waited 2 s for its connections once the container had
  ended, and init as long for its relays, whatever was still moving. Any
  reader slower than about 1 MiB/s lost what was queued past that, with no
  load at all: at 60 KiB/s, `start -a` gave 209,100 bytes of 2 MiB. A busy
  machine would make an ordinary reader that slow.
- **A named pipe's name is taken while a connection to it is open**, even
  once its listener is closed: creating it again with
  `FILE_FLAG_FIRST_PIPE_INSTANCE` fails with "Access is denied". Without the
  flag, a process of the same user joins the pipe with a new instance; it
  has to check that the pipe is its user's own.
- **ReFS never reports the removal of a directory a handle was open on as
  it went**, even once the handle is closed; NTFS does. And a large ReFS
  volume's 128-bit file ids give no stat by name, so a stat there opens the
  file: a watcher that stats a directory as the host removes it, or a guest
  looking it up, loses the record of its removal. A directory watched
  with `ReadDirectoryChangesW` can be renamed and removed, but not the
  directory above it: "Access is denied".
- **Linux reserves a disk's queue vector on every vCPU,** which limits a
  guest's virtio-pci devices before PCI's slots do: 100 with one vCPU, 133
  with two, 160 with four and 188 with sixteen, `200*N/(N+1)` for N vCPUs.
  Images at each limit were booted, on runwhp's kernel and on WSL's.
- **A queue per vCPU gains from where the interrupt comes, not from the
  locks.** A lock for each queue alone gained nothing; the interrupt reaching
  the vCPU that asked spares waking another. Eight queues on each of an
  image's 50 layers would cost about 100 ms of boot, so layers keep one.
- **PCI's configuration space can be mapped read-only.** The guest's reads, most
  of a bus scan, then take no exit. Its writes do, without the instruction's
  bytes, which runwhp fetches itself.
- **A lock made on first use is not one.** `chanMutex`, a channel made when the
  first caller found none, hung one `docker exec` in many, as two callers each
  made a channel. The goroutines of a memory dump, read with Delve, showed the
  one waiting to unlock.
- **A bind mount's owner cannot follow whoever asks**, as Docker Desktop's
  does. With `default_permissions` the guest's kernel checks an owner and mode
  it caches, one for every caller, so an owner for each would need attributes
  uncached, and would still race between two of them. One owner per container,
  chosen as it is made, costs nothing: init hands it to the file system before
  anything is mounted.
- **The Dev Containers CLI says who `remoteUser` is in a label**,
  `devcontainer.metadata`: a JSON array of entries, or one object, where the
  last with a `remoteUser` wins. The CLI (0.90.0) puts it in the image when it
  built features, and on the container otherwise. A value may be unsubstituted,
  such as `${localEnv:USER}`. The container's own labels say that Dev
  Containers made it, with `devcontainer.local_folder` and
  `devcontainer.config_file`, but not when features were built and the user
  gave an `--id-label`.
- **Docker's `--group-add` holds for execs too**, whoever their user: `exec -u
  nobody` in a container with `--group-add audio` has nobody's groups and
  audio. A name must be in the image's `/etc/group`, where a gid need not be.
  Recorded with Docker 29.10.1, as is the next.
- **Docker shows capabilities as it would have had them named**: upper case,
  with `CAP_`, sorted, once each, but `ALL` without it. An unknown one fails
  as the container is created.
- **gRPC gives a connection 20 s to answer its first bytes**, and Docker
  Compose does not try again: `failed to list workers: ... error reading server
  preface: file already closed`. The Engine API server answers the upgrade at
  once, as buildx's probe needs, and starts the builder behind it.
- **Who removes a `--rm` container is a race** between the runwhp that ran it
  and any that lists the containers, once the lock is given up. Whoever finds
  it gone has to finish what it would have done after removing it.
- **Dropping capabilities does not hold root back by itself.** With none, uid
  0 can still write `/proc/sys/kernel/core_pattern`, whose owner it is, and have
  the kernel run a program with every capability. Docker's masked and
  read-only paths are half of the confinement, not an extra.
- **The bounding set is enough to take capabilities away, and is a thread's.**
  A process gets that of the thread that forks it. What it executes as root has
  no more than the set, and as another user none. Go's `ForkExec` cannot set it,
  so init forks from a locked goroutine, whose thread ends with it. It must not
  be init's first thread, whose state `/proc/1/status` shows.
- **Docker, recorded with 29.10.1:** an added capability wins over a dropped
  one; `--privileged` ignores both flags, but `no-new-privileges` holds for
  privileged containers and `exec --privileged` all the same.
  `systempaths=unconfined` reaches the API not in `SecurityOpt`, but as empty,
  non-null `MaskedPaths` and `ReadonlyPaths`. `--read-only` covers `/etc/hosts`
  and its like. `update --cpus 0` changes nothing, and `--pids-limit -1` is no
  limit.
- **A limit on open files set on a process of Go's as it starts is undone by
  it:** Go raises its soft limit to the hard one in `os`'s initialisation. Init
  waits for the process to say it is up before it sets the limits, and the
  process then executes the command by a raw `execve`, since `syscall.Exec`
  puts back the limit it started with.
- **An empty SETTINGS frame, sent at once, satisfies gRPC's 20 s.** The server
  behind it sends its own later, and gRPC's server passes over the
  acknowledgement of one it did not send. Neither Compose nor buildx had another
  deadline within 90 s.
- **A container's CAP_MKNOD reaches its VM's disks.** Docker's default set has
  it, and its device cgroup is what stops it there; runwhp had none until
  iteration 34. A block node for a layer's disk, made in a container, was read.
  The disks are the VM's own, and the host opens layers read-only.
- **A seccomp filter needs a fork child of one's own.** runc installs it after
  the bounding set and before the user, while the process still holds
  CAP_SYS_ADMIN, unless no_new_privs is set, when it goes last. Go's
  `ForkExec` child has no hook there, and a filter on the forking thread would
  hold back that thread's own `clone3`, which Docker's profile answers with
  ENOSYS, and its `setns` and `unshare`. Go 1.26 lets other packages call the
  runtime's fork hooks by linkname, as gvisor does, but not its
  `rawVforkSyscall`, of which init has a copy in assembly. The child replaced the
  `--ulimit` helper, and its 2-3.5 ms.
- **Docker's filters, recorded with Docker 29.10.1, runc 1.5.3 and its
  libseccomp:** another architecture is killed; past the largest number the
  profile names, 456 on x86_64 and i386, a call answers ENOSYS; i386 and x32
  compare an argument's low 32 bits; several conditions on one argument split
  the whole rule into one for each condition, any of which may hold; a rule with
  the default's action is dropped; ERRNO and TRACE answer EPERM unless told.
  `exec --privileged` keeps the container's filter, and `-u` and
  no-new-privileges change nothing in it. A profile naming a syscall no
  architecture has works. Docker Compose reads a profile's file in the project's
  directory and sends compact JSON, as the docker CLI does.
- **Docker's libseccomp is older than Docker's profile.** It does not know
  `uretprobe`, x32's `map_shadow_stack`, nor 457 to 466, so Docker refuses them
  though the profile allows them, and answers ENOSYS for the `lsm_*` calls.
- **The BPF verifier gives up with EAGAIN when a signal is pending.** Go's
  runtime preempts its threads with signals, so a program's load fails now and
  then, after one instruction, unless tried again, as cilium's library does.
  The verifier also refuses a program with an unreachable instruction: the
  final default after Docker's leading rule, which matches every device.
- **nerdctl on Windows sends no Linux options.** Its spec for a Linux image has
  no `linux` section at all, whatever `--privileged`, `--cap-*`,
  `--security-opt`, `--ulimit`, `--sysctl`, `--pids-limit` or
  `--device-cgroup-rule` say; `root.readonly`, the user and the CPU count get
  through.
- **Making the filters costs a start milliseconds, though init does not wait
  for them.** Resolving Docker's profile takes 24 µs and compiling it 0.6 ms in
  WSL; in the guest, the profile is ready in 0.6-3 ms and the device program
  loaded in 1-6 ms, beside init's other boot work, which waits under a
  microsecond for them. A run still takes about 3 ms more: about 1.5 ms with
  neither filter, the larger init's, and about 1.5 ms more with the device
  program. Loading it without the JIT, or with RCU expedited, changed nothing.
- **Where a run's time went, by `RUNWHP_TRACE=boot`:** iteration 34's
  `run --rm -m 512m alpine:3.20 true`, 152 ms, was 13 ms before runwhp's
  `main`; 20 ms of the store's work, the record, the supervisor and reading
  the kernel and init, one after another, before the partition; 7 ms setting
  up the VM; 24 ms of the guest's LZ4 decompressor before its clock started;
  49 ms of kernel, 102 ms at the default memory; 12 ms of init; and 19 ms from
  the process's end to the report, 10 of them freeing the VM. `--debug`'s
  `loglevel=7` makes about 28,000 port exits, so it cannot time a boot.
- **The kernel's decompressor is a fifth of a boot,** and LZ4 is already the
  fastest it has. runwhp unpacks the payload itself, once, about 22 MB of
  ELF, and boots at the ELF's 64-bit entry, `startup_64`, with the zero page
  as the decompressor would leave it; a non-relocatable kernel needs no
  relocations. The guest's clock then starts 12 ms after its first vCPU
  runs rather than 24.
- **`chr_dev_init` costs 7 ms of every boot, whatever the memory:** it is the
  virtual terminal's setup, which `CONFIG_VT=n` takes away, and which takes
  `CONFIG_EXPERT`. With `EXPERT`, `allnoconfig` turns off what upstream keeps
  on unless asked, `PRINTK`, `FUTEX`, `SHMEM`, `BLOCK` and 48 more, so a
  fragment over it has to name them; `EXPERT` also selects `DEBUG_KERNEL`,
  which turns nothing on by itself.
- **`DEFERRED_STRUCT_PAGE_INIT` saves 10 ms at the default memory,** 7852
  MiB here, and 1.5 ms at 512 MiB, and commits about 4 MiB more with 16
  vCPUs. Together with no VT, a run took 157 ms rather than 177 at the
  default memory, and 114 rather than 121 with 512 MiB, booting a bzImage.
- **`driver_async_probe=*` saves 7 ms with 512 MiB and 60 ms with 50
  layers,** each disk's probe a millisecond or two of register accesses,
  but reorders `eth0` and `eth1`, which init now names itself, and makes
  WSL's 6.6 panic now and then: the serial port's PNP driver re-registers
  COM1 while serial core still sets it up, a NULL dereference in
  `serial_core_unregister_port`. A list of virtio's drivers keeps nearly
  all of the gain.
- **A WHv partition goes faster before its memory than after,** and the two
  overlap: deleting the partition first and freeing the guest's RAM beside
  it took the default memory's release from 24 to 17 ms.
- **A boot touches nearly the same 2 MiB chunks each time,** 115-120 of them
  with 16 vCPUs, and mapping them ahead of the guest, a few at a time,
  spares a boot its memory exits. A profile of every boot's faults only
  grows, though, as a chunk mapped ahead never faults: taking a chunk once
  two boots in a row have touched it, and dropping one a boot left all
  zeros, keeps it to what boots write.
- **With eight guests of 16 vCPUs at once,** a fetch from the internet takes
  4-5 s and sometimes 20, iteration 34's build too, and a name lookup can
  pass musl's 5 s timeout.
- **nerdctl's `exec --privileged` sets no capabilities** in the process it
  sends the shim; ctr's exec copies the container's process.
- **A guest's network goes no faster than about 1.6 GB/s, whatever it
  has:** one vCPU or 8, one interface or two, one stream or four. Each frame
  goes through one chain of copies, the guest's, the device's, the stack's
  and the host socket's, one after another; iteration 36's first measure,
  1-1.2 GB/s, was the same with every one of those. Multi-queue would add
  queues to a chain that is not waiting on them.
- **Windows's default socket buffers hold a TCP stream through the
  loopback to 0.3-0.9 GB/s,** varying run to run, as each write waits for
  the last to drain; 4 MiB buffers each way give 2.5-4 GB/s.
- **`io.CopyBuffer` ignores its buffer** when the destination has
  `ReadFrom` or the source `WriteTo`, as `*net.TCPConn` does, which then
  copies in 32 KiB.
- **gVisor's default receive window, 1 MiB, held a guest sending at 1 GB/s
  to the window** for most of a transfer, by the guest's TCP_INFO
  (`rwnd_limited`); letting it grow to 16 MiB as the host side reads took
  that away.
- **The guest is not what limits it:** `perf` in a guest sending at
  1.6 GB/s found it 31% idle, 28% copying and 9% notifying the device, and
  `mitigations=off`, other congestion controls and HyStart changed nothing.
- **A goroutine of the device's own draining the transmit queue** freed the
  vCPU while frames were copied out twice, but once they were copied once,
  straight into the stack's buffers on the vCPU, it made a stream 5%
  slower, between containers 10%, and round trips 50 us longer.
- **A 100-byte round trip to the host varies by 20 us from run to run** of
  50, the same build: 293 us one run, 313 the next.
- **gVisor drops a SYN that comes on a connection in TIME-WAIT** unless a
  listener takes it, and its TCP forwarder is none. The stack closes first
  whenever the host's side does, a server that closes after its answer,
  and then held the connection's addresses and ports for gVisor's 60 s; a
  guest whose own side had closed could pick the same port to the same
  place again, and its SYNs went unanswered until the minute was up.
  Under 8 guests' load, 2 or 3 downloads in some 1,100 waited 11 to 69 s;
  the guest's frames during them were its SYN, sent again and again.
- **A segment that comes as gVisor's TIME-WAIT ends is answered with a
  reset** when no listener takes it, a forwarder's SYN among them: a guest
  retrying its SYN a second on, against a TIME-WAIT of a second, was now
  and then refused under load, about once in 230 tries.
- **Some transfers between two containers keep a small window
  throughout:** in about 3 of 100 transfers of 200 MB, the receiving guest
  advertised 84 KiB, under two of its 64 KiB segments, from start to end,
  without a loss, and the transfer took 0.6-0.9 s rather than 0.15; on the
  build before the frame pools, the slow ones were window-limited for part
  of the transfer only, and took at most 0.5 s. The receiver had sent
  thousands of zero windows (`TCPToZeroWindowAdv`) over the run.
- **Between two containers beside 6 loaded guests of 6 vCPUs,** 2.5 vCPUs
  to each of the host's logical processors, 200 MB takes about a second
  and at worst 7-8 s, some of them with retransmissions, as with
  iteration 35's build.
- **The Go profiler on Windows counts a thread blocked in a system call as
  busy,** so a profile of runwhp overstates its pipe and socket calls.
- **BusyBox's `wget --post-file` sends a file only up to its first zero
  byte.**
- **Where a file tar makes on an NTFS bind mount spent its 1.97 ms,** with
  iteration 36's build, by `RUNWHP_TRACE=fs`: 0.46 ms creating it, 0.54 in
  three SETATTRs (owner, mode, times), 0.13 in three GETATTRs, 0.31 in
  the write, release and lookup, and about 0.55 in the guest and the trip
  to the host. GNU tar opens each file `O_CREAT|O_EXCL`, writes it, sets
  its times, owner and mode on the open file, and closes it, and the
  kernel adds a negative LOOKUP before the create, a GETATTR before each
  `fchown` (gone with `HANDLE_KILLPRIV_V2`), and a GETATTR of the parent
  directory after each change in it, as `fuse_dir_changed` drops its
  attributes. A request costs about 15 us there and back, and about 40 us
  of the guest's and the VM's time all told; more vCPUs change nothing.
- **Windows calls take 1.5-2 times as long inside runwhp as in a test
  process making the same calls, one after another,** with no guest: on
  C:, creating a file with its WSL attributes took 258-373 us there.
  Real-time scanning and NTFS's own work on the files just written run
  beside each new call: with the closes and metadata writes moved off the
  vCPU, each create took longer by about what they had cost, 500 us
  rather than 373 in the test process, and later 640 once the lookups
  and directory GETATTRs were answered without Windows. On NTFS a file's
  time is no longer the guest's or runwhp's: of 14.2 s for 10,000 files
  in a traced run, 12.9 went in serving requests, nearly all of it in
  Windows calls.
- **A Dev Drive makes the same work about a quarter quicker** than C:,
  with Defender's real-time protection on both: 10.2 s against 13.6 for
  the tree, and 55-114 us against 258-373 to create a file in the test
  process. ReFS's 128-bit file ids cost a directory's GETATTR an open,
  172 us, as Windows gives no id by name that fits the guest's inode.
- **Windows refuses to rename a directory with a file under it open,**
  with "Access is denied", so handles closed after the guest's release
  must be closed before a directory moves.
- **A file deleted with POSIX semantics keeps its name until the handle
  that deleted it closes;** another create of the name meanwhile is
  refused. An unlink's close cannot wait, which keeps `rm -rf` at about
  0.22 ms a file on NTFS. A directory goes as soon as its last name has,
  however many handles stay open to its files.
- **The folder watcher can tell of a file before the request that made
  it returns:** its record came between `NtCreateFile` and the reply, now
  and then, in the unit tests. A name the guest makes is counted before
  Windows makes it.
- **FLUSH answered with ENOSYS,** which stops the kernel sending one at
  each `close`, saved nothing measurable: a FLUSH took 1 us.
- **Every build's `RUN` waited half a second to start,** since iteration
  17: init waits up to 500 ms for the host's time when its guest is to
  keep the clock, and the guest that runs a step was never sent it. The
  build trace showed it at once: of a 0.7 s `RUN echo`, 0.54 s went
  before the process started. Ten such steps took 2.1 s rather than 7.2
  with the time sent, before any other change.
- **A RUN's second guest cost only its boot.** The guest that ran the
  command already served its root, and the diff reads only the overlay's
  upper directory, so a guest that keeps serving after its process ends,
  until the host is done reading, makes the same layer.
- **A worker process starts in about 77 ms,** from `CreateProcess` to its
  first frame; the first start of a runwhp.exe just built took 1.35 s,
  all of it in starting the process, as Windows checks a new program on
  its first run. Two guests in two processes run side by side as fast as
  one alone: two stages of `RUN sleep 1` build in 1.5 s rather than 2.7
  one after another.
- **`COPY --from` of a directory holding hard links failed** with
  "linkat ... no such file or directory", one source guest or spooled, in
  every build since `COPY --from` came: the guest's tar names a link's
  target from the copied directory's parent, and the copy renamed the
  entries but not the targets.
- **A layer's directories, heredoc files and whiteouts have the second
  their step ran,** in this build and the last, so two `--no-cache`
  builds of one Dockerfile have one image ID only within one second.
  Compared without times, their layers are the same, and each build hits
  the cache the other filled.
- **A file just closed in a bind mount can show Windows's mode for an
  instant,** iteration 37's: a closer writes its owner and mode, then
  drops what was pending, and a GETATTR that read the file from Windows
  before the write and looked for what was pending after the drop finds
  neither, `0755`. `TestBindOwner` failed so once in four e2e matrix
  runs at one vCPU, and never in 40 runs alone. In another run
  `TestBindRenameAfterWrite`'s `mv` of a directory just written was
  refused once, as a file under it was still held, and never in 30 runs
  alone.
- **Whatever stats a file with something pending must hold it across the
  stat and the overlay:** a closer that wrote the pending between them, and
  dropped it, left neither, `0755`; a seam between the two showed it every
  time. A READDIRPLUS was the widest window, sending entries of a listing
  taken before a file's metadata was written, after it was dropped. The
  same code dropped a mode set as an fsync wrote the pending, and a pending
  left on a handle the closer had just closed.
- **A RELEASE can come after the next request:** the guest sends it in the
  background once close(2) returns, and the device serves a kick's first
  request on the vCPU and the rest on workers, in whatever order they
  finish. A directory moved just after its files were closed could still
  have one open on the host; draining the closers waits only for releases
  already served.
- **gVisor gives a SYN for a connection in TIME-WAIT only to a listener,**
  and the forwarder is not one: iteration 38's build held two or three of
  TestNetworkPortReuse's six reconnects for the guest's retry a second on,
  every run, each counted by the guest as `TCPSynRetrans`; one that came
  as the TIME-WAIT ended was refused. `Abort` takes a connection in
  TIME-WAIT out of the stack at once. Linux in SYN-SENT ignores the reset
  it sends, as it acknowledges nothing the new connection sent, but then
  sends its SYN again a few milliseconds on, in case it ignored something
  it should not have: the stack drops that reset.
- **DNS on a user-defined network answered from a snapshot up to 2 s
  old** for a name it knew: a service scaled to three resolved to one
  address for 5 s under the e2e matrix's load, where each `exec` asking
  took seconds.
- **A process that `TerminateProcess` cannot end blocks `exec.Cmd.Wait`
  for good,** as it waits on the process before anything else; a context
  or `WaitDelay` does not help. Only a goroutine left waiting, with a
  deadline beside it, does.
- **A guest's page descriptors were most of an idle container's memory:**
  at the default 7852 MiB, 123 MiB of the 206 an alpine `true` held, set by
  the RAM in the e820 map and kept for the guest's life. Only booting on
  less shrinks them; tuning the reclaimer cannot.
- **virtio-mem works on WHP without an SRAT,** with `nokaslr`: the region
  sits at the first whole GiB past the RAM, 4 GiB at least, Linux adds a
  128 MiB memory block as it plugs into it, in 4 MiB sub-blocks of the
  device's 2 MiB blocks, and with `memory_hotplug.online_policy=
  auto-movable` most of it comes online in ZONE_MOVABLE, so it can be
  unplugged. Each plug of 256-640 MiB took 0.13-0.25 s; after a 2.5 GB
  fill was freed, the guest was back on its base 37 s later.
- **Free memory in pieces under 2 MiB was most of what a guest kept after
  a build:** a guest 180 s after a `go build` held 780 MiB of committed
  memory with free page reporting alone, and 324 MiB once init wrote
  `compact_memory` each idle round.
- **A memory.high set from the container's limit never let the guest
  grow:** a sixteenth of 7852 MiB is 490 MiB, more than the base, so the
  host always saw plenty available and the container was throttled for
  good. The headroom has to come from what the guest has.
- **Polling a guest's memory every second cost about 30 times an idle
  container's CPU,** host and guest together; init's reports are sent as
  the container crosses memory.high, and every 10 s besides, and the host
  polls nothing. An idle container's CPU over a few minutes varies by
  about 10% with the order containers were started in, and Windows counts
  it in 15.6 ms ticks: one minute says nothing.
- **Linux's console driver fills every port's receive queue, and the
  control receive queue, with page-sized buffers:** six queues of 256
  held 6 MiB of each guest, though the host sends on two of them.
- **Every Go process on Windows commits its arena map, 8 MiB,** and heap
  profiling's tables more than a MiB once anything is allocated, though no
  profile is taken; `MemProfileRate = 0` as main starts
  avoids the second.
- **Linux reads a GPT disk the host makes up as it is read,** runwhp's
  kernel and WSL's 6.6 alike, without a warning, given a protective MBR,
  the backup entries and header ending on the last LBA, and both copies'
  CRCs right. It reads at most 255 partitions on a disk: an image of 256
  layers gave "has 255 partitions, not 256". The partitions past the 15th
  get numbers of the extended range, which needs nothing more of the
  kernel or of init than polling `/sys/block` for them.
- **Fifty ext4 mounts in a row left an RCU grace period pending,** and the
  first `synchronize_rcu` after them, the first open of `/proc/<pid>` or
  the network's configuration, waited 8-16 ms on it. Writing 1 to
  `/sys/kernel/rcu_expedited` from the layers' mounts until the cgroup's
  took that away; with the mounts made 16 at a time, 50 layers cost a boot
  23 ms rather than 105.
- **One queue for all the layers had uncached reads at half the speed of
  a queue for each vCPU:** a tar of golang:1.26's `/usr/local/go` took
  2.3 s rather than 1.1, and four at once 1.6 s rather than 0.85; the
  queues cost a boot nothing.
- **Listing the store's records cost every push 0.75 s,** with 499 of them;
  a push of one tag now reads its record alone. `images` still lists them
  all, in about a second.
- **go-containerregistry's in-memory registry shares blobs between
  repositories and has no cross-repository mounts,** so a test of a push
  that mounts has to keep each repository's blobs, and answer mounts,
  itself.
- **Defender scans each new file a process it does not exclude closes,
  about 0.8 ms for a small one, one at a time, however many threads close
  them;** 4 to 64 threads made it slower, not faster. It remembers its
  verdicts, so files of the same contents are cheap, and a benchmark needs
  distinct ones. On the machine measured, it excludes processes named
  `python.exe` and `tar.exe`: a Go program writing 10,000 small files
  took 9.8 s under its own name, 2.0 s named `python.exe` and 1.6 s
  named `tar.exe`.
- **go-archive's Unpack on Windows costs about eight opens and closes a
  file,** as `os.Root` walks each name from the root: 5.1 s for 10,000
  small files where Defender does not scan, against 1.9 s with a handle
  kept on each directory and files made relative to it. Go's `os.Root`
  cleans names as Win32 does, trailing dots and spaces and device names,
  and NtCreateFile relative to a handle does not, so only plain names can
  take the shorter way and stay go-archive's.

- **Windows refuses a connect to a loopback port nothing listens on after
  about 2 s, not at once,** for `::1` as for `127.0.0.1`. Python's urllib
  and .NET Framework's WebClient try `localhost` as `::1` first, then
  `127.0.0.1`, so each new connection to a server on `127.0.0.1` alone
  waited 2 s; Go's net/http, Node and curl.exe did not. On the machine
  measured, Python's first request to `localhost` takes about 55 ms
  however fast the server, `getaddrinfo("localhost")` 19 ms of it in a new
  process.
- **`GetExtendedTcpTable` and `GetExtendedUdpTable` list the host's
  listeners in 17-28 us a call,** cheap enough to look at on each
  host-gateway connection. A dual-stack listener on `::` shows in the
  IPv4 table, as `0.0.0.0`.
- **Docker 29 pairs a random port's IPv4 and IPv6 bindings,** binding the
  second on the port the first got and trying again when it is taken;
  `docker port` lists both, and Docker Compose's `port` the first.

- **Linux finds a PCI device added while it runs without PCI hotplug in
  its kernel:** a write to `/sys/bus/pci/rescan` finds a function written
  into an empty slot, assigns its BARs, gives it MSI-X vectors and probes
  its driver, about 2.5 ms from the scan to the driver, on runwhp's 6.18
  as on WSL's 6.6; a write to a device's `remove` unbinds its driver and
  takes it away. Only function 0 of an empty slot will do, as Linux reads
  a slot's multifunction bit once.
- **Linux assigns a BAR it finds on a rescan itself,** in the first free
  gap of the host bridge's window, rather than keep the address the
  device was given, as it keeps those it finds as it boots: a function
  given `0xd0040000` was moved to `0xd0020000` on 6.18 and to
  `0xd001c000` on 6.6. A VMM must find a function's registers by where
  its BAR is.
- **A removed function that is still in configuration space is found
  again by the next rescan,** at the same address: the VMM must take it
  off the bus before anything rescans.
- **A virtio interface's sysfs `device` link names the virtio device,**
  `virtio7`, not the PCI function it is on; its class link,
  `../../devices/pci0000:00/0000:00:03.0/virtio7/net/eth1`, runs through
  both. A device's sysfs directory can outlast the write to its `remove`
  a little.
- **Mapping all of configuration space at boot costs nothing:** 1 MiB
  of 0xff, committed and mapped, took a boot 166.8 ms against 166.2 for
  the boot slots alone, 30 runs each, as the guest's reads of empty slots
  no longer exit.
- **Docker 29 renumbers nothing as a running container joins and leaves
  networks:** an interface joined live gets the lowest `eth` free, so a
  network left and joined again gets its name back, and `eth0` comes back
  once all are gone. The default route goes through the first network,
  by name, that is not internal, chosen again on each change; published
  ports keep answering through it, and with no network left `docker port`
  is empty. `/etc/hosts` gains a line on a connect and loses it on a
  disconnect; `resolv.conf` stays. A paused container is connected and
  disconnected as a running one.
- **virtio-mem does not use `memmap_on_memory`:** Linux 6.18's driver adds
  its memory with `MHP_MERGE_RESOURCE | MHP_NID_IS_MGID` alone, so a
  block's `struct page`s come from the guest's other memory whatever the
  boot parameter says.
- **`--debug` hides the memory-growth kill it was turned on to catch:** a
  reproducer that killed 2 of 20 fills killed none of 93 with `--debug`,
  whose console output goes to the host through a UART, an exit a byte.
- **A guest that grows keeps back more than it plugs:** memory virtio-mem
  plugs goes to the Movable zone, and each zone under it keeps back from
  pages that could have come from Movable part of what is above it, its
  `protection` in `/proc/zoneinfo`: Normal 1/32 of it, DMA32 and DMA
  1/256. A guest booted on 256 MiB kept back 58 MiB at 1.9 GiB, and 83
  MiB at 2.4 GiB, with its high watermarks, which `MemAvailable` already
  leaves out, but a `memory.high` held under `MemTotal` did not.
- **`memory.high` lets a writer well past it:** Linux 6.18 delays a task
  over `memory.high` by 64·f² seconds each time it returns to user space,
  f being how far over it the cgroup is, and not at all while that is
  under 10 ms, f under 1.25 %; a writer whose pages cannot be reclaimed,
  as tmpfs's cannot without swap, goes about 3 % over before it is held.
- **A writer starved of the host's processors looks idle:** under two
  guests keeping 16 vCPUs busy each, a fill in a third 16-vCPU guest wrote
  about 130 MiB in 32 s, so its guest had half its memory available in
  three reports in a row, and runwhp took memory back under it.
- **A CLI that waits for a lock it knows is held pays for it:** `network
  connect` on a running container took 300 ms, 200 of them waiting for
  the container's lock, which its runwhp holds while it runs, before
  asking that runwhp; the change itself took 16-18 ms.
- **Docker 29's `--network container:A` checks most conflicts in the
  daemon:** `-p`, `-P`, `--expose`, `--hostname`, `--dns`, `--add-host`
  and `--link` fail the create, with "conflicting options: ...", while
  `--dns-search`, `--dns-option`, `--mac-address` and `--domainname` are
  taken and change nothing. `container:missing` is taken at create and
  fails the start. A chain, `container:B` where B shares A's, works.
  B's processes are its own, and `top A` leaves them out. When A stops,
  B goes on with loopback alone and is not rejoined when A starts again;
  a B started while A does not run stays Created, exit code 128, with
  "cannot join network namespace of a non running container: container
  A is exited".
- **A process can leave a chroot for an earlier root and still unshare
  a mount namespace:** a member init is forked with `CLONE_NEWPID`, does
  `fchdir` to an `O_PATH` descriptor of the initramfs root, kept before
  init entered the container's root, and `chroot(".")`, and only then
  `unshare(NEWNS|NEWUTS|NEWIPC)`; it then mounts its own overlay and
  moves it over `/` with `MS_MOVE`, so `unshare -U` works in it, on
  runwhp's 6.18.64-4 and on WSL's 6.6.114.1 alike. From clone to its root
  takes 7 ms.
- **A container's `/dev` is filled once:** it is a tmpfs init fills at
  boot, so a disk added later has no node there; a member init mounts a
  `devtmpfs` of its own. One PCI rescan finds a GPT disk's partitions, a
  scratch disk and a virtio-fs, in 30-40 ms; a boot leaves 30 slots free
  for them.
- **A member's file systems outlive it a little:** the kernel unmounts
  them, and syncs them, a little after the last process of its mount
  namespace has ended, so init waits for `/sys/fs/ext4/<dev>` to go before
  it writes each device's `remove`. Letting go of a member's disks took 91 ms one
  after another, and 72 ms at once with `rcu_expedited`: most of it is the
  kernel's removal itself, not RCU's grace periods.
- **A cgroup costs tens of microseconds to make:** a pod level above each
  container's cgroup, which members' cgroups join, added nothing
  measurable to a run; busybox's 200 `mkdir`s took 90 ms, nearly all of it
  fork and exec.
- **MSYS's and Cygwin's programs pay a timer tick for each write to a pipe
  they read:** `wc -c` read a native writer's 32 KiB writes at 6 MB/s and
  its 1 MiB writes at 58 MB/s, whatever the writer's rate; a native reader
  takes either at 230 MB/s. io.Copy to an `*os.File` writes 32 KiB at a
  time, so `runwhp exec ... | wc -c` in Git Bash read 6 MB/s. A member's
  streams, through its host's runwhp, cost nothing more: `exec` in a member
  and in its host took the same time.
- **Docker's daemon looks only at the endpoint named as a `container:`
  mode:** in Docker 29.10, a create's `EndpointsConfig` naming another
  network, or a MAC address, is taken and ignored, while an alias in the
  mode's own endpoint is refused with "invalid config for network
  container:A: invalid endpoint settings:", and `container:` with no name
  with "invalid container format container:<name|id>". A start answers 409
  while A does not run, and 500 once A is gone; a restart says "Cannot
  restart container B: " before why. A start that fails leaves its error
  in the state, and 128 for an exit code only if there was none, so a B
  that ran keeps its 137. The docker CLI, docker-py and Docker Compose 5.7
  send `HostConfig.NetworkMode` and nothing more: no hostname, ports or
  endpoints. The docker CLI's `run --rm` waits for the container's
  removal, which Docker's daemon does itself when its start fails.
- **Docker Compose resolves `network_mode: service:web` as it makes the
  container:** to `container:` and the ID of web's first container, which
  goes into the config hash, so a web made again has its sidecar made
  again. Before it makes web again, it stops the sidecar; `restart web`
  restarts the sidecar after web, as compose-go has the sidecar depend on
  web with `restart: true`; `stop web` and `start web` leave the sidecar
  alone, and `up --no-deps side` without web fails with "cannot share
  network namespace with service web: container missing".
- **Linux lists a disk before it can be opened:** `add_partition`, and
  `add_disk` for the whole disk, add the device's sysfs directory and its
  devtmpfs node, then register its number; an open between gets ENXIO.
  A disk hot-plugged while something polls for its node can be found in
  that moment.
- **A PCI rescan finds what the kernel let go of, if it is still on the
  bus:** writing `remove` takes a device out of the kernel only; until
  the VMM takes it off the bus, `/sys/bus/pci/rescan` finds it again,
  binds its driver and may move other devices' BARs to fit it.
- **ReFS sets a file's change time on rename**, which a stat racing the
  rename sees, by handle or by name.
- **BuildKit's ssh mount is optional unless `required=true`:** with
  Docker 29.10 and buildx 0.39, a mount whose id was not given is
  skipped, and `SSH_AUTH_SOCK` is still set, to the first ssh mount's
  target, `/run/buildkit/ssh_agent.N` by its index among the step's ssh
  mounts, unless the image sets it; with `required=true` the build fails
  with "unset ssh forward key ID". The socket is root `0600` unless
  `uid`, `gid` and `mode` say otherwise. The step's cache key holds the
  id and the target, not the agent, so changing or dropping `--ssh` keeps
  the step cached. busybox's `nc` has no `-U`.
- **A named context matches a name exactly, and wins over a stage:**
  `--from=Extra` with a context `extra` goes to the registry. A directory
  context applies its own `.dockerignore`; as `FROM` it is one layer with
  history "local source for NAME" and a config of `PATH` and `/` alone.
  A value BuildKit does not know as a scheme is a path, so `foo://bar`
  fails as a missing directory would.
- **`RUN --mount=type=cache,from=` seeds the cache from its source each
  build:** the source's directory, with its owner and mode, whatever
  `uid`, `gid` and `mode` say; what steps write stays for the rest of the
  build, and the next build starts from the source again. A `bind,rw`
  takes writes the step sees and nothing keeps; `from=$VAR` is refused
  as the Dockerfile is parsed.
- **overlayfs takes a virtio-fs share as a lower layer,** with a tmpfs
  upper, on runwhp's kernel: a step writing through a `bind,rw` of the
  context leaves the host's files alone, with nothing copied.
- **A git context is git's, not the client's:** BuildKit checks out
  submodules, each with its `.git` file, drops `.git` unless
  `BUILDKIT_CONTEXT_KEEP_GIT_DIR=1` or `keep-git-dir=true`, keeps git's
  modes and symlinks, takes a commit's SHA as the ref, and reads `-f`
  under the subdir. Docker's legacy builder, the API's `remote=`, gives
  every file `0666`. Git for Windows checks a symlink out as a file of
  its target's name unless `core.symlinks` is on, and lines with CRLF
  under `core.autocrlf`, so runwhp turns both off and takes modes and
  links from `git ls-files -s`. git's dumb HTTP serves no shallow fetch.
- **A URL context is a tar, whatever its compression, or a Dockerfile:**
  BuildKit unpacks gzip, bzip2, xz and plain tars with their owners, and
  takes anything else as the Dockerfile with an empty context.
- **`--output` records no image, even with `-t`:** a local export keeps
  the layer's modes and times, leaves files already there, and makes a
  FIFO a FIFO; a tar has no root entry, `d/` for directories, owners by
  number with no names, and PAX times to the nanosecond. On a console
  `-o -` is refused with "dest file is required for tar exporter.
  refusing to write to console". runwhp's export reads the image's
  layers as an overlay of their own, mounted detached with `fsmount`,
  since the container's root has init's mounts under it.
- **Docker Compose's watch waits for 500 ms of quiet:** with Compose
  5.8.1 and Docker 29.10, each change restarts the wait, so a write every
  300 ms for 3 s is one sync, 0.5 s after the last; it counts the distinct
  paths, directories included, in "Syncing service "app" after N changes
  were detected", and runs one action at a time, a change during a
  restart waiting for it. A sync goes to every container of the service:
  an exec of `rm -rf` for what went, a rename's old name included, then
  an archive upload to `/` of what is there, with no parent entries but
  changed directories. The service's `.dockerignore` applies to sync
  rules too; editors' swap files and `.git` are ignored, `node_modules`
  is not. `initial_sync` uploads every file not ignored, whatever its
  time, and deletes nothing. A path that does not exist is no error.
  `sync+exec` runs the hook as root in `/` with the image's environment.
- **The Compose client starts an exec twice:** it calls attach, then
  start, so its watch's `rm -rf` sends two `POST /exec/ID/start`. Docker
  answers the second with 200 and a stdout frame, "exec command ID has
  already run" or "is already running", or with 409 when detached;
  runwhp answered 409 to both, so the Compose plugin's deletes failed.
  On Windows the plugin's tar has every file and directory root's, mode
  0755.
- **Docker Compose 5 follows what is made again:** attached `up` tells
  "NAME has been recreated", then "NAME exited with code 0", then the new
  container's output, and "(restarting)" on a restart's exit line; exit
  lines start with `\r` and an erase. Under `up --watch` the watcher's
  lines start with a green `⦿`. Log prefixes are no longer aligned to
  the longest name. `up -d --watch` is refused with the `--attach` flags'
  text. Making a service again stops its `restart: true` dependents first
  and starts them after it; a plain `depends_on` is left alone.
- **Compose makes a replacement before stopping the old container:**
  create as `ID12_NAME`, stop, remove by force, rename, start. In runwhp
  the replacement parked, without a VM, as its port was held, so
  creating first gained nothing until a created container on a network of
  `network create`'s booted and took its ports as it started.
- **Windows retries a refused localhost connect for about 500 ms:** a
  probe whose connect may take 200 ms sees any outage shorter than that
  as about 215 ms. Measured with a 20 ms connect timeout, the outage was
  about 600 ms stopping first, and 30-60 ms creating first. The first
  connection to a port of a container on a user network, made while its
  guest boots, can take about 1 s; iteration 46 does the same.
- **Docker's own store holds one platform per tag:** with Docker 29.10 on
  overlay2, `pull --platform linux/arm64` moves the tag, and the old image
  stays as `<none>`. A run that asks for no platform, of an image of
  another, warns "The requested image's platform (linux/arm64/v8) does not
  match the detected host platform (linux/amd64/v3) and no specific
  platform was requested", the host with its CPU's level. A create whose
  platform the tag's image lacks answers 404, "image with reference X was
  found but its platform (P) does not match the specified platform (Q)",
  and the docker CLI then pulls and creates again. A platform an index
  lacks fails "no matching manifest for P in the manifest list entries";
  a one-platform image of another is pulled anyway, with a `WARNING`
  status. `save` writes no platform; `load --platform` of an archive
  without it loads nothing and says nothing; `import --platform` takes
  any os/arch.
- **WSL's QEMU handlers cannot run a container's binaries:** Ubuntu's
  `qemu-user-binfmt` registers them without binfmt's `F` flag, so the
  kernel opens the interpreter in the container's root, where it is not:
  `exec /bin/uname: no such file or directory`. Docker Desktop's VM
  registers tonistiigi/binfmt's with `F`. Docker's own BuildKit has no
  emulators of its own either, so an arm64 `RUN` fails there, exit 255,
  where a buildx builder's BuildKit falls back to its bundled
  `buildkit-qemu-*`.
- **tonistiigi/binfmt's QEMU takes argv0 as its first argument:** built
  with `QEMU_PRESERVE_ARGV0`, its handlers must have `P`; registered
  without it, busybox runs under the name `-c`. With `F` the interpreter is
  open from registration on, so a guest's init can register handlers from
  a disk of its own and the container never sees it; with `C` a setuid
  program's credentials are its own. A guest has `binfmt_misc` built in
  but not mounted; registering eight handlers takes under 10 ms, and a
  second registration of a name fails `EEXIST`. QEMU's default ARM CPU is
  a v7, so arm/v6 images see `armv7l`.
- **Emulation costs what it does in WSL:** a busy loop of 1e6 takes 23.3 s
  under runwhp, against 22.2-24.2 s in WSL's Docker with the same QEMU,
  and 2.3 s natively; a `run --rm` takes 16 ms more.
- **BuildKit takes the store's image whatever its platform:** buildx's
  docker driver asks BuildKit to prefer local images, and BuildKit then
  fails on a local image of another platform than the one it resolves,
  rather than ask the registry. The worker's `ResolveSourceMetadata`
  knows the platform; the pull that follows names the image by the
  digest it resolved, which BuildKit checks against the store's.
- **buildx refuses a multi-platform build Docker's own store cannot
  keep:** "Multi-platform build is not supported for the docker driver",
  from buildx and from Docker Compose alike; a multi-platform `--load`,
  "docker exporter does not currently support exporting manifest lists".
  A `--push` of several makes an index, with an attestation per image.
  BuildKit leaves `TARGETVARIANT` empty for arm64, and the image without a
  variant. Docker's classic builder, `DOCKER_BUILDKIT=0`, builds a local
  amd64 FROM as amd64 whatever `--platform` asks.
- **Docker Compose 5.7.1's other commands** delegate to the engine one
  container at a time, with progress lines as `up`'s: `cp` copies to every
  replica at once, and from the first the daemon lists, which varies;
  `cp - SERVICE:DIR` to two replicas fails on the second, its stdin read
  once; `export` and `commit` say ` NAME Exporting ` and ` NAME Committed
  as sha256:ID `; `wait` prints `container "ID" exited with status code N`
  with the whole ID and exits with the last code, 42 on an error;
  `scale` is `up` of those services alone; `events` filters the engine's
  by the project's label, leaves out one-offs and the
  `com.docker.compose.*` attributes, and prints each event in map order
  with a blank line after. A one-letter service is a drive to `cp`, as
  `w:/a.txt`, in Docker Compose and in runwhp alike. runwhp's `cp -`
  reads stdin once and gives every replica the same archive.
- **Docker Compose's published projects** are OCI manifests of one inline
  layer a file: with OCI 1.1, artifact type
  `application/vnd.docker.compose.project` and the empty config; with 1.0,
  a config of type `application/vnd.docker.compose.config.empty.v1+json`;
  `auto` falls back to 1.0 on a 4xx other than an auth error. Compose
  files come first, in `-f` order, then extended files, then env files,
  each named by the SHA-256 of its path, `.yaml` or `.env`, and
  `image-digests.yaml`. It rewrites `env_file` and `extends.file` paths
  in the files' text, to the end of the line, so a flow style such as
  `env_file: [web.env]` or `extends: {file: b.yaml, service: s}` comes out
  broken YAML and the push fails; runwhp replaces the scalar alone. Its
  reader joins the compose files into one `compose.yaml` with `---`
  between, an extended file's layer included, and caches each digest
  under `docker-compose\oci`; `COMPOSE_EXPERIMENTAL_OCI_REMOTE=0` turns
  `oci://` off. `--app` pushes too an untagged index naming the artifact
  and the images; go-containerregistry also tags it `sha256-DIGEST`, the
  referrers fallback tag, where Docker Compose's pusher does not.
- **A pause leaves no time in a container's state**, unlike a start or a
  stop, so events made by comparing the store's states see a pause and
  unpause between two looks as nothing. The Engine API looks before it
  answers a pause; `runwhp compose events`, which looks every 200 ms,
  can miss one. `runwhp compose config`, then as now, prints `$` where
  Docker Compose's prints `$$`, and keeps `env_file`.
- **Go 1.27 changes a symlink's target on Windows:** runwhp built with Go
  1.27.4 wrote the symlink `ln -> d/f` of a `build -o` as `d\f`, which
  `TestBuildOutput` refuses, where built with the pinned 1.26.8 it writes
  `d/f`; where in Go or runwhp the slash turns is not known yet.
- **Testcontainers for Java checks the engine's version.** docker-java
  speaks API 1.44, and Testcontainers' start-up checks want `/version`'s
  `Version` to be 1.6.0 or more: runwhp's own, 0.20.0, failed every test,
  unless `TESTCONTAINERS_CHECKS_DISABLE=true`. Its checks run `alpine:3.17`,
  and it pulls `testcontainers/ryuk:0.14.0` and, for `exposeHostPorts`,
  `testcontainers/sshd:1.3.0` itself; Node's library pulls `sshd:1.4.0`.
  Node's only prints the version, and Traefik logs it.
- **`exposeHostPorts` goes through an sshd container** on the default
  network: Testcontainers gives each container it starts afterwards
  `host.testcontainers.internal` at the sshd's address, and connects it to
  `bridge`, the sshd's network, when inspect does not list it there
  (Java), or always (Node). On runwhp's default network that address is
  every container's own, and the connect was refused, which failed every
  later start.
- **Testcontainers for Node reaches `docker_engine` alone.** A WHATWG URL
  takes the `.` of `npipe:////./pipe/NAME` as a path segment and drops
  it, leaving `//pipe/NAME`; docker-modem takes no spelling of a pipe but
  `npipe://`, and `tc.host` is TCP's. It asks for logs with `tail=-1`,
  which Docker's daemon reads as all, as it does any tail that is not a
  count; runwhp answered 400. It gives a container network aliases by
  creating it on the default network, then connecting it to the
  network with the aliases. Its Kafka module runs Confluent's `cp-kafka`.
- **A JVM committing its heap in a growing guest.** cp-kafka's JVM
  commits 1 GiB as it starts, and failed (`os::commit_memory ... Not
  enough space`): a guest that boots on 256 MiB and grows reports a
  MemTotal of 239 MB, and the kernel's heuristic overcommit refuses more.
  `dd bs=1G count=1` failed the same way, where Docker's host copies it.
  Overcommit is now always allowed in a guest that grows; `-m` still
  holds through memory.max.
- **A peer's first frames were dropped for up to a second.** runwhp's
  router answered ARP and routed frames from its snapshot of the
  network's directory alone, up to 2 s old and read again in the
  background after a miss: a container polled by address failed for 3 s
  after it started, and the first request to a whoami at a reused
  address, whose MAC follows the address so that the guest skipped ARP,
  took 1.03 s. A miss now waits for the directory to be read again, about
  10 ms. Docker reuses the lowest free address too, with random MACs.
- **Traefik's Docker provider** asks `/_ping` and `/version`, follows
  `/events` filtered to containers, and on each start, die and
  health_status lists the containers with `all=1` and inspects each, 3 to
  5 ms after the event. It loads a new configuration at most once in 2 s
  (`providersThrottleDuration`), so timings need 3 s between steps. It
  routes to a container with a health check once it is healthy, in 1.6
  to 1.9 s on runwhp and 0.7 to 1.7 s on Docker, polled every 300 ms.
- **Windows' loopback and a new connection per request:** a client
  opening one for each request, about 70 a second, to a published port
  runs after about 2,000 into the TIME-WAIT of the proxy's side, which
  closes first, and its connects take 1 to 2 s. Iteration 49's build does
  the same; a client keeping its connections, as browsers do, never does.
- **Docker's `network connect bridge`** of a created container already on
  `bridge` exits 0; of a running one, it fails with `endpoint with name
  NAME already exists in network bridge`. Docker's names need two
  characters at least.
- **runwhp's compose panicked** warning of an unserved API for a
  container binding Docker's socket, its writer nil; it warns on stderr
  now.
- **Traefik lists the containers, then follows events.** Its Docker
  provider lists them, skipping those not running (`Filtering non
  running container` in its debug log), and only then asks for events,
  so it never routes to a container that starts in between until another
  event comes. That holds with Docker as with runwhp: neither engine
  sends a subscriber what happened before it asked. Under the e2e
  matrix's load, a compose project starting Traefik and a whoami
  together now and then started the whoami that late, and Traefik
  answered 404 for good; the e2e tests start Traefik after the whoami.
- **A container's health started a moment after it ran.** The
  supervisor recorded a start as running in one write and, from the
  health loop it then started, the health as starting in another; a
  client inspecting it between the two saw a running container with no
  health, and Docker Compose's `depends_on: service_healthy` said it had
  no healthcheck. Seen once in the matrix, on WSL's kernel. Both are now
  one write.
- **Renaming a file just written** failed with access denied once, when
  `compose publish`'s cache moved an `oci://` artifact into place: the
  store's other renames already waited such a hold out, and this one did
  not.
- **The e2e matrix and the host's memory.** Each Testcontainers suite
  takes about 2.8 GiB of the host's commit at its peak, the JVMs and
  Node on the host included. With both, the memory tests and the Dev
  Containers builds at once, the 16 GB test machine reached 20.9 GiB of
  its 21.3 GiB commit limit, with under 1 GB free, and a build's export
  failed once with an I/O error in the builder. With the heavy tests kept
  to 6 GiB at once, peaks still reached 20.5 to 21.2 GiB, while the
  memory tests and the Dev Containers builds ran, and nothing failed.
  The page file, on D: and managed by Windows, grows past the limit: at
  21.2 GiB the limit rose by 1 GiB for a few seconds, and Windows logged
  no low-memory event.
- **Docker 29's IPv6, as runwhp follows it** (Docker 29.10.2 in WSL, no
  `daemon.json`). `network create --ipv6` with no subnet takes a `/64` of
  a ULA `/48` derived from the engine's ID, the lowest free first; the
  gateway is `::1` and containers lease from `::2` in order, with random
  MACs. A v6 `--subnet` without `--ipv6` is dropped without a word, and a
  v4 one with `--ipv4=false`; `--ipv4=false` alone is "IPv4 or IPv6 must
  be enabled". In the container, the global address has no duplicate
  address detection (`IFA_F_NODAD`), and the link-local one has it,
  tentative for a moment after boot or a connect; the default route goes
  through the gateway, with metric 1024. An interface on a network
  without IPv6 has `disable_ipv6=1`. `/etc/hosts` names the container at
  each of its addresses, IPv4 then IPv6. A name with no address of the
  family asked gets NOERROR with no answer. Docker forwards AAAA
  questions for outside names to every container, IPv4-only ones too.
  A `[::1]` client of a port whose server listens on `0.0.0.0` alone is
  connected, then closed by docker-proxy.
- **gVisor's IPv6 works behind runwhp's router** with promiscuous mode and
  spoofing, as IPv4 does: its forwarders take IPv6 TCP and UDP for any
  address, and it answers neighbour solicitations for the gateway. With
  `HandleRAs` off and no SLAAC it sends no router advertisements or
  duplicate address checks of its own. A wildcard listen wants an empty
  address, not `::`.
- **Linux drops UDP over IPv6 with a zero checksum**, whatever the frame
  is marked. With the guest's checksums offloaded, gVisor leaves UDP's
  checksum zero and the device marks the frame as checked: TCP takes
  that, and UDP over IPv4, where zero means none, but IPv6 makes UDP's
  checksum mandatory, and udp6 refuses a zero one even when the skb is
  `CHECKSUM_UNNECESSARY`. DNS at the IPv6 gateway, outside UDP and
  published UDP to IPv6 addresses got nothing back, while unit tests,
  whose guests are gVisor stacks, passed. The stack now fills such a
  checksum in on its way out.
- **A live connect could not write `disable_ipv6`.** At boot init sets it
  before the container's `/proc/sys` is mounted read-only; on a
  hot-plugged interface it is too late. Init now opens
  `/proc/sys/net/ipv6/conf` as it starts, as it does the vm sysctls, and
  writes through `openat`. Deleting a default route that is not there is
  ESRCH for IPv4 and ENOENT for IPv6.
- **`Icmp6SendEcho2` needs no administrator**, as `IcmpSendEcho2` does
  not: `::1` answers in about 1.1 ms. With no IPv6 route it fails with
  `ERROR_NETWORK_UNREACHABLE`, or status 11002 or 11003, at once. Its
  reply is `ICMPV6_ECHO_REPLY`, 36 bytes: the address at 6 and the status
  at 28.
- **The docker CLI puts `--ip` and `--ip6` given no `--network` on an
  endpoint named `default`**, which runwhp read as the mode's own and
  skipped, so the addresses were dropped rather than refused.
- **Go turns Windows Error Reporting off in its programs**, so a Go
  program that Windows ends for a damaged heap, `STATUS_HEAP_CORRUPTION`
  (`0xC0000374`), leaves no dump and no event in the Application log.
  `GOTRACEBACK=wer` turns it back on, and Windows then writes a minidump
  to `%LOCALAPPDATA%\CrashDumps`, as `LocalDumps` sets it on the test
  machine. The access violation in iteration 44's hang dump, `ntdll.dll`
  at `0x53f1b`, is in the function only `RtlFreeHeap` calls: the heap
  was damaged before `ExitProcess` freed it.
- **Windows tells of a directory's changes only from the first
  `ReadDirectoryChangesW`.** What changes after the directory is opened
  but before that first read is not told of; what changes between two
  reads is kept for the next. compose watch had said "Watch enabled"
  before its first read was issued.
- **A store's 30,000 build cache entries slow the commands that read
  them all**, `container prune`, `image prune`, `builder prune` and
  `system df`, the last three under the store's lock, which `run` waits
  on. A stress of 1,539 `--no-cache` builds left that many in the e2e
  store, and the matrix after it was a third slower, with three tests
  past their times.
- **Testcontainers' Kafka module runs a script it copies in after the
  start**: its command waits, `while [ ! -f /tmp/testcontainers_start.sh
  ]; do sleep 0.1; done`, and execs the file as soon as it is there.
  Linux refuses to exec a file some process still has open for writing,
  `ETXTBSY`, and `sh` exits 126. A copy that makes the file at its name
  before its data is in can lose that race; Docker's does it in
  microseconds, runwhp's waited on the host's stream.
- **Docker 29's host network, as runwhp follows it** (Docker 29.10.2 in
  WSL). `-p` is discarded with "WARNING: Published ports are discarded
  when using host network mode", the API's create returning it as a
  warning; `-P`, `--expose`, `--hostname`, `--dns*` and `--add-host` are
  taken, the last turning `/etc/hosts` from the host's own into the one
  Docker writes. `--ip` is "invalid config for network host: invalid
  endpoint settings", an alias "network-scoped aliases are only
  supported for user-defined networks", a second network "conflicting
  options: cannot attach both user-defined and non-user-defined
  network-modes", and `network connect` and `disconnect` have texts of
  their own. Inspect gives `Networks.host` with every address empty and
  `Ports` `{}`; `docker port` prints nothing. Docker Compose prints the
  same warning for `ports:` beside `network_mode: host`, and refuses
  `networks:` beside it as "mutually exclusive". BuildKit refuses `RUN
  --network=host` with "network.host is not allowed" unless `--allow
  network.host` grants it, and `build --network host` runs every `RUN`
  on the host's network.
- **cgroup BPF programs assembled by hand pass the verifier** on runwhp's
  6.18 kernel and on WSL's 6.6, and attach to a cgroup with
  `BPF_F_ALLOW_MULTI`: `sock_ops` with `TCP_LISTEN_CB`, bind and post-bind,
  `sock_release`, connect, UDP sendmsg and recvmsg, and getpeername. They
  load in 1.7 ms once hash maps are made with `BPF_F_NO_PREALLOC`; an LRU
  map of 65,536 entries, which preallocates, cost several milliseconds
  and megabytes.
- **Linux will not have a BPF program send IPv6 UDP to an IPv4-mapped
  address.** `udpv6_sendmsg` refuses the rewrite with `ENOTSUPP` (524),
  "BPF program rewrote IPv6-only by IPv4-mapped IPv6. It's currently
  unsupported.", so a datagram sent to `::1` cannot be redirected to the
  gateway; a connect's rewrite can, for TCP and connected UDP. An
  `IPV6_V6ONLY` socket so rewritten gets `ENETUNREACH`.
- **A post-bind program sees the port the kernel chose**, so it cannot
  tell a UDP client's socket, bound to port 0, from a server's bound to a
  port in the ephemeral range: a test server on port 51910 went
  unpublished. The bind program, before the bind, sees the port asked
  for, and marks port-0 sockets by cookie for the post-bind one to skip.
- **`route_localnet=1` on `eth0`, with a DNAT to `127.0.0.1`,** lets a
  connection that arrives on `eth0` reach a listener on `127.0.0.1`
  alone; without it the guest resets it.
- **The guest's connection tracking table held 2,048 connections.** Once
  nftables' NAT is in use, as a user-defined network's DNS and the host
  network's DNAT use it, every connection is tracked, and stays so for
  120 s after it closes. 5,000 connections to a container's own server
  timed out after about 2,200, on a user-defined network as on the host
  network. Init now sets `nf_conntrack_max` to 262,144 and the hash to
  16,384 buckets, before `/proc/sys` turns read-only; resizing the hash
  waits about 13 ms for RCU, so it is written from another goroutine.
- **Each cgroup BPF attach type turns a static key on**, and in a WHP
  guest that costs: the kernel patches its text with IPIs to every vCPU.
  Attaching the host network's 13 programs took 0.15 to 1.1 ms each,
  4 to 10 ms in all, where the device program's attach takes 0.15 ms,
  and the device program's waits for the same lock meanwhile.
- **Opening a listener pair on `127.0.0.1` and `::1`** takes 0.12 ms for
  TCP and 0.09 ms for UDP. Hyper-V reserves ranges of ports, 62901-63500
  on the test machine, where a bind fails with `WSAEACCES`.
- **BuildKit's executor calls the network's `Namespace.Set` after it has
  set the step's cgroup path**, and keeps the providers map the worker's
  options hold, so a host provider of runwhp's own can move each
  `network=host` step into a cgroup that has the programs.
- **nerdctl 2.4.2 refuses `--network host` on Windows itself**: "failed
  to verify networking settings: cannot use host networking on
  Windows", before containerd or the shim sees it.
- **Go's clock on Windows moves with the timer interrupt**, every
  0.5 ms on the test machine, so a stdin round trip of 0.3 ms timed with
  `time.Now` read 0 more often than not. The benches time short spans
  with `QueryPerformanceCounter`.
- **A reader that opens a file without `FILE_SHARE_DELETE` and an
  editor's save get in each other's way.** Windows' rename holds the file
  it moves with delete access, so `os.Open`, which shares reads and writes
  but not deletes, fails with a sharing violation while the rename runs;
  and while such a reader has the file open, the rename fails. With 3,000
  renames of a file written aside over another, beside opens of it, 4,920
  opens and 1,878 renames failed on ReFS; opened sharing deletes, none
  did. A rename over a file some program has open fails whatever its
  sharing.
- **Docker 29's PID 1, as runwhp follows it** (Docker 29.10.2 in WSL).
  `echo $$` prints 1, and an exec's shell is in the same namespace; `kill
  -9 1` from an exec, and `kill -9 $$` or `kill -TERM $$` from PID 1
  itself, do nothing. `stop` of `sleep 600` takes 10.35 s and ends 137,
  with `-t 2` 2.29 s, and of a shell that traps TERM 0.32 s, with its own
  code. SIGINT from a foreground `run` without a terminal is ignored.
  `--init` binds tini read-only at `/sbin/docker-init` and runs
  `/sbin/docker-init -- CMD`: the command is PID 7, its parent 1; HUP,
  USR1, INT, QUIT and TERM are passed on, orphans reaped, and the exit is
  the command's, 137 for `kill -9 $$` and 143 for TERM; `stop` of `sleep`
  takes 0.29 s and ends 143. Inspect gives `HostConfig.Init` true with
  it, null without. With `--cap-add SYS_BOOT`, `reboot -f` ends the
  container with 129 (128 and SIGHUP), `halt -f` and `poweroff -f` with
  130 (SIGINT), from a child too; without it, "reboot: Operation not
  permitted", exit 1. With `-t`, `/dev/console` is a bind of the pty
  (devpts, 136:0); without, there is none. `RUN echo $$` prints 1 under
  the classic builder and BuildKit.
- **A pty master reads EIO whenever no slave is open**, not only once the
  last has closed for good. systemd opens `/dev/console` for each status
  line and closes it again, and once journald had its stdout, kind's
  node's console lines stopped reaching `docker logs`: init read EIO
  between two lines and took the terminal for closed. Init now keeps a
  slave of its own open until the process ends.
- **kind's node entrypoint remounts `/sys` read-only**, and stops if it
  cannot. The kernel has a sysfs for each network namespace, the
  container's being the guest's own, and refused the remount with EBUSY
  while init held files of it open for writing: `rcu_expedited`,
  conntrack's `hashsize`, the PCI bus's rescan. A sysfs mounted through
  `fsopen` from a thread that has unshared its network namespace is
  another superblock, so init writes through one of those, mounted
  nowhere, at some 0.5 ms of such a boot.
- **kubelet sizes its node by `MemTotal` as it starts.** In a guest that
  boots on 256 MiB and grows, kind's node had a capacity of 745 MiB, which
  never followed the guest's growth, and stayed NotReady. A privileged
  container's guest now boots with all its memory.
- **Page cache counts as available, so a thrashing guest did not grow.**
  kind's node read its files back some 3,500 pages a second as each
  crossing of `memory.high` dropped them, and memplug, seeing more than
  twice its headroom available, declined to grow. The pod cgroup's
  `workingset_refault_file` and `workingset_refault_anon` count it.
  `workingset_activate` would not: without swap it counts only refaults
  the active list takes back, which misses a working set larger than the
  guest. runwhp's kernel has no multi-gen LRU. A container re-reading a
  600 MiB file in a guest of `-m 2g` stayed on 233 MiB, reading the file
  from disk on every pass; with refaults read as a rate over 0.5 s, it
  grew in 0.6 s, and read the file from cache in 0.01 s rather than 0.47.
- **kindnet's network policies set a conntrack label** on the connections
  a policy allows, and its nftables rule failed with EOPNOTSUPP without
  `NF_CONNTRACK_LABELS`; kube-proxy counts the invalid packets it drops in
  an nfacct object. WSL's 6.6.114.1 has kube-proxy's matches, ipsets and
  VXLAN as modules, which a runwhp guest cannot load.
- **What Testcontainers' k3s modules send.** Java's `K3sContainer` asks for
  a privileged container with `CgroupnsMode: host`, a read-write bind of
  `/sys/fs/cgroup`, and tmpfs on `/run` and `/var/run`; Go's for the same
  without the bind or the cgroup mode. k3s then pulls its packaged
  components, and the pause image, `rancher/mirrored-pause`, from Docker
  Hub.
- **kind on runwhp and on WSL's Docker**, one node, on the test machine:
  create 13.7 to 15.5 s against 14.6 to 15.9 s, Ready 28.8 to 30.6 s
  against 30.6 to 31.5 s, and delete 0.7 s against 1.3 s. Loading
  kindest/node into WSL's Docker grew its virtual disk by 2.4 GB, which
  WSL does not give back.
- **Docker 29's links live on the endpoint.** On a user-defined network
  `--link db:dbal` lands in `NetworkSettings.Networks.NET.Links` as
  `db:dbal`, and `HostConfig.Links` stays null. Docker checks no target at
  create or start: a missing or stopped one is taken, and the alias
  resolves once the target runs on a network the two share. On the
  default bridge the CLI warns that links are deprecated, and the link is
  a line of `/etc/hosts`; Docker 29 sets no environment variables for it.
  `rm --link` of a link on a user-defined network answers "No such
  container" for `app/alias`, and "Conflict, cannot remove the default
  link name of the container" for a name alone.
- **Docker Compose 5 sends links of its own.** `compose run` while its
  service runs gives the one-off container links to the service's
  containers, so the service's name resolves in it, and its container's
  name; a runtime that refuses `HostConfig.Links` fails `compose run`
  there.
- **Docker 29's `images` has a new default view**, even to a pipe:
  `IMAGE`, `ID`, `DISK USAGE`, `CONTENT SIZE` and `EXTRA`, a row a name,
  sorted. `--format table`, `--digests` and `--no-trunc` give the older
  table, and templates the older fields; `.VirtualSize` is gone. Within an
  image of several repositories, the CLI orders the rows by a Go map's
  iteration, so their order changes from run to run.
- **Docker 29's filters.** `publish` and `expose` match running containers
  only. `before` and `since` take a name or a whole ID, not a short one.
  `until` takes a duration, a timestamp, local without a zone, or Unix
  seconds; volume prune refuses it, and `system prune --volumes` with it
  stops before anything is removed. Events' CLI ignores filter keys it
  does not know, and buildx's prune ignores unknown filters, where the
  Engine API refuses them. In WSL, a `system prune --filter label=...`
  did not keep buildx's prune to the label, and removed 9.6 GB of build
  cache that was not the test's.
- **Docker's template errors.** A template that fails to parse exits 64,
  with "template parsing error:" for `info` and `version` and "Error
  parsing format:" for `events`; one that fails to execute exits 1, naming
  the formatter's Go type, `*formatter.ContainerContext` say. `events`'
  `.Status`, `.ID` and `.From` are gone in Docker 29. `inspect` runs
  templates over JSON decoded into a map, so a missing field reads "map
  has no entry for key".
- **`--volumes-from` in Docker** copies binds, read-only ones staying so
  even with `:rw`, named and anonymous volumes and socket binds, but not
  tmpfs; `:ro` makes all read-only, and `-v` at the same path wins. A
  running source and a `--rm` source are both taken. In runwhp, the
  volume claim already shared a volume a created container's waiting VM
  held, and refused one a running container held, with a hint to restart
  it: the data-container pattern needed no new code.
- **WHP's scheduler honours a vCPU thread's affinity.** Two spinning vCPUs
  whose threads had CPUs 2 and 5 kept those at 100 %, and the host's other
  CPUs at their idle load; six vCPUs of three guests on one CPU kept time,
  with no soft lockups, and stopped cleanly. The boot processor runs on
  the caller's thread and the others on locked goroutines, which go back
  to Go's pool when unlocked, so their old affinity is put back first.
- **A MAC of the user's own needs one change in the router.** Peers,
  ARP and neighbour answers, the directory's lookup by MAC and link-local
  addresses all followed the endpoint's MAC already; only the drop of
  frames to MACs other than `02:42`'s assumed every MAC was derived.
- **A killed process's handles outlive its end.** After `Wait` returns
  for a runwhp killed with `TerminateProcess`, its exclusive lock file
  stayed open for up to 1 ms on an idle machine, and in 2 of 20 tries
  something else, likely Defender as the handle closed, held it for half
  a millisecond after that. A `list` that probed the lock once took the
  container for running.
- **The BPF verifier gives up on a pending signal.** `BPF_PROG_LOAD`
  returns EAGAIN when a signal is pending as the verifier works, and Go's
  runtime preempts goroutines with SIGURG, the more often the more CPUs are
  busy: in a guest of 16 vCPUs, BuildKit's host-network step failed to
  load runwhp's programs. libbpf and cilium/ebpf load again; with SIGURG
  sent every 50 us, 200 loads in a row succeed when tried again for up to
  2 s, and the first fails without.
- **Docker's templates cost size, not time.** runwhp's binary grew from
  28.7 to 34.5 MB with `text/template`, as the linker keeps every
  exported method of a type a template may reach; `inittrace` showed the
  template packages' init at 0 ms, and `run` and `exec` within about a
  millisecond of iteration 53's.
- **Docker 29's volumes are shared at once, in one kernel.** Two
  containers on one volume see each other's files at once, `flock -n` from
  one fails while the other holds the lock, inotify in one sees the
  other's `touch`, and `docker cp` into a created container's volume while
  another runs works.
- **Docker's local driver checks its options at create, and the device at
  mount.** An unknown key is `invalid option: "foo"`, `size` is "quota size
  requested but no quota support", `o` or `device` without `type` "missing
  required option: "type"", and `type=tmpfs` without `device` "missing
  required option: "device""; `type=none` without `o=bind`, or without a
  device, is taken. A missing or relative device fails the mount, `./rel`
  included, which Docker Compose 5.8.1 passes on unresolved from
  `driver_opts: {device: ./data}`. An empty folder is filled from the
  image; `inspect` gives the options exactly as given; `volume rm` leaves
  the folder; `system df -v` lists no volume with options. A tmpfs volume
  is shared by containers running at once and empty again once the last
  stops; `o=size=10m,uid=1000` gives a directory `drwxrwxrwt 1000 root`,
  without `noexec`, `nosuid` or `nodev`, and a bad `o` fails at mount with
  "invalid argument".
- **A session can move between guests by file handle.** On ext4,
  `name_to_handle_at` on an `O_PATH` descriptor gives an 8-byte handle,
  and `open_by_handle_at` on another mount of the same disk, after an
  unmount, reopens files and directories, given a mount descriptor that is
  not `O_PATH`. A file reopened so is a disconnected dentry, whose
  `/proc/self/fd` link reads "/", so volfs exports each node's path too,
  and reopens by path when it still names the same inode. An orphan,
  open and unlinked at the unmount, answers ESTALE. ext4's directory
  offsets carry over: reading on from a recorded offset after the remount
  gave the remaining names, none twice. `F_GETFL` gives a descriptor's
  flags, with `O_NOFOLLOW` kept, which a reopen by path must drop.
- **A running container's guest can serve its volume without changing
  what its processes inherit.** A volume's server sets init's umask to 0
  for the processes asking; a container's init cannot, as execs inherit
  it. Creations run instead on locked threads that called
  `unshare(CLONE_FS)` and set a umask of 0 there, and the container's
  `exec umask` stays 0022.
- **Shutting a vsock down for reading stops the host's writes, not its
  reads.** runwhp's vsock device answers the host's writes with EPIPE once
  the guest shuts its socket for reading, and goes on delivering what the
  guest sends: a guest handing a session on stops reading, sends its last
  replies and a note, then closes, and the relay drops what the container
  sends meanwhile, which the container sends again to the new server.
- **A request through a container's guest costs a halted vCPU's wake.** A
  lookup of a name that is not there took 596 us through a holder that
  let its vCPUs halt, 322 us through a volume's server that spins them for
  500 us after each request, and 494-620 us through a server with its
  spinning off; spinning in the holder too, 312 us.
- **`disk.Open`'s retries cost a start on a held volume 300 ms.** The
  exclusive open of a disk another process has retries three times, 100
  ms apart, for a scanner that holds it a moment; for a disk a running
  container has, that only waited. The open now tries once when a
  container has the disk, and a start on a held volume takes 177 ms, 10
  more than on a free one.
- **A file system can be mounted over a container's `/proc/meminfo` from
  outside its tree.** `fsopen("fuse")`, `fsconfig` with the `/dev/fuse`
  descriptor, `rootmode`, `allow_other` and `default_permissions`, and
  `fsmount` give a mount in no namespace; `open_tree(OPEN_TREE_CLONE)` of
  its file gives a detached clone, which the container's process moves
  onto `/proc/meminfo` with `move_mount(..., MOVE_MOUNT_F_EMPTY_PATH)`
  after mounting its own `/proc`. 6.18 allows a source that is an
  anonymous namespace's root. Done while init makes the root, it adds
  0.11 ms before the root is entered and 0.05 ms at the process's start:
  `run --rm -m 512m` took 158.0 ms against 158.2 without the view.
- **A container's memory controller files come late.** `memory.current`
  and `memory.stat` are not there when init makes the container's cgroup:
  the controller is enabled when the limits are set, later. The view opens
  them at its first read.
- **A small FUSE file costs a few round trips a read.** An open, a 64 KiB
  read and a close of the view took 141 us at first on one vCPU; the
  rendering was 61 us of it, 98 allocations, and is now 3.6 us and one.
  The kernel's FLUSH needs an ENOSYS once, after which it sends none. Now
  36-45 us on one vCPU and about 190 on four, against 10 for a kernel
  file: the rest is waking another vCPU, which halts when idle. The OPEN
  must stay: without it the kernel keeps the page cache and, with no
  direct I/O, reads a file of size 0 as empty. busybox's `read` builtin
  reads a byte a call, 28 round trips a line.
- **busybox's `cat` reads a FUSE file through the page cache.** It sends
  the file with `sendfile`, which FUSE serves by splicing from the page
  cache even with `FOPEN_DIRECT_IO`, up to the inode's size: the view,
  whose size is 0, gave nothing, where Python's reads gave the text. Before each OPEN's reply init's server now sends a
  `FUSE_NOTIFY_STORE` of one byte at 1 MiB - 1, which makes the inode
  1 MiB long; the open drops the stored page, the splice asks the server,
  and the kernel takes the server's shorter answer as the file's size.
- **`sysinfo(2)` is the guest's.** busybox's `free` takes total, used,
  free, shared and buffers from it, 234 MiB in a guest of a 1 GiB
  container, and available from MemAvailable, 1023 MiB: less total than
  available. glibc's `sysconf(_SC_PHYS_PAGES)` asks it too. procps's
  `free` and `top` read `/proc/meminfo`.
- **kubelet sizes its node from MemTotal, once.** A kind node whose guest
  grows and whose `/proc/meminfo` gives `-m` has a capacity of `-m`
  (7852Mi, the default), where iteration 53's growing node, which saw
  745 MiB, stayed NotReady. With the view, a single-node cluster was
  created in 14.1 s and Ready in 30.8 (medians of 3), against 13.5 and
  28.9 for nodes with all their memory, with no pod evicted and no memory
  pressure, and held 1187 MiB of the host's idle at 2 minutes, against
  2683.
- **WHP maps a file's view into a guest.** A view of a file opened for
  read and execute, mapped `PAGE_EXECUTE_READ`, goes into the guest with
  `WHvMapGpaRange` for read and execute: the guest reads the file, the
  process's commit does not grow, two processes' guests share the
  physical pages, a guest's write is a memory-access exit, and
  `WHvAdviseGpaRange`'s populate with read access faults pages in (with
  write access, E_ACCESSDENIED).
- **A raw pmem namespace needs BTT or PFN.** nd_pmem's probe failed with
  -ENXIO and said nothing: `devm_nsio_enable` is a stub returning -ENXIO
  unless ND_CLAIM is built, which only BTT or NVDIMM_PFN select. Found
  with a kernel printing along the probe; `CONFIG_NVDIMM_PFN=y` fixes it,
  with device DAX off.
- **WHP starts guests with their MTRRs off, which makes DAX uncached.**
  With MTRR_DEF_TYPE 0, Linux's memory types make a write-back mapping of
  anything not RAM uncached-minus, and DAX read at 53-63 MB/s. runwhp now
  sets MTRR_DEF_TYPE to enabled and write-back (0x806) on every vCPU,
  which cost no measurable boot time.
- **Mapping a view into a guest costs 17 ms a GiB, and unmapping as
  much.** Mapped whole at boot, kindest/node's 916 MiB of layers made its
  run 35 ms slower. runwhp maps 2 MiB at a time on the guest's first
  touch, a memory-access exit of about 80 us, and unmaps after the
  partition is deleted, in a goroutine.
- **Host faults cost a cold guest read 13 us a page.** Reading
  python:3.12-slim's `/usr`, 108 MiB, took 374 ms without populating the
  touched chunks and 120 ms with; runwhp populates, after boot, the chunks
  the guest touched while booting, and maps and populates ahead those
  earlier boots of the same layers touched.
- **The page structures of DAX cost 12.5 MiB a GiB, and some boot time.**
  The guest's kernel describes the region's pages, 64 bytes for each
  4 KiB, as it does RAM's: a run of kindest/node committed 10-12 MiB more
  at its peak. An image of 1.82 GiB of layers ran `true` in 164.3 ms
  against 158.2 on the block disk; alpine in 154.5 against 155.7.
- **A boot's RAM profile flapped with DAX.** Mapping the region moved
  which RAM the guest touched at boot, so the RAM profile learned from one
  run missed in the next, about 2 ms; regions of 128 MiB or more learn a
  profile of their own, per layer layout, beside the RAM profile.
- **Linux warns of a GPT whose backup is not at the device's end.** The
  region is the layers' GPT rounded up to 2 MiB, so the GPT is now made
  for the region's size.
- **A guest's write to the region stopped it.** A privileged container
  that made `/dev/pmem0` and wrote to it with `dd` ended with exit 125,
  "the guest wrote to read-only memory". init sets the device read-only
  with BLKROSET, so a write fails with EPERM, unless a privileged process
  sets it writable again.
- **DAX reads layers in place faster than virtio-blk, cold most of all.**
  Reading every file of kindest/node, 898 MiB, took 0.42 s warm and
  1.16 s with nothing of the layers in the host's cache, against 0.98 and
  6.2 s on the block disk (iteration 55's 0.98 and 6.0), medians of 9.
  The block disk's cold reads go at about 150 MB/s, and the view's at
  about 800; why the block disk's are so slow is not measured.
- **Shared pages show in working sets, not in commit.** Ten idle
  node:22-alpine containers committed 1088 MiB together with DAX, against
  1349 on the block disk and 1326 on iteration 55; their private working
  sets were 704 MiB, with 101 shared, against 1215 and 16. postgres's
  memory is its own: ten idle postgres:17-alpine committed 1768 MiB with
  DAX, against 1746 and 1722, the page structures costing more than the
  little the guests had cached. python:3.12-slim's committed 1243 against
  1423 and 1416.
- **The first arm of a memory bench measures from a lower baseline.**
  Ten idle containers of each arm in turn, measured by Windows's
  Available MBytes before they started and at 2 minutes, made whichever
  arm ran first look 300-450 MiB lighter, whatever its build: its
  baseline was that much lower, 10 s after what ran before it. Among the
  arms after the first, iteration 55's build and the block disk took the
  same, 1285-1345 MiB, and DAX 17-18 % less. The runwhps' private
  working sets and the largest shared one show it without a baseline.
- **A mapped layer cannot be deleted.** runwhp opens a layer it maps
  with only read sharing, so a delete or rename fails, "Device or
  resource busy" from MSYS's `rm`, rather than leaving the name to a file
  still mapped. `rmi -f` and the prunes keep a running container's layers
  already.
- **A step's key does not depend on the host.** A store cloned and built
  from another directory, with other file times, named context paths and
  secret files, found every step cached, and gave the same image ID:
  `COPY` from the context, a stage and a named context, binds, a secret, a
  cache mount, `--link`, `WORKDIR` and an arm64 stage. So a cache can be
  read elsewhere. `ADD` of a URL without Last-Modified takes the time it
  was fetched, and is never cached.
- **BuildKit's failed cache imports do not fail a build.** Its vertex
  `importing cache manifest from REF` ends in `ERROR: failed to configure
  registry cache importer`, and the build exits 0; a missing local cache
  is a warning at the end. With several targets, bake prefixes vertices,
  `[web stage 1/2]`, and with one it does not.
- **Fetching layers on demand spares whole images.** The results of a
  stage whose steps are all cached are enough: a second stage's `COPY
  --from` is found by its key, so neither the stage's layers nor its base
  are fetched. A 200 MB layer exported with `mode=max` took 1.3 s, writing
  it over unchanged 3 ms more than the cached build, and building from it
  on an empty store 0.5 s.
- **Copying a store with `cp -r` can fill the disk.** Each cache mount's
  volume is a sparse disk of 64 GiB, which `cp` writes out in full. Leave
  `buildcache/volumes` out.
- **Test data checked out with CRLF failed `TestMeminfo`.** With
  `core.autocrlf` on, git gave a guest's saved `/proc/meminfo` Windows line
  ends; `.gitattributes` keeps them now.
- **WHP shares writable memory between a guest and other processes.** A
  section of the page file, reserved whole and committed 2 MiB at a time,
  is mapped into a guest for reading and writing with `WHvMapGpaRange`, as
  a file's view is, also while the guest runs, and into other processes
  with a duplicated handle. With both sides spinning, 100,000 round trips
  between a process and a guest's init took 86 ns each.
- **ext4 with DAX is a program's way to a range of physical memory.**
  runwhp's kernel has neither `/dev/mem` nor UIO, and a block device cannot
  be mapped in place. The host formats the memory as ext4 before the guest
  sees it as a virtio-pmem device; init mounts it `dax=always`, makes an
  `O_TMPFILE`, writes it once, so that no extent is left unwritten, asks
  `FS_IOC_FIEMAP` where it lies, and maps it: 0.9 ms for the mount and
  2.9 for a 1 MiB file. `fsmount` keeps it out of the container's sight.
- **Plugged into a running guest, 64 MiB of it take Linux some 10 ms,**
  for their page structures, on top of 2.7 ms for the bus's rescan. Waited
  for, it made the first start beside a volume's holder 16 ms slower; the
  container now goes on booting meanwhile.
- **A request between guests costs what waking threads costs, no more.**
  An uncached `fstat` on a shared volume took 155 us through the pipe and
  vsock. Through shared memory, with each side asleep between requests, it
  took 246; with the vCPU looking for its reply, 183, of which 125 in the
  server's guest, where a spinning thread woke the reader through Go's
  scheduler; with the reader looking itself, 22. From the container's queue
  to its vCPU let go takes 7 of those, less than a bind mount's 15.
- **A goroutine made beside a busy one waits for another thread.** A
  change handed to a goroutine while its maker went on looking at the
  memory took over 400 us to be served; with `runtime.Gosched` after `go`,
  Go runs the new goroutine next on the same thread, and 64.
- **Large frames were copied six times, one after another.** A 512 KiB
  write took 1.75 ms, 0.33 of them the server's `pwrite`. Showing the other
  side 32 KiB at a time, writing frames straight into the ring, handing
  the buffer read into to the goroutine that serves it and using the
  request's again took it to 1.2.
- **The kernel asks before it lists a directory from its cache,** with an
  OPENDIR, whose reply says whether the listing may be kept
  (`FOPEN_CACHE_DIR`, `FOPEN_KEEP_CACHE`), so a server that knows which
  guest listed what needs recall nothing. Without KEEP, the kernel drops
  what it has. It forgets a directory's atime at each listing, though, so
  `find`'s `lstat` of each directory is a request again.
- **A listing from the cache brings no attributes,** where READDIRPLUS
  brings every entry's: once their leases end, `ls -l` asks for each. The
  server has a guest that looks names up in a directory list it anew.
- **Windows reserves ranges of UDP ports,** some 600 from 49244 on this
  machine on 22 December, apart from TCP's: a bind to one fails with "An
  attempt was made to access a socket in a way forbidden by its access
  permissions". `netsh interface ipv4 show excludedportrange protocol=udp`
  lists them.
- **`WHvCancelRunVirtualProcessor` on a deleted partition damages the
  process's heap.** The handle is a pointer Windows does not check. A
  cancel while `WHvDeletePartition` runs, or after it, ended a test process
  with `STATUS_HEAP_CORRUPTION`, `0xC0000374`, 8 times in 8; cancels of
  deleted vCPUs, while the partition is there, do no harm. Where the heap
  is next used decides what is seen: that status, or an access violation in
  `RtlFreeHeap`, in `closesocket` once. `HeapValidate` on each heap
  `GetProcessHeaps` lists finds the damage at once, with no debugger.
- **Go's `select` takes any of the cases that are ready.** The loop that
  cancels the vCPUs waited on "all have stopped" and on a 10 ms tick: when
  one round of cancels had taken longer than the tick, both were ready, and
  half the time it went round again, as the partition was deleted.
- **A pointer given to `syscall.SyscallN` stays where it is only until the
  call returns.** x/sys/windows's wrappers, `ReadDirectoryChanges` among
  them, call it so, and the compiler leaves an `OVERLAPPED` made for them on
  the goroutine's stack, which moves as it grows. Windows writes there when
  the I/O ends, later. `LazyProc.Call` moves its arguments to the heap.
  `runtime.Pinner` does too, and says why. `go build -gcflags=-m` tells: a
  variable that is safe is "moved to heap".
- **`CancelIoEx` cancels what is pending as it is called.** A read issued
  just after waits for good: whoever issues one has to look again
  afterwards whether it is still wanted.
- **`FILE_OPEN_REPARSE_POINT` is about a path's last name alone.** Links
  before it are followed. `OBJ_DONT_REPARSE` refuses them, with
  `STATUS_REPARSE_POINT_ENCOUNTERED`, on NTFS and ReFS, and costs nothing
  measurable: 24.0 against 24.5 us an open on NTFS, 8.6 on ReFS either way.
  With both, a link at the end is opened itself. The object manager's own
  links count: `\??\UNC\...` and `\??\Volume{GUID}\...` are refused, and
  drive letters are not, so elsewhere files are opened relative to a
  directory's handle. A rename's or hard link's target given by its whole
  path follows links too, and has no such flag: it is named relative to a
  handle of its directory. `FILE_RENAME_INFORMATION` must be 24 bytes at
  least, though a name of one character ends at 22.
- **A cloud folder's directories pass `OBJ_DONT_REPARSE`,** though they are
  reparse points: the filter that serves them resolves them first, and
  Windows hides the tags from programs that do not ask for them. cldapi
  makes a folder a sync root, and files placeholders, unelevated, which is
  enough to test with; not on ReFS (`0x800701DE`).
- **A crash's minidump tells the command line.** A thread's TEB, the PEB at
  0x60 in it, the process's parameters at 0x20 there and the command line at
  0x70 of those are all in the dumps Windows Error Reporting writes.
- **Virtio's rings bound a driver, not a device.** A split ring's available
  index may move by up to 65,535 at once, whatever the ring's size, and
  descriptors may overlap: 256 of them can name 256 times the guest's RAM.
  A device that takes "at most a queue's worth" for granted has to count.
- **ReFS never reports a removal made while another handle to the file is
  open.** `ReadDirectoryChangesW` gives no record of it, neither then nor as
  that handle closes, whatever access the handle has: 45 of 45, and 0 of 45
  on NTFS. The file is gone from the directory at once either way. Opened
  with `FILE_FLAG_DELETE_ON_CLOSE` and shared with nobody, a file is removed
  with no other handle to it, and that is always reported.
- **A device that waits for "the ring is empty" must see a full one as
  empty too.** With every chain out and none returned, the device has run
  out just the same, and with `EVENT_IDX` it is the look at the empty ring
  that asks the driver for its next notification. A check that returned
  before it, for a driver that offers more than the ring holds, stopped a
  port for good once its reader fell a whole ring behind.
- **Go's runtime writes to stderr if it cannot start a thread,** which it
  cannot in a process that `TerminateProcess` is ending: "failed to create
  new OS thread", `errno=5`, with the exit code still the one given. It
  knows to keep quiet only after its own `ExitProcess`. It asks
  `GetStdHandle` anew for each write, so clearing `STD_ERROR_HANDLE` first
  silences it, and `os.Stderr` keeps its own.
- **Linux starts its processors at once, and those that wait spin.** Since
  6.5, x86 sends each its start-up interrupt together, and each then spins,
  interrupts off, in `cpuhp_ap_sync_alive` until the first has seen to it,
  in their order. The first gives each up to 10 s, asleep between looks.
  Two or three guests of 16 booting at once so had 16 and more vCPUs
  spinning on 16 processors, while those they waited for had yet to be
  started: all of them, and every other container, stood still for 35 to
  85 s, in about one round in twelve of the platform tests at 16 vCPUs.
  `cpuhp.parallel=0` starts them one by one, so none waits: seven guests
  of 16 started at once take 1.3 s rather than 3.4, and one alone 3 ms more.
- **WHP starts a vCPU late on a busy host, because of priorities.** Beside
  20 vCPUs spinning at normal priority a guest of 16 takes 10.8 s to boot,
  one of one vCPU 2.0, and beside 20 busy threads of a program 6.6 and 1.4;
  with the spinning threads one step lower, 0.31 and 0.2, as on an idle
  host. The thread of a vCPU being started is blocked in
  `WHvRunVirtualProcessor` meanwhile, not once switched to, and system
  threads of priority 7 wait to run.
- **To see where a guest's kernel stands,** cancel its vCPUs, read RIP and
  walk the stack through the page tables from CR3: with `nokaslr` and
  `/proc/kallsyms` the words on it that lie in the kernel's text name the
  calls. A thread's switches and processor time, from
  `NtQuerySystemInformation`, tell one kept waiting from one that sleeps.
- **FreeBSD's GENERIC boots on a VMM without firmware** through its PVH
  entry, an ELF note of type 18, with `hvm_start_info`, a memory map and the
  ACPI tables' address. There is no loader to read its settings, so the
  command line, split at spaces and commas, is its environment: root on a
  disk (`vfs.root.mountfrom`), init's path, the serial port's hints. Boot to
  init took 578 ms at first and 91 to 111 in the end: `boot_mute=YES`, as
  each byte on the serial port is an exit; port 0x64 reading 0 and
  `hint.atkbd.0.disabled=1`, or the keyboard is waited for; and CPUID leaf
  0x40000010 with the clock's frequencies.
- **FreeBSD has all processors meet 3,000 times to try the TSC,** spinning,
  though it then uses Hyper-V's clock. Beside 14 other guests that took
  minutes. `kern.timecounter.invariant_tsc=0` has it skip that: four rounds
  of the tests took 118 s before and 12.9 after.
- **What is left is TLB shootdowns.** Each kernel thread's stack made, and
  each large buffer freed, has every processor flush, idle ones woken by an
  interrupt, while the first spins until the last has answered. A third of
  them come from the PCI bus trying each driver on each device, with a new
  buffer for each. On a busy host each costs a time slice. Thread priorities
  for the vCPUs do not help, whichever way: the boot has phases in which the
  first waits for the others, and ones in which the others spin on it, and
  it took from 1.7 to 8 times as long.
- **FreeBSD gives a processor it starts 5 s to begin, then panics:** "AP #2
  (PHY# 2) failed!". On a host whose processors are all busy, a vCPU's
  thread may not have run by then. With `X64ApicInitSipiExitTrap` of WHP's
  extended exits, the interrupts that start a processor exit instead: the
  VMM passes them on with `WHvRequestInterrupt`, and can keep the vCPU that
  sent them in its exit until the other has run, so that the guest's 5 s
  begin only then. That also made an ordinary boot of 4 vCPUs 40 ms
  shorter. To provoke such a fault, hold one thread back: starving it with a
  busy host took the whole machine down with it, and did not show it.
- **What is slow beside busy vCPUs is each wake of a vCPU that halted,** and
  FreeBSD's boot has far more of them than Linux's. Beside a container that
  keeps all 16 processors busy, a FreeBSD container of 4 vCPUs takes 32 to
  42 s to start and a Linux one 4.2. With the busy vCPUs' threads one
  priority step lower, it is 0.5 s and 0.2.
- **UFS with soft updates can lose a synced file's name.** `fsync` writes
  the directory's block, but not the directory's new size when it grew
  within its last fragment: that follows up to 30 s later. After a kill the
  file has no name. Without soft updates names are written at once.
- **UFS2 initialises inodes as it goes,** and notes how far it got,
  `cg_initediblk` in the cylinder group's header, up to 30 s late when there
  are no soft updates. `fsck_ffs` takes inodes past that for unused: of
  21,630 synced files in 50 kills it dropped 17,992. On a disk that was all
  zeros every inode can be marked initialised right after `newfs`, with the
  header's check-hash, a CRC-32C without the final inversion, made anew.
  `fsck_ffs` then reads all of them, so fewer are better.
- **FreeBSD's UFS sends its disk no flush,** not at `fsync` either: a
  trace of the disk's requests had none. A host that offers the guest a
  write cache has to flush by itself.
- **FreeBSD's TCP starts with a receive buffer of 64 KiB,** one frame at an
  MTU of 65,520. The sender then waits for an acknowledgment after each,
  which may be held back 40 ms: 200 MB came in at 40 to 160 MB/s, the slower
  the sooner the program read. With 256 KiB it is 830. The setting is each
  network stack's own, and those of jails do not take it from the kernel's
  environment: it has to be set in the jail.
- **FreeBSD's virtio console loses input:** its driver ignores a full
  buffer. It cannot carry a stream.
- **FreeBSD's kernel loads modules though no loader started it:** without a
  loader's metadata it links them against its own dynamic symbols. fusefs
  and nullfs take 12 ms. nullfs mounts single files too, since 14.
- **FreeBSD's fusefs differs from Linux's in what a server must know.** Its
  `O_CREAT`, 0x200, is Linux's `O_TRUNC`: a server that reads its flags as
  Linux's empties a file it means to open. The mount option `linux_errnos`
  has the kernel translate errors, but not flags. It does not drop a file's
  cached pages as its time changes, so an edit that keeps the size is never
  seen unless an open's reply leaves `FOPEN_KEEP_CACHE` out. It reads the
  page it writes in part through a handle opened for writing alone. It
  writes access times back, a SETATTR for each file read, unless mounted
  `noatime`. It names the asking process in a request, not the thread.
- **fusefs keeps a program's file handle after the program has closed the
  file,** until nothing has the file open, and has processes without a
  handle of their own use any there is that fits. A handle that stands for
  nothing, as the one that replays a change had, then breaks another
  process's reads. Its FLUSH, sent at each close, is the one sign of a close.
- **Windows refuses to rename a file over one that is open,** even with
  every sharing allowed, on NTFS as on ReFS, though `ReplaceFile` does it. A
  kqueue watcher keeps each file open, so an editor could not save. The
  host's handle is closed a moment after an open that is not followed by a
  read, and opened again, by name and checked by its ID, if it is needed.
- **On FreeBSD a truncate is no write to a watcher:** it raises
  `NOTE_ATTRIB` and `IN_ATTRIB`. Only a write of at least a byte raises
  `NOTE_WRITE` and `IN_MODIFY`. Both reach watchers through nullfs, whose
  vnodes hand them to those below.
- **ext4 counts its mounts in 16 bits:** a volume mounted 65,536 times has a
  count of 0. Its last mount's time, 0 only if there was none, tells a
  volume nobody has used.
- **A guest's vCPUs best give way all together.** One of them lowered alone
  can hold a lock another, at the usual priority, spins for. And a guest
  that gives way and gets nothing uses little, so it looks idle: that it
  then has its usual priority back is what keeps it from starving.
- **A jail in a jail keeps a network out of its reach:** the outer has a
  network stack of its own, and the inner, with `ip4=inherit` and
  `ip6=inherit`, uses it but may not change it.
- **A struct's offsets are best had from a compiler.** One of UFS's was
  counted by hand four bytes off, onto a field of flags whose bit happened
  to say the same with soft updates on. The tests, which made their disks
  with the same constant, passed.
- **FreeBSD's fusefs wakes a sleeping reader for every request,** with
  `wakeup_one`, though another thread is polling `/dev/fuse` at that moment.
  With a thread for each processor asleep there, each request cost 90 us more
  than it took. One thread that polls for a moment before it sleeps, with the
  others asleep somewhere else, brought a look-up from 112 us to 23-38.
- **A program can have the host answer it in place.** FreeBSD's `/dev/io`
  gives a thread the right to use I/O ports, and `/dev/mem` maps memory the
  kernel was not told of: a write to a port exits to the VMM, which answers
  in that memory before the program goes on, with no driver in the guest.
- **UFS gives a file its new change time late if a program wrote it through a
  mapping:** as its pages are written out, seconds later, or as it is
  unmounted. `sync(2)` has that begin at once. Every other change moves the
  time at once, and no program can set it, so with the file's number and
  generation it tells a file that was not touched.
- **`os.Root` opens every directory of a path anew** for each file it is
  asked about, five system calls and more in a deep tree. Going from an open
  directory to what is in it, with `openat` and `fstatat`, compares two trees
  of 8,300 files in a third of the time.
- **FreeBSD numbers the types of `fcntl` locks otherwise too:** read, unlock
  and write are 1, 2 and 3, and Linux's 0, 2 and 1. fusefs passes its own on.
  It keeps `flock` locks to itself, and appends at the size it last asked
  for, not with `O_APPEND`.
- **On FreeBSD a device joins a running guest by an ioctl on
  `/dev/devctl2`:** `DEV_RESCAN` of `pci0` finds it, and `DEV_DELETE`, forced,
  of `pci0:0:3:0` lets go of one, after which it must have left the bus
  before the next rescan, or it is found again. An `RTM_DELETE` of a route
  that names a gateway of 0.0.0.0 matches none: it has to name no gateway.
- **pkg's first catalogue takes 130 s, and not on runwhp's account.** 99 s of
  it is pkg 2.9 building an index of every package's files, on one processor,
  with next to no system calls; it has no setting for that. Programs compute
  as fast in a FreeBSD guest as on Windows.
- **What a guest frees may be zeroed on the host only after a flush.** A sparse
  file's zeros may last though the write that said the file was gone did not.
- **Linux goes on without a processor that does not begin within 10 s,** and
  sets up the next one, with the stack and number it hands over in one
  place for all. If the late one begins after all, two processors run on one
  stack: of 24 guests of 16 vCPUs, one to three of them held back by 10 s
  or more, 4 hung, with two vCPUs spinning in `cpuhp_ap_sync_alive`, in an
  oops's lock or in a call to all processors, 9 crashed, and one had 15
  processors. On a host short of memory and processors Windows took that
  long once. Neither command line nor `/proc` has the 10 s, so the vCPU that
  sends the start-up interrupt has to be held until the other has begun.
- **What is answered while the guest's processor waits must not wait for the
  guest.** With one vCPU held in an exit, nothing in the guest goes on, and
  what the host waits for may be stuck in it. Runs with one vCPU show that
  soonest: with two it takes both to be held.
- **WHP's run time of a vCPU says little of whether it has run:** making one,
  setting its registers and requesting an interrupt for it add to it, some
  100 us, and while it runs the number changes only every half millisecond
  or so. The count of what the hypervisor intercepted, CPUID and control
  registers, goes up 20 to 30 us after the start-up interrupt.
- **Two UFS volumes, alike and fresh, differ more than two builds do.** `rm` of
  1,000 files took a median of 245 to 405 ms from one volume to the next,
  the same build each time. By rounds on one volume, answering discards
  together seemed to save a fifth, and was built; over fresh volumes it cost
  a tenth, and was taken out. A bench of a disk needs several of them.
- **A program started through a junction starts 3 ms later.** `CreateProcess`
  took 6.6 ms for `current\runwhp.exe`, `current` a junction, against 3.7 for
  the file itself, on NTFS and ReFS alike, which made an installed `exec` 13 %
  slower. A hard link costs nothing.
- **Windows gives a process's path by its file's name, follows a renaming, and
  not a replacement.** `QueryFullProcessImageName` gives the new name of a
  program that was renamed as it runs. If another file took its name in one
  step, with `MoveFileEx` or `os.Rename`, which Windows allows if the program
  has another hard link, it still gives the old path, which is the other file
  by then. So runwhp renames the old link first. A hard link to a program that
  runs can be deleted, the last name of it not.
- **`FindFirstFileNameW` lists a file's hard links**, in 0.2 to 0.6 ms, on
  ReFS too.
- **The optional features' choices are in the registry**, readable by anyone,
  under `Component Based Servicing\Notifications\OptionalFeatures`, `Selection`
  1 or 0, for those that can be chosen; DISM wants an administrator, and
  WMI's `Win32_OptionalFeature` takes 2 to 4 s, for one feature or all.
- **Go stamps a program with a version made of the tags its clone has**, so the
  same commit gives other bytes in a shallow clone. With `-buildvcs=false`,
  `-trimpath`, no cgo and an empty build ID, Go 1.26 gives the same bytes on
  Windows and Linux.
- **`schtasks /query /xml` prints a task in the console's code page**, though the
  XML says UTF-16: with 437 a Ž comes out as Z, and a “ as a plain one, and
  nothing says so. The Task Scheduler's COM interface, `IRegisteredTask`'s
  `Xml`, gives it as it is, unelevated, in 12 ms.
- **Go's fuzzer ends an input's process after 10 s**, saying only "fuzzing
  process hung or terminated unexpectedly: exit status 2".
