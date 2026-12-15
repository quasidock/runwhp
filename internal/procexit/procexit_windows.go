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
	// TerminateProcess of the process itself does not return.
	windows.TerminateProcess(windows.CurrentProcess(), uint32(code))
	os.Exit(code)
}
