//go:build unix

package doctext

import (
	"syscall"
	"time"
)

// setLimits sets the worker's OS resource limits, best effort: CPU seconds
// (Go ignores the SIGXCPU of the soft limit; Linux kills the process at the
// hard limit, which Extract reports as a timeout), no file writes, and on
// Linux the address space (limits_linux.go).
func setLimits(timeout time.Duration) {
	cpu := uint64(timeout/time.Second) + 2
	_ = syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: cpu, Max: cpu + 1})
	_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: 0})
	setMemoryLimit()
}

// workerFiles caps the worker's file descriptors once it has read its
// input: stdin, stdout and stderr are open, nothing new can be.
const workerFiles = 3

// limitFiles lowers RLIMIT_NOFILE (soft and hard) to workerFiles. The Go
// runtime opens its poller (kqueue, epoll) with the first timer, so a timer
// is started first; descriptors already open stay usable.
func limitFiles() {
	time.AfterFunc(time.Hour, func() {}).Stop()
	_ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: workerFiles, Max: workerFiles})
}
