//go:build windows

package e2e

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// showSeccomp prints a shell's seccomp mode, 2 for a filter, and whether
// it may make a user namespace, which Docker's profile allows only with
// CAP_SYS_ADMIN.
const showSeccomp = `awk '/^Seccomp:/ {printf "%s ", $2}' /proc/self/status; unshare -U true 2>/dev/null && echo unshare || echo refused`

// TestSeccomp checks that a container has Docker's default profile, which
// --cap-add widens, and none if privileged or unconfined.
func TestSeccomp(t *testing.T) {
	parallel(t)
	for _, c := range []struct{ flags, want string }{
		{"", "2 refused\n"},
		{"-u 1000", "2 refused\n"},
		{"--security-opt no-new-privileges", "2 refused\n"},
		{"--security-opt seccomp=builtin", "2 refused\n"},
		{"--cap-add SYS_ADMIN", "2 unshare\n"},
		{"--security-opt seccomp=unconfined", "0 unshare\n"},
		{"--privileged", "0 unshare\n"},
	} {
		r := run(t, append(strings.Fields(c.flags), alpine, "sh", "-c", showSeccomp)...)
		if r.stdout != c.want || r.code != 0 {
			t.Errorf("run %s: %+v, want %q", c.flags, r, c.want)
		}
	}
}

// denyMkdir is a profile of Docker's format with which mkdir fails with
// EACCES.
const denyMkdir = `{
  "defaultAction": "SCMP_ACT_ALLOW",
  "syscalls": [{"names": ["mkdir", "mkdirat"], "action": "SCMP_ACT_ERRNO", "errnoRet": 13}]
}`

// TestSeccompProfile checks a profile given by file, as the docker CLI
// gives it.
func TestSeccompProfile(t *testing.T) {
	parallel(t)
	dir := buildDir(t, map[string]string{"p.json": denyMkdir})
	r := run(t, "--security-opt", "seccomp="+filepath.Join(dir, "p.json"), alpine, "sh", "-c", "mkdir /d 2>&1; unshare -U true && echo unshare")
	expect(t, r, "mkdir: can't create directory '/d': Permission denied\nunshare\n", 0)
	r = run(t, "--security-opt", `seccomp={"defaultAction":"SCMP_ACT_NOTIFY"}`, alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "SCMP_ACT_NOTIFY is not supported") {
		t.Errorf("NOTIFY: %+v", r)
	}
}

// TestSeccompElsewhere checks that the filter holds an exec, a privileged
// one too, as Docker's does, a healthcheck and a build's RUN.
func TestSeccompElsewhere(t *testing.T) {
	parallel(t)
	name := running(t, "--health-cmd", "("+showSeccomp+") > /health", "--health-interval", "1s")
	expect(t, execIn(t, name, "sh", "-c", showSeccomp), "2 refused\n", 0)
	expect(t, execIn(t, "--privileged", name, "sh", "-c", "unshare -U true 2>/dev/null || echo refused"), "refused\n", 0)
	waitFor(t, 20*time.Second, func() bool { return execIn(t, name, "cat", "/health").stdout == "2 refused\n" })

	tag := strings.ToLower(newName(t))
	dir := buildDir(t, map[string]string{"Dockerfile": "FROM " + alpine + "\nRUN (" + showSeccomp + ") > /seccomp\n"})
	if r := cli(t, "build", "-q", "-t", tag, dir); r.code != 0 {
		t.Fatalf("build: %+v", r)
	}
	t.Cleanup(func() { cli(t, "rmi", "-f", tag) })
	expect(t, run(t, tag, "cat", "/seccomp"), "2 refused\n", 0)
}

