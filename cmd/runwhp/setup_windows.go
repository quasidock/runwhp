//go:build windows

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/install"
	"github.com/quasidock/runwhp/internal/selfexe"
	"github.com/quasidock/runwhp/internal/storefile"
)

const setupUsage = `Usage: runwhp setup [flags]

Install the release this runwhp is part of, for you alone, with no
administrator's rights: into a folder of its version's own, beside the
versions there, which containers that run go on using. Installing a newer
release upgrades runwhp.

      --dir DIR     install in DIR (default where it is installed, or
                    %LOCALAPPDATA%\Programs\runwhp)
      --no-path     do not put runwhp on your PATH
      --enable      turn the Windows Hypervisor Platform on if it is off,
                    which asks for an administrator's consent, without asking
                    you first
      --no-enable   leave it as it is, without asking

      --remove      remove runwhp instead: its programs, its daemon's task, its
                    place on your PATH and in Installed apps. The store, with
                    images, containers and volumes, stays
      --stop        with --remove, stop the containers that run, rather than
                    refuse
      --purge       with --remove, delete the store too, after asking
      --yes         with --purge, delete it without asking
`

// exitContainersRun is setup --remove's exit code when it refuses as
// containers run, for uninstall.ps1 to ask about.
const exitContainersRun = 3

type setupOptions struct {
	dir                              string
	noPath, enable, noEnable         bool
	remove, stop, purge, yes, placed bool
}

func cmdSetup(args []string) int {
	var o setupOptions
	fs := newFlags("setup", setupUsage)
	fs.StringVar(&o.dir, "dir", "", "")
	fs.BoolVar(&o.noPath, "no-path", false, "")
	fs.BoolVar(&o.enable, "enable", false, "")
	fs.BoolVar(&o.noEnable, "no-enable", false, "")
	fs.BoolVar(&o.remove, "remove", false, "")
	fs.BoolVar(&o.stop, "stop", false, "")
	fs.BoolVar(&o.purge, "purge", false, "")
	fs.BoolVar(&o.yes, "yes", false, "")
	// The runwhp that was put in its place goes on from there.
	fs.BoolVar(&o.placed, "placed", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() != 0 || o.enable && o.noEnable || !o.remove && (o.stop || o.purge || o.yes) {
		fs.Usage()
		return 2
	}
	exe, err := selfexe.Path()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	l, version, installed := install.Of(exe)
	if o.dir != "" || !installed {
		root := o.dir
		if root == "" {
			// Where it is, if it is installed: this is an upgrade.
			root = install.UserKeys().Location()
		}
		if root == "" {
			root, err = install.DefaultRoot()
		} else {
			root, err = filepath.Abs(root)
		}
		if err != nil {
			errorf("%v", err)
			return 1
		}
		if !strings.EqualFold(root, l.Root) {
			l, version = install.Layout{Root: root}, ""
		}
	}
	switch {
	case o.placed:
		// Bin may not be there yet for Of to know l by.
		version = filepath.Base(filepath.Dir(exe))
		if !strings.EqualFold(l.Version(version), filepath.Dir(exe)) {
			errorf("--placed is for runwhp's own use")
			return 2
		}
		return finishSetup(l, version, o)
	case o.remove:
		return removeSetup(l, o)
	}

	if p := hostcheck.Diagnose(hostcheck.Facts{Usable: true, Arm64: hostcheck.IsArm64()}); p != nil {
		errorf("%v", p)
		return 1
	}
	if err := l.Free(); err != nil {
		errorf("%v", err)
		return 1
	}
	release, err := lockSetup(l)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	name, err := l.Place(filepath.Dir(exe), runwhpVersion)
	if err != nil {
		errorf("installing runwhp: %v", err)
		return 1
	}
	next := []string{"setup", "--placed", "--dir", l.Root}
	for flag, set := range map[string]bool{"--no-path": o.noPath, "--enable": o.enable, "--no-enable": o.noEnable} {
		if set {
			next = append(next, flag)
		}
	}
	cmd := exec.Command(filepath.Join(l.Version(name), "runwhp.exe"), next...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	} else if err != nil {
		errorf("starting the runwhp just installed: %v\n%s", err, taken)
		return 1
	}
	return 0
}

// lockSetup has one setup at a time change what is installed at l.
func lockSetup(l install.Layout) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	release, err := storefile.Lock(ctx, strings.TrimSuffix(l.Lock(), ".lock"))
	if err != nil {
		return nil, fmt.Errorf("waiting for another setup of runwhp: %w", err)
	}
	return release, nil
}

