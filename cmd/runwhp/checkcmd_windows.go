//go:build windows

package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/install"
	"github.com/quasidock/runwhp/internal/selfexe"
)

const checkUsage = `Usage: runwhp check [--enable]

Say whether this computer can run containers, and what is missing if it
cannot: the Windows Hypervisor Platform, a file of runwhp's, or its daemon's
scheduled task. Exits 1 if something is.

  --enable   turn the Windows Hypervisor Platform on if it is off, which
             asks for an administrator's consent; Windows then has to be
             restarted, which runwhp leaves to you
`

func cmdCheck(args []string, stdout io.Writer) int {
	fs := newFlags("check", checkUsage)
	enable := fs.Bool("enable", false, "")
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
	c := checklist{w: stdout}
	facts := hostcheck.Look()
	problem := hostcheck.Diagnose(facts)
	if *enable && problem.CanEnable() {
		return enableHypervisor(stdout)
	}
	c.host(facts, problem)
	c.files()
	c.store(root)
	if trouble := daemonTrouble(root); trouble != "" {
		c.bad("daemon", trouble)
	} else if _, err := askDaemon(root); err == nil {
		c.good("daemon", "runs")
	} else if taskRegistered(root) {
		c.good("daemon", "is not running; Windows starts it as you log on")
	} else {
		c.good("daemon", "none, which is as well: 'runwhp daemon enable' registers one")
	}
	if *enable && problem == nil {
		fmt.Fprintln(stdout, "The Windows Hypervisor Platform is on already.")
	}
	return c.failed
}

// checklist prints what check found, a line each.
type checklist struct {
	w      io.Writer
	failed int
}

func (c *checklist) good(what, says string) { fmt.Fprintf(c.w, "ok       %-11s %s\n", what, says) }

func (c *checklist) bad(what, says string) {
	c.failed = 1
	fmt.Fprintf(c.w, "PROBLEM  %-11s %s\n", what, strings.ReplaceAll(says, "\n", "\n"+strings.Repeat(" ", 21)))
}

func (c *checklist) host(f hostcheck.Facts, p *hostcheck.Problem) {
	v := windows.RtlGetVersion()
	c.good("Windows", fmt.Sprintf("%d.%d.%d, on %s", v.MajorVersion, v.MinorVersion, v.BuildNumber, orUnknown(f.Machine)))
	if p != nil {
		c.bad("hypervisor", p.Error())
		return
	}
	c.good("hypervisor", "runs, and the Windows Hypervisor Platform answers")
}

func orUnknown(s string) string {
	if s == "" {
		return "an unknown machine"
	}
	return s
}

// taken is said of files that were there and are not.
const taken = "An antivirus may have taken it. Windows Security keeps what Microsoft Defender took\nunder Virus & threat protection, Protection history, where it can be restored."

func (c *checklist) files() {
	exe, err := selfexe.Path()
	if err != nil {
		c.bad("files", err.Error())
		return
	}
	dir := filepath.Dir(exe)
	damage, released, err := install.Verify(dir)
	switch {
	case err != nil:
		c.bad("files", fmt.Sprintf("%s: %v", dir, err))
	case len(damage) > 0:
		var says []string
		missing := false
		for _, d := range damage {
			says = append(says, d.Error())
			missing = missing || errors.Is(d.Err, os.ErrNotExist)
		}
		text := dir + ":\n" + strings.Join(says, "\n")
		if missing && released {
			text += "\n" + taken
		}
		if released {
			text += "\nInstalling runwhp again puts all of them back."
		}
		c.bad("files", text)
	case released:
		c.good("files", "runwhp "+versionString()+", as released, in "+dir)
	default:
		c.good("files", "runwhp "+versionString()+", a build of its own, in "+dir)
	}
}

func (c *checklist) store(root string) {
	at := root
	for {
		if _, err := os.Stat(at); err == nil || filepath.Dir(at) == at {
			break
		}
		at = filepath.Dir(at) // the store is made by the first run
	}
	p, err := windows.UTF16PtrFromString(at)
	var free uint64
	if err == nil {
		err = windows.GetDiskFreeSpaceEx(p, &free, nil, nil)
	}
	if err != nil {
		c.bad("store", fmt.Sprintf("%s: %v", root, err))
		return
	}
	c.good("store", fmt.Sprintf("%s, with %s free", root, humanSize(int64(free))))
}

// daemonTrouble is what is wrong with how Windows starts the store's
// daemon, or empty: daemon enable left its settings, but its scheduled task
// is gone, or the program the task starts is.
func daemonTrouble(root string) string {
	if _, err := os.Stat(daemonSettingsPath(root)); err != nil {
		return "" // never enabled, or disabled
	}
	out, err := exec.Command("schtasks.exe", "/query", "/tn", daemonTaskName(root), "/xml").Output()
	if err != nil {
		return "It was enabled, but its scheduled task, " + daemonTaskName(root) + ", is gone.\n" + taken + "\n'runwhp daemon enable' registers it again."
	}
	exe := taskCommand(out)
	if exe == "" {
		return ""
	}
	if _, err := os.Stat(exe); errors.Is(err, os.ErrNotExist) {
		return "Its scheduled task starts " + exe + ", which is not there.\n" + taken + "\n'runwhp daemon enable' has the task start this runwhp."
	}
	return ""
}

// taskCommand is the program a scheduled task starts, from its definition
// as schtasks prints it: it says UTF-16, but writes the console's code page.
func taskCommand(def []byte) string {
	text := string(def)
	if i := strings.Index(text, "?>"); i >= 0 {
		text = text[i+2:]
	}
	var task struct {
		Command string `xml:"Actions>Exec>Command"`
	}
	if xml.Unmarshal([]byte(text), &task) != nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(task.Command), `"`)
}

// dismRestart is DISM's exit code for a change a restart will finish.
const dismRestart = 3010

// enableHypervisor turns the Windows Hypervisor Platform on, with an
// administrator's consent, and says that Windows has to be restarted.
func enableHypervisor(stdout io.Writer) int {
	fmt.Fprintln(stdout, "Turning the Windows Hypervisor Platform on, which can take a minute...")
	code, err := 0, error(nil)
	if elevatedToken() {
		code = cmdElevatedDism()
	} else {
		code, err = runElevated([]string{"__enable-hypervisor"})
	}
	switch {
	case errors.Is(err, errDeclined):
		errorf("without an administrator's consent, the Windows Hypervisor Platform stays off")
		return 1
	case err != nil:
		errorf("turning the Windows Hypervisor Platform on: %v", err)
		return 1
	case code == dismRestart || code == 0 && hostcheck.Need() != nil:
		fmt.Fprintln(stdout, "The Windows Hypervisor Platform is on once Windows has restarted. Restart it when it suits you.")
		return 0
	case code == 0:
		fmt.Fprintln(stdout, "The Windows Hypervisor Platform is on.")
		return 0
	}
	errorf("turning the Windows Hypervisor Platform on: DISM ended with exit code %d; see %s", code, `C:\Windows\Logs\DISM\dism.log`)
	return 1
}

// cmdElevatedDism is runwhp __enable-hypervisor: runwhp, as an
// administrator, turning the feature on. Its exit code is DISM's.
func cmdElevatedDism() int {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return 1
	}
	cmd := exec.Command(filepath.Join(dir, "dism.exe"), "/online", "/enable-feature", "/featurename:"+hostcheck.FeatureName, "/all", "/norestart", "/quiet")
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	return 1
}
