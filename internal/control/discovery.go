package control

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"syscall"
)

// RuntimeAbsent marks an optional discovery source that isn't installed or running.
type RuntimeAbsent struct{ Err error }

func (e RuntimeAbsent) Error() string { return e.Err.Error() }
func (e RuntimeAbsent) Unwrap() error { return e.Err }

// DiscoveryError filters one probe at a time, before joining independent failures.
// Only the initial dial can establish absence. A missing credential or a failed
// exchange with a responding server must still be reported.
func DiscoveryError(err error, explicit bool) error {
	if explicit || err == nil {
		return err
	}
	if _, absent := err.(RuntimeAbsent); absent || errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" && op.Net == "unix" &&
		(errors.Is(op, os.ErrNotExist) || errors.Is(op, syscall.ECONNREFUSED)) {
		return nil
	}
	return err
}
