package daemon

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const (
	// controlTimeout bounds each control connection, so a client that
	// connects and goes quiet can't tie up the supervisor.
	controlTimeout = 5 * time.Second
	// maxControlRequest caps a request line ("STATUS <token>").
	maxControlRequest = 256
)

// Snapshot is the supervisor's answer to a STATUS control request.
type Snapshot struct {
	State       string    `json:"state"`
	HostName    string    `json:"hostname"`
	IPAddr      string    `json:"ip_addr"`
	CountryLong string    `json:"country"`
	StartedAt   time.Time `json:"started_at"`
	PID         int       `json:"pid"`
}

// NewToken returns a random secret for authenticating control requests
// and the OpenVPN management interface.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ControlServer is the supervisor side of the control protocol: a
// loopback TCP listener that answers STATUS and STOP requests from
// separate `vpngate status`/`vpngate disconnect` invocations. Each request
// carries the token from the state file, so only a user who can read it
// (root) can query or stop the daemon. Neither command touches OpenVPN's
// management socket directly — only the supervisor can tell "OpenVPN
// exited, reconnect" apart from "the user asked to disconnect".
type ControlServer struct {
	listener net.Listener
	token    string
	onStatus func() (Snapshot, error)
	onStop   func()
}

// NewControlServer wraps an already-open listener. Requests must carry
// token. onStatus answers STATUS requests; onStop (may be nil) is invoked
// in its own goroutine, after the client has been acknowledged, to tear
// the daemon down.
func NewControlServer(listener net.Listener, token string, onStatus func() (Snapshot, error), onStop func()) *ControlServer {
	return &ControlServer{listener: listener, token: token, onStatus: onStatus, onStop: onStop}
}

// Addr returns the address clients should dial.
func (c *ControlServer) Addr() string {
	return c.listener.Addr().String()
}

// Serve accepts connections until the listener is closed, handling each
// in its own goroutine.
func (c *ControlServer) Serve() {
	for {
		conn, err := c.listener.Accept()
		if err != nil {
			return
		}
		go c.handle(conn)
	}
}

func (c *ControlServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(controlTimeout))

	line, err := bufio.NewReader(io.LimitReader(conn, maxControlRequest)).ReadString('\n')
	if err != nil {
		return
	}

	command, token, _ := strings.Cut(strings.TrimSpace(line), " ")
	if subtle.ConstantTimeCompare([]byte(token), []byte(c.token)) != 1 {
		_, _ = fmt.Fprintln(conn, "ERROR unauthorized")
		return
	}

	switch command {
	case "STATUS":
		if c.onStatus == nil {
			_, _ = fmt.Fprintln(conn, "ERROR status unavailable")
			return
		}
		snap, err := c.onStatus()
		if err != nil {
			_, _ = fmt.Fprintf(conn, "ERROR %s\n", err)
			return
		}
		data, err := json.Marshal(snap)
		if err != nil {
			_, _ = fmt.Fprintf(conn, "ERROR %s\n", err)
			return
		}
		_, _ = conn.Write(append(data, '\n'))
	case "STOP":
		_, _ = conn.Write([]byte("OK\n"))
		if c.onStop != nil {
			go c.onStop()
		}
	default:
		_, _ = fmt.Fprintln(conn, "ERROR unknown command")
	}
}

// request sends one control command and returns the response line.
func request(addr, token, command string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	if _, err := fmt.Fprintf(conn, "%s %s\n", command, token); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "ERROR") {
		return "", fmt.Errorf("daemon: %s", line)
	}
	return line, nil
}

// SendStatus dials addr and returns the daemon's current snapshot.
func SendStatus(addr, token string, timeout time.Duration) (Snapshot, error) {
	var snap Snapshot
	line, err := request(addr, token, "STATUS", timeout)
	if err != nil {
		return snap, err
	}
	if err := json.Unmarshal([]byte(line), &snap); err != nil {
		return snap, fmt.Errorf("parsing status response: %w", err)
	}
	return snap, nil
}

// SendStop dials addr and asks the daemon to disconnect and exit. It
// returns once the daemon has acknowledged the request, not once
// teardown is complete.
func SendStop(addr, token string, timeout time.Duration) error {
	line, err := request(addr, token, "STOP", timeout)
	if err != nil {
		return err
	}
	if line != "OK" {
		return fmt.Errorf("daemon: unexpected response %q", line)
	}
	return nil
}
