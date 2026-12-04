// Package clock provides a single monotonic time base for the whole process.
//
// All events (BGP, probe TX/RX, state changes) are stamped with Now(), which
// returns nanoseconds elapsed on the monotonic clock (CLOCK_MONOTONIC, read by
// the Go runtime through the vDSO) since process start. Because every event is
// measured against the same base, differences between stamps are exact
// monotonic durations, which is what the design (N-06) requires.
package clock

import "time"

var base = time.Now()

// Now returns monotonic nanoseconds since process start.
func Now() int64 { return int64(time.Since(base)) }

// Wall converts a monotonic stamp back to wall-clock time (for display only).
func Wall(ns int64) time.Time { return base.Add(time.Duration(ns)) }
