//go:build windows

package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Keys are where under HKEY_CURRENT_USER an installed runwhp is known: the
// user's environment, and the list of Installed apps.
type Keys struct {
	Environment, Uninstall string
	// Test has nothing said to other programs of a changed environment.
	Test bool
}

// UserKeys are the user's own keys, or with RUNWHP_SETUP_KEY a stand-in's
// for them, for tests, which must not touch the user's.
func UserKeys() Keys {
	if k := os.Getenv("RUNWHP_SETUP_KEY"); k != "" {
		return Keys{k + `\Environment`, k + `\Uninstall\runwhp`, true}
	}
	return Keys{Environment: `Environment`, Uninstall: `Software\Microsoft\Windows\CurrentVersion\Uninstall\runwhp`}
}

// pathMade, in the Installed apps' entry, says the user had no PATH.
const pathMade = "PathMade"

// AddToPath puts dir on the user's PATH, and reports whether it was not
// there. The PATH as it was goes to the file backup.
func (k Keys) AddToPath(dir, backup string) (bool, error) {
	env, _, err := registry.CreateKey(registry.CURRENT_USER, k.Environment, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return false, fmt.Errorf("the user's environment: %w", err)
	}
	defer env.Close()
	old, kind, err := env.GetStringValue("Path")
	made := errors.Is(err, registry.ErrNotExist)
	if made {
		kind = registry.EXPAND_SZ
	} else if err != nil {
		return false, fmt.Errorf("the user's PATH: %w", err)
	}
	path, changed := addPath(old, dir)
	if !changed {
		return false, nil
	}
	if made {
		if u, _, err := registry.CreateKey(registry.CURRENT_USER, k.Uninstall, registry.SET_VALUE); err == nil {
			u.SetDWordValue(pathMade, 1)
			u.Close()
		}
	} else if err := os.WriteFile(backup, []byte(old), 0o600); err != nil {
		return false, fmt.Errorf("keeping the user's PATH as it was: %w", err)
	}
	if err := setPath(env, path, kind); err != nil {
		return false, err
	}
	k.tellEnvironment()
	return true, nil
}

// RemoveFromPath takes dir off the user's PATH again.
func (k Keys) RemoveFromPath(dir string) error {
	env, err := registry.OpenKey(registry.CURRENT_USER, k.Environment, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("the user's environment: %w", err)
	}
	defer env.Close()
	old, kind, err := env.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("the user's PATH: %w", err)
	}
	path, changed := removePath(old, dir)
	if !changed {
		return nil
	}
	if path == "" && k.madePath() {
		err = env.DeleteValue("Path")
	} else {
		err = setPath(env, path, kind)
	}
	if err != nil {
		return err
	}
	k.tellEnvironment()
	return nil
}

func (k Keys) madePath() bool {
	u, err := registry.OpenKey(registry.CURRENT_USER, k.Uninstall, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer u.Close()
	n, _, err := u.GetIntegerValue(pathMade)
	return err == nil && n == 1
}

// setPath writes the user's PATH as the kind of string it was, whose
// variables Windows expands or does not.
func setPath(env registry.Key, path string, kind uint32) (err error) {
	if kind == registry.EXPAND_SZ {
		err = env.SetExpandStringValue("Path", path)
	} else {
		err = env.SetStringValue("Path", path)
	}
	if err != nil {
		return fmt.Errorf("setting the user's PATH: %w", err)
	}
	return nil
}

var procSendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

// tellEnvironment tells other programs, Explorer first, that the user's
// environment has changed: what they start from then on has the new one.
func (k Keys) tellEnvironment() {
	if k.Test {
		return
	}
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001a, 0x0002
	what, _ := windows.UTF16PtrFromString("Environment")
	procSendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(what)), smtoAbortIfHung, 1000, 0)
}

// Register lists runwhp under Installed apps, as version, which l's
// uninstall.ps1 removes.
func (k Keys) Register(l Layout, version string) error {
	u, _, err := registry.CreateKey(registry.CURRENT_USER, k.Uninstall, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("the entry in Installed apps: %w", err)
	}
	defer u.Close()
	remove := `powershell.exe -NoProfile -ExecutionPolicy Bypass -File "` + l.Uninstaller() + `"`
	var errs []error
	for name, value := range map[string]string{
		"DisplayName":          "runwhp",
		"DisplayVersion":       version,
		"DisplayIcon":          l.Program(),
		"Publisher":            "The runwhp authors",
		"URLInfoAbout":         "https://github.com/quasidock/runwhp",
		"InstallLocation":      l.Root,
		"UninstallString":      remove + " -Ask",
		"QuietUninstallString": remove,
	} {
		errs = append(errs, u.SetStringValue(name, value))
	}
	size := uint32(dirSize(l.Version(version)) >> 10)
	errs = append(errs, u.SetDWordValue("EstimatedSize", size), u.SetDWordValue("NoModify", 1), u.SetDWordValue("NoRepair", 1))
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("the entry in Installed apps: %w", err)
	}
	return nil
}

// Location is where the runwhp among Installed apps is, or empty.
func (k Keys) Location() string {
	u, err := registry.OpenKey(registry.CURRENT_USER, k.Uninstall, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer u.Close()
	dir, _, _ := u.GetStringValue("InstallLocation")
	return dir
}

// Uninstaller is the script that removes what is installed at l.
func (l Layout) Uninstaller() string { return filepath.Join(l.Root, "uninstall.ps1") }

// Unregister takes runwhp off the list of Installed apps.
func (k Keys) Unregister() error {
	err := registry.DeleteKey(registry.CURRENT_USER, k.Uninstall)
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("the entry in Installed apps: %w", err)
	}
	return nil
}

func dirSize(dir string) (n int64) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
	}
	return n
}
