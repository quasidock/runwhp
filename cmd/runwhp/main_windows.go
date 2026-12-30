//go:build windows

// runwhp runs Linux containers on the Windows Hypervisor Platform, one small
// virtual machine per container, from an ordinary unelevated process.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/quasidock/runwhp/internal/imagecommit"
	"github.com/quasidock/runwhp/internal/procexit"
	"github.com/quasidock/runwhp/internal/vmm"
)

const usage = `Usage:
  runwhp run [flags] IMAGE [COMMAND [ARG...]]   run a command in a new container
  runwhp create [flags] IMAGE [COMMAND...]      create a container, ready to start
  runwhp start [-a [-i]] CONTAINER...           start created or stopped containers
  runwhp attach CONTAINER                       attach this console to a running container
  runwhp wait CONTAINER...                      wait for containers to stop, and print their exit codes
  runwhp exec [flags] CONTAINER COMMAND...      run a command in a running container
  runwhp kill [-a] CONTAINER [SIGNAL]           send a signal to a container
  runwhp stop [-t SECONDS] CONTAINER...         stop containers
  runwhp restart [-t SECONDS] CONTAINER...      stop containers and start them again
  runwhp pause CONTAINER...                     freeze every process in containers
  runwhp unpause CONTAINER...                   thaw what runwhp pause froze
  runwhp cp [-a] [-L] SRC DEST                  copy files into or out of a container, named as CONTAINER:PATH
  runwhp export [-o FILE] CONTAINER             write a container's files to a tar
  runwhp diff CONTAINER                         list what a container changed in its image's files
  runwhp commit CONTAINER [REPOSITORY[:TAG]]    make an image of a container's changes
  runwhp logs [-f] CONTAINER                    print the output of a container in the background
  runwhp ps [-a] [-q] [-s] [--format FORMAT]    list containers, as Docker's ps does
  runwhp list [-q] [--format table|json]        list every container, in runwhp's own shape
  runwhp inspect [--type T] [-f FORMAT] NAME... describe containers, images, networks or volumes, as Docker's
  runwhp state CONTAINER                        describe a container's state as JSON, as runc's
  runwhp stats [-a] [--no-stream] [CONTAINER...] show what containers use
  runwhp top CONTAINER [-ef|aux]                list a running container's processes
  runwhp rm [-f] [-v] CONTAINER...              remove containers, as Docker's rm does
  runwhp delete [-f] CONTAINER...               remove containers, as runc's delete does
  runwhp rename CONTAINER NAME                  rename a container
  runwhp update [flags] CONTAINER...            change containers' restart policy and resources
  runwhp port CONTAINER [PORT]                  list a container's published ports, as bound
  runwhp container prune [-f]                   remove stopped and created containers
  runwhp pull [--platform P] IMAGE              pull an image, and runwhp's kernel, into the local store
  runwhp images [-a] [-q] [-f F] [REPO[:TAG]]   list images
  runwhp rmi [-f] IMAGE...                      remove images
  runwhp tag SOURCE TARGET                      name an image anew
  runwhp history IMAGE                          show how an image was built
  runwhp load [-i FILE]                         load images from an archive docker save wrote
  runwhp import FILE|- [REPOSITORY[:TAG]]       make an image from a root file system tar
  runwhp save [-o FILE] IMAGE...                write images to an archive docker load takes
  runwhp build [-t NAME] [-f FILE] PATH|-        build an image from a Dockerfile
  runwhp builder prune [-a] [-f]                remove build cache
  runwhp push [-a] [-q] NAME[:TAG]              push an image to its registry
  runwhp image COMMAND                          list, inspect, tag, save, load, remove and prune images
  runwhp volume COMMAND                         create, list, inspect and remove volumes
  runwhp network COMMAND                        create, list, inspect, connect and remove networks
  runwhp compose COMMAND                        run a compose.yaml's services, as docker compose does
  runwhp system df [-v]                         show the space the store takes
  runwhp info [-f FORMAT]                       describe runwhp and its store, as Docker's info
  runwhp version [-f FORMAT]                    print runwhp's version, as Docker's version
  runwhp check [--enable]                       say whether this computer can run containers
  runwhp setup [--remove]                       install this release, upgrade to it, or remove runwhp
  runwhp events [--since T] [-f F] [--format F] print what happens to containers, as Docker's events
  runwhp system prune [-a] [--volumes] [-f]     remove what nothing uses
  runwhp containerd [--address PIPE]            run a containerd of your own for nerdctl, through runwhp
  runwhp docker-api start|stop|status           serve Docker's Engine API, for the docker CLI and its kin
  runwhp daemon enable|disable|status            have Windows start containers as Docker's daemon does

Run 'runwhp run -h' for the run flags, and 'runwhp image', 'runwhp volume'
or 'runwhp network' for their commands. A container is named by its ID, a
unique prefix of it, or its name. It is kept after it stops, with its
writable layer, until deleted, unless it was run with --rm.

The local store is in %LOCALAPPDATA%\runwhp unless RUNWHP_ROOT is set. The
first run or pull fetches runwhp's kernel into it.
`

