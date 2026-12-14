package doctext

import (
	"os"
	"testing"
)

// TestMain lets the test binary act as the worker: Extract starts it again
// with WorkerCommand, like the sidecar binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == WorkerCommand {
		os.Exit(WorkerMain(os.Stdin, os.Stdout))
	}
	Protect()
	UseOwnBinary()
	os.Exit(m.Run())
}
