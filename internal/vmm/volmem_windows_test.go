//go:build windows

package vmm

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/shmstream"
	"github.com/quasidock/runwhp/internal/volume"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// TestVolumeMemory connects to a volume's pipe as a container does, and
// has what a guest would do echo what it is sent, through memory the two
// share, or through the pipe when either side has none to give or take.
func TestVolumeMemory(t *testing.T) {
	const at = 8 << 20 // where in the memory the guest puts the stream
	for _, c := range []struct {
		name                        string
		serverHas, guestGives, asks bool
	}{
		{"memory", true, true, true},
		{"guest gives none", true, false, true},
		{"server has none", false, false, true},
		{"client asks for none", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !c.asks {
				t.Setenv("RUNWHP_VOLUME_SHM", "0")
			}
			v, err := volume.Open(t.TempDir()).Create("vol", 64<<20)
			if err != nil {
				t.Fatal(err)
			}
			var shared *volumeMemoryMap
			if c.serverHas {
				if shared, err = newVolumeMemory(); err != nil {
					t.Fatal(err)
				}
				defer shared.close()
			}
			inMemory := make(chan bool, 1)
			guest := func(conn net.Conn) {
				var hello guestspec.SessionHello
				if err := readJSONLine(conn, &hello); err != nil {
					t.Errorf("the hello: %v", err)
					return
				}
				var stream io.ReadWriteCloser = conn
				if hello.Memory {
					m := guestspec.SessionMemory{Error: "none left"}
					if c.guestGives {
						m = guestspec.SessionMemory{Offset: at, Size: shmstream.Size}
						b, err := shared.mem.Bytes(at, shmstream.Size)
						if err != nil {
							t.Error(err)
							return
						}
						if stream, err = shmstream.New(b, shmstream.Server, conn); err != nil {
							t.Error(err)
							return
						}
					}
					line, _ := json.Marshal(m)
					conn.Write(append(line, '\n'))
				}
				inMemory <- stream != io.ReadWriteCloser(conn)
				io.Copy(stream, stream)
				conn.Close()
			}
			r := newVolumeRelay(func(context.Context) (io.ReadWriteCloser, error) {
				a, b := net.Pipe()
				go guest(b)
				return a, nil
			}, t.Logf, true)
			r.shared = shared
			sddl, err := container.PipeSecurity()
			if err != nil {
				t.Fatal(err)
			}
			l, err := winpipe.Listen(v.PipeName(), sddl, 64<<10)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			go r.accept(l)

			conn, err := v.Connect(t.Context(), "c1")
			if err != nil {
				t.Fatal(err)
			}
			p, later := conn.(*volume.Connecting)
			if want := c.serverHas && c.asks; later != want {
				t.Errorf("the connection is to finish later: %v, want %v", later, want)
			}
			if later {
				if conn, err = p.Finish(); err != nil {
					t.Fatal(err)
				}
			}
			_, mem := conn.(*volume.MemoryConn)
			if want := c.serverHas && c.guestGives && c.asks; mem != want || <-inMemory != want {
				t.Errorf("through memory: %v, want %v", mem, want)
			}
			for i := range 100 {
				msg := make([]byte, 1+i*1000)
				msg[i], msg[len(msg)-1] = byte(i), 7
				go conn.Write(msg)
				got := make([]byte, len(msg))
				if _, err := io.ReadFull(conn, got); err != nil {
					t.Fatal(err)
				}
				if string(got) != string(msg) {
					t.Fatalf("message %d came back changed", i)
				}
			}
			conn.Close()
			for end := time.Now().Add(5 * time.Second); r.count() != 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the relay did not let the client go")
				}
			}
		})
	}
}
