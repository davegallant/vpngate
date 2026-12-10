package cmd

import (
	"io"
	"net"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/davegallant/vpngate/pkg/daemon"
)

// captureStdout redirects os.Stdout for the duration of fn and returns
// what was written to it.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	r, w, err := os.Pipe()
	assert.NoError(t, err)
	original := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = original }()

	fn()

	assert.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	assert.NoError(t, err)
	return string(out)
}

func TestStatusNotConnected(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())

	out := captureStdout(t, func() {
		assert.NoError(t, statusCmd.RunE(statusCmd, nil))
	})
	assert.Contains(t, out, "Not connected.")
}

func TestStatusStalePID(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())

	assert.NoError(t, daemon.Save(daemon.State{PID: 999999, HostName: "public-vpn-1"}))

	out := captureStdout(t, func() {
		assert.NoError(t, statusCmd.RunE(statusCmd, nil))
	})
	assert.Contains(t, out, "Not connected.")

	_, err := daemon.Load()
	assert.True(t, os.IsNotExist(err))
}

// TestStatusPermissionDenied simulates the real-world non-root case: a
// root `connect -d` writes root-owned, 0600 state, and a non-root
// `status` invocation gets EACCES from ReadFile, not ErrNotExist. Skips
// under root, where chmod 0o000 doesn't actually deny access.
func TestStatusPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("chmod 0o000 doesn't deny access to root, or on windows")
	}

	t.Setenv(daemon.DirEnvVar, t.TempDir())

	assert.NoError(t, daemon.Save(daemon.State{PID: os.Getpid(), HostName: "public-vpn-1"}))
	assert.NoError(t, os.Chmod(daemon.StatePath(), 0o000))

	out := captureStdout(t, func() {
		assert.NoError(t, statusCmd.RunE(statusCmd, nil))
	})
	assert.Contains(t, out, "insufficient permissions")
}

func TestStatusConnected(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	snap := daemon.Snapshot{State: "CONNECTED", HostName: "public-vpn-1", IPAddr: "1.2.3.4", CountryLong: "Japan", StartedAt: time.Now().Add(-time.Minute), PID: os.Getpid()}
	server := daemon.NewControlServer(ln, "tok", func() (daemon.Snapshot, error) { return snap, nil }, nil)
	go server.Serve()

	assert.NoError(t, daemon.Save(daemon.State{
		PID:         os.Getpid(),
		ControlAddr: ln.Addr().String(),
		Token:       "tok",
		HostName:    "public-vpn-1",
		IPAddr:      "1.2.3.4",
		CountryLong: "Japan",
	}))

	out := captureStdout(t, func() {
		assert.NoError(t, statusCmd.RunE(statusCmd, nil))
	})
	assert.Contains(t, out, "CONNECTED")
	assert.Contains(t, out, "public-vpn-1")
	assert.Contains(t, out, "Uptime:")
}
