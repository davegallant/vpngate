//go:build windows

package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	detachedProcess = 0x00000008
	// stillActive is the well-known Win32 GetExitCodeProcess() value for
	// a process that hasn't exited yet. Not exported by
	// golang.org/x/sys/windows, so it's defined here directly.
	stillActive = 259
)

// IsAlive reports whether pid identifies a running process.
func IsAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == uint32(stillActive)
}

// Terminate stops pid. Windows has no SIGTERM to send a console-less
// process, so this kills it.
func Terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}

// DetachAttr returns the SysProcAttr that starts a child process detached
// from the parent's console and process group, so it survives the parent
// exiting.
func DetachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | detachedProcess,
	}
}

// defaultBaseDir is the fixed, machine-wide parent of Dir() on Windows:
// %ProgramData% (falling back to os.TempDir() in the rare case it's
// unset) rather than %TEMP%, which is per-user and — for consistency
// with the unix side of this same fix — shouldn't be relied on to agree
// between an elevated "Run as Administrator" connect -d and a normal
// status/disconnect invocation. ensurePrivateDir locks the directory
// down, since any user can create folders in %ProgramData%.
func defaultBaseDir() string {
	if v := os.Getenv("ProgramData"); v != "" {
		return v
	}
	return os.TempDir()
}

// ensurePrivateDir creates dir if needed with a protected ACL granting
// access only to SYSTEM, Administrators and the current user, and checks
// that one of them owns it: any user can create folders in %ProgramData%,
// and whoever creates dir first owns it and controls what's inside.
func ensurePrivateDir(dir string) error {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	self := tokenUser.User.Sid

	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + self.String() + ")")
	if err != nil {
		return err
	}

	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		path, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		sa := &windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
		}
		if err := windows.CreateDirectory(path, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return err
		}
	} else if err != nil {
		return err
	}

	current, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := current.Owner()
	if err != nil {
		return err
	}
	if !owner.Equals(self) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !owner.IsWellKnown(windows.WinLocalSystemSid) {
		return fmt.Errorf("refusing to use %s: it is owned by another account (%s); delete it and retry", dir, owner)
	}

	// Re-apply the ACL in case dir predates it (older versions inherited
	// %ProgramData%'s, which lets any user add files).
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}
