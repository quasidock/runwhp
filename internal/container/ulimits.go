package container

import (
	"fmt"
	"slices"
	"strings"

	"github.com/docker/go-units"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// Ulimit is one of --ulimit's, -1 being no limit.
type Ulimit struct {
	Name string `json:"name"`
	Soft int64  `json:"soft"`
	Hard int64  `json:"hard"`
}

// ParseUlimits reads --ulimit's NAME=SOFT[:HARD], a name's last one
// counting, and returns them by name.
func ParseUlimits(list []string) ([]Ulimit, error) {
	var out []Ulimit
	for _, s := range list {
		u, err := units.ParseUlimit(s)
		if err != nil {
			return nil, fmt.Errorf("invalid --ulimit %q: %w", s, err)
		}
		out = slices.DeleteFunc(out, func(o Ulimit) bool { return o.Name == u.Name })
		out = append(out, Ulimit{Name: u.Name, Soft: u.Soft, Hard: u.Hard})
	}
	slices.SortFunc(out, func(a, b Ulimit) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Rlimits are list, as ParseUlimits returns them, as init takes them.
func Rlimits(list []Ulimit) []guestspec.Rlimit {
	var out []guestspec.Rlimit
	for _, u := range list {
		if l, err := (&units.Ulimit{Name: u.Name, Soft: u.Soft, Hard: u.Hard}).GetRlimit(); err == nil {
			out = append(out, guestspec.Rlimit{Type: l.Type, Soft: l.Soft, Hard: l.Hard})
		}
	}
	return out
}