// main gives back the commit of Go's unused entropy buffer before
// anything else, while Windows still takes it back.
func main() {
	imagecommit.Release()
	// No heap profile is ever taken; the profiler's tables would cost
	// each container's runwhp more than a MiB.
	runtime.MemProfileRate = 0
	// Not os.Exit: see procexit.
	procexit.Exit(realMain(os.Args[1:]))
}

func realMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:])
	case "pull":
		return cmdPull(args[1:])
	case "volume":
		return cmdVolume(args[1:], os.Stdin, os.Stdout)
	case "network":
		return cmdNetwork(args[1:], os.Stdin, os.Stdout)
	case "compose":
		return cmdCompose(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "image":
		return cmdImage(args[1:], os.Stdin, os.Stdout)
	case "container":
		return cmdContainer(args[1:], os.Stdin, os.Stdout)
	case "containerd":
		return cmdContainerd(args[1:])
	case "system":
		return cmdSystem(args[1:], os.Stdin, os.Stdout)
	case "images":
		return cmdImages(args[1:], os.Stdout)
	case "rmi":
		return cmdRmi(args[1:], os.Stdout)
	case "tag":
		return cmdTag(args[1:])
	case "history":
		return cmdHistory(args[1:], os.Stdout)
	case "load":
		return cmdLoad(args[1:], os.Stdin, os.Stdout)
	case "import":
		return cmdImport(args[1:], os.Stdin, os.Stdout)
	case "save":
		return cmdSave(args[1:], os.Stdout)
	case "build":
		return cmdBuild(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "builder":
		return cmdBuilder(args[1:], os.Stdin, os.Stdout)
	case "push":
		return cmdPush(args[1:], os.Stdout)
	case "list":
		return cmdList(args[1:], os.Stdout)
	case "state":
		return cmdState(args[1:], os.Stdout)
	case "stats":
		return cmdStats(args[1:], os.Stdout)
	case "delete":
		return cmdDelete(args[1:], os.Stdout)
	case "update":
		return cmdUpdate(args[1:], os.Stdout)
	case "ps":
		return cmdPs(args[1:], os.Stdout)
	case "rm":
		return cmdRm(args[1:], os.Stdout)
	case "inspect":
		return cmdInspect(args[1:], os.Stdout)
	case "info":
		return cmdInfo(args[1:], os.Stdout)
	case "version":
		return cmdVersion(args[1:], os.Stdout)
	case "check":
		return cmdCheck(args[1:], os.Stdout)
	case "setup":
		return cmdSetup(args[1:])
	case "__enable-hypervisor":
		return cmdElevatedDism()
	case "events":
		return cmdEvents(args[1:], os.Stdout)
	case "rename":
		return cmdRename(args[1:])
	case "port":
		return cmdPort(args[1:], os.Stdout)
	case "top":
		return cmdTop(args[1:], os.Stdout)
	case "create":
		return cmdCreate(args[1:])
	case "start":
		return cmdStart(args[1:], os.Stdout)
	case "attach":
		return cmdAttach(args[1:])
	case "wait":
		return cmdWait(args[1:], os.Stdout)
	case "kill":
		return cmdKill(args[1:])
	case "stop":
		return cmdStop(args[1:], os.Stdout)
	case "restart":
		return cmdRestart(args[1:], os.Stdout)
	case "logs":
		return cmdLogs(args[1:], os.Stdout, os.Stderr)
	case "exec":
		return cmdExec(args[1:])
	case "cp":
		return cmdCp(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "export":
		return cmdExport(args[1:], os.Stdout)
	case "diff":
		return cmdDiff(args[1:], os.Stdout)
	case "commit":
		return cmdCommit(args[1:], os.Stdout)
	case "pause":
		return cmdPause(args[1:], os.Stdout)
	case "unpause":
		return cmdUnpause(args[1:], os.Stdout)
	case "__supervise":
		return cmdSupervise(args[1:])
	case "__volume":
		return cmdVolumeServer(args[1:])
	case "__build-worker":
		return cmdBuildWorker(args[1:])
	case "__freebsd-base":
		return cmdFreeBSDBase()
	case "daemon":
		return cmdDaemon(args[1:])
	case "docker-api":
		return cmdDockerAPI(args[1:])
	case "__api-job":
		return cmdAPIJob(args[1:])
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "runwhp: unknown command %q\n\n%s", args[0], usage)
	return 2
}

// storeRoot is where images, layers and kernels are kept.
func storeRoot() (string, error) {
	if root := os.Getenv("RUNWHP_ROOT"); root != "" {
		return root, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "runwhp"), nil
}

// errorf prints one of runwhp's own messages where vmm.Diag says: stderr,
// except in a runwhp running a container in the background, whose stderr
// may be the container's.
func errorf(format string, a ...any) {
	fmt.Fprintf(vmm.Diag, "runwhp: "+format+"\n", a...)
}
