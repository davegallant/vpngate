package daemon

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestControlStatus answers STATUS with the snapshot.
func TestControlStatus(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	want := Snapshot{State: "CONNECTED", HostName: "public-vpn-1", IPAddr: "1.2.3.4", CountryLong: "Japan", PID: 42}
	server := NewControlServer(ln, "tok", func() (Snapshot, error) { return want, nil }, nil)
	go server.Serve()

	got, err := SendStatus(ln.Addr().String(), "tok", time.Second)
	assert.NoError(t, err)
	assert.Equal(t, want.State, got.State)
	assert.Equal(t, want.HostName, got.HostName)
	assert.Equal(t, want.PID, got.PID)
}

// TestControlStatusError passes onStatus errors back to the client.
func TestControlStatusError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	server := NewControlServer(ln, "tok", func() (Snapshot, error) { return Snapshot{}, errors.New("boom") }, nil)
	go server.Serve()

	_, err = SendStatus(ln.Addr().String(), "tok", time.Second)
	assert.Error(t, err)
}

// TestControlStop acknowledges STOP and calls onStop.
func TestControlStop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	stopped := make(chan struct{})
	server := NewControlServer(ln, "tok", nil, func() { close(stopped) })
	go server.Serve()

	assert.NoError(t, SendStop(ln.Addr().String(), "tok", time.Second))

	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("onStop was not called")
	}
}

// TestSendStatusUnreachable fails when nothing listens.
func TestSendStatusUnreachable(t *testing.T) {
	_, err := SendStatus("127.0.0.1:1", "tok", 100*time.Millisecond)
	assert.Error(t, err)
}

// TestControlRejectsBadToken refuses requests without the right token.
func TestControlRejectsBadToken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	stopped := make(chan struct{})
	server := NewControlServer(ln, "tok", nil, func() { close(stopped) })
	go server.Serve()

	for _, token := range []string{"", "wrong", "tok extra"} {
		err := SendStop(ln.Addr().String(), token, time.Second)
		assert.ErrorContains(t, err, "unauthorized", "token %q", token)
	}
	select {
	case <-stopped:
		t.Fatal("STOP with a bad token reached onStop")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestControlIdleClientDoesNotBlock keeps serving while another client
// holds a connection open without sending anything.
func TestControlIdleClientDoesNotBlock(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer func() { _ = ln.Close() }()

	server := NewControlServer(ln, "tok", func() (Snapshot, error) { return Snapshot{State: "CONNECTED"}, nil }, nil)
	go server.Serve()

	idle, err := net.Dial("tcp", ln.Addr().String())
	assert.NoError(t, err)
	defer func() { _ = idle.Close() }()
	_, _ = idle.Write([]byte(strings.Repeat("x", 100)))

	snap, err := SendStatus(ln.Addr().String(), "tok", time.Second)
	assert.NoError(t, err)
	assert.Equal(t, "CONNECTED", snap.State)
}
