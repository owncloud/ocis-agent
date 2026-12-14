//go:build unix

package doctext

import "syscall"

// rlimitAS is RLIMIT_AS where the syscall package has it.
const rlimitAS = syscall.RLIMIT_AS
