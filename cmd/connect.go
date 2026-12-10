package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	osexec "os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/davegallant/vpngate/pkg/daemon"
	"github.com/davegallant/vpngate/pkg/util"
	"github.com/davegallant/vpngate/pkg/vpn"
)

var (
	flagRandom    bool
	flagReconnect bool
	flagDaemon    bool
	flagDaemonRun bool
)

// daemonReadyTimeout is how long `connect -d` waits for the background
// connection to come up before handing it off to status/logs.
const daemonReadyTimeout = 75 * time.Second

func init() {
	connectCmd.Flags().BoolVarP(&flagRandom, "random", "r", false, "connect to a random server")
	connectCmd.Flags().BoolVarP(&flagReconnect, "reconnect", "t", false, "continually attempt to connect to the server")
	addServerListFlags(connectCmd, "connecting")
	connectCmd.Flags().BoolVarP(&flagDaemon, "daemon", "d", false, "run the connection in the background; see 'vpngate status' and 'vpngate disconnect'")
	connectCmd.Flags().BoolVar(&flagDaemonRun, "__daemon-run", false, "internal: run as the background daemon supervisor")
	_ = connectCmd.Flags().MarkHidden("__daemon-run")
	rootCmd.AddCommand(connectCmd)
}

var connectCmd = &cobra.Command{
	Use:   "connect",
	Short: "Connect to a vpn server (an interactive picker appears if hostname is not provided)",
	Long:  `Connect to a vpn from a list of relay servers. Because openvpn creates a network interface, run the connect command with 'sudo' or a user with escalated privileges.`,
	Args:  cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if flagDaemonRun {
			return runSupervisor()
		}

		vpnServers, err := getServerList()
		if err != nil {
			return err
		}
		servers := *filterServers(vpnServers)
		if len(servers) == 0 {
			return fmt.Errorf("no vpn servers matched the provided filters")
		}

		// With --random, server stays the zero value: each attempt picks
		// its own.
		var server vpn.Server
		if !flagRandom {
			if server, err = selectServer(servers, args); err != nil {
				return err
			}
		}

		if flagDaemon {
			return startDaemon(launchPlan{
				Servers:   servers,
				HostName:  server.HostName,
				Random:    flagRandom,
				Reconnect: flagReconnect,
			})
		}
		return connectForeground(cmd.Context(), servers, server)
	},
}

// selectServer resolves the server named on the command line (by
// hostname), or asks the user to pick one.
func selectServer(servers []vpn.Server, args []string) (vpn.Server, error) {
	labels, byKey := buildServerSelection(servers)

	var selection string
	if len(args) > 0 {
		selection = strings.TrimSpace(args[0])
	} else {
		prompt := huh.NewSelect[string]().
			Title("Choose a server:").
			Options(huh.NewOptions(labels...)...).
			Height(12).
			Value(&selection)
		if err := prompt.Run(); err != nil {
			return vpn.Server{}, fmt.Errorf("unable to obtain a server selection: %w", err)
		}
	}

	if server, ok := byKey[selection]; ok {
		return server, nil
	}
	return vpn.Server{}, fmt.Errorf("server %q was not found", selection)
}

func randomServer(servers []vpn.Server) vpn.Server {
	return servers[rand.IntN(len(servers))]
}

// connectForeground runs openvpn in the foreground until it exits, or,
// with --reconnect, until interrupted.
func connectForeground(parent context.Context, servers []vpn.Server, server vpn.Server) error {
	// On Ctrl+C or SIGTERM, cancelling ctx makes vpn.Connect stop openvpn
	// cleanly and wait for it, rather than exiting with it still running.
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := connectLoop(ctx, flagReconnect, func() error {
		if flagRandom {
			server = randomServer(servers)
		}
		return connectOnceForeground(ctx, server)
	})
	if err != nil {
		return fmt.Errorf("vpn connection failed: %w", err)
	}
	return nil
}

func connectOnceForeground(ctx context.Context, server vpn.Server) error {
	config, err := server.OpenVPNConfig()
	if err != nil {
		// Retrying the same server can't fix its config; a random pick
		// next time might.
		if !flagRandom {
			return util.Permanent(err)
		}
		return err
	}

	tmpfile, err := os.CreateTemp("", "vpngate-openvpn-config-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	if _, err := tmpfile.Write(config); err != nil {
		_ = tmpfile.Close()
		return err
	}
	if err := tmpfile.Close(); err != nil {
		return err
	}

	log.Info().Msgf("Connecting to %s (%s) in %s", server.HostName, server.IPAddr, server.CountryLong)
	return vpn.Connect(ctx, tmpfile.Name())
}

// connectLoop runs attempt once or, with reconnect, again each time it
// returns — backing off so a dead server doesn't spin the loop, and
// resetting the backoff after a connection that lived a while. It returns
// nil once ctx is cancelled, and otherwise the error of an attempt that
// failed without reconnect, or with an error retrying can't fix.
func connectLoop(ctx context.Context, reconnect bool, attempt func() error) error {
	backoff := util.NewBackoff(2*time.Second, time.Minute)
	for {
		started := time.Now()
		err := attempt()
		switch {
		case ctx.Err() != nil:
			return nil
		case !reconnect, errors.Is(err, vpn.ErrOpenVPNNotFound), util.IsPermanent(err):
			return err
		}

		if time.Since(started) > 30*time.Second {
			backoff.Reset()
		}
		if err != nil {
			log.Error().Err(err).Msg("connection attempt failed, retrying")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff.Next()):
		}
	}
}

