//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	winio "github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/vmm"
)

// runwhp's daemon is a process of its own for a store, which containers'
// runwhps are started under, so that they leave the session that started
// them, and which starts, as it starts, the containers Docker's daemon
// would start as it starts: those whose restart policy says so. It does
// not run containers itself; each keeps a runwhp of its own, and outlives
// the daemon.

const daemonUsage = `Usage: runwhp daemon enable|disable|start|stop|status

runwhp's daemon starts, as it starts, the containers whose restart policy
says to, as Docker's daemon does: always, unless-stopped unless stopped by
hand, and on-failure after a failure. While it runs, the runwhps that run
containers in the background, and the Engine API's, are started by it,
not in the session that started them, so that they outlive that session
and any job it keeps its processes in.

  enable [--docker-api] [--docker-engine] [--logon-only]
                                  have Windows start the daemon, now and
                                  from then on: as a scheduled task that
                                  runs at boot and logon, whether or not
                                  you are logged on, which only an
                                  administrator can register, so UAC asks
                                  once; containers then outlive a logoff.
                                  Declined, or with --logon-only, it runs
                                  as you log on, and ends as you log off,
                                  with its containers. --docker-api has it
                                  start the Engine API too, as docker-api
                                  start does, and --docker-engine serve
                                  Docker's own pipe, docker_engine
  disable                         stop the daemon and remove its task;
                                  containers keep running
  start                           start the daemon's task now
  stop                            stop the daemon; containers keep running
  status                          say whether it runs, and how

The store is %LOCALAPPDATA%\runwhp unless RUNWHP_ROOT is set; each store
has a daemon of its own. Its log is in the store, in daemon\daemon.log.
`

func cmdDaemon(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, daemonUsage)
		return 2
	}
	switch args[0] {
	case "serve":
		return daemonServe(args[1:])
	case "enable":
		return daemonEnableCmd(args[1:])
	case "disable":
		return daemonDisableCmd(args[1:])
	case "start":
		return daemonStartCmd(args[1:])
	case "__schtasks":
		return cmdElevatedSchtasks(args[1:])
	case "status":
		return daemonStatusCmd(args[1:])
	case "stop":
		return daemonStopCmd(args[1:])
	case "help", "-h", "-help", "--help":
		fmt.Print(daemonUsage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "runwhp: unknown daemon command %q\n\n%s", args[0], daemonUsage)
	return 2
}

func daemonDir(root string) string { return filepath.Join(root, "daemon") }

// daemonPipe is the pipe the daemon of the store at root serves.
func daemonPipe(root string) string { return `\\.\pipe\runwhp_daemon` + storeSuffix(root) }

// daemonSettings are what runwhp daemon enable asked for, in the store's
// daemon\daemon.json.
type daemonSettings struct {
	// DockerAPI has the daemon start the Engine API's server as it starts,
	// serving Docker's own pipe too with DockerEngine.
	DockerAPI    bool `json:"dockerAPI,omitempty"`
	DockerEngine bool `json:"dockerEngine,omitempty"`
	// Tier is how its scheduled task runs it: tierS4U or tierLogon.
	Tier string `json:"tier,omitempty"`
}

func daemonSettingsPath(root string) string { return filepath.Join(daemonDir(root), "daemon.json") }

func readDaemonSettings(root string) (daemonSettings, error) {
	var s daemonSettings
	data, err := os.ReadFile(daemonSettingsPath(root))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("%s: %w", daemonSettingsPath(root), err)
	}
	return s, nil
}

// daemonStatus is what a daemon says of itself.
type daemonStatus struct {
	Pid     int       `json:"pid"`
	Root    string    `json:"root"`
	Version string    `json:"version"`
	Started time.Time `json:"started"`
	// Session is the Windows session it runs in, and Logon the kind of
	// logon its token is of: interactive, batch (a scheduled task run
	// whether or not the user is logged on), service or network.
	Session uint32 `json:"session"`
	Logon   string `json:"logon"`
	Log     string `json:"log"`
}

