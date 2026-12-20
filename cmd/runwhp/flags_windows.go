//go:build windows

package main

import (
	"flag"
	"strings"
)

// parseFlags parses args as fs.Parse does, but first expands combined
// short flags as Docker's CLI takes them: -aq is -a -q and -dit is -d -i
// -t, and a last letter that takes a value takes the rest of the group or
// the next argument: -n3, -qf name=x. A group that is a flag's own name,
// as run's -it, stays as it is, and so does one with a letter fs does not
// know, for Parse to refuse.
func parseFlags(fs *flag.FlagSet, args []string) error {
	return fs.Parse(shortGroups(fs, args))
}

// shortGroups is args with their combined short flags expanded, up to the
// first argument that is not a flag, as Parse stops there.
func shortGroups(fs *flag.FlagSet, args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || len(a) < 2 || a[0] != '-' {
			return append(out, args[i:]...)
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		f := fs.Lookup(name)
		if f != nil || hasValue || strings.HasPrefix(a, "--") || len(name) < 2 {
			out = append(out, a)
			if f != nil && !hasValue && !isBoolFlag(f) && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
			continue
		}
		group, takesNext, ok := expandGroup(fs, name)
		if !ok {
			out = append(out, a)
			continue
		}
		out = append(out, group...)
		if takesNext && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

// expandGroup expands letters, a group of short flags without its dash:
// each a flag of its own, until one that takes a value, which takes the
// rest of the group, or the next argument if it is last.
func expandGroup(fs *flag.FlagSet, letters string) (group []string, takesNext, ok bool) {
	for j, r := range letters {
		f := fs.Lookup(string(r))
		if f == nil {
			return nil, false, false
		}
		group = append(group, "-"+string(r))
		if !isBoolFlag(f) {
			if rest := letters[j+len(string(r)):]; rest != "" {
				return append(group, rest), false, true
			}
			return group, true, true
		}
	}
	return group, false, true
}

// isBoolFlag reports whether f takes no value, as flag's boolean flags.
func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