// finishSetup is the rest of a setup, by the runwhp installed: what it
// starts is then of its version. The runwhp that placed it holds the lock.
func finishSetup(l install.Layout, version string, o setupOptions) int {
	before := l.Installed()
	if err := l.Use(version); err != nil {
		errorf("%v", err)
		return 1
	}
	keys, code := install.UserKeys(), 0
	// At the root, as the version that has it may go first.
	script, err := os.ReadFile(filepath.Join(l.Version(version), "uninstall.ps1"))
	if err == nil {
		err = os.WriteFile(l.Uninstaller(), script, 0o644)
	}
	if err != nil {
		errorf("the script that removes runwhp: %v", err)
		code = 1
	}
	added := false
	if !o.noPath {
		var err error
		if added, err = keys.AddToPath(l.Bin(), filepath.Join(l.Root, "path-before.txt")); err != nil {
			errorf("%v; add %s yourself", err, l.Bin())
			code = 1
		}
	}
	if err := keys.Register(l, version); err != nil {
		errorf("%v", err)
		code = 1
	}
	switch before {
	case "":
		fmt.Printf("runwhp %s is installed in %s.\n", versionString(), l.Root)
	case version:
		fmt.Printf("runwhp %s is installed in %s, as it was.\n", versionString(), l.Root)
	default:
		fmt.Printf("runwhp %s is installed in %s, in place of %s.\n", versionString(), l.Root, before)
	}
	root, err := storeRoot()
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := renewServices(root, l, version); err != nil {
		errorf("%v", err)
		code = 1
	}
	if old := containersOf(root, func(of install.Layout, v string) bool {
		return strings.EqualFold(of.Root, l.Root) && !strings.EqualFold(v, version)
	}); len(old) > 0 {
		fmt.Printf("%s on the version before; 'runwhp restart' moves a container to this one.\n", goOn(old))
	}
	if _, _, err := l.Sweep(version); err != nil {
		errorf("removing older versions: %v", err)
		code = 1
	}

	facts := hostcheck.Look()
	switch p := hostcheck.Diagnose(facts); {
	case p == nil:
		if added {
			fmt.Println("It is on your PATH now, for the terminals you open from here on.")
		}
		fmt.Println("Try it:\n  runwhp run --rm alpine echo hello")
	case p.CanEnable() && !o.noEnable && (o.enable || askEnable(p)):
		if c := enableHypervisor(os.Stdout); c != 0 {
			code = c
		}
	default:
		// Installed it is; it cannot run containers yet.
		fmt.Printf("\nThis computer cannot run containers yet.\n%v\n", p)
	}
	return code
}

// goOn says which containers go on.
func goOn(names []string) string {
	if len(names) == 1 {
		return "Container " + names[0] + " goes on running"
	}
	return fmt.Sprintf("%d containers (%s) go on running", len(names), strings.Join(names, ", "))
}

// askEnable asks at the console whether to turn the feature on.
func askEnable(p *hostcheck.Problem) bool {
	if classify(os.Stdin) != handleConsole || classify(os.Stdout) != handleConsole {
		return false
	}
	fmt.Printf("\n%s\nTurn it on now? Windows asks for an administrator's consent, and has to be restarted later. [Y/n] ", p.What)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return err == nil && (a == "" || a == "y" || a == "yes")
}

