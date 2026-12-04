//go:build !windows

package boottrace

import "time"

var t0 time.Time

func processAge() time.Duration {
	t0 = time.Now()
	return 0
}

func since() time.Duration { return time.Since(t0) }
