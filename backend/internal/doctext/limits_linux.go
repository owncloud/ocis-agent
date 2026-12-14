//go:build linux

package doctext

import (
	"bytes"
	"os"
	"strconv"
	"syscall"
)

// setMemoryLimit caps the address space at what is mapped now plus
// addressHeadroom and makes the worker the kernel's first choice when the
// container runs out of memory, never the sidecar.
func setMemoryLimit() {
	if vm, ok := virtualMemory(); ok {
		limit := vm + addressHeadroom
		_ = syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: limit, Max: limit})
		mappedAtLimit = vm
	}
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	oom, _ := os.ReadFile("/proc/self/oom_score_adj")
	oomAtLimit = string(bytes.TrimSpace(oom))
}

// What setMemoryLimit found and set, for the worker tests (the worker can
// open no file later).
var (
	mappedAtLimit uint64
	oomAtLimit    string
)

// virtualMemory returns the process's mapped address space (VmSize).
func virtualMemory() (uint64, bool) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		v, ok := bytes.CutPrefix(line, []byte("VmSize:"))
		if !ok {
			continue
		}
		kb, err := strconv.ParseUint(string(bytes.TrimSuffix(bytes.TrimSpace(v), []byte(" kB"))), 10, 64)
		if err != nil || kb == 0 {
			return 0, false
		}
		return kb << 10, true
	}
	return 0, false
}

// Protect makes the sidecar process not dumpable: a worker (the same uid)
// can no longer ptrace it, and its root-owned /proc entries such as environ,
// mem, io and auxv become unreadable to it (world-readable ones such as
// status or cmdline stay readable). It also disables core dumps and
// same-uid debugging (dlv attach, strace -p) without CAP_SYS_PTRACE. The
// process still reads its own entries. The worker is dumpable again after
// exec, which is harmless.
func Protect() {
	_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0)
}