// logonKind names the kind of logon this process's token is of.
func logonKind() string {
	g, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		return "unknown"
	}
	kinds := map[string]string{"S-1-5-4": "interactive", "S-1-5-3": "batch", "S-1-5-6": "service", "S-1-5-2": "network"}
	for _, a := range g.AllGroups() {
		if k, ok := kinds[a.Sid.String()]; ok && a.Attributes&windows.SE_GROUP_ENABLED != 0 {
			return k
		}
	}
	return "unknown"
}

func daemonClient(root string) *http.Client {
	pipe := daemonPipe(root)
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if c := takeDaemonConn(root); c != nil {
				return c, nil
			}
			return winio.DialPipeContext(ctx, pipe)
		},
	}}
}

// askDaemon asks the daemon of the store at root how it stands; it fails
// if none runs.
func askDaemon(root string) (*daemonStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://runwhp/status", nil)
	resp, err := daemonClient(root).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var st daemonStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// daemonServe runs the daemon in the foreground, until stopped: what a
// logon starts, through runwhp's scheduled task.
func daemonServe(args []string) int {
	fs := flag.NewFlagSet("daemon serve", flag.ContinueOnError)
	var rootFlag string
	var task, filtered bool
	fs.StringVar(&rootFlag, "root", "", "")
	// Started by its scheduled task; filtered, again under the token
	// filteredToken makes.
	fs.BoolVar(&task, "task", false, "")
	fs.BoolVar(&filtered, "filtered", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		return 2
	}
	if rootFlag != "" {
		// A task's action cannot set the environment.
		os.Setenv("RUNWHP_ROOT", rootFlag)
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if root, err = filepath.Abs(root); err != nil {
		errorf("%v", err)
		return 1
	}
	os.Setenv("RUNWHP_ROOT", root)
	if task && !filtered && elevatedToken() {
		// An administrator's task runs with their whole token: the daemon,
		// and the containers it runs, run with UAC's filtered one, as the
		// user's own unelevated processes do, which must reach them.
		if err := relaunchFiltered(root, []string{"daemon", "serve", "--task", "--filtered", "--root", root}); err != nil {
			os.MkdirAll(daemonDir(root), 0o755)
			if f, ferr := openServerLog(filepath.Join(daemonDir(root), "daemon.log")); ferr == nil {
				fmt.Fprintf(f, "%s starting again with a filtered token: %v\n", time.Now().Format("2006-01-02T15:04:05.000Z07:00"), err)
				f.Close()
			}
			return 1
		}
		return 0
	}
	// What it starts, and what that starts, it starts here, in the
	// daemon's session.
	os.Setenv(daemonChildEnv, "1")
	if err := os.MkdirAll(daemonDir(root), 0o755); err != nil {
		errorf("%v", err)
		return 1
	}
	logPath := filepath.Join(daemonDir(root), "daemon.log")
	logFile, err := openServerLog(logPath)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer logFile.Close()
	d := &daemon{root: root, log: logFile, logPath: logPath, started: time.Now(), stopped: make(chan struct{})}
	if err := d.listen(); err != nil {
		if st, serr := askDaemon(root); serr == nil {
			fmt.Printf("runwhp's daemon already runs for %s, as process %d.\n", root, st.Pid)
			return 0
		}
		errorf("%v", err)
		return 1
	}
	// Containers' runwhps started under it take its priority class, which
	// a scheduled task's is below normal unless told.
	windows.SetPriorityClass(windows.CurrentProcess(), windows.NORMAL_PRIORITY_CLASS)
	var session uint32
	windows.ProcessIdToSessionId(uint32(os.Getpid()), &session)
	d.session, d.logon = session, logonKind()
	d.logf("runwhp %s daemon, process %d, session %d, %s logon, store %s", versionString(), os.Getpid(), session, d.logon, root)

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	go func() {
		<-sigs
		d.stop()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-d.stopped
		cancel()
	}()
	go d.start(ctx)
	if session == 0 && vmm.StopsAtShutdown() {
		// Containers' runwhps there are told nothing of Windows shutting
		// down, but this process is, having a console.
		d.atShutdown()
	}
	fmt.Printf("runwhp's daemon serves %s until stopped. Its log is %s.\n", daemonPipe(root), logPath)
	err = d.http.Serve(d.ln)
	if !errors.Is(err, http.ErrServerClosed) {
		d.logf("serving ended: %v", err)
		return 1
	}
	<-d.done
	d.logf("stopped")
	return 0
}

type daemon struct {
	root    string
	logPath string
	started time.Time
	session uint32
	logon   string

	logMu sync.Mutex
	log   io.Writer

	ln       net.Listener
	http     *http.Server
	shutdown sync.Once
	stopped  chan struct{} // closed as it begins to stop
	done     chan struct{} // closed once it has
}

func (d *daemon) logf(format string, a ...any) {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	fmt.Fprintf(d.log, "%s %s\n", time.Now().Format("2006-01-02T15:04:05.000Z07:00"), fmt.Sprintf(format, a...))
}

// listen serves the daemon's pipe, which only one daemon of a store can.
func (d *daemon) listen() error {
	sddl, err := container.PipeSecurity()
	if err != nil {
		return err
	}
	d.ln, err = winio.ListenPipe(daemonPipe(d.root), &winio.PipeConfig{SecurityDescriptor: sddl})
	if err != nil {
		return fmt.Errorf("serving %s: %w", daemonPipe(d.root), err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, daemonStatus{Pid: os.Getpid(), Root: d.root, Version: versionString(), Started: d.started,
			Session: d.session, Logon: d.logon, Log: d.logPath})
	})
	mux.HandleFunc("POST /spawn", d.spawn)
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		d.stop()
	})
	d.http = &http.Server{Handler: mux, ReadHeaderTimeout: 30 * time.Second}
	d.done = make(chan struct{})
	return nil
}

