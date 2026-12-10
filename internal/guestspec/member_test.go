package guestspec

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMemberPorts(t *testing.T) {
	own := []uint32{ExecPort, ArchivePort, RootPort, PipePort, BuildKitPort, VolumePort, WatchPort, BreakPort, StreamPort}
	seen := map[uint32]string{}
	for k := 0; k <= MaxMembers; k++ {
		for _, p := range own {
			port := MemberPort(k, p)
			if k == 0 && port != p {
				t.Fatalf("the guest's own container's port %d is %d", p, port)
			}
			if prev, ok := seen[port]; ok {
				t.Fatalf("member %d's port %d is %s's too", k, p, prev)
			}
			seen[port] = "another's"
			if gk, gp := PortMember(port); gk != k || gp != p {
				t.Fatalf("PortMember(MemberPort(%d, %d)) = %d, %d", k, p, gk, gp)
			}
		}
	}
}

func TestMemberSerials(t *testing.T) {
	names := []string{LayersSerial, ScratchSerial, LayerSerial(254), VolumeSerial(999)}
	tags := []string{FSTag, FSTagDelegated, VolumeFSTag(999)}
	seen := map[string]bool{}
	for k := 0; k <= MaxMembers; k++ {
		for _, s := range names {
			m := MemberSerial(k, s)
			if len(m) > 20 {
				t.Errorf("member %d's serial %q is longer than virtio-blk's 20 bytes", k, m)
			}
			if seen[m] {
				t.Errorf("serial %q twice", m)
			}
			seen[m] = true
		}
		for _, tag := range tags {
			m := MemberFSTag(k, tag)
			if len(m) > 36 {
				t.Errorf("member %d's tag %q is longer than virtio-fs's 36 bytes", k, m)
			}
			if seen[m] {
				t.Errorf("tag %q twice", m)
			}
			seen[m] = true
		}
	}
	if MemberSerial(0, ScratchSerial) != ScratchSerial || MemberSerial(3, ScratchSerial) != "m3-scratch" {
		t.Errorf("serials: %q %q", MemberSerial(0, ScratchSerial), MemberSerial(3, ScratchSerial))
	}
}

func TestMemberJSON(t *testing.T) {
	c := Control{Member: &Member{Seq: 7, Index: 2, Spec: &Spec{Args: []string{"true"}, Member: 2}, PCI: []string{"0000:00:03.0"}}}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var back Control
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, back) {
		t.Errorf("%s came back as %+v", data, back)
	}
	// Init's older messages read as before.
	var e Event
	if err := json.Unmarshal([]byte(`{"started":true,"pid":9}`), &e); err != nil || e.Member != nil || e.Pid != 9 {
		t.Errorf("%+v %v", e, err)
	}
}