// containersOf lists the store's containers whose runwhp runs, installed as
// match says.
func containersOf(root string, match func(l install.Layout, version string) bool) []string {
	if _, err := os.Stat(root); err != nil {
		return nil // nothing has run yet
	}
	list, err := container.Open(root).List()
	if err != nil {
		return nil
	}
	var names []string
	for _, c := range list {
		if !c.State.Active() || c.State.Pid == 0 {
			continue
		}
		if l, v, ok := install.Of(selfexe.ImagePath(c.State.Pid)); ok && match(l, v) {
			name := c.Name
			if name == "" {
				name = c.Short()
			}
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// ofLayout reports whether the process pid is installed at l, and as which
// version.
func ofLayout(pid int, l install.Layout) (string, bool) {
	of, v, ok := install.Of(selfexe.ImagePath(pid))
	return v, ok && strings.EqualFold(of.Root, l.Root)
}

// renewServices has the store's daemon and Engine API, if they run another
// version installed at l, start again as version, serving what they did.
// Containers go on meanwhile.
func renewServices(root string, l install.Layout, version string) error {
	pipe := apiPipe(root)
	api, err := askStatus(pipe)
	if err == nil {
		if v, ok := ofLayout(api.Pid, l); !ok || strings.EqualFold(v, version) {
			api = nil
		}
	} else {
		api = nil
	}
	if api != nil {
		if err := stopAPI(pipe, api); err != nil {
			return fmt.Errorf("stopping the Engine API, to start this version's: %w", err)
		}
	}
	if d, err := askDaemon(root); err == nil {
		if v, ok := ofLayout(d.Pid, l); ok && !strings.EqualFold(v, version) {
			if !taskRegistered(root) {
				fmt.Printf("The daemon, process %d, runs the version before: Windows does not start it, so restart it yourself.\n", d.Pid)
			} else {
				if err := stopDaemonProcess(root, d); err != nil {
					return fmt.Errorf("stopping runwhp's daemon, to start this version's: %w", err)
				}
				if _, err := schtasks("/run", "/tn", daemonTaskName(root)); err != nil {
					return fmt.Errorf("starting runwhp's daemon: %w", err)
				}
				if _, err := waitForDaemon(root, 30*time.Second); err != nil {
					return err
				}
				fmt.Println("The daemon runs this version now.")
				if s, err := readDaemonSettings(root); err == nil && s.DockerAPI && api != nil {
					// It starts the Engine API itself.
					waitForAPI(pipe, 10*time.Second)
				}
			}
		}
	}
	if api == nil {
		return nil
	}
	if !pipeServed(pipe) {
		extra := []string{"--pipe", pipe}
		if slices.Contains(api.Also, dockerEnginePipe) {
			extra = append(extra, "--docker-engine")
		}
		if err := spawnAPIServer(root, extra); err != nil {
			return fmt.Errorf("starting the Engine API: %w", err)
		}
	}
	fmt.Println("The Engine API runs this version now.")
	return nil
}

// stopAPI stops the API server st describes, and waits for its process to
// end.
func stopAPI(pipe string, st *apiStatus) error {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://runwhp/runwhp/shutdown", nil)
	resp, err := apiClient(pipe).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	// It has stopped once its process has.
	if h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(st.Pid)); err == nil {
		windows.WaitForSingleObject(h, 35_000)
		windows.CloseHandle(h)
	}
	return nil
}

// removeSetup removes the runwhp installed at l, all but bin and the folder
// of the version that runs this, which uninstall.ps1 removes once it has
// ended.
func removeSetup(l install.Layout, o setupOptions) int {
	fail := func(format string, a ...any) int {
		errorf(format, a...)
		return 1
	}
	if l.Installed() == "" {
		return fail("runwhp is not installed in %s", l.Root)
	}
	root, err := storeRoot()
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		return fail("%v", err)
	}
	release, err := lockSetup(l)
	if err != nil {
		return fail("%v", err)
	}
	defer release()

	here := func(of install.Layout, _ string) bool { return strings.EqualFold(of.Root, l.Root) }
	if names := containersOf(root, here); len(names) > 0 {
		if !o.stop {
			errorf("containers are running: %s\nStop them first, or give --stop. Nothing was removed.", strings.Join(names, ", "))
			return exitContainersRun
		}
		fmt.Printf("Stopping %s...\n", strings.Join(names, ", "))
		if err := stopAll(root, names); err != nil {
			return fail("%v\nNothing was removed", err)
		}
	}
	// The task first: an administrator who registered it has to consent, and
	// without it nothing else goes either.
	if task := taskProgram(root); task != "" && within(task, l.Root) {
		if d, err := askDaemon(root); err == nil {
			if err := stopDaemonProcess(root, d); err != nil {
				return fail("stopping runwhp's daemon: %v", err)
			}
		}
		if err := deleteTask(root); err != nil {
			return fail("removing the daemon's scheduled task, %s: %v\nThe rest is as it was", daemonTaskName(root), err)
		}
		os.Remove(daemonSettingsPath(root))
	}
	if st, err := askStatus(apiPipe(root)); err == nil {
		if _, ok := ofLayout(st.Pid, l); ok {
			if err := stopAPI(apiPipe(root), st); err != nil {
				return fail("stopping the Engine API: %v", err)
			}
		}
	}
	// A shared volume's server goes a moment after its last container.
	left, err := waitGone(l, 45*time.Second)
	if err != nil {
		return fail("%v", err)
	}
	if len(left) > 0 {
		var says []string
		for _, p := range left {
			says = append(says, fmt.Sprintf("  process %d, %s", p.Pid, p.Path))
		}
		return fail("still running, another store's containers perhaps:\n%s\nEnd them, and remove runwhp again", strings.Join(says, "\n"))
	}

	code := 0
	keys := install.UserKeys()
	for _, err := range []error{keys.RemoveFromPath(l.Bin()), removeDockerContext(apiContextName(root)), keys.Unregister()} {
		if err != nil {
			errorf("%v", err)
			code = 1
		}
	}
	_, version, _ := install.Of(selfPath())
	l.Sweep(version)
	os.Remove(filepath.Join(l.Root, "path-before.txt"))

	switch _, err := os.Stat(root); {
	case err != nil:
		fmt.Println("runwhp is removed.")
	case !o.purge:
		fmt.Printf("runwhp is removed. Its store, %s, stays, with your images, containers and volumes: %s.\nDelete the folder if you want none of it back.\n", root, humanSize(treeSize(root)))
	default:
		fmt.Println("runwhp is removed.")
		if err := purgeStore(root, o.yes, os.Stdin); err != nil {
			errorf("%v", err)
			code = 1
		}
	}
	return code
}

func selfPath() string {
	p, _ := selfexe.Path()
	return p
}

// within reports whether path lies in dir.
func within(path, dir string) bool {
	rel, err := filepath.Rel(strings.ToLower(dir), strings.ToLower(path))
	return err == nil && filepath.IsLocal(rel)
}

// stopAll stops containers at once, as each asks to be stopped.
func stopAll(root string, names []string) error {
	store := container.Open(root)
	errs := make(chan error, len(names))
	for _, n := range names {
		go func() { errs <- stopContainer(store, n, -1) }()
	}
	var all []error
	for range names {
		all = append(all, <-errs)
	}
	return errors.Join(all...)
}

// waitGone waits until nothing runs from l, and returns what still does.
func waitGone(l install.Layout, d time.Duration) ([]install.Process, error) {
	said := false
	for start := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		left, err := install.Running(l.Root)
		if err != nil || len(left) == 0 || time.Since(start) > d {
			return left, err
		}
		if !said && time.Since(start) > 2*time.Second {
			said = true
			fmt.Println("Waiting for the last of runwhp's processes to end...")
		}
	}
}

