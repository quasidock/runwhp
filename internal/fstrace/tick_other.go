//go:build !windows

package fstrace

import "time"

var base = time.Now()

func tick() int64 { return int64(time.Since(base)) + 1 }
