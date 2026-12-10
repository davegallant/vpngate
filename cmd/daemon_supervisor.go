package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/davegallant/vpngate/pkg/daemon"
	"github.com/davegallant/vpngate/pkg/util"
	"github.com/davegallant/vpngate/pkg/vpn"
)

const (
	// connectTimeout bounds each wait while openvpn starts: for its
	// management interface, then for it to report CONNECTED.
	connectTimeout = 30 * time.Second
	// stopGrace is how long openvpn gets to exit cleanly before it's
	// killed.
	stopGrace = 10 * time.Second
)

// errOpenVPNExited reports that openvpn exited before connecting; its
// output in the daemon log says why.
var errOpenVPNExited = errors.New("openvpn exited while connecting")

// supervisor owns a single daemon's lifecycle: it launches openvpn,
// tracks the current connection, answers control requests from separate
// `status`/`disconnect` invocations, and — with Reconnect — restarts
// openvpn when it exits on its own.
type supervisor struct {
	plan    launchPlan
	token   string
	control *daemon.ControlServer
	// ctx is cancelled to stop the daemon: by a STOP request or a signal.
	ctx  context.Context
	stop context.CancelFunc

	mu         sync.Mutex
	server     vpn.Server
	openvpnPID int
	mgmt       *daemon.Management // set while connected
	startedAt  time.Time
}

// runSupervisor is the entry point used when connect is re-exec'd with
// --__daemon-run: it reads the launch plan the foreground process left,
// opens the control socket, and runs the connect/reconnect loop until
// told to stop.
func runSupervisor() error {
	// startDaemon made daemon.log this process's stdout/stderr.
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, NoColor: true})

	plan, err := readLaunchPlan()
	if err != nil {
		return err
	}
	var initial vpn.Server
	if plan.Random {
		initial = randomServer(plan.Servers)
	} else if initial, err = findServer(plan.Servers, plan.HostName); err != nil {
		return err
	}

	token, err := daemon.NewToken()
	if err != nil {
		return err
	}
	controlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	s := &supervisor{plan: plan, token: token, ctx: ctx, stop: stop, server: initial}
	s.control = daemon.NewControlServer(controlLn, token, s.handleStatus, stop)
	go s.control.Serve()

	// A signal (kill, shutdown) stops the daemon the way `disconnect`
	// does, instead of leaving openvpn running unsupervised.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			stop()
		case <-ctx.Done():
		}
	}()

	// Publish state before the first attempt, so status/disconnect can
	// see and stop a daemon that is still connecting.
	if err := s.setConnection(initial, 0, nil); err != nil {
		return err
	}
	return s.run()
}

// readLaunchPlan reads and removes the plan startDaemon wrote.
func readLaunchPlan() (launchPlan, error) {
	var plan launchPlan
	data, err := os.ReadFile(daemon.LaunchPath())
	if err != nil {
		return plan, fmt.Errorf("reading the launch plan: %w", err)
	}
	_ = os.Remove(daemon.LaunchPath())
	if err := json.Unmarshal(data, &plan); err != nil {
		return plan, fmt.Errorf("parsing the launch plan: %w", err)
	}
	if len(plan.Servers) == 0 {
		return plan, errors.New("the launch plan has no servers")
	}
	return plan, nil
}

func findServer(servers []vpn.Server, hostName string) (vpn.Server, error) {
	for _, s := range servers {
		if s.HostName == hostName {
			return s, nil
		}
	}
	return vpn.Server{}, fmt.Errorf("server %q was not found", hostName)
}

func (s *supervisor) run() error {
	defer func() {
		_ = daemon.Remove()
		_ = os.Remove(daemon.ConfigPath())
		_ = os.Remove(daemon.ManagementPasswordPath())
	}()

	return connectLoop(s.ctx, s.plan.Reconnect, func() error {
		s.mu.Lock()
		if s.plan.Random {
			s.server = randomServer(s.plan.Servers)
		}
		server := s.server
		s.mu.Unlock()
		return s.connectOnce(server)
	})
}

