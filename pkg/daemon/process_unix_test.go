//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsAliveCurrentProcess(t *testing.T) {
	assert.True(t, IsAlive(os.Getpid()))
}

func TestIsAliveExitedProcess(t *testing.T) {
	cmd := exec.Command("true")
	assert.NoError(t, cmd.Run())
	assert.False(t, IsAlive(cmd.Process.Pid))
}

func TestDetachAttrNotNil(t *testing.T) {
	assert.NotNil(t, DetachAttr())
}

// TestDirIsFixedNotPerUserTemp locks in the fix for a real bug: Dir()
// must NOT depend on os.TempDir()/$TMPDIR, because on macOS $TMPDIR is a
// per-user path assigned by launchd that sudo does not preserve — a root
// `connect -d` and a non-root `status`/`disconnect` would otherwise
// resolve to two different directories for the same daemon. Unsetting
// TMPDIR here simulates that divergence; Dir() must be unaffected. It
// also must not be under /tmp: /tmp is world-writable, which lets an
// unprivileged user pre-create Dir()'s path before the root supervisor
// does (see process_unix.go's defaultBaseDir doc comment).
func TestDirIsFixedNotPerUserTemp(t *testing.T) {
	t.Setenv("TMPDIR", "/some/other/per-user/temp/dir")
	assert.True(t, strings.HasPrefix(Dir(), "/var/run/vpngate"), "Dir() = %q, want prefix /var/run/vpngate", Dir())
}

// TestEnsureDirRejectsSharedDir refuses a directory others can access.
func TestEnsureDirRejectsSharedDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv(DirEnvVar, base)
	assert.NoError(t, EnsureDir())

	assert.NoError(t, os.Chmod(Dir(), 0o777))
	assert.ErrorContains(t, EnsureDir(), "refusing")

	// A symlink to a private directory isn't accepted either.
	assert.NoError(t, os.Remove(Dir()))
	target := filepath.Join(base, "elsewhere")
	assert.NoError(t, os.Mkdir(target, 0o700))
	assert.NoError(t, os.Symlink(target, Dir()))
	assert.ErrorContains(t, EnsureDir(), "refusing")
}

// TestTerminate stops a process with SIGTERM.
func TestTerminate(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	assert.NoError(t, cmd.Start())
	assert.NoError(t, Terminate(cmd.Process.Pid))
	assert.Error(t, cmd.Wait())
}
