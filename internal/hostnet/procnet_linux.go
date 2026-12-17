//go:build linux

package hostnet

import (
	"errors"
	"io/fs"
	"os"
)

// Listening reads the sockets of the caller's network namespace from
// /proc/net, as ParseProcNet keeps them: for kernels without cgroup BPF,
// where the programs cannot keep them. A file missing, as tcp6 is without
// IPv6, lists none.
func Listening(low, high uint16) ([]Socket, error) {
	var out []Socket
	for _, f := range []struct{ name, proto string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		data, err := os.ReadFile("/proc/net/" + f.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ParseProcNet(f.proto, data, low, high)...)
	}
	return out, nil
}
