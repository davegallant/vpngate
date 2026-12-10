//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"syscall"
)

// IsAlive reports whether pid identifies a running process.
func IsAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return process.Signal(syscall.Signal(0)) == nil
}

// Terminate asks pid to exit (SIGTERM).
func Terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Signal(syscall.SIGTERM)
}

// DetachAttr returns the SysProcAttr that starts a child process in its
// own session, detached from the parent's controlling terminal and
// process group, so it survives the parent exiting.
func DetachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// defaultBaseDir is the fixed, machine-wide parent of Dir() on unix. It
// deliberately does not use os.TempDir()/$TMPDIR: on macOS, $TMPDIR is a
// per-user path assigned by launchd, and sudo does not preserve it by
// default, so a root supervisor (sudo connect -d) and a status/disconnect
// invocation run under a different sudo session would otherwise resolve
// to two different directories for the same daemon. It's also not /tmp:
// /tmp is world-writable, so an unprivileged user could pre-create
// Dir()'s path before the root supervisor does (a symlink/TOCTOU risk),
// and — since connect/status/disconnect all require root (openvpn needs
// it regardless; see README) — there's no reason to make daemon state
// readable outside of root in the first place. /var/run is root-owned
// and not world-writable on every mainstream unix.
func defaultBaseDir() string {
	return "/var/run"
}

// ensurePrivateDir creates dir (mode 0700) if needed and checks that it is
// a real directory owned by the current user with no group or other
// access.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing to use %s: it must be a directory owned by the current user with no group or other access", dir)
	}
	return nil
}
