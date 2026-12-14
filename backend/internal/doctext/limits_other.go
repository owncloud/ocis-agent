//go:build !unix

package doctext

import "time"

// setLimits: no OS limits on this platform; the parent's kill at the
// deadline and the worker's Go heap limit still apply.
func setLimits(time.Duration) {}

// limitFiles: no file limit on this platform.
func limitFiles() {}

// Protect is Linux only.
func Protect() {}
