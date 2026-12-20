//go:build windows

package network

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/storefile"
	"github.com/quasidock/runwhp/internal/volume"
)

// Store is the networks in a runwhp store.
type Store struct {
	root string
	// HostPrefixes are the subnets the host's interfaces are on, which
	// no network may overlap; nil means the host's own. Tests replace it.
	HostPrefixes func() []netip.Prefix
}

func Open(root string) *Store { return &Store{root: root} }

func (s *Store) dir() string             { return filepath.Join(s.root, "networks") }
func (s *Store) netDir(id string) string { return filepath.Join(s.dir(), id) }
func (s *Store) nameFile(name string) string {
	return filepath.Join(s.dir(), "names", strings.ToLower(name))
}
func (s *Store) endpointsDir(id string) string { return filepath.Join(s.netDir(id), "endpoints") }

// CheckName checks a network name as a volume's, but for one letter or
// digit alone, which Docker takes for a network.
func CheckName(name string) error {
	if len(name) == 1 && volume.CheckName(name+name) == nil {
		return nil
	}
	if err := volume.CheckName(name); err != nil {
		return invalid{fmt.Errorf("invalid network name %q: use letters, digits, _ . or -, starting with a letter or digit", name)}
	}
	return nil
}

// lock takes the networks' lock, which every change to the networks or
// their endpoints is made under. Windows lets go of it when the process
// ends, however it ends.
func (s *Store) lock() (func(), error) {
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir(), "lock")
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped)); err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "lock", Path: path, Err: err}
	}
	return func() {
		windows.UnlockFileEx(h, 0, 1, 0, new(windows.Overlapped))
		windows.CloseHandle(h)
	}, nil
}

// Create makes a network called name, with the first free subnet.
func (s *Store) Create(name string) (*Network, error) {
	return s.CreateWith(name, CreateOptions{})
}

// CreateWith makes a network called name as o asks: on its subnet, which
// may overlap the host's, as Docker's may, but no other network's, or on
// the first free one.
func (s *Store) CreateWith(name string, o CreateOptions) (*Network, error) {
	if err := predefinedError(name); err != nil {
		return nil, err
	}
	if err := CheckName(name); err != nil {
		return nil, err
	}
	o.normalize()
	if err := o.check(); err != nil {
		return nil, invalid{err}
	}
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()

	if n, err := s.byName(name); err == nil {
		return nil, fmt.Errorf("network with name %s %w", n.Name, ErrExists)
	}
	nets, err := s.records()
	if err != nil {
		return nil, err
	}
	taken := []netip.Prefix{netstack.Subnet}
	for _, n := range nets {
		if n.Subnet.IsValid() {
			taken = append(taken, n.Subnet)
		}
		if n.Subnet6.IsValid() {
			taken = append(taken, n.Subnet6)
		}
	}
	hosts := s.HostPrefixes
	if hosts == nil {
		hosts = hostPrefixes
	}
	var hostTaken []netip.Prefix
	pick := func(given netip.Prefix, choose func([]netip.Prefix) (netip.Prefix, error)) (netip.Prefix, error) {
		if given.IsValid() {
			for _, t := range taken {
				if given.Overlaps(t) {
					return netip.Prefix{}, invalid{errors.New("invalid pool request: Pool overlaps with other one on this address space")}
				}
			}
			return given, nil
		}
		if hostTaken == nil {
			hostTaken = append(slices.Clone(taken), hosts()...)
		}
		return choose(hostTaken)
	}
	n := &Network{
		ID: container.NewID(), Name: name, Created: time.Now(), Driver: "bridge", Aux: o.Aux, Internal: o.Internal,
		Options: o.Options, IPAMOptions: o.IPAMOptions, Labels: o.Labels, IPv6: o.IPv6, NoIPv4: o.NoIPv4,
	}
	if !o.NoIPv4 {
		if n.Subnet, err = pick(o.Subnet, pickSubnet); err != nil {
			return nil, err
		}
		n.Gateway, n.IPRange = o.Gateway, o.IPRange
		if !n.Gateway.IsValid() {
			n.Gateway = n.firstFree()
		}
	}
	if o.IPv6 {
		choose := func(taken []netip.Prefix) (netip.Prefix, error) {
			global, err := s.ulaGlobal()
			if err != nil {
				return netip.Prefix{}, err
			}
			return pickSubnet6(global, taken)
		}
		if n.Subnet6, err = pick(o.Subnet6, choose); err != nil {
			return nil, err
		}
		n.Gateway6, n.IPRange6 = o.Gateway6, o.IPRange6
		if !n.Gateway6.IsValid() {
			n.Gateway6 = firstFree(n.Subnet6, n.IPRange6)
		}
		// Configurations given come first, as Docker lists them: the IPv6
		// one, given alone or first, before an IPv4 one chosen.
		n.IPv6First = o.NoIPv4 || o.IPv6First || (o.Subnet6.IsValid() && !o.Subnet.IsValid())
	}

	// Made aside and moved into place whole, then named.
	tmp, err := os.MkdirTemp(s.dir(), "tmp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	data, _ := json.MarshalIndent(n, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, "network.json"), data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Mkdir(filepath.Join(tmp, "endpoints"), 0o755); err != nil {
		return nil, err
	}
	if err := storefile.RenameNew(tmp, s.netDir(n.ID)); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.nameFile(name)), 0o755); err != nil {
		return nil, err
	}
	err = storefile.Create(s.nameFile(name), []byte(n.ID))
	if errors.Is(err, fs.ErrExist) {
		// Left by a network that is gone: the lock is held, so no one
		// else is naming one.
		os.Remove(s.nameFile(name))
		err = storefile.Create(s.nameFile(name), []byte(n.ID))
	}
	if err != nil {
		os.RemoveAll(s.netDir(n.ID))
		return nil, err
	}
	return n, nil
}

