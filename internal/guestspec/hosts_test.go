package guestspec

import "testing"

// A container's hosts file gains and loses the line naming it on a network
// as it joins and leaves, and keeps everything else, its own edits too.
func TestEditHosts(t *testing.T) {
	const boot = "127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n172.18.0.2\tweb\n"
	tests := []struct {
		name, content, add, remove, want string
	}{
		{"join", boot, "172.19.0.3", "",
			boot + "172.19.0.3\tweb\n"},
		{"leave", boot + "172.19.0.3\tweb\n", "", "172.18.0.2",
			"127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n172.19.0.3\tweb\n"},
		{"own edits stay", boot + "10.0.0.9\tdb\n", "172.19.0.3", "172.18.0.2",
			"127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n10.0.0.9\tdb\n172.19.0.3\tweb\n"},
		{"another name at that address stays", boot + "172.18.0.2\tother\n", "", "172.18.0.2",
			"127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n172.18.0.2\tother\n"},
		{"no newline at the end", "127.0.0.1\tlocalhost", "172.19.0.3", "",
			"127.0.0.1\tlocalhost\n172.19.0.3\tweb\n"},
		{"crlf", "127.0.0.1\tlocalhost\r\n172.18.0.2\tweb\r\n", "", "172.18.0.2",
			"127.0.0.1\tlocalhost\r\n"},
		{"nothing", boot, "", "", boot},
		{"empty", "", "172.19.0.3", "", "172.19.0.3\tweb\n"},
	}
	list := func(a string) []string {
		if a == "" {
			return nil
		}
		return []string{a}
	}
	for _, tt := range tests {
		if got := EditHosts(tt.content, "web", list(tt.add), list(tt.remove)); got != tt.want {
			t.Errorf("%s: got\n%q\nwant\n%q", tt.name, got, tt.want)
		}
	}
	// A dual-stack network's two lines, IPv4's first.
	joined := EditHosts(boot, "web", []string{"172.19.0.3", "fd00::3"}, nil)
	if joined != boot+"172.19.0.3\tweb\nfd00::3\tweb\n" {
		t.Errorf("join both: %q", joined)
	}
	if got := EditHosts(joined, "web", nil, []string{"172.19.0.3", "fd00::3"}); got != boot {
		t.Errorf("leave both: %q", got)
	}
}
