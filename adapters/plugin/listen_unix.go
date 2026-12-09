//go:build unix

package adapterplugin

import (
	"net"
	"os"
	"syscall"
)

// ListenUnix listens on a Unix socket only its owner may use, replacing a stale socket file.
//
//nolint:gosec // G703: the path is the operator's or PayMesh's own, never a request's
func ListenUnix(path string) (net.Listener, error) {
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(path)
	}
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	return ln, os.Chmod(path, 0o600)
}
