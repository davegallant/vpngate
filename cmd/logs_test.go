package cmd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/davegallant/vpngate/pkg/daemon"
)

// TestLogsNoLogYet explains there is no log yet.
func TestLogsNoLogYet(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())

	out := captureStdout(t, func() {
		assert.NoError(t, logsCmd.RunE(logsCmd, nil))
	})
	assert.Contains(t, out, "No daemon log yet")
}

// TestLogsPrintsWholeFile prints the whole log by default.
func TestLogsPrintsWholeFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(daemon.DirEnvVar, dir)
	assert.NoError(t, os.MkdirAll(daemon.Dir(), 0o700))
	assert.NoError(t, os.WriteFile(daemon.LogPath(), []byte("line1\nline2\nline3\n"), 0o644))

	out := captureStdout(t, func() {
		assert.NoError(t, logsCmd.RunE(logsCmd, nil))
	})
	assert.Equal(t, "line1\nline2\nline3\n", out)
}

// TestLogsLinesFlag honors --lines.
func TestLogsLinesFlag(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(daemon.DirEnvVar, dir)
	assert.NoError(t, os.MkdirAll(daemon.Dir(), 0o700))
	assert.NoError(t, os.WriteFile(daemon.LogPath(), []byte("line1\nline2\nline3\n"), 0o644))

	flagLogsLines = 2
	defer func() { flagLogsLines = 0 }()

	out := captureStdout(t, func() {
		assert.NoError(t, logsCmd.RunE(logsCmd, nil))
	})
	assert.Equal(t, "line2\nline3\n", out)
}

// TestLogsPermissionDenied explains a permission error.
func TestLogsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("chmod 0o000 doesn't deny access to root, or on windows")
	}

	dir := t.TempDir()
	t.Setenv(daemon.DirEnvVar, dir)
	assert.NoError(t, os.MkdirAll(daemon.Dir(), 0o700))
	assert.NoError(t, os.WriteFile(daemon.LogPath(), []byte("secret\n"), 0o000))

	out := captureStdout(t, func() {
		assert.NoError(t, logsCmd.RunE(logsCmd, nil))
	})
	assert.Contains(t, out, "Insufficient permissions")
}

// TestLastLines keeps the last n lines.
func TestLastLines(t *testing.T) {
	assert.Equal(t, "", lastLines([]byte(""), 5))
	assert.Equal(t, "a\n", lastLines([]byte("a"), 5))
	assert.Equal(t, "b\nc\n", lastLines([]byte("a\nb\nc\n"), 2))
	assert.Equal(t, "a\nb\nc\n", lastLines([]byte("a\nb\nc\n"), 10))
}

// TestFollowFileTruncated starts over when a new daemon truncates the log.
func TestFollowFileTruncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	assert.NoError(t, os.WriteFile(path, []byte("old session\n"), 0o600))
	f, err := os.Open(path)
	assert.NoError(t, err)
	defer func() { _ = f.Close() }()
	_, err = f.Seek(0, io.SeekEnd)
	assert.NoError(t, err)

	w := &stopAfter{want: "new\n"}
	done := make(chan error)
	go func() { done <- followFile(w, f) }()
	assert.NoError(t, os.WriteFile(path, []byte("new\n"), 0o600))

	select {
	case err := <-done:
		assert.ErrorIs(t, err, errSeen)
		assert.Equal(t, "new\n", w.got.String())
	case <-time.After(3 * time.Second):
		t.Fatal("followFile didn't pick up the truncated log")
	}
}

var errSeen = errors.New("seen")

// stopAfter collects writes and fails once it has seen want, to end
// followFile's loop.
type stopAfter struct {
	want string
	got  strings.Builder
}

func (s *stopAfter) Write(p []byte) (int, error) {
	s.got.Write(p)
	if strings.Contains(s.got.String(), s.want) {
		return len(p), errSeen
	}
	return len(p), nil
}
