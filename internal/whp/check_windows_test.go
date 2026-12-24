//go:build windows

package whp

import "testing"

func TestCheck(t *testing.T) {
	for r, want := range map[uintptr]string{
		0:          "",
		1:          "", // S_FALSE
		0xC0370008: "WHvX: HRESULT 0xC0370008",
		0x800705AA: "WHvX: HRESULT 0x800705AA: the host has too little memory free",
	} {
		got := ""
		if err := check("WHvX", r); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%#x: %q, want %q", r, got, want)
		}
	}
}