// connectOnce starts openvpn for server, waits for it to report a
// successful connection, records daemon state, and blocks until openvpn
// exits on its own or the daemon is told to stop.
func (s *supervisor) connectOnce(server vpn.Server) error {
	config, err := server.OpenVPNConfig()
	if err != nil {
		// Retrying the same server can't fix its config; a random pick
		// next time might.
		if !s.plan.Random {
			return util.Permanent(err)
		}
		return err
	}
	if err := util.WriteFileAtomic(daemon.ConfigPath(), config, 0o600); err != nil {
		return err
	}
	password, err := daemon.NewToken()
	if err != nil {
		return err
	}
	if err := util.WriteFileAtomic(daemon.ManagementPasswordPath(), []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	mgmtAddr, err := reserveLoopbackAddr()
	if err != nil {
		return err
	}

	cmd, err := vpn.ConnectDetached(daemon.ConfigPath(), mgmtAddr, daemon.ManagementPasswordPath(), os.Stderr, daemon.DetachAttr())
	if err != nil {
		return err
	}
	// Wait in the background, so every step below can stop waiting as
	// soon as openvpn exits.
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()

	mgmt, err := s.awaitConnected(server, cmd.Process.Pid, mgmtAddr, password, exited)
	if err != nil {
		stopOpenVPN(cmd.Process, mgmt, exited)
		if mgmt != nil {
			_ = mgmt.Close()
		}
		_ = s.setConnection(server, 0, nil)
		return err
	}

	log.Info().Msgf("Connected in background to %s (%s) in %s", server.HostName, server.IPAddr, server.CountryLong)
	select {
	case <-exited:
	case <-s.ctx.Done():
		stopOpenVPN(cmd.Process, mgmt, exited)
	}
	_ = mgmt.Close()
	_ = s.setConnection(server, 0, nil)
	return waitErr
}

// awaitConnected waits for openvpn's management interface, then for
// openvpn to report CONNECTED, and publishes the connection. It gives up
// early if openvpn exits or the daemon is told to stop. It returns the
// management connection, if it got one, even on error.
func (s *supervisor) awaitConnected(server vpn.Server, pid int, addr, password string, exited <-chan struct{}) (*daemon.Management, error) {
	// Record openvpn's PID straight away, so disconnect can stop it even
	// if this process dies mid-connect.
	if err := s.setConnection(server, pid, nil); err != nil {
		return nil, err
	}
	mgmt, err := waitForManagement(s.ctx, addr, password, connectTimeout, exited)
	if err != nil {
		return nil, err
	}
	if err := waitForConnectedState(s.ctx, mgmt, connectTimeout, exited); err != nil {
		return mgmt, err
	}
	return mgmt, s.setConnection(server, pid, mgmt)
}

// setConnection records the current server, openvpn PID and management
// connection (nil until connected), and saves them to the state file.
func (s *supervisor) setConnection(server vpn.Server, openvpnPID int, mgmt *daemon.Management) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.server, s.openvpnPID, s.mgmt = server, openvpnPID, mgmt
	s.startedAt = time.Time{}
	if mgmt != nil {
		s.startedAt = time.Now()
	}
	return daemon.Save(daemon.State{
		PID:         os.Getpid(),
		OpenVPNPID:  openvpnPID,
		ControlAddr: s.control.Addr(),
		Token:       s.token,
		Connected:   mgmt != nil,
		HostName:    server.HostName,
		IPAddr:      server.IPAddr,
		CountryLong: server.CountryLong,
		StartedAt:   s.startedAt,
	})
}

// stopOpenVPN asks openvpn to exit cleanly — over the management
// interface when there is one, otherwise with an interrupt — and kills it
// if it hasn't exited after stopGrace.
func stopOpenVPN(p *os.Process, mgmt *daemon.Management, exited <-chan struct{}) {
	if mgmt != nil {
		_ = mgmt.Disconnect()
	} else {
		_ = p.Signal(os.Interrupt) // unsupported on Windows; the kill below covers it
	}
	select {
	case <-exited:
	case <-time.After(stopGrace):
		_ = p.Kill()
		<-exited
	}
}

// reserveLoopbackAddr picks a free loopback TCP port by opening then
// immediately closing a listener, so the caller can hand the address to
// a separate process (openvpn) rather than a listener it can't pass on.
func reserveLoopbackAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		return "", err
	}
	return addr, nil
}

// interrupted reports why to stop waiting on openvpn, if there's a reason.
func interrupted(ctx context.Context, exited <-chan struct{}) error {
	select {
	case <-exited:
		return errOpenVPNExited
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

// waitForManagement polls addr until OpenVPN's management interface
// accepts a connection, openvpn exits, ctx is cancelled, or timeout
// elapses.
func waitForManagement(ctx context.Context, addr, password string, timeout time.Duration, exited <-chan struct{}) (*daemon.Management, error) {
	var mgmt *daemon.Management
	var dialErr error
	err := util.Poll(timeout, 200*time.Millisecond, func() (bool, error) {
		if err := interrupted(ctx, exited); err != nil {
			return false, err
		}
		mgmt, dialErr = daemon.DialManagement(addr, password, time.Second)
		return dialErr == nil, nil
	})
	if errors.Is(err, util.ErrTimeout) {
		return nil, fmt.Errorf("timed out waiting for openvpn management interface: %w", dialErr)
	}
	return mgmt, err
}

// waitForConnectedState polls the management interface until openvpn
// reports CONNECTED, fails fast if openvpn starts exiting or ctx is
// cancelled, or gives up after timeout.
func waitForConnectedState(ctx context.Context, mgmt *daemon.Management, timeout time.Duration, exited <-chan struct{}) error {
	var state string
	err := util.Poll(timeout, 500*time.Millisecond, func() (bool, error) {
		if err := interrupted(ctx, exited); err != nil {
			return false, err
		}
		var err error
		if state, err = mgmt.State(); err != nil {
			return false, fmt.Errorf("reading openvpn connection state: %w", err)
		}
		switch state {
		case "CONNECTED":
			return true, nil
		case "EXITING":
			return false, errOpenVPNExited
		}
		return false, nil
	})
	if errors.Is(err, util.ErrTimeout) {
		return fmt.Errorf("timed out waiting for openvpn to report CONNECTED (last state %q)", state)
	}
	return err
}

// handleStatus answers a STATUS control request with the supervisor's
// current view of the connection.
func (s *supervisor) handleStatus() (daemon.Snapshot, error) {
	s.mu.Lock()
	mgmt := s.mgmt
	server := s.server
	startedAt := s.startedAt
	s.mu.Unlock()

	state := "CONNECTING"
	if mgmt != nil {
		if st, err := mgmt.State(); err == nil {
			state = st
		}
	}

	return daemon.Snapshot{
		State:       state,
		HostName:    server.HostName,
		IPAddr:      server.IPAddr,
		CountryLong: server.CountryLong,
		StartedAt:   startedAt,
		PID:         os.Getpid(),
	}, nil
}
