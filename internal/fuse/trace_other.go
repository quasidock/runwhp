//go:build !windows

package fuse

import "time"

var traceBase = time.Now()

func traceTick() int64 { return int64(time.Since(traceBase)) }

func traceFreq() int64 { return int64(time.Second) }