// stop stops serving. Containers, and the API's server, keep running.
func (d *daemon) stop() {
	d.shutdown.Do(func() {
		close(d.stopped)
		go func() {
			defer close(d.done)
			d.logf("stopping")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := d.http.Shutdown(ctx); err != nil {
				d.http.Close()
			}
		}()
	})
}

var procSetConsoleCtrlHandler = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")

// atShutdown has the store's containers in this session stopped as Windows
// shuts down or restarts. A user's sign-out says nothing here.
func (d *daemon) atShutdown() {
	const ctrlShutdownEvent = 6
	h := windows.NewCallback(func(event uintptr) uintptr {
		if event != ctrlShutdownEvent {
			return 0
		}
		start := time.Now()
		d.logf("Windows shuts down: stopping the containers in session %d", d.session)
		vmm.EndSession(d.root, d.session, vmm.SystemStop, d.logf)
		d.logf("stopped them in %v", time.Since(start).Round(time.Millisecond))
		return 0
	})
	if r, _, err := procSetConsoleCtrlHandler.Call(h, 1); r == 0 {
		d.logf("containers will not be stopped as Windows shuts down: SetConsoleCtrlHandler: %v", err)
	}
}

// daemonStartsAtOnce bounds the containers the daemon starts at once.
const daemonStartsAtOnce = 4

// start starts what the daemon starts as it starts: the containers whose
// restart policy says so, then the Engine API's server, if asked for.
func (d *daemon) start(ctx context.Context) {
	d.startContainers(ctx)
	settings, err := readDaemonSettings(d.root)
	if err != nil {
		d.logf("%v", err)
		return
	}
	if settings.DockerAPI && ctx.Err() == nil {
		d.startAPI(settings)
	}
}

// startContainers starts every container Docker's daemon would start as
// it starts (container.StartsWithDaemon), a few at a time; one that fails
// is logged, and the rest go on. Those that share another's network start
// once the others have, as they run in those others' guests.
func (d *daemon) startContainers(ctx context.Context) {
	store := container.Open(d.root)
	sweepStore(d.root, d.logf)
	cs, err := store.List()
	if err != nil {
		d.logf("listing containers: %v", err)
		return
	}
	var hosts, members []*container.Container
	for _, c := range cs {
		if !container.StartsWithDaemon(c.Config, c.State) {
			continue
		}
		if _, shared := c.Config.NetworkContainer(); shared {
			members = append(members, c)
		} else {
			hosts = append(hosts, c)
		}
	}
	d.startEach(ctx, store, hosts)
	d.startEach(ctx, store, members)
}

