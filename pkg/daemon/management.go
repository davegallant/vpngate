package daemon

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// managementTimeout bounds each management command, so a wedged openvpn
// can't hang the supervisor (or a STATUS request waiting on it).
const managementTimeout = 5 * time.Second

// passwordPrompt is what OpenVPN's management interface sends, without a
// newline, when it was started with a password file.
const passwordPrompt = "ENTER PASSWORD:"

// Management is a client for OpenVPN's plaintext management protocol. It
// is used only by the supervisor process, which is the sole client of a
// given OpenVPN instance's management socket — status/disconnect never
// dial it directly (see docs/superpowers/specs/2026-07-22-daemon-mode-design.md).
// It is safe for concurrent use.
type Management struct {
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

// DialManagement connects to addr, answers the password prompt when
// password is set, and discards OpenVPN's greeting line.
func DialManagement(addr, password string, timeout time.Duration) (*Management, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))

	m := &Management{conn: conn, r: bufio.NewReader(conn)}
	if err := m.handshake(password); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return m, nil
}

func (m *Management) handshake(password string) error {
	if password != "" {
		prompt := make([]byte, len(passwordPrompt))
		if _, err := io.ReadFull(m.r, prompt); err != nil {
			return fmt.Errorf("reading management password prompt: %w", err)
		}
		if string(prompt) != passwordPrompt {
			return fmt.Errorf("unexpected management prompt %q", prompt)
		}
		if _, err := fmt.Fprintf(m.conn, "%s\n", password); err != nil {
			return err
		}
		reply, err := m.r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("reading management password reply: %w", err)
		}
		if !strings.HasPrefix(reply, "SUCCESS") {
			return fmt.Errorf("management password rejected: %s", strings.TrimSpace(reply))
		}
	}
	if _, err := m.r.ReadString('\n'); err != nil {
		return fmt.Errorf("reading management greeting: %w", err)
	}
	return nil
}

// Close closes the underlying connection.
func (m *Management) Close() error {
	return m.conn.Close()
}

// State queries OpenVPN's current connection state (e.g. "CONNECTED",
// "RECONNECTING", "EXITING").
func (m *Management) State() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.conn.SetDeadline(time.Now().Add(managementTimeout))

	if _, err := m.conn.Write([]byte("state\n")); err != nil {
		return "", err
	}

	var lines []string
	for {
		line, err := m.r.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "END" {
			break
		}
		lines = append(lines, line)
	}
	return parseState(lines)
}

// parseState extracts the state field from OpenVPN's "state" command
// response. Each response line is comma-separated; the second field
// (index 1) is the connection state, per OpenVPN's management-notes.txt.
// Real-time notifications (">HOLD:...", ">INFO:...") can arrive at any
// time, and a "SUCCESS: ..." reply to an earlier Disconnect may still be
// unread, so those lines are skipped.
func parseState(lines []string) (string, error) {
	for _, line := range lines {
		if strings.HasPrefix(line, ">") || strings.HasPrefix(line, "SUCCESS:") {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) >= 2 && fields[1] != "" {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("no state found in management response")
}

// Disconnect asks OpenVPN to shut down cleanly.
func (m *Management) Disconnect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.conn.SetDeadline(time.Now().Add(managementTimeout))
	_, err := m.conn.Write([]byte("signal SIGTERM\n"))
	return err
}