// launchPlan is what `connect -d` hands the daemon supervisor through
// daemon.LaunchPath(): the filtered server list and the selection already
// made, so the daemon doesn't fetch the list again (it may have changed),
// and proxy settings never appear on its command line, where ps would
// show them.
type launchPlan struct {
	Servers   []vpn.Server `json:"servers"`
	HostName  string       `json:"hostname,omitempty"` // unset with Random
	Random    bool         `json:"random"`
	Reconnect bool         `json:"reconnect"`
}

// startDaemon re-execs the current binary detached from the terminal to
// run the connection in the background, then waits for it to report a
// successful connection.
func startDaemon(plan launchPlan) error {
	if state, err := daemon.Load(); err == nil {
		if daemon.IsAlive(state.PID) {
			return fmt.Errorf("a background connection is already running (PID %d); run 'vpngate disconnect' first", state.PID)
		}
		_ = daemon.Remove()
	} else if os.IsPermission(err) {
		return fmt.Errorf("insufficient permissions to manage the background connection (try with sudo): %w", err)
	} else if !os.IsNotExist(err) {
		return err
	}

	// Setting up the daemon directory (root-only on unix) doubles as the
	// privilege check: fail here, where the user sees it, rather than in a
	// detached child.
	if err := daemon.EnsureDir(); err != nil {
		return fmt.Errorf("preparing %s (run with sudo?): %w", daemon.Dir(), err)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	if err := util.WriteFileAtomic(daemon.LaunchPath(), data, 0o600); err != nil {
		return err
	}

	// Each daemon starts a fresh log, and gets it as its stdout/stderr, so
	// even errors from before it sets up logging end up there.
	logFile, err := os.OpenFile(daemon.LogPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()

	selfPath, err := os.Executable()
	if err != nil {
		return err
	}
	child := osexec.Command(selfPath, "connect", "--__daemon-run")
	child.Stdout, child.Stderr = logFile, logFile
	child.SysProcAttr = daemon.DetachAttr()
	if err := child.Start(); err != nil {
		_ = os.Remove(daemon.LaunchPath())
		return fmt.Errorf("starting background daemon: %w", err)
	}

	// Wait for the child (rather than releasing it) so its exit is seen
	// at once: an unreaped child still looks alive to a PID check.
	exited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(exited)
	}()
	return waitForDaemonReady(child.Process.Pid, exited, daemonReadyTimeout)
}

// waitForDaemonReady polls the daemon's state file until it reports the
// tunnel is up. It fails fast, with the tail of the daemon log, when the
// daemon exits first; on timeout it leaves a still-connecting daemon
// running and says how to check on or stop it.
func waitForDaemonReady(pid int, exited <-chan struct{}, timeout time.Duration) error {
	err := util.Poll(timeout, 200*time.Millisecond, func() (bool, error) {
		select {
		case <-exited:
			return false, fmt.Errorf("background connection failed; see %s\n%s", daemon.LogPath(), tailLog())
		default:
		}
		state, err := daemon.Load()
		if err != nil {
			if os.IsNotExist(err) {
				return false, nil
			}
			return false, err
		}
		if state.Connected {
			fmt.Printf("Connected in background to %s (PID %d)\n", state.HostName, state.PID)
			return true, nil
		}
		return false, nil
	})
	if errors.Is(err, util.ErrTimeout) {
		return fmt.Errorf("the background connection (PID %d) is still starting; check 'vpngate status' or 'vpngate logs', or stop it with 'vpngate disconnect'", pid)
	}
	return err
}

// tailLog returns the last few lines of the daemon log for error
// messages, or an empty string if it can't be read.
func tailLog() string {
	data, err := os.ReadFile(daemon.LogPath())
	if err != nil {
		return ""
	}
	return strings.TrimRight(lastLines(data, 10), "\n")
}

func buildServerSelection(servers []vpn.Server) ([]string, map[string]vpn.Server) {
	serverSelection := make([]string, len(servers))
	serverMap := make(map[string]vpn.Server, len(servers)*2)
	for i, server := range servers {
		label := formatServerSelection(server)
		serverSelection[i] = label
		serverMap[label] = server
		serverMap[server.HostName] = server
	}

	return serverSelection, serverMap
}

func formatServerSelection(server vpn.Server) string {
	flag := countryFlag(server.CountryShort)
	if flag == "" {
		return fmt.Sprintf("%s (%s)", server.CountryLong, server.IPAddr)
	}
	return fmt.Sprintf("%s %s (%s)", flag, server.CountryLong, server.IPAddr)
}

// countryFlag converts an ISO 3166-1 alpha-2 country code (e.g. "jp") into
// its regional indicator flag emoji (e.g. "🇯🇵"). It returns "" for codes
// that aren't exactly two ASCII letters.
func countryFlag(countryShort string) string {
	letters := []rune(strings.ToUpper(countryShort))
	if len(letters) != 2 {
		return ""
	}

	var flag strings.Builder
	for _, r := range letters {
		if r < 'A' || r > 'Z' {
			return ""
		}
		flag.WriteRune(0x1F1E6 + (r - 'A'))
	}
	return flag.String()
}
