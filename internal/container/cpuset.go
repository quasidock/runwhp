package container

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ParseCPUList reads a list of CPUs or NUMA nodes as --cpuset-cpus and
// --cpuset-mems take it, "0-3,5", into the numbers it names, sorted, each
// once. Its error is Docker's.
func ParseCPUList(s string) ([]int, error) {
	if s == "" {
		return nil, nil
	}
	bad := fmt.Errorf("invalid format: %s", s)
	var list []int
	for part := range strings.SplitSeq(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(lo, 10, 16)
		if err != nil {
			return nil, bad
		}
		b := a
		if isRange {
			if b, err = strconv.ParseUint(hi, 10, 16); err != nil || b < a {
				return nil, bad
			}
		}
		for n := a; n <= b; n++ {
			list = append(list, int(n))
		}
	}
	slices.Sort(list)
	return slices.Compact(list), nil
}

// FormatCPUList is ParseCPUList's opposite: "0-3,5" of [0 1 2 3 5].
func FormatCPUList(list []int) string {
	var b strings.Builder
	for i := 0; i < len(list); {
		j := i
		for j+1 < len(list) && list[j+1] == list[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(list[i]))
		if j > i {
			fmt.Fprintf(&b, "-%d", list[j])
		}
		i = j + 1
	}
	return b.String()
}

// CheckCPUSet checks --cpuset-cpus and --cpuset-mems against a host of so
// many CPUs and NUMA nodes, in Docker's words.
func CheckCPUSet(cpus, mems string, hostCPUs, hostNodes int) error {
	for _, c := range []struct {
		value, name, avail string
		have               int
	}{{cpus, "cpus", "CPUs", hostCPUs}, {mems, "mems", "memory nodes", hostNodes}} {
		list, err := ParseCPUList(c.value)
		if err != nil {
			return fmt.Errorf("Invalid value %s for cpuset %s: %w", c.value, c.name, err)
		}
		if len(list) > 0 && list[len(list)-1] >= c.have {
			return fmt.Errorf("Requested %s are not available - requested %s, available: %s", c.avail, c.value, FormatCPUList(seq(c.have)))
		}
	}
	return nil
}

func seq(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}
	return s
}

// CPUSet is the host CPUs --cpuset-cpus gave the container, or nil for any.
func (c *Config) CPUSet() []int {
	list, _ := ParseCPUList(c.CpusetCpus)
	return list
}

// VCPUs is how many vCPUs the container's VM boots with: CPUs, but no more
// than its CPU set has CPUs.
func (c *Config) VCPUs() int {
	if n := len(c.CPUSet()); n > 0 && n < c.CPUs {
		return n
	}
	return c.CPUs
}

// ErrMemberCPUSet refuses --cpuset-cpus to a container that runs in
// another's VM.
var ErrMemberCPUSet = errors.New("--cpuset-cpus pins the vCPUs of a container's own VM, and a container made with --network container:NAME runs in NAME's: set it on NAME")
