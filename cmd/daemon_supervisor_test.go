package cmd

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestReserveLoopbackAddr returns a free loopback address.
func TestReserveLoopbackAddr(t *testing.T) {
	addr, err := reserveLoopbackAddr()
	assert.NoError(t, err)
	assert.NotEmpty(t, addr)

	// The port must be free immediately afterward.
	ln, err := net.Listen("tcp", addr)
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()
}

// TestWaitForManagementSucceeds connects once the interface answers.
func TestWaitForManagementSucceeds(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface Version 5\n"))
		// Keep the connection open for State()/Disconnect() calls the
		// caller might make; just block until the test ends.
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
	}()

	mgmt, err := waitForManagement(context.Background(), ln.Addr().String(), "", time.Second, make(chan struct{}))
	assert.NoError(t, err)
	assert.NotNil(t, mgmt)
	defer func() { _ = mgmt.Close() }()
}

// TestWaitForManagementTimesOut gives up after the timeout.
func TestWaitForManagementTimesOut(t *testing.T) {
	_, err := waitForManagement(context.Background(), "127.0.0.1:1", "", 300*time.Millisecond, make(chan struct{}))
	assert.Error(t, err)
}

// TestWaitForManagementOpenVPNExited stops waiting once openvpn exits.
func TestWaitForManagementOpenVPNExited(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	_, err := waitForManagement(context.Background(), "127.0.0.1:1", "", 10*time.Second, exited)
	assert.ErrorIs(t, err, errOpenVPNExited)
}

// TestWaitForManagementCancelled stops waiting when the daemon is stopped.
func TestWaitForManagementCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := waitForManagement(ctx, "127.0.0.1:1", "", 10*time.Second, make(chan struct{}))
	assert.ErrorIs(t, err, context.Canceled)
}
