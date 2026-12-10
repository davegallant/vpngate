package daemon

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// startFakeManagementServer starts a loopback TCP server that mimics
// OpenVPN's management interface: it sends the greeting line on connect,
// then calls onCommand for each line the client sends.
func startFakeManagementServer(t *testing.T, onCommand func(cmd string, conn net.Conn)) string {
	return startFakeManagementServerWithPassword(t, "", onCommand)
}

// startFakeManagementServerWithPassword is startFakeManagementServer
// behind OpenVPN's password prompt when password is set.
func startFakeManagementServerWithPassword(t *testing.T, password string, onCommand func(cmd string, conn net.Conn)) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		reader := bufio.NewReader(conn)
		if password != "" {
			_, _ = conn.Write([]byte("ENTER PASSWORD:"))
			got, err := reader.ReadString('\n')
			if err != nil || strings.TrimRight(got, "\r\n") != password {
				_, _ = conn.Write([]byte("ERROR: bad password\r\n"))
				return
			}
			_, _ = conn.Write([]byte("SUCCESS: password is correct\r\n"))
		}
		_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface Version 5 -- type 'help' for more info\n"))

		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			onCommand(strings.TrimRight(line, "\r\n"), conn)
		}
	}()

	return ln.Addr().String()
}

// TestManagementState reads the state field from the response.
func TestManagementState(t *testing.T) {
	addr := startFakeManagementServer(t, func(cmd string, conn net.Conn) {
		if cmd == "state" {
			_, _ = conn.Write([]byte("1690000000,CONNECTED,SUCCESS,10.9.0.2,1.2.3.4,1194,,\r\nEND\r\n"))
		}
	})

	m, err := DialManagement(addr, "", time.Second)
	assert.NoError(t, err)
	defer func() { _ = m.Close() }()

	state, err := m.State()
	assert.NoError(t, err)
	assert.Equal(t, "CONNECTED", state)
}

// TestManagementDisconnect sends signal SIGTERM.
func TestManagementDisconnect(t *testing.T) {
	received := make(chan string, 1)
	addr := startFakeManagementServer(t, func(cmd string, conn net.Conn) {
		received <- cmd
	})

	m, err := DialManagement(addr, "", time.Second)
	assert.NoError(t, err)
	defer func() { _ = m.Close() }()

	assert.NoError(t, m.Disconnect())

	select {
	case cmd := <-received:
		assert.Equal(t, "signal SIGTERM", cmd)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for disconnect command")
	}
}

// TestParseStateNoStateLine fails without a state line.
func TestParseStateNoStateLine(t *testing.T) {
	_, err := parseState([]string{"", "garbage-with-no-comma"})
	assert.Error(t, err)
}

// TestDialManagementConnectionRefused fails when nothing listens.
func TestDialManagementConnectionRefused(t *testing.T) {
	_, err := DialManagement("127.0.0.1:1", "", 100*time.Millisecond)
	assert.Error(t, err)
}

// TestManagementPassword answers the password prompt, and fails with the
// wrong password.
func TestManagementPassword(t *testing.T) {
	addr := startFakeManagementServerWithPassword(t, "s3cret", func(cmd string, conn net.Conn) {
		if cmd == "state" {
			// A real-time notification can arrive before the reply.
			_, _ = conn.Write([]byte(">HOLD:Waiting for hold release:0\r\n1690000000,CONNECTED,SUCCESS,10.9.0.2,1.2.3.4,1194,,\r\nEND\r\n"))
		}
	})
	m, err := DialManagement(addr, "s3cret", time.Second)
	assert.NoError(t, err)
	defer func() { _ = m.Close() }()
	state, err := m.State()
	assert.NoError(t, err)
	assert.Equal(t, "CONNECTED", state)

	addr = startFakeManagementServerWithPassword(t, "s3cret", func(string, net.Conn) {})
	_, err = DialManagement(addr, "wrong", time.Second)
	assert.ErrorContains(t, err, "rejected")
}

// TestManagementStateTimesOut gives up on an openvpn that never answers.
func TestManagementStateTimesOut(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out managementTimeout")
	}
	addr := startFakeManagementServer(t, func(string, net.Conn) {})
	m, err := DialManagement(addr, "", time.Second)
	assert.NoError(t, err)
	defer func() { _ = m.Close() }()
	_, err = m.State()
	assert.Error(t, err)
}
