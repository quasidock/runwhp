package gc

import (
	"strings"
	"time"
)

// Filter is a prune's until, label and label! filters, as Docker's: what is
// to go must have been made before Until, if it is set, have every label
// Labels gives and none NotLabels gives. A label is KEY, for any value, or
// KEY=VALUE.
type Filter struct {
	Until     time.Time
	Labels    []string
	NotLabels []string
}

// Empty reports whether f lets everything through.
func (f Filter) Empty() bool {
	return f.Until.IsZero() && len(f.Labels) == 0 && len(f.NotLabels) == 0
}

// Match reports whether something made at created, with labels, passes f.
// As Docker's prunes, what was made at Until passes it, and what has no time
// of making (a zero created) does not.
func (f Filter) Match(created time.Time, labels map[string]string) bool {
	if !f.Until.IsZero() && (created.IsZero() || created.After(f.Until)) {
		return false
	}
	for _, l := range f.Labels {
		if !hasLabel(labels, l) {
			return false
		}
	}
	for _, l := range f.NotLabels {
		if hasLabel(labels, l) {
			return false
		}
	}
	return true
}

// hasLabel reports whether labels has KEY, or KEY=VALUE, as l gives it.
func hasLabel(labels map[string]string, l string) bool {
	k, v, withValue := strings.Cut(l, "=")
	got, ok := labels[k]
	return ok && (!withValue || got == v)
}
