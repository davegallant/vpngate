package cmd

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/davegallant/vpngate/pkg/daemon"
	"github.com/davegallant/vpngate/pkg/util"
	"github.com/davegallant/vpngate/pkg/vpn"
)

// TestBuildServerSelection indexes servers by label and hostname.
func TestBuildServerSelection(t *testing.T) {
	servers := []vpn.Server{
		{HostName: "public-vpn-1", CountryLong: "Japan", IPAddr: "1.2.3.4", Ping: "10"},
		{HostName: "public-vpn-2222", CountryLong: "United States", IPAddr: "5.6.7.8", Ping: "200"},
	}

	labels, serverMap := buildServerSelection(servers)
	assert.Len(t, labels, 2)
	// each server is indexed by both its formatted label and its hostname
	assert.Len(t, serverMap, 4)

	for _, s := range servers {
		got, ok := serverMap[s.HostName]
		assert.True(t, ok)
		assert.Equal(t, s, got)
	}
}

// TestTailLogMissingFile returns "" without a log.
func TestTailLogMissingFile(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())
	assert.Equal(t, "", tailLog())
}

// TestSelectServerByHostname finds a server named on the command line.
func TestSelectServerByHostname(t *testing.T) {
	servers := []vpn.Server{{HostName: "public-vpn-1"}, {HostName: "public-vpn-2"}}

	got, err := selectServer(servers, []string{" public-vpn-2 "})
	assert.NoError(t, err)
	assert.Equal(t, "public-vpn-2", got.HostName)

	_, err = selectServer(servers, []string{"public-vpn-3"})
	assert.ErrorContains(t, err, "not found")
}

// TestConnectLoopWithoutReconnect returns the first attempt's result.
func TestConnectLoopWithoutReconnect(t *testing.T) {
	want := errors.New("boom")
	calls := 0
	err := connectLoop(context.Background(), false, func() error { calls++; return want })
	assert.Equal(t, want, err)
	assert.Equal(t, 1, calls)
}

// TestConnectLoopStopsOnPermanentError gives up when retrying can't help.
func TestConnectLoopStopsOnPermanentError(t *testing.T) {
	for _, want := range []error{util.Permanent(errors.New("bad config")), vpn.ErrOpenVPNNotFound} {
		calls := 0
		err := connectLoop(context.Background(), true, func() error { calls++; return want })
		assert.Equal(t, want, err)
		assert.Equal(t, 1, calls)
	}
}

// TestConnectLoopStopsOnCancel returns nil once the context is cancelled,
// even mid-backoff.
func TestConnectLoopStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	done := make(chan error)
	go func() {
		done <- connectLoop(ctx, true, func() error { calls++; return errors.New("transient") })
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
		assert.GreaterOrEqual(t, calls, 1)
	case <-time.After(time.Second):
		t.Fatal("connectLoop didn't stop on cancel")
	}
}

// TestWaitForDaemonReady reports success once the state says connected.
func TestWaitForDaemonReady(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())
	assert.NoError(t, daemon.Save(daemon.State{PID: os.Getpid(), HostName: "public-vpn-1"}))
	time.AfterFunc(100*time.Millisecond, func() {
		_ = daemon.Save(daemon.State{PID: os.Getpid(), HostName: "public-vpn-1", Connected: true})
	})

	out := captureStdout(t, func() {
		assert.NoError(t, waitForDaemonReady(os.Getpid(), make(chan struct{}), 5*time.Second))
	})
	assert.Contains(t, out, "Connected in background to public-vpn-1")
}

// TestWaitForDaemonReadyChildExited fails fast when the daemon exits.
func TestWaitForDaemonReadyChildExited(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())
	exited := make(chan struct{})
	close(exited)

	start := time.Now()
	err := waitForDaemonReady(1, exited, 5*time.Second)
	assert.ErrorContains(t, err, "background connection failed")
	assert.Less(t, time.Since(start), time.Second)
}

// TestWaitForDaemonReadyTimeout leaves a still-starting daemon to status.
func TestWaitForDaemonReadyTimeout(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())
	err := waitForDaemonReady(42, make(chan struct{}), 100*time.Millisecond)
	assert.ErrorContains(t, err, "PID 42) is still starting")
}

// TestReadLaunchPlan reads and removes the launch plan.
func TestReadLaunchPlan(t *testing.T) {
	t.Setenv(daemon.DirEnvVar, t.TempDir())
	assert.NoError(t, daemon.EnsureDir())
	assert.NoError(t, os.WriteFile(daemon.LaunchPath(), []byte(`{"servers":[{"HostName":"public-vpn-1"}],"hostname":"public-vpn-1","reconnect":true}`), 0o600))

	plan, err := readLaunchPlan()
	assert.NoError(t, err)
	assert.Equal(t, "public-vpn-1", plan.HostName)
	assert.True(t, plan.Reconnect)
	assert.Len(t, plan.Servers, 1)
	assert.NoFileExists(t, daemon.LaunchPath())

	_, err = findServer(plan.Servers, "public-vpn-9")
	assert.ErrorContains(t, err, "not found")
}
