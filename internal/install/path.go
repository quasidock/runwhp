package install

import "strings"

// addPath adds dir to old, a PATH as the registry holds it, unless it is
// there already, at the end, so that nothing the user had is hidden. What
// old says is left as it is, empty entries and variables too, so that
// removePath gives it back byte for byte.
func addPath(old, dir string) (string, bool) {
	for _, e := range pathEntries(old) {
		if sameDir(old[e.from:e.to], dir) {
			return old, false
		}
	}
	entry := dir
	if strings.Contains(dir, ";") {
		entry = `"` + dir + `"`
	}
	switch {
	case old == "":
		return entry, true
	case strings.HasSuffix(old, ";"):
		return old + entry + ";", true
	}
	return old + ";" + entry, true
}

// removePath takes dir out of old again, with one separator.
func removePath(old, dir string) (string, bool) {
	changed := false
	for {
		found := false
		for _, e := range pathEntries(old) {
			if !sameDir(old[e.from:e.to], dir) {
				continue
			}
			switch {
			case e.to < len(old): // the separator after it
				old = old[:e.from] + old[e.to+1:]
			case e.from > 0:
				old = old[:e.from-1]
			default:
				old = ""
			}
			found, changed = true, true
			break
		}
		if !found {
			return old, changed
		}
	}
}

type span struct{ from, to int }

// pathEntries finds the entries of a PATH, between semicolons that are not
// within quotes.
func pathEntries(path string) []span {
	var out []span
	from, quoted := 0, false
	for i := range len(path) {
		switch path[i] {
		case '"':
			quoted = !quoted
		case ';':
			if !quoted {
				out = append(out, span{from, i})
				from = i + 1
			}
		}
	}
	return append(out, span{from, len(path)})
}

// sameDir reports whether a PATH's entry names dir.
func sameDir(entry, dir string) bool {
	clean := func(s string) string {
		s = strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(s, `"`, "")), "/", `\`)
		return strings.TrimRight(s, `\`)
	}
	return clean(entry) != "" && strings.EqualFold(clean(entry), clean(dir))
}
