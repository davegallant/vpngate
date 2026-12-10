package vpn

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
)

// dataCiphers is the data-channel cipher list offered to the server.
// VPNGate hosts a mix of modern and legacy servers, so GCM comes first
// with CBC kept as a fallback for servers that only speak the older
// modes.
const dataCiphers = "AES-256-GCM:AES-128-GCM:AES-256-CBC:AES-128-CBC"

// shutdownGrace is how long Connect waits for openvpn to exit after
// interrupting it before killing it.
const shutdownGrace = 10 * time.Second

// ErrOpenVPNNotFound is returned when the openvpn binary can't be found.
var ErrOpenVPNNotFound = errors.New("openvpn is required, please install it")

// allowedDirectives is the allow-list of directives a server-supplied
// OpenVPN config may use. VPNGate configs come from volunteer-run
// servers and openvpn runs as root, so anything else is commented out
// rather than trusted: scripts and plugins, file writes (log, status,
// writepid), file reads that are sent to the server (auth-user-pass
// <file>), daemon, and so on. The configs VPNGate serves use only the
// first block; the second holds harmless tuning options a customized
// server template might add.
var allowedDirectives = map[string]bool{
	"auth": true, "cipher": true, "client": true, "dev": true, "nobind": true,
	"persist-key": true, "persist-tun": true, "proto": true, "remote": true,
	"resolv-retry": true, "verb": true,

	"connect-retry": true, "data-ciphers": true, "data-ciphers-fallback": true,
	"float": true, "fragment": true, "keepalive": true, "key-direction": true,
	"mssfix": true, "mute": true, "mute-replay-warnings": true, "ping": true,
	"ping-restart": true, "rcvbuf": true, "remote-cert-tls": true,
	"remote-random": true, "reneg-sec": true, "sndbuf": true, "tls-client": true,
	"tls-version-min": true, "tun-mtu": true,
}

// allowedBlocks are the inline <block>s a config may carry; their
// contents (PEM data) pass through untouched.
var allowedBlocks = map[string]bool{
	"ca": true, "cert": true, "key": true, "tls-auth": true, "tls-crypt": true,
}

// maxConfigLine is the longest config line SanitizeConfig accepts.
// OpenVPN reads config lines into a 256-byte buffer and, inside an inline
// block, splits longer lines silently — so a long line could hide a
// closing tag, and the directives after it, from a line-based check.
// Real lines are far shorter (PEM lines are 64 bytes).
const maxConfigLine = 250

// asciiSpace is the whitespace OpenVPN's parser skips (C isspace).
const asciiSpace = " \t\n\v\f\r"

// SanitizeConfig comments out every directive in an OpenVPN config that
// isn't on the allow-list, returning the sanitized config and the names
// of what it disabled (for logging). A directive passes only when
// written plainly — lowercase name, then a space, tab or end of line —
// because OpenVPN also accepts quoted or escaped names and a leading
// "--", which a looser check could miss. Comments, blank lines and the
// contents of allowed inline blocks pass through untouched. It rejects
// configs with NUL bytes, overlong lines or an unterminated block, which
// OpenVPN could read differently from this check.
func SanitizeConfig(config []byte) ([]byte, []string, error) {
	if bytes.IndexByte(config, 0) >= 0 {
		return nil, nil, errors.New("config contains NUL bytes")
	}

	var out bytes.Buffer
	var disabled []string
	block := "" // name of the allowed inline block we're inside, if any
	for i, line := range bytes.Split(config, []byte("\n")) {
		if i > 0 {
			out.WriteByte('\n')
		}
		if len(line) > maxConfigLine {
			return nil, nil, fmt.Errorf("config line %d is too long (%d bytes)", i+1, len(line))
		}

		if block != "" {
			// OpenVPN ends a block at the first line that starts with its
			// closing tag, ignoring the rest of that line.
			if bytes.HasPrefix(bytes.TrimLeft(line, asciiSpace), []byte("</"+block+">")) {
				block = ""
			}
			out.Write(line)
			continue
		}

		trimmed := bytes.Trim(line, asciiSpace)
		if len(trimmed) == 0 || trimmed[0] == '#' || trimmed[0] == ';' {
			out.Write(line)
			continue
		}
		if name, ok := blockName(trimmed); ok && allowedBlocks[name] {
			block = name
			out.Write(line)
			continue
		}
		if name, ok := directiveName(line); ok && allowedDirectives[name] {
			out.Write(line)
			continue
		}

		disabled = append(disabled, firstField(trimmed))
		out.WriteString("# vpngate disabled directive: ")
		out.Write(line)
	}
	if block != "" {
		return nil, nil, fmt.Errorf("config has an unterminated <%s> block", block)
	}
	return out.Bytes(), disabled, nil
}

