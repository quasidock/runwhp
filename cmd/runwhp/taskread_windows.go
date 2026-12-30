//go:build windows

package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A task's definition is read from Windows's Task Scheduler itself, through
// COM. schtasks prints one in the console's code page, where a letter that
// has none becomes another: a program in a folder of Žofie's would be one in
// Zofie's, which is not there.

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	oleaut32             = windows.NewLazySystemDLL("oleaut32.dll")
	procSysAllocString   = oleaut32.NewProc("SysAllocString")
	procSysFreeString    = oleaut32.NewProc("SysFreeString")

	clsidTaskScheduler = windows.GUID{Data1: 0x0f87369f, Data2: 0xa4e5, Data3: 0x4cfc, Data4: [8]byte{0xbd, 0x3e, 0x73, 0xe6, 0x15, 0x45, 0x72, 0xdd}}
	iidTaskService     = windows.GUID{Data1: 0x2faba4c7, Data2: 0x4da9, Data3: 0x4013, Data4: [8]byte{0x96, 0x97, 0x20, 0xcc, 0x3f, 0xd4, 0x0f, 0x85}}
)

// Where the methods used are in taskschd.h's interfaces, after IUnknown's
// three and IDispatch's four.
const (
	comRelease            = 2
	taskServiceGetFolder  = 7
	taskServiceConnect    = 10
	taskFolderGetTask     = 13
	registeredTaskGetXML  = 20
	clsctxInprocServer    = 1
	coinitMultithreaded   = 0
	hresultChangedMode    = syscall.Errno(0x80010106)
	hresultFileNotFound   = syscall.Errno(0x80070002)
	hresultFolderNotFound = syscall.Errno(0x80070003)
)

// comObject is a COM interface's object.
type comObject struct{ methods *[32]uintptr }

// call calls a method. What args point to stays where it is meanwhile.
//
//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) error {
	return hresult(syscall.SyscallN(o.methods[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...))
}

func (o *comObject) release() { o.call(comRelease) }

// hresult is the error a call that returns an HRESULT gave, if any.
func hresult(r, _ uintptr, _ syscall.Errno) error {
	if int32(r) < 0 {
		return syscall.Errno(uint32(r))
	}
	return nil
}

// variant is an empty VARIANT, which is passed by reference to a copy.
type variant [3]uint64

// bstr calls f with s as COM's functions take strings.
func bstr(s string, f func(uintptr) error) error {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return err
	}
	b, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(p)))
	if b == 0 {
		return windows.ERROR_NOT_ENOUGH_MEMORY
	}
	defer procSysFreeString.Call(b)
	return f(b)
}

// taskDefinition is the XML of the scheduled task called name, or empty if
// there is none.
func taskDefinition(name string) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// S_FALSE, that the thread has COM already, is an error to x/sys.
	if err := windows.CoInitializeEx(0, coinitMultithreaded); err == nil || err == syscall.Errno(1) {
		defer windows.CoUninitialize()
	} else if err != hresultChangedMode {
		return "", fmt.Errorf("CoInitializeEx: %w", err)
	}
	var service, folder, task *comObject
	if err := hresult(syscall.SyscallN(procCoCreateInstance.Addr(), uintptr(unsafe.Pointer(&clsidTaskScheduler)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidTaskService)), uintptr(unsafe.Pointer(&service)))); err != nil {
		return "", fmt.Errorf("the Task Scheduler's interface: %w", err)
	}
	defer service.release()
	var none [4]variant // this computer, as the user
	if err := service.call(taskServiceConnect, uintptr(unsafe.Pointer(&none[0])), uintptr(unsafe.Pointer(&none[1])),
		uintptr(unsafe.Pointer(&none[2])), uintptr(unsafe.Pointer(&none[3]))); err != nil {
		return "", fmt.Errorf("connecting to the Task Scheduler: %w", err)
	}
	err := bstr(`\`, func(b uintptr) error {
		return service.call(taskServiceGetFolder, b, uintptr(unsafe.Pointer(&folder)))
	})
	if err != nil {
		return "", fmt.Errorf("the Task Scheduler's tasks: %w", err)
	}
	defer folder.release()
	err = bstr(strings.TrimPrefix(name, `\`), func(b uintptr) error {
		return folder.call(taskFolderGetTask, b, uintptr(unsafe.Pointer(&task)))
	})
	if errors.Is(err, hresultFileNotFound) || errors.Is(err, hresultFolderNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("the scheduled task %s: %w", name, err)
	}
	defer task.release()
	var text *uint16
	if err := task.call(registeredTaskGetXML, uintptr(unsafe.Pointer(&text))); err != nil {
		return "", fmt.Errorf("the definition of the scheduled task %s: %w", name, err)
	}
	defer procSysFreeString.Call(uintptr(unsafe.Pointer(text)))
	return windows.UTF16PtrToString(text), nil
}

// taskProgram is the program the scheduled task called name starts, or
// empty if there is no such task.
func taskProgram(name string) (string, error) {
	def, err := taskDefinition(name)
	if def == "" || err != nil {
		return "", err
	}
	// It says that it is in UTF-16, which it no longer is.
	if i := strings.Index(def, "?>"); i >= 0 {
		def = def[i+2:]
	}
	var task struct {
		Command string `xml:"Actions>Exec>Command"`
	}
	if err := xml.Unmarshal([]byte(def), &task); err != nil {
		return "", fmt.Errorf("the definition of the scheduled task %s: %w", name, err)
	}
	return strings.Trim(strings.TrimSpace(task.Command), `"`), nil
}
