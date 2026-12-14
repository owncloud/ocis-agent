//go:build unix && !linux

package doctext

// setMemoryLimit is a no-op where RLIMIT_AS is not enforced (macOS, the
// BSDs); the worker's Go heap limit still applies.
func setMemoryLimit() {}

// virtualMemory is only read on Linux.
func virtualMemory() (uint64, bool) { return 0, false }

// Protect is Linux only (PR_SET_DUMPABLE); elsewhere the worker's isolation
// is about resources only.
func Protect() {}

var (
	mappedAtLimit uint64
	oomAtLimit    string
)
