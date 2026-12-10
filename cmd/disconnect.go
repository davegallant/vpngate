package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/davegallant/vpngate/pkg/daemon"
)

func init() {
	rootCmd.AddCommand(disconnectCmd)
}

var disconnectCmd = &cobra.Command{
	Use:   "disconnect",
	Short: "Disconnect a background vpn connection started with 'connect -d'",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		state, ok, err := loadDaemonState()
		if !ok {
			return err
		}

		supervisorAlive := daemon.IsAlive(state.PID)
		if supervisorAlive {
			if err := daemon.SendStop(state.ControlAddr, state.Token, controlTimeout); err == nil {
				fmt.Println("Disconnected.")
				return nil
			}
			// Control socket unreachable: signal the supervisor directly
			// (it stops openvpn on SIGTERM).
			_ = daemon.Terminate(state.PID)
		}

		// openvpn runs detached from the supervisor, so a crashed or
		// wedged supervisor can leave the tunnel up behind it: stop that
		// too instead of reporting "Disconnected" prematurely.
		openvpnAlive := state.OpenVPNPID > 0 && daemon.IsAlive(state.OpenVPNPID)
		if openvpnAlive {
			_ = daemon.Terminate(state.OpenVPNPID)
		}
		_ = daemon.Remove()

		if supervisorAlive || openvpnAlive {
			fmt.Println("Disconnected.")
		} else {
			fmt.Println("Not connected.")
		}
		return nil
	},
}
