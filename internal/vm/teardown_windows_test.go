//go:build windows

package vm

import (
	"context"
	"encoding/binary"
	"flag"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/whp"
)

// resettingKernel is a kernel that asks to be reset as soon as it is
// entered: the shortest guest there is.
func resettingKernel(t *testing.T) *boot.Kernel {
	t.Helper()
	le := binary.LittleEndian
	const setupSects = 2
	img := make([]byte, (setupSects+1)*512+4096)
	img[0x1f1] = setupSects
	le.PutUint16(img[0x1fe:], 0xaa55)
	img[0x201] = 0x66
	copy(img[0x202:], "HdrS")
	le.PutUint16(img[0x206:], 0x020f)
	le.PutUint32(img[0x22c:], 0x7fffffff)
	le.PutUint16(img[0x236:], 1) // XLF_KERNEL_64
	le.PutUint32(img[0x238:], 2047)
	le.PutUint64(img[0x258:], 0x1000000)
	le.PutUint32(img[0x260:], 0x800000)
	// The 64-bit entry: mov edx, ResetPort; mov al, ResetValue; out dx, al; jmp $
	code := append([]byte{0xba}, le.AppendUint32(nil, uint32(boot.ResetPort))...)
	code = append(code, 0xb0, byte(boot.ResetValue), 0xee, 0xeb, 0xfe)
	copy(img[(setupSects+1)*512+0x200:], code)
	k, err := boot.ParseKernel(img)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var (
	procHeaps        = kernel32.NewProc("GetProcessHeaps")
	procHeapValidate = kernel32.NewProc("HeapValidate")
)

// heapsValid reports whether Windows finds every heap of the process whole.
func heapsValid() bool {
	var heaps [64]uintptr
	n, _, _ := procHeaps.Call(uintptr(len(heaps)), uintptr(unsafe.Pointer(&heaps)))
	for _, h := range heaps[:min(int(n), len(heaps))] {
		if r, _, _ := procHeapValidate.Call(h, 0, 0); r == 0 {
			return false
		}
	}
	return true
}

var teardowns = flag.Int("teardowns", 20, "how many guests TestTeardownHeap runs")

// TestTeardownHeap runs guests of 16 vCPUs one after another, with what
// cancels their vCPUs held up between two of them, as on a busy host, and
// has Windows check the heap after each. Until iteration 59 the partition
// was deleted meanwhile, and the cancels after that damaged the heap: the
// test's process ended with STATUS_HEAP_CORRUPTION, so it runs in one of
// its own.
func TestTeardownHeap(t *testing.T) {
	if !whp.Present() {
		t.Skip("no Windows hypervisor")
	}
	if os.Getenv("TEARDOWN_CHILD") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTeardownHeap$", "-test.v", "-teardowns="+strconv.Itoa(*teardowns))
		cmd.Env = append(os.Environ(), "TEARDOWN_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Fatalf("%v (exit %#x)\n%s", err, uint32(cmd.ProcessState.ExitCode()), out)
		}
		return
	}
	const cpus = 16
	// A round of cancels past cancelOnStop's 10 ms tick is what lets it start
	// another as the machine is torn down.
	betweenCancels = func() { time.Sleep(time.Millisecond) }
	defer func() { betweenCancels = nil }()
	k := resettingKernel(t)
	for i := range *teardowns {
		r, err := Run(context.Background(), Config{Kernel: k, Memory: 64 << 20, CPUs: cpus})
		if err != nil || !r.Reset {
			t.Fatalf("guest %d: %+v, %v", i, r, err)
		}
		if !heapsValid() {
			t.Fatalf("the heap is damaged after guest %d", i)
		}
	}
	time.Sleep(20 * time.Millisecond) // for a cancel still to come
	if !heapsValid() {
		t.Fatal("the heap is damaged after the last guest")
	}
}
