package hostnet

import (
	"fmt"
	"testing"
)

// /proc/net's files as a little-endian guest's kernel writes them.
const (
	procTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0000000000000000 100 0 0 10 0
   1: 00000000:0050 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12346 1 0000000000000000 100 0 0 10 0
   2: 0F02000A:C350 0202000A:0050 01 00000000:00000000 00:00000000 00000000     0        0 12347 1 0000000000000000 20 4 30 10 -1
   3: 0100007F:1F91 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 12348 1 0000000000000000 100 0 0 10 0
`
	procTCP6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22345 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:1F92 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22346 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:2328 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22347 1 0000000000000000 100 0 0 10 0
`
	procUDP = `   sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  100: 00000000:14E9 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 32345 2 0000000000000000 0
  101: 00000000:9C40 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 32346 2 0000000000000000 0
  102: 0F02000A:D000 0302000A:0035 01 00000000:00000000 00:00000000 00000000     0        0 32347 2 0000000000000000 0
  103: 0100007F:EE48 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 32348 2 0000000000000000 0
`
)

func TestParseProcNet(t *testing.T) {
	for _, c := range []struct {
		proto, data, want string
	}{
		{"tcp", procTCP, "[{tcp 8080 127.0.0.1} {tcp 80 0.0.0.0}]"},
		{"tcp", procTCP6, "[{tcp 443 ::} {tcp 8082 ::1} {tcp 9000 ::ffff:127.0.0.1}]"},
		// 40000 is ephemeral, the third connected; 61000 is beyond the
		// range.
		{"udp", procUDP, "[{udp 5353 0.0.0.0} {udp 61000 127.0.0.1}]"},
		{"udp", "", "[]"},
		{"tcp", "heading\n garbage\n 0: zz:zz 0 0A\n", "[]"},
	} {
		if got := fmt.Sprint(ParseProcNet(c.proto, []byte(c.data), 32768, 60999)); got != c.want {
			t.Errorf("%s: %s, want %s", c.proto, got, c.want)
		}
	}
}
