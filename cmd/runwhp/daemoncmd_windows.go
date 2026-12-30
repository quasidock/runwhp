//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/install"
	"github.com/quasidock/runwhp/internal/selfexe"
)

func writeDaemonSettings(root string, s daemonSettings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(daemonSettingsPath(root), append(data, '\n'), 0o644)
}

// daemonExe is the runwhp the daemon's task starts: runwhp.exe, beside
// runwhp-compose.exe in a compose build, and of an installed runwhp's, the
// one of whichever version is installed as the task starts it.
func daemonExe() (string, error) {
	real, err := selfexe.Path()
	if err != nil {
		return "", err
	}
	if l, _, ok := install.Of(real); ok {
		return filepath.Join(l.Current(), "runwhp.exe"), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if composeBuild {
		exe = filepath.Join(filepath.Dir(exe), "runwhp.exe")
	}
	return exe, nil
}

// waitForDaemon waits until the store's daemon serves, for up to d.
func waitForDaemon(root string, d time.Duration) (*daemonStatus, error) {
	var err error
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var st *daemonStatus
		if st, err = askDaemon(root); err == nil {
			return st, nil
		}
	}
	return nil, fmt.Errorf("runwhp's daemon did not start within %v; see %s", d, filepath.Join(daemonDir(root), "daemon.log"))
}

func daemonEnableCmd(args []string) int {
	fs := newFlags("daemon enable", daemonUsage)
	var dockerAPI, dockerEngine, logonOnly bool
	fs.BoolVar(&dockerAPI, "docker-api", false, "")
	fs.BoolVar(&dockerEngine, "docker-engine", false, "")
	fs.BoolVar(&logonOnly, "logon-only", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	if dockerEngine {
		dockerAPI = true
	}
	root, err := storeRoot()
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := os.MkdirAll(daemonDir(root), 0o755); err != nil {
		errorf("%v", err)
		return 1
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	exe, err := daemonExe()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	name, sid := daemonTaskName(root), u.User.Sid.String()
	register := func(tier string, elevated bool) error {
		path := filepath.Join(daemonDir(root), "task-"+tier+".xml")
		if err := os.WriteFile(path, daemonTaskXML(tier, sid, exe, root), 0o644); err != nil {
			return err
		}
		args := []string{"/create", "/tn", name, "/xml", path, "/f"}
		if elevated && !elevatedToken() {
			_, err := schtasksElevated(root, args...)
			return err
		}
		_, err := schtasks(args...)
		return err
	}
	tier := tierS4U
	if logonOnly {
		tier = tierLogon
	} else if err := register(tierS4U, true); err != nil {
		tier = tierLogon
		if errors.Is(err, errDeclined) {
			fmt.Println("Without an administrator's consent, runwhp's daemon runs as you log on, and ends as you log off, with its containers.")
		} else {
			fmt.Printf("Registering the daemon to run whether or not you are logged on failed (%v):\nit runs as you log on, and ends as you log off, with its containers.\n", err)
		}
	}
	if tier == tierLogon {
		if err := register(tierLogon, false); err != nil {
			errorf("registering runwhp's daemon as a scheduled task: %v", err)
			return 1
		}
	}
	if err := writeDaemonSettings(root, daemonSettings{DockerAPI: dockerAPI, DockerEngine: dockerEngine, Tier: tier}); err != nil {
		errorf("%v", err)
		return 1
	}
	// A daemon already running, of an earlier enable or of daemon serve,
	// gives way to the task's.
	if _, err := askDaemon(root); err == nil {
		if err := stopDaemonQuietly(root); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	if _, err := schtasks("/run", "/tn", name); err != nil {
		errorf("starting runwhp's daemon: %v", err)
		return 1
	}
	st, err := waitForDaemon(root, 30*time.Second)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if tier == tierS4U {
		fmt.Printf("runwhp's daemon runs, as process %d, and Windows starts it at boot and as you log on: containers run in the background outlive a logoff.\n", st.Pid)
	} else {
		fmt.Printf("runwhp's daemon runs, as process %d, and Windows starts it as you log on: containers run in the background end as you log off, and those whose restart policy says so start again as you log on.\n", st.Pid)
	}
	fmt.Printf("Its scheduled task is %s; its log is %s.\n", name, st.Log)
	if dockerAPI {
		var also []string
		if dockerEngine {
			also = []string{dockerEnginePipe}
		}
		if _, err := waitForAPI(apiPipe(root), 30*time.Second); err != nil {
			errorf("the daemon has not started the Engine API: %v; see %s", err, st.Log)
			return 1
		}
		fmt.Printf("It serves the Docker Engine API on %s.\n", pipeList(apiPipe(root), also))
		return writeContextAndHint(root, apiPipe(root), also)
	}
	return 0
}

// waitForAPI waits until the Engine API serves pipe, for up to d.
func waitForAPI(pipe string, d time.Duration) (*apiStatus, error) {
	var err error
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var st *apiStatus
		if st, err = askStatus(pipe); err == nil {
			return st, nil
		}
	}
	return nil, err
}

func daemonDisableCmd(args []string) int {
	fs := newFlags("daemon disable", daemonUsage)
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := stopDaemonQuietly(root); err != nil {
		errorf("%v", err)
		return 1
	}
	name := daemonTaskName(root)
	if taskRegistered(root) {
		if err := deleteTask(root); err != nil {
			errorf("removing the scheduled task %s: %v", name, err)
			return 1
		}
	}
	os.Remove(daemonSettingsPath(root))
	fmt.Println("runwhp's daemon is stopped, and Windows no longer starts it; containers keep running.")
	if pipeServed(apiPipe(root)) {
		fmt.Println("The Engine API it started serves until 'runwhp docker-api stop'.")
	}
	return 0
}

func daemonStartCmd(args []string) int {
	fs := newFlags("daemon start", daemonUsage)
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if st, err := askDaemon(root); err == nil {
		fmt.Printf("runwhp's daemon already runs, as process %d.\n", st.Pid)
		return 0
	}
	if !taskRegistered(root) {
		errorf("runwhp's daemon has no scheduled task: run 'runwhp daemon enable' first")
		return 1
	}
	if _, err := schtasks("/run", "/tn", daemonTaskName(root)); err != nil {
		errorf("starting runwhp's daemon: %v", err)
		return 1
	}
	st, err := waitForDaemon(root, 30*time.Second)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	fmt.Printf("runwhp's daemon runs, as process %d.\n", st.Pid)
	return 0
}

// stopDaemonQuietly stops the store's daemon, if one runs, and waits for
// its process to end.
func stopDaemonQuietly(root string) error {
	st, err := askDaemon(root)
	if err != nil {
		return nil
	}
	return stopDaemonProcess(root, st)
}
