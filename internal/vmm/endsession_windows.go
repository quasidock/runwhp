//go:build windows

package vmm

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/volume"
)

// Windows signing out, restarting or shutting down: containers are stopped,
// as Docker's daemon stops them as it ends, rather than killed with their
// runwhps.
//
// Windows tells a session's processes in turn, those with a window through
// WM_QUERYENDSESSION and WM_ENDSESSION, and waits for each to return from the
// second. So a container's runwhp in the background, which has no console,
// makes a window that is never shown, and the first to be told has every
// container of its store in its session stop at once: the others, told
// later, find theirs stopping or stopped. A process in session 0 is sent
// neither message, but one with a console gets CTRL_SHUTDOWN_EVENT there:
// the daemon, which calls EndSession too.

const (
	// SessionStop bounds how long a container is given to stop as its
	// session ends, before SIGKILL, whatever its own timeout: Windows waits
	// longer, but shows the user what it waits for.
	SessionStop = 20 * time.Second
	// SystemStop is the same in session 0, which had 6.7 s in all.
	SystemStop = 4 * time.Second

	// Processes are told from the highest shutdown level down: containers'
	// runwhps before the default, 0x280, volume servers' and others'.
	containerShutdownLevel = 0x300
	defaultShutdownLevel   = 0x280

	wmQueryEndSession = 0x11
	wmEndSession      = 0x16
	wsPopup           = 0x80000000

	// EndSessionClass is the class of a container's window.
	EndSessionClass = "runwhp-container"
)

var (
	user32                           = windows.NewLazySystemDLL("user32.dll")
	procDefWindowProcW               = user32.NewProc("DefWindowProcW")
	procRegisterClassExW             = user32.NewProc("RegisterClassExW")
	procCreateWindowExW              = user32.NewProc("CreateWindowExW")
	procGetMessageW                  = user32.NewProc("GetMessageW")
	procDispatchMessageW             = user32.NewProc("DispatchMessageW")
	procShutdownBlockReasonCreate    = user32.NewProc("ShutdownBlockReasonCreate")
	procShutdownBlockReasonDestroy   = user32.NewProc("ShutdownBlockReasonDestroy")
	procSetProcessShutdownParameters = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetProcessShutdownParameters")
)

// wndClassEx is WNDCLASSEXW, and winMsg MSG.
type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background windows.Handle
	menuName, className                *uint16
	iconSm                             windows.Handle
}

type winMsg struct {
	hwnd           windows.Handle
	message        uint32
	wParam, lParam uintptr
	time           uint32
	x, y           int32
	private        uint32
}

// StopsAtShutdown reports whether containers are stopped as Windows ends
// their session: RUNWHP_SHUTDOWN_STOP=0 has them end with their runwhps.
func StopsAtShutdown() bool { return os.Getenv("RUNWHP_SHUTDOWN_STOP") != "0" }

// currentSession is the Windows session this process runs in.
func currentSession() uint32 {
	var id uint32
	windows.ProcessIdToSessionId(uint32(os.Getpid()), &id)
	return id
}

