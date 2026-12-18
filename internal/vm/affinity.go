package vm

import "fmt"

// Host CPUs are numbered as Linux numbers a machine's, from 0, across the
// host's processor groups in order: group 0's, then group 1's, and so on.
// --cpuset-cpus names them so.

// groupAffinity is Windows' GROUP_AFFINITY: CPUs of one processor group.
type groupAffinity struct {
	Mask     uintptr
	Group    uint16
	Reserved [3]uint16
}

// affinities are the affinities of the threads of a guest's vcpus vCPUs
// that run on the host CPUs set, of a host whose processor groups have
// sizes CPUs each: every vCPU may run on any CPU of the set in its group,
// as a cgroup's cpuset lets a process run on any of its CPUs. A thread has
// CPUs of one group alone: vCPU i takes the group of set[i%len(set)], so a
// set across groups spreads the vCPUs over them.
func affinities(set []int, sizes []int, vcpus int) ([]groupAffinity, error) {
	if len(set) == 0 {
		return nil, nil
	}
	var masks []uintptr
	var groupOf []uint16
	for _, cpu := range set {
		g, first := 0, 0
		for g < len(sizes) && cpu >= first+sizes[g] {
			first += sizes[g]
			g++
		}
		if cpu < 0 || g == len(sizes) || cpu-first >= maskBits {
			return nil, fmt.Errorf("the host has no CPU %d", cpu)
		}
		for len(masks) <= g {
			masks = append(masks, 0)
		}
		masks[g] |= 1 << (cpu - first)
		groupOf = append(groupOf, uint16(g))
	}
	affs := make([]groupAffinity, vcpus)
	for i := range affs {
		g := groupOf[i%len(groupOf)]
		affs[i] = groupAffinity{Mask: masks[g], Group: g}
	}
	return affs, nil
}

// maskBits is how many CPUs a group's mask has room for.
const maskBits = 32 << (^uintptr(0) >> 63)