// startEach starts the containers cs, a few at a time.
func (d *daemon) startEach(ctx context.Context, store *container.Store, cs []*container.Container) {
	sem := make(chan struct{}, daemonStartsAtOnce)
	var wg sync.WaitGroup
	for _, c := range cs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			if ctx.Err() != nil {
				return
			}
			why := fmt.Sprintf("--restart %s, last exit %d", c.Config.Restart, c.State.ExitCode)
			if c.State.ManuallyStopped {
				why += ", stopped by hand"
			}
			start := time.Now()
			if err := startContainerIO(ctx, store, c.ID, false); err != nil {
				d.logf("starting container %s (%s): %v", c.Short(), why, err)
				return
			}
			d.logf("started container %s (%s) in %v", c.Short(), why, time.Since(start).Round(time.Millisecond))
		}()
	}
	wg.Wait()
}

// startAPI starts the Engine API's server, unless one serves its pipe.
func (d *daemon) startAPI(settings daemonSettings) {
	pipe := apiPipe(d.root)
	if pipeServed(pipe) {
		d.logf("the Engine API is already served on %s", pipe)
		return
	}
	extra := []string{"--pipe", pipe}
	if settings.DockerEngine {
		extra = append(extra, "--docker-engine")
	}
	if err := spawnAPIServer(d.root, extra); err != nil {
		d.logf("starting the Engine API: %v", err)
		return
	}
	d.logf("started the Engine API on %s", pipe)
}

func daemonStatusCmd(args []string) int {
	fs := newFlags("daemon status", daemonUsage)
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if root, err = filepath.Abs(root); err != nil {
		errorf("%v", err)
		return 1
	}
	task := "none: 'runwhp daemon enable' registers one"
	if taskRegistered(root) {
		settings, _ := readDaemonSettings(root)
		switch settings.Tier {
		case tierS4U:
			task = daemonTaskName(root) + ", at boot and logon, whether or not you are logged on"
		case tierLogon:
			task = daemonTaskName(root) + ", as you log on"
		default:
			task = daemonTaskName(root)
		}
		if settings.DockerAPI {
			task += "; it starts the Engine API"
		}
	}
	if trouble := daemonTrouble(root); trouble != "" {
		defer fmt.Println("\n" + trouble)
	}
	st, err := askDaemon(root)
	if err != nil {
		fmt.Printf("runwhp's daemon is not running for %s.\n  task     %s\n", root, task)
		return 3
	}
	outlives := "no: it ends with your logon"
	if st.Logon == "batch" {
		outlives = "yes"
	}
	fmt.Printf("runwhp's daemon runs\n  process  %d, session %d, %s logon\n  logoff   containers outlive it: %s\n  task     %s\n  since    %s\n  store    %s\n  version  %s\n  log      %s\n",
		st.Pid, st.Session, st.Logon, outlives, task, st.Started.Local().Format(time.RFC3339), st.Root, st.Version, st.Log)
	return 0
}

func daemonStopCmd(args []string) int {
	fs := newFlags("daemon stop", daemonUsage)
	if parseFlags(fs, args) != nil || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := stopDaemon(root); err != nil {
		errorf("%v", err)
		return 1
	}
	return 0
}

// stopDaemon stops the store's daemon, if it runs, and waits for its
// process to end.
func stopDaemon(root string) error {
	st, err := askDaemon(root)
	if err != nil {
		fmt.Printf("runwhp's daemon is not running for %s.\n", root)
		return nil
	}
	if err := stopDaemonProcess(root, st); err != nil {
		return err
	}
	fmt.Printf("runwhp's daemon has stopped; containers keep running.\n")
	return nil
}

// stopDaemonProcess asks the daemon st describes to stop, and waits for
// its process to end.
func stopDaemonProcess(root string, st *daemonStatus) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://runwhp/stop", nil)
	resp, err := daemonClient(root).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(st.Pid)); err == nil {
		windows.WaitForSingleObject(h, 12_000)
		windows.CloseHandle(h)
	}
	return nil
}
