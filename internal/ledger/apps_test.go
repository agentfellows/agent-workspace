package ledger

import (
	"path/filepath"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/apps/appstest"
)

func TestSQLiteKeepsApplications(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appstest.Run(t, s)
}
