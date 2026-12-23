package guestproc

import (
	"fmt"
	"strings"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// HostsFile is the container's /etc/hosts: on a user-defined network,
// Docker's, which names the container at its addresses; otherwise runwhp's
// own, which names it at 127.0.0.1.
func HostsFile(spec *guestspec.Spec) string {
	var b strings.Builder
	names := spec.Hostname
	if spec.Domainname != "" && spec.Hostname != "" {
		names = spec.Hostname + "." + spec.Domainname + " " + spec.Hostname
	}
	addrs := spec.HostnameAddrs
	switch {
	case len(addrs) == 0 && spec.Domainname != "":
		// The FQDN first on a line of its own, for the resolver to take
		// it as the hostname's canonical name, as on Docker's.
		b.WriteString("127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n")
		addrs = []string{"127.0.0.1"}
	case len(addrs) == 0:
		b.WriteString("127.0.0.1\tlocalhost " + names + "\n::1\tlocalhost ip6-localhost ip6-loopback\n")
	default:
		b.WriteString("127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n" +
			"fe00::\tip6-localnet\nff00::\tip6-mcastprefix\nff02::1\tip6-allnodes\nff02::2\tip6-allrouters\n")
	}
	for _, h := range spec.Hosts {
		b.WriteString(h + "\n")
	}
	if spec.Hostname != "" {
		for _, a := range addrs {
			b.WriteString(a + "\t" + names + "\n")
		}
	}
	return b.String()
}

// ResolvFile is the container's /etc/resolv.conf, naming the embedded DNS
// server rather than r's if embedded.
func ResolvFile(r *guestspec.Resolv, embedded bool) string {
	var b strings.Builder
	servers := r.Nameservers
	if embedded {
		servers = []string{guestspec.EmbeddedDNS}
	}
	for _, server := range servers {
		fmt.Fprintf(&b, "nameserver %s\n", server)
	}
	if len(r.Search) > 0 {
		fmt.Fprintf(&b, "search %s\n", strings.Join(r.Search, " "))
	}
	if len(r.Options) > 0 {
		fmt.Fprintf(&b, "options %s\n", strings.Join(r.Options, " "))
	}
	return b.String()
}
