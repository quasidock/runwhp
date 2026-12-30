//go:build windows

package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/selfexe"
)

// runwhp's daemon starts as a scheduled task of the user's. Of the two
// kinds of task Windows has for a user, one runs whether or not the user
// is logged on, in a logon of its own (S4U, no password kept), which a
// logoff does not end: only an administrator can register it, so enable
// asks, once, through UAC. The other runs in the user's logon, as they log
// on, and ends with it: anyone can register it, and enable falls back on
// it.

// Daemon tiers: how its task runs it.
const (
	tierS4U   = "s4u"   // at boot and logon, in a logon of its own: it outlives a logoff
	tierLogon = "logon" // at logon, in the user's logon: it ends with it
)

// daemonTaskName is the scheduled task that starts the store's daemon.
func daemonTaskName(root string) string { return `\runwhp\daemon` + storeSuffix(root) }

// daemonTaskXML is the task's definition, for schtasks /create /xml: as
// UTF-16 with a byte order mark, as schtasks takes no other.
func daemonTaskXML(tier, userSID, exe, root string) []byte {
	esc := func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	logonType, triggers := "InteractiveToken", ""
	if tier == tierS4U {
		logonType = "S4U"
		triggers = "    <BootTrigger>\n      <Enabled>true</Enabled>\n    </BootTrigger>\n"
	}
	triggers += "    <LogonTrigger>\n      <Enabled>true</Enabled>\n      <UserId>" + esc(userSID) + "</UserId>\n    </LogonTrigger>\n"
	doc := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>runwhp's daemon, for the store ` + esc(root) + `: it starts containers whose restart policy says so, and runs containers in the background. 'runwhp daemon disable' removes it.</Description>
  </RegistrationInfo>
  <Triggers>
` + triggers + `  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + esc(userSID) + `</UserId>
      <LogonType>` + logonType + `</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + esc(exe) + `</Command>
      <Arguments>` + esc(`daemon serve --task --root "`+root+`"`) + `</Arguments>
      <WorkingDirectory>` + esc(root) + `</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`
	doc = strings.ReplaceAll(doc, "\n", "\r\n")
	var b bytes.Buffer
	b.Write([]byte{0xff, 0xfe})
	for _, u := range utf16.Encode([]rune(doc)) {
		b.WriteByte(byte(u))
		b.WriteByte(byte(u >> 8))
	}
	return b.Bytes()
}

// schtasks runs schtasks.exe with args, and returns what it printed.
func schtasks(args ...string) (string, error) {
	out, err := exec.Command("schtasks.exe", args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, errors.New(text)
	}
	return text, nil
}

// taskRegistered reports whether the store's daemon has a task.
func taskRegistered(root string) bool {
	_, err := schtasks("/query", "/tn", daemonTaskName(root))
	return err == nil
}

var (
	shell32                   = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW       = shell32.NewProc("ShellExecuteExW")
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = advapi32.NewProc("CreateRestrictedToken")
)

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	hwnd       uintptr
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instApp    uintptr
	idList     uintptr
	class      *uint16
	keyClass   uintptr
	hotKey     uint32
	icon       uintptr
	process    windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	seeMaskFlagNoUI       = 0x00000400
)

// errDeclined is an elevation the user declined, or could not give.
var errDeclined = errors.New("elevation was declined")

// runElevated runs runwhp with args as an administrator, which UAC asks
// the user for, and waits for it: it returns its exit code.
func runElevated(args []string) (int, error) {
	exe, err := selfexe.Path()
	if err != nil {
		return 0, err
	}
	var params []string
	for _, a := range args {
		params = append(params, syscall.EscapeArg(a))
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	p, _ := windows.UTF16PtrFromString(strings.Join(params, " "))
	info := shellExecuteInfo{mask: seeMaskNoCloseProcess | seeMaskNoAsync | seeMaskFlagNoUI, verb: verb, file: file, parameters: p, show: windows.SW_HIDE}
	info.size = uint32(unsafe.Sizeof(info))
	if r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		if errors.Is(e, windows.ERROR_CANCELLED) {
			return 0, errDeclined
		}
		return 0, e
	}
	if info.process == 0 {
		return 0, errors.New("the elevated runwhp gave no process")
	}
	defer windows.CloseHandle(info.process)
	windows.WaitForSingleObject(info.process, windows.INFINITE)
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return 0, err
	}
	return int(code), nil
}

// cmdElevatedSchtasks is runwhp daemon __schtasks OUT ARGS...: runwhp, as
// an administrator, running schtasks with ARGS, and writing what it
// printed to OUT for the runwhp that asked, which UAC's window hides.
func cmdElevatedSchtasks(args []string) int {
	if len(args) < 2 {
		return 2
	}
	out, err := schtasks(args[1:]...)
	os.WriteFile(args[0], []byte(out), 0o644)
	if err != nil {
		return 1
	}
	return 0
}

// schtasksElevated runs schtasks with args as an administrator.
func schtasksElevated(root string, args ...string) (string, error) {
	out := daemonDir(root) + `\schtasks.out`
	os.Remove(out)
	code, err := runElevated(append([]string{"daemon", "__schtasks", out}, args...))
	text, _ := os.ReadFile(out)
	os.Remove(out)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("schtasks, as an administrator: %s", strings.TrimSpace(string(text)))
	}
	return string(text), nil
}

// elevatedToken reports whether this process runs as an administrator.
func elevatedToken() bool { return windows.GetCurrentProcessToken().IsElevated() }

const luaToken = 0x4 // CreateRestrictedToken's LUA_TOKEN

// filteredToken is a copy of this process's token as UAC filters an
// administrator's: Administrators deny-only, no administrator's
// privileges, at medium integrity. Its default DACL and owner are the
// user's, so that the user's unelevated processes can reach what runs with
// it, as they reach their own. An administrator's S4U logon, as a
// scheduled task run whether or not they are logged on, gets the whole
// token, whatever the task's run level asks.
func filteredToken() (windows.Token, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &tok); err != nil {
		return 0, err
	}
	defer tok.Close()
	var lua windows.Token
	if r, _, e := procCreateRestrictedToken.Call(uintptr(tok), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&lua))); r == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", e)
	}
	fail := func(what string, err error) (windows.Token, error) {
		lua.Close()
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	medium, err := windows.StringToSid("S-1-16-8192")
	if err != nil {
		return fail("the medium integrity SID", err)
	}
	tml := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(lua, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&tml)), tml.Size()); err != nil {
		return fail("setting medium integrity", err)
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		return fail("the token's user", err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;SY)(A;;GA;;;" + u.User.Sid.String() + ")")
	if err != nil {
		return fail("the default DACL", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fail("the default DACL", err)
	}
	def := struct{ DefaultDacl *windows.ACL }{dacl}
	if err := windows.SetTokenInformation(lua, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&def)), uint32(unsafe.Sizeof(def))); err != nil {
		return fail("setting the default DACL", err)
	}
	owner := struct{ Owner *windows.SID }{u.User.Sid}
	if err := windows.SetTokenInformation(lua, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		return fail("setting the owner", err)
	}
	return lua, nil
}

// relaunchFiltered starts this runwhp again with args, under the filtered
// token, detached, and waits until it serves the daemon's pipe or ends.
func relaunchFiltered(root string, args []string) error {
	tok, err := filteredToken()
	if err != nil {
		return err
	}
	defer tok.Close()
	exe, err := selfexe.Path()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = root
	// With a console of its own, which is not shown: Windows tells it through
	// that of shutting down.
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(tok), CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if _, err := askDaemon(root); err == nil {
			return nil
		}
		select {
		case err := <-ended:
			return fmt.Errorf("the daemon ended at once (%v)", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("the daemon did not serve within 30 s")
}
