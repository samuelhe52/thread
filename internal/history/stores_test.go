package history

import (
	"os"
	"testing"
)

// Load can consult other stores to resolve mentions even for a single fixture.
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "thread-history-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(root)
	for _, key := range []string{"HOME", "XDG_CACHE_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "THREAD_OMP_DIR", "OMP_DAEMON_DIR"} {
		if err := os.Setenv(key, root); err != nil {
			panic(err)
		}
	}
	m.Run()
}
