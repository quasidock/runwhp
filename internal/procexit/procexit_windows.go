//go:build windows

// Package procexit ends a process without ExitProcess.
//
// os.Exit calls ExitProcess, which ends every other thread and then tells
// each loaded DLL that the process is detaching. Twice in the e2e matrix,
// at 16 vCPUs, a runwhp that had ended its guest and printed everything
// never ended there: an access violation came in ntdll inside
// ExitProcess, and Go's exception handler, on the one thread left, then
// waited on a runtime lock that an ended thread held, spinning a core
// until Windows was restarted, as no one could end the process.
// TerminateProcess ends the process as the kernel ends any process, its
// handles closed and its exit code set, but tells no DLL.
package procexit

import (
	"os"

	"golang.org/x/sys/windows"
)

// Exit ends the process with code, as os.Exit does: deferred functions do
// not run, and what is buffered in the process is lost, but what was
// written to a pipe, a file or the console is there.
func Exit(code int) {
	// The Go runtime may be starting a thread meanwhile, which fails in a
	// process that is ending. It keeps quiet about that after its own
	// ExitProcess, but does not know of this, and writes "failed to create
	// new OS thread" to whatever is the standard error by then: nothing.
	// os.Stderr has its own copy of the handle.
	windows.SetStdHandle(windows.STD_ERROR_HANDLE, 0)
	// TerminateProcess of the process itself does not return.
	windows.TerminateProcess(windows.CurrentProcess(), uint32(code))
	os.Exit(code)
}
