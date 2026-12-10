package daemon

import (
	"encoding/json"
	"os"
	"time"

	"github.com/davegallant/vpngate/pkg/util"
)

// State is the on-disk record of a running daemon. The supervisor writes
// it at startup and again whenever the connection changes, and
// `status`/`disconnect` read it in separate process invocations.
type State struct {
	PID        int `json:"pid"`
	OpenVPNPID int `json:"openvpn_pid,omitempty"`
	// ControlAddr and Token are where and how to reach the supervisor:
	// only someone who can read this file (root) can send it requests.
	ControlAddr string `json:"control_addr"`
	Token       string `json:"token"`
	// Connected reports whether openvpn has reported CONNECTED; the
	// fields below describe the server it's connected (or connecting) to.
	Connected   bool      `json:"connected"`
	HostName    string    `json:"hostname"`
	IPAddr      string    `json:"ip_addr"`
	CountryLong string    `json:"country"`
	StartedAt   time.Time `json:"started_at"`
}

// Save writes state to StatePath(), creating Dir() if needed. The write
// is atomic, so a crash mid-save never leaves a half-written state file
// for the next `status` invocation to choke on.
func Save(state State) error {
	if err := EnsureDir(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return util.WriteFileAtomic(StatePath(), data, 0o600)
}

// Load reads and parses StatePath(). Callers should check
// os.IsNotExist(err) to distinguish "no daemon running" from a real
// error.
func Load() (State, error) {
	var state State
	data, err := os.ReadFile(StatePath())
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(data, &state)
	return state, err
}

// Remove deletes StatePath(). It is not an error if the file is already
// gone.
func Remove() error {
	err := os.Remove(StatePath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