// directiveName returns the directive a line starts with, if it's written
// plainly: [a-z0-9-] characters after optional spaces or tabs, followed by
// a space, a tab, or the end of the line.
func directiveName(line []byte) (string, bool) {
	line = bytes.TrimLeft(line, " \t")
	n := 0
	for n < len(line) && isNameByte(line[n]) {
		n++
	}
	rest := line[n:]
	if n == 0 || len(rest) > 0 && rest[0] != ' ' && rest[0] != '\t' && string(rest) != "\r" {
		return "", false
	}
	return string(line[:n]), true
}

// blockName returns the name of an inline block opening tag such as
// "<ca>".
func blockName(trimmed []byte) (string, bool) {
	if len(trimmed) < 3 || trimmed[0] != '<' || trimmed[len(trimmed)-1] != '>' {
		return "", false
	}
	name := trimmed[1 : len(trimmed)-1]
	for _, c := range name {
		if !isNameByte(c) {
			return "", false
		}
	}
	return string(name), true
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
}

// firstField returns a line's first word, shortened, for log messages.
func firstField(trimmed []byte) string {
	if i := bytes.IndexAny(trimmed, asciiSpace); i >= 0 {
		trimmed = trimmed[:i]
	}
	if len(trimmed) > 32 {
		trimmed = trimmed[:32]
	}
	return fmt.Sprintf("%q", trimmed)
}

// OpenVPNConfig decodes the server's OpenVPN config and runs it through
// SanitizeConfig, logging any directives it disabled.
func (s Server) OpenVPNConfig() ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(s.OpenVpnConfigData)
	if err != nil {
		return nil, fmt.Errorf("decoding the config for %s: %w", s.HostName, err)
	}
	config, disabled, err := SanitizeConfig(decoded)
	if err != nil {
		return nil, fmt.Errorf("rejecting the config for %s: %w", s.HostName, err)
	}
	if len(disabled) > 0 {
		log.Warn().Msgf("disabled directives in the config for %s: %s", s.HostName, strings.Join(disabled, ", "))
	}
	return config, nil
}

// executablePath returns the platform-specific path to the openvpn
// binary.
func executablePath() string {
	if runtime.GOOS == "windows" {
		hardcoded := `C:\Program Files\OpenVPN\bin\openvpn.exe`
		if _, err := os.Stat(hardcoded); err == nil {
			return hardcoded
		}
		// Custom install location — fall through to PATH lookup.
	}
	return "openvpn"
}

// openvpnArgs builds openvpn's arguments. --script-security 1 comes after
// --config so it overrides whatever the config sets: even a directive
// SanitizeConfig let through couldn't run a user-defined script.
func openvpnArgs(configPath string, extra ...string) []string {
	args := []string{
		"--verb", "4",
		"--config", configPath,
		"--data-ciphers", dataCiphers,
		"--script-security", "1",
	}
	return append(args, extra...)
}

// startError turns a missing binary into ErrOpenVPNNotFound.
func startError(err error) error {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return ErrOpenVPNNotFound
	}
	return err
}

// Connect runs openvpn against configPath and blocks until it exits,
// logging its output line by line at debug level. Cancelling ctx asks
// openvpn to shut down cleanly (an interrupt, so it can remove its
// routes) and kills it if it hasn't exited within shutdownGrace.
func Connect(ctx context.Context, configPath string) error {
	cmd := exec.CommandContext(ctx, executablePath(), openvpnArgs(configPath)...)
	cmd.Cancel = func() error {
		// Interrupts aren't supported on Windows: kill instead.
		if err := cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = shutdownGrace

	out := &lineLogger{}
	cmd.Stdout, cmd.Stderr = out, out
	log.Debug().Strs("command", cmd.Args).Msg("Executing command")

	if err := cmd.Start(); err != nil {
		return startError(err)
	}
	err := cmd.Wait()
	out.flush()
	return err
}

// ConnectDetached starts openvpn with its management interface on
// managementAddr, protected by the password in passwordFile, detached via
// sysProcAttr so it outlives the calling process, writing its combined
// output to logWriter. It returns once the process has started; callers
// wait on the returned *exec.Cmd to learn when it exits.
func ConnectDetached(configPath, managementAddr, passwordFile string, logWriter io.Writer, sysProcAttr *syscall.SysProcAttr) (*exec.Cmd, error) {
	host, port, err := net.SplitHostPort(managementAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid management address %q: %w", managementAddr, err)
	}

	cmd := exec.Command(executablePath(), openvpnArgs(configPath, "--management", host, port, passwordFile)...)
	cmd.Stdout = logWriter
	cmd.Stderr = logWriter
	cmd.SysProcAttr = sysProcAttr

	if err := cmd.Start(); err != nil {
		return nil, startError(err)
	}
	return cmd, nil
}

// lineLogger is an io.Writer that logs each complete line written to it
// at debug level.
type lineLogger struct {
	mu  sync.Mutex
	buf []byte
}

func (l *lineLogger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		log.Debug().Msg(string(bytes.TrimRight(l.buf[:i], "\r")))
		l.buf = l.buf[i+1:]
	}
}

// flush logs a final line that didn't end in a newline.
func (l *lineLogger) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		log.Debug().Msg(string(l.buf))
		l.buf = nil
	}
}