// hostPrefixes are the subnets of the host's interfaces, of either family,
// less loopback and link-local ones.
func hostPrefixes() []netip.Prefix {
	var ps []netip.Prefix
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
				continue
			}
			bits, _ := ipn.Mask.Size()
			ps = append(ps, netip.PrefixFrom(ip, bits).Masked())
		}
	}
	return ps
}

// ulaGlobal is the global ID of the store's unique local IPv6 prefix, from
// which networks made with IPv6 and no subnet get theirs, as Docker's come
// from a /48 its engine's ID names: made at random once, and kept in
// networks\ula. The networks' lock is held.
func (s *Store) ulaGlobal() ([5]byte, error) {
	var g [5]byte
	path := filepath.Join(s.dir(), "ula")
	if data, err := storefile.Read(path); err == nil {
		if b, err := hex.DecodeString(strings.TrimSpace(string(data))); err == nil && len(b) == len(g) {
			copy(g[:], b)
			return g, nil
		}
	}
	if _, err := rand.Read(g[:]); err != nil {
		return g, err
	}
	os.Remove(path)
	if err := storefile.Create(path, []byte(hex.EncodeToString(g[:]))); err != nil {
		return g, err
	}
	return g, nil
}

// Get is the network with the full ID id.
func (s *Store) Get(id string) (*Network, error) {
	for _, b := range builtins {
		if n := Builtin(b); n.ID == id {
			return n, nil
		}
	}
	if len(id) != 64 || strings.ContainsAny(id, `\/.:`) {
		return nil, NotFound(id)
	}
	data, err := storefile.Read(filepath.Join(s.netDir(id), "network.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, NotFound(id)
	}
	if err != nil {
		return nil, err
	}
	n := &Network{}
	if err := json.Unmarshal(data, n); err != nil {
		return nil, fmt.Errorf("network %.12s: bad network.json: %w", id, err)
	}
	return n, nil
}

func (s *Store) byName(name string) (*Network, error) {
	if CheckName(name) != nil {
		return nil, NotFound(name)
	}
	id, err := storefile.Read(s.nameFile(name))
	if err != nil {
		return nil, NotFound(name)
	}
	n, err := s.Get(string(id))
	if err != nil || !strings.EqualFold(n.Name, name) {
		return nil, NotFound(name)
	}
	return n, nil
}

// Resolve finds the network ref names: a built-in one by name, else one by
// its full ID, its name, or a unique prefix of its ID.
func (s *Store) Resolve(ref string) (*Network, error) {
	if n := Builtin(ref); n != nil {
		return n, nil
	}
	if n, err := s.Get(ref); err == nil {
		return n, nil
	}
	if n, err := s.byName(ref); err == nil {
		return n, nil
	}
	prefix := strings.ToLower(ref)
	if prefix == "" || strings.Trim(prefix, "0123456789abcdef") != "" {
		return nil, NotFound(ref)
	}
	nets, err := s.List()
	if err != nil {
		return nil, err
	}
	var found []*Network
	for _, n := range nets {
		if strings.HasPrefix(n.ID, prefix) {
			found = append(found, n)
		}
	}
	switch len(found) {
	case 0:
		return nil, NotFound(ref)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("network %s is ambiguous (%d matches found based on ID prefix)", ref, len(found))
}

// records are the user's networks, unsorted.
func (s *Store) records() ([]*Network, error) {
	entries, err := os.ReadDir(s.dir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var nets []*Network
	for _, e := range entries {
		if !e.IsDir() || len(e.Name()) != 64 {
			continue
		}
		if n, err := s.Get(e.Name()); err == nil {
			nets = append(nets, n)
		}
	}
	return nets, nil
}

// List is every network, the built-in ones included, by name.
func (s *Store) List() ([]*Network, error) {
	nets, err := s.records()
	if err != nil {
		return nil, err
	}
	for _, b := range builtins {
		nets = append(nets, Builtin(b))
	}
	SortByName(nets)
	return nets, nil
}

// Remove removes a network no container is running on. A container that
// is not running keeps its network's name in its configuration, and fails
// to start without it, as with Docker.
func (s *Store) Remove(ref string) (*Network, error) {
	n, err := s.Resolve(ref)
	if err != nil {
		return nil, err
	}
	if n.IsBuiltin() {
		return nil, predefinedError(n.Name)
	}
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	return n, s.removeLocked(n)
}

// RemoveIfUnused removes a network if no container is running on it, and
// reports whether it did, for prunes, which check again under the lock.
func (s *Store) RemoveIfUnused(n *Network) (bool, error) {
	release, err := s.lock()
	if err != nil {
		return false, err
	}
	defer release()
	err = s.removeLocked(n)
	if errors.Is(err, ErrActive) || errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) removeLocked(n *Network) error {
	if _, err := s.Get(n.ID); err != nil {
		return err
	}
	live, err := s.Endpoints(n.ID)
	if err != nil {
		return err
	}
	if len(live) > 0 {
		cs := container.Open(s.root)
		var desc []string
		for _, e := range live {
			desc = append(desc, fmt.Sprintf("name:%q id:%q", cs.Name(e.Container), e.ID[:12]))
		}
		return fmt.Errorf("error while removing network: network %s %w (%s)", n.Name, ErrActive, strings.Join(desc, ", "))
	}
	var b [6]byte
	rand.Read(b[:])
	aside := filepath.Join(s.dir(), "removed-"+hex.EncodeToString(b[:]))
	// No container uses it, but one exiting may hold a lease file of it a
	// moment longer, or an antivirus scanner a file.
	if err := storefile.RenameNew(s.netDir(n.ID), aside); err != nil {
		return err
	}
	if id, err := storefile.Read(s.nameFile(n.Name)); err == nil && string(id) == n.ID {
		os.Remove(s.nameFile(n.Name))
	}
	return os.RemoveAll(aside)
}

// Subnets are the subnets of every user-defined network, which a guest's
// stack must not carry to the host.
func (s *Store) Subnets() []netip.Prefix {
	nets, _ := s.records()
	var ps []netip.Prefix
	for _, n := range nets {
		if n.Subnet.IsValid() {
			ps = append(ps, n.Subnet)
		}
		if n.Subnet6.IsValid() {
			ps = append(ps, n.Subnet6)
		}
	}
	return ps
}
