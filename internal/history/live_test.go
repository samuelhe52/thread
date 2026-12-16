package history

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/samuelhe52/thread/internal/control"
)

func TestAbsentMeshKeepsWorkerResultsAndOwnershipChecks(t *testing.T) {
	dir, err := os.MkdirTemp("", "mesh-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("OMP_DAEMON_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	workerErr := errors.New("invalid worker response")
	rt := Runtimes{OMP: func(context.Context) ([]control.Target, error) {
		return []control.Target{{ID: "worker"}}, workerErr
	}}
	check := func() {
		t.Helper()
		s := rt.live(t.Context(), "omp", "")
		if s.rows["worker"].ID != "worker" || !errors.Is(s.diagnostic(false), workerErr) {
			t.Fatalf("lost worker or diagnostic: %+v", s)
		}
		if err := s.diagnostic(false); err.Error() != workerErr.Error() {
			t.Fatalf("unexpected mesh warning: %v", err)
		}
	}
	check()
	if err := CheckOMPPeers(t.Context(), "worker", 0); err != nil {
		t.Fatal(err)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "daemon.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	check()
	if err := CheckOMPPeers(t.Context(), "worker", 0); err == nil {
		t.Fatal("refused mesh was treated as proof of exclusive ownership")
	}
}
