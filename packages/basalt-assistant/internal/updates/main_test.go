package updates

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
)

// TestMain keeps the tests off the machine's journal: an audit log sends
// every record to journald by default, and the computer running the tests
// (a desktop's basalt-notify reads those records) must not get them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "basalt-test-journal-")
	if err != nil {
		panic(err)
	}
	audit.JournalSocket = filepath.Join(dir, "no-journal.sock")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
