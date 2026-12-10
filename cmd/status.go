package cmd

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/davegallant/vpngate/pkg/daemon"
)

// controlTimeout bounds status/disconnect requests to the daemon.
const controlTimeout = 5 * time.Second

func init() {
	rootCmd.AddCommand(statusCmd)
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the status of a background vpn connection started with 'connect -d'",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		state, ok, err := loadDaemonState()
		if !ok {
			return err
		}

		if !daemon.IsAlive(state.PID) {
			if state.OpenVPNPID > 0 && daemon.IsAlive(state.OpenVPNPID) {
				fmt.Printf("The background daemon (PID %d) is gone, but its openvpn (PID %d) is still running; run 'vpngate disconnect' to stop it.\n", state.PID, state.OpenVPNPID)
				return nil
			}
			_ = daemon.Remove()
			fmt.Println("Not connected.")
			return nil
		}

		snap, err := daemon.SendStatus(state.ControlAddr, state.Token, controlTimeout)
		if err != nil {
			fmt.Printf("Status:  unknown (control socket unreachable: %v)\n", err)
			fmt.Printf("Server:  %s (%s) - %s\n", state.HostName, state.IPAddr, state.CountryLong)
			fmt.Printf("PID:     %d\n", state.PID)
			return nil
		}

		fmt.Printf("Status:  %s\n", snap.State)
		fmt.Printf("Server:  %s (%s) - %s\n", snap.HostName, snap.IPAddr, snap.CountryLong)
		if !snap.StartedAt.IsZero() {
			fmt.Printf("Uptime:  %s\n", time.Since(snap.StartedAt).Round(time.Second))
		}
		fmt.Printf("PID:     %d\n", snap.PID)
		return nil
	},
}

// loadDaemonState reads the daemon state file for status and disconnect.
// When there's no state to act on it prints why and returns ok=false,
// with an error only for unexpected failures.
func loadDaemonState() (state daemon.State, ok bool, err error) {
	state, err = daemon.Load()
	switch {
	case err == nil:
		return state, true, nil
	case os.IsNotExist(err):
		fmt.Println("Not connected.")
	case os.IsPermission(err):
		// Daemon state is root-owned (openvpn itself requires root), so a
		// non-root invocation gets a permission error rather than "not
		// exist": report it plainly.
		fmt.Println("Not connected, or insufficient permissions to check (try with sudo).")
	default:
		return state, false, err
	}
	return state, false, nil
}
