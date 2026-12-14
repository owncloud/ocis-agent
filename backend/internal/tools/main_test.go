package tools

import (
	"os"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/doctext"
)

// TestMain lets the test binary act as the document worker, like the
// sidecar binary does.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == doctext.WorkerCommand {
		os.Exit(doctext.WorkerMain(os.Stdin, os.Stdout))
	}
	doctext.SetWorker(os.Args[0], doctext.WorkerCommand)
	os.Exit(m.Run())
}