// EndSession stops the containers of the store at root that run in the
// Windows session called session, all at once, each with its stop signal and
// timeout, which limit bounds, and then the volume servers no other container
// uses, whose guests hold what was last written. It returns once they have
// stopped.
func EndSession(root string, session uint32, limit time.Duration, logf func(string, ...any)) {
	store := container.Open(root)
	cs, err := store.List()
	if err != nil {
		logf("listing containers: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit+KillGrace+time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, c := range cs {
		if !c.State.Active() {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep, err := container.Ask(ctx, root, c.ID, container.Request{Op: container.OpShutdown, Session: &session, Timeout: limit.Seconds()})
			if err == nil && !rep.OK {
				err = container.ReplyError(rep)
			}
			if err != nil {
				logf("stopping container %s: %v", c.Short(), err)
			}
		}()
	}
	wg.Wait()
	vs, err := volume.Open(root).List()
	if err != nil {
		logf("listing volumes: %v", err)
	}
	for _, v := range vs {
		if !v.ThroughServer() {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			stopVolumeServer(ctx, store, v)
		}()
	}
	wg.Wait()
}

// stopVolumeServer stops v's server, if one runs, once it has seen its
// containers go, unless one of them still runs.
func stopVolumeServer(ctx context.Context, store *container.Store, v *volume.Volume) {
	for ctx.Err() == nil {
		if v.StopIdleServer() {
			return
		}
		rep, err := v.ServerStatus()
		if err != nil {
			return // none runs
		}
		for _, id := range rep.Containers {
			if c, err := store.Get(id); err == nil && c.State.Active() {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// watchSession makes the window that tells this process its session ends, if
// it runs a container in the background of a user's session, once.
func (s *Supervisor) watchSession() {
	if s.endSession {
		s.watchOnce.Do(func() { go s.window() })
	}
}

// window makes the container's window and serves it, for as long as the
// process lives. user32.dll is loaded here alone: a foreground run, with a
// console, would get no console events once it is.
func (s *Supervisor) window() {
	session := currentSession()
	if session == 0 {
		return // windows there are told nothing
	}
	runtime.LockOSThread()
	setShutdownLevel(containerShutdownLevel)
	logf := func(format string, a ...any) {
		fmt.Fprintf(Diag, time.Now().Format(time.RFC3339)+" "+format+"\n", a...)
	}
	proc := windows.NewCallback(func(hwnd, message, wParam, lParam uintptr) uintptr {
		switch uint32(message) {
		case wmQueryEndSession:
			// Another process may still refuse, or the user: nothing is
			// stopped yet.
			if reason, err := windows.UTF16PtrFromString("Stopping container " + s.rec.Name); err == nil {
				procShutdownBlockReasonCreate.Call(hwnd, uintptr(unsafe.Pointer(reason)))
			}
			return 1
		case wmEndSession:
			if wParam != 0 {
				s.sessionEnds(session, logf)
			}
			procShutdownBlockReasonDestroy.Call(hwnd)
			return 0
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
		return r
	})
	class, _ := windows.UTF16PtrFromString(EndSessionClass)
	wc := wndClassEx{wndProc: proc, className: class}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		logf("the container will not be stopped as Windows signs out or shuts down: RegisterClassEx: %v", err)
		return
	}
	// A top-level window: a message-only one is not told.
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(class)), wsPopup, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		logf("the container will not be stopped as Windows signs out or shuts down: CreateWindowEx: %v", err)
		return
	}
	var m winMsg
	for {
		if r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func setShutdownLevel(level uintptr) { procSetProcessShutdownParameters.Call(level, 0) }

// sessionEnds stops the container as its session ends, with the store's
// others there, unless another's runwhp is at it, and returns once it has
// stopped and, if the others were this one's to stop, they have too. The
// process does not end before, though its container has.
func (s *Supervisor) sessionEnds(session uint32, logf func(string, ...any)) {
	s.endMu.Lock()
	defer s.endMu.Unlock()
	s.mu.Lock()
	told := s.shutdown
	s.mu.Unlock()
	if !told {
		logf("Windows ends session %d: stopping the store's containers in it", session)
		EndSession(s.root, session, SessionStop, logf)
	}
	select {
	case <-s.over:
	case <-time.After(SessionStop + KillGrace):
	}
}

// Shutdown stops the container as Docker's daemon stops its containers as it
// ends: with its stop signal and timeout, at most limit, and not as by hand,
// so that the daemon starts it again as its restart policy says. One that
// runs in another Windows session than session, if given, is left alone.
func (s *Supervisor) Shutdown(session *uint32, limit time.Duration) container.Reply {
	if session != nil && *session != currentSession() {
		return container.Reply{OK: true, Status: s.status()}
	}
	s.mu.Lock()
	if !s.stopping {
		s.shutdown = true
	}
	s.mu.Unlock()
	timeout := 10 * time.Second // Docker's
	if t := s.rec.Config.StopTimeout; t != nil {
		timeout = time.Duration(*t) * time.Second
	}
	s.stopBy(0, min(timeout, limit), false)
	return s.reply()
}