// taskProgram is the program the store's daemon's task starts, or empty
// without a task.
func taskProgram(root string) string {
	out, err := exec.Command("schtasks.exe", "/query", "/tn", daemonTaskName(root), "/xml").Output()
	if err != nil {
		return ""
	}
	return taskCommand(out)
}

// deleteTask removes the store's daemon's task, as an administrator if one
// registered it.
func deleteTask(root string) error {
	name := daemonTaskName(root)
	if _, err := schtasks("/delete", "/tn", name, "/f"); err != nil {
		_, err := schtasksElevated(root, "/delete", "/tn", name, "/f")
		return err
	}
	return nil
}

// removeDockerContext removes the docker context runwhp wrote.
func removeDockerContext(name string) error {
	dir, err := dockerContextDir(name)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// treeSize is what the files in dir take on the disk: the store's are sparse.
func treeSize(dir string) (n int64) {
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if size, err := allocatedSize(path); err == nil {
				n += size
			}
		}
		return nil
	})
	return n
}

// purgeStore deletes the store at root, all of it, after asking. A folder
// that does not look like one is left alone.
func purgeStore(root string, yes bool, stdin io.Reader) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	known := []string{"images", "layers", "containers", "volumes", "kernels", "names", "tmp", "networks", "builds", "daemon", "docker-api"}
	like := 0
	for _, e := range entries {
		if e.IsDir() && slices.Contains(known, e.Name()) {
			like++
		}
	}
	if len(entries) > 0 && like == 0 {
		return fmt.Errorf("%s does not look like runwhp's store: it was left alone", root)
	}
	if !yes && !confirm(stdin, fmt.Sprintf("This deletes %s, %s: every image, container and volume of runwhp's.", root, humanSize(treeSize(root)))) {
		fmt.Printf("The store, %s, stays.\n", root)
		return nil
	}
	if err := os.RemoveAll(root); err != nil {
		return fmt.Errorf("deleting the store: %w", err)
	}
	fmt.Printf("The store, %s, is deleted.\n", root)
	return nil
}