// unshare32 is an i386 program that calls unshare(CLONE_NEWUSER) through
// int 0x80 and exits with the errno it gets, 0 if none.
func unshare32() []byte {
	code := []byte{
		0xb8, 0x36, 0x01, 0x00, 0x00, // mov eax, 310 (unshare)
		0xbb, 0x00, 0x00, 0x00, 0x10, // mov ebx, CLONE_NEWUSER
		0xcd, 0x80, // int 0x80
		0xf7, 0xd8, // neg eax
		0x89, 0xc3, // mov ebx, eax
		0xb8, 0x01, 0x00, 0x00, 0x00, // mov eax, 1 (exit)
		0xcd, 0x80, // int 0x80
	}
	const base, headers = 0x08048000, 52 + 32
	b := make([]byte, headers, headers+len(code))
	copy(b, "\x7fELF\x01\x01\x01")
	le := binary.LittleEndian
	le.PutUint16(b[16:], 2)                         // ET_EXEC
	le.PutUint16(b[18:], 3)                         // EM_386
	le.PutUint32(b[20:], 1)                         // EV_CURRENT
	le.PutUint32(b[24:], base+headers)              // entry
	le.PutUint32(b[28:], 52)                        // program headers
	le.PutUint16(b[40:], 52)                        // header size
	le.PutUint16(b[42:], 32)                        // program header size
	le.PutUint16(b[44:], 1)                         // one
	le.PutUint32(b[52:], 1)                         // PT_LOAD
	le.PutUint32(b[60:], base)                      // vaddr
	le.PutUint32(b[64:], base)                      // paddr
	le.PutUint32(b[68:], uint32(headers+len(code))) // filesz
	le.PutUint32(b[72:], uint32(headers+len(code))) // memsz
	le.PutUint32(b[76:], 5)                         // R+X
	le.PutUint32(b[80:], 0x1000)                    // align
	return append(b, code...)
}

// TestSeccompI386 checks that the filter holds i386's system calls, by
// their own numbers, as it does x86_64's.
func TestSeccompI386(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unshare32"), unshare32(), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = "cp /t/unshare32 /u && chmod +x /u && /u; echo $?"
	expect(t, run(t, "-v", dir+":/t", alpine, "sh", "-c", script), "1\n", 0)
	expect(t, run(t, "-v", dir+":/t", "--security-opt", "seccomp=unconfined", alpine, "sh", "-c", script), "0\n", 0)
}

// TestDevices checks the container's device cgroup: Docker's devices open,
// a node made for its own VM's disk or for /dev/kmsg does not, unless
// --device-cgroup-rule names it or the container is privileged.
func TestDevices(t *testing.T) {
	parallel(t)
	// The kernel numbers virtio's disks: 254 for runwhp's, another for WSL's,
	// whose TUN may be a module not loaded, which no container opens.
	r := run(t, alpine, "sh", "-c", "cat /sys/block/vda/dev; [ -e /sys/class/misc/tun ] || echo no-tun")
	fields := strings.Fields(r.stdout)
	if r.code != 0 || len(fields) == 0 || !strings.Contains(fields[0], ":") {
		t.Fatalf("the disk's number: %+v", r)
	}
	disk := strings.Replace(fields[0], ":", " ", 1)
	major, _, _ := strings.Cut(fields[0], ":")
	tun := "tun\n"
	if strings.Contains(r.stdout, "no-tun") {
		tun = ""
	}
	script := `
for d in /dev/null /dev/zero /dev/full /dev/random /dev/urandom /dev/ptmx; do (: <>$d) 2>/dev/null || echo "no $d"; done
mkdir -p /dev/net && mknod /dev/net/tun c 10 200 2>/dev/null; (: <>/dev/net/tun) 2>/dev/null && echo tun
mknod /disk b ` + disk + ` && (head -c1 /disk >/dev/null) 2>/dev/null && echo disk
mknod /fuse c 10 229 && (: <>/fuse) 2>/dev/null && echo fuse
mknod /kmsg c 1 11 && (: </kmsg) 2>/dev/null && echo kmsg
echo done`
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{nil, tun + "done\n"},
		{[]string{"--cap-drop", "ALL", "--cap-add", "MKNOD"}, tun + "done\n"},
		{[]string{"--device-cgroup-rule", "b " + major + ":* r", "--device-cgroup-rule", "c 10:229 rwm"}, tun + "disk\nfuse\ndone\n"},
		{[]string{"--device-cgroup-rule", "c 10:229 r"}, tun + "done\n"},
		{[]string{"--privileged"}, tun + "disk\nfuse\nkmsg\ndone\n"},
	} {
		r := run(t, append(c.flags, alpine, "sh", "-c", script)...)
		if r.stdout != c.want || r.code != 0 {
			t.Errorf("run %q: %+v, want %q", c.flags, r, c.want)
		}
	}
}
