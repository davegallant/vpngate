package vpn

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestConnectDetached starts a stub openvpn and checks its arguments.
func TestConnectDetached(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ConnectDetached resolves an absolute openvpn.exe path on windows; not fakeable via PATH")
	}

	dir := t.TempDir()
	stub := filepath.Join(dir, "openvpn")
	argsFile := filepath.Join(dir, "args.txt")
	script := "#!/bin/sh\necho \"$@\" > \"" + argsFile + "\"\n"
	assert.NoError(t, os.WriteFile(stub, []byte(script), 0o755))

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var log bytes.Buffer
	configPath := filepath.Join(dir, "config.ovpn")
	cmd, err := ConnectDetached(configPath, "127.0.0.1:12345", "/pw", &log, nil)
	assert.NoError(t, err)
	assert.NoError(t, cmd.Wait())

	args, err := os.ReadFile(argsFile)
	assert.NoError(t, err)
	// --script-security must come after --config so it overrides it.
	assert.Contains(t, string(args), "--config "+configPath+" --data-ciphers "+dataCiphers+" --script-security 1")
	assert.Contains(t, string(args), "--management 127.0.0.1 12345 /pw")
}

// TestConnectDetachedMissingExecutable reports ErrOpenVPNNotFound.
func TestConnectDetachedMissingExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ConnectDetached resolves an absolute openvpn.exe path on windows")
	}
	t.Setenv("PATH", t.TempDir())

	_, err := ConnectDetached("config.ovpn", "127.0.0.1:12345", "/pw", &bytes.Buffer{}, nil)
	assert.ErrorIs(t, err, ErrOpenVPNNotFound)
}

// TestConnectCancel interrupts openvpn when the context is cancelled.
func TestConnectCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell-script stub")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "interrupted")
	script := "#!/bin/sh\ntrap 'touch \"" + marker + "\"; exit 0' INT\nwhile :; do sleep 0.05; done\n"
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "openvpn"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_ = Connect(ctx, filepath.Join(dir, "config.ovpn"))
	assert.Less(t, time.Since(start), shutdownGrace)
	assert.FileExists(t, marker)
}

// TestSanitizeConfig keeps allowed directives and comments out the rest.
func TestSanitizeConfig(t *testing.T) {
	config := []byte("client\r\n" +
		"dev tun\n" +
		"remote vpn.example.com 1194\n" +
		"up /etc/openvpn/update-resolv-conf\n" +
		"plugin /usr/lib/openvpn/plugins/openvpn-plugin-auth-pam.so login\n" +
		"script-security 2\n" +
		"log /etc/passwd\n" +
		"auth-user-pass /etc/shadow\n" +
		"# up is commented out here\n" +
		";down also commented\n" +
		"<ca>\n-----BEGIN CERTIFICATE-----\nup and away\n-----END CERTIFICATE-----\n</ca>\n")

	sanitized, disabled, err := SanitizeConfig(config)
	assert.NoError(t, err)

	assert.Equal(t, []string{`"up"`, `"plugin"`, `"script-security"`, `"log"`, `"auth-user-pass"`}, disabled)
	out := string(sanitized)
	assert.Contains(t, out, "# vpngate disabled directive: up /etc/openvpn/update-resolv-conf\n")
	assert.Contains(t, out, "# vpngate disabled directive: log /etc/passwd\n")
	// Comments, allowed directives and block contents pass through.
	assert.Contains(t, out, "client\r\ndev tun\nremote vpn.example.com 1194\n")
	assert.Contains(t, out, "# up is commented out here\n;down also commented\n")
	assert.Contains(t, out, "<ca>\n-----BEGIN CERTIFICATE-----\nup and away\n")
}

// TestSanitizeConfigBypasses disables directives written in the other
// forms OpenVPN accepts: a leading "--", quotes, escapes, odd whitespace.
func TestSanitizeConfigBypasses(t *testing.T) {
	for _, line := range []string{
		"--up /tmp/x",
		"--script-security 2",
		`"up" /tmp/x`,
		`'up' /tmp/x`,
		`u\p /tmp/x`,
		"up\v/tmp/x",
		"up\f/tmp/x",
		"\vup /tmp/x",
		"UP /tmp/x",
		"<up>",
		"remote\v1.2.3.4",
	} {
		t.Run(line, func(t *testing.T) {
			sanitized, disabled, err := SanitizeConfig([]byte("client\n" + line + "\n"))
			assert.NoError(t, err)
			assert.Len(t, disabled, 1)
			assert.Contains(t, string(sanitized), "# vpngate disabled directive: "+line)
		})
	}
}

// TestSanitizeConfigBlocks follows OpenVPN's rules for inline blocks.
func TestSanitizeConfigBlocks(t *testing.T) {
	// OpenVPN ends a block at a line that merely starts with the closing
	// tag, so what follows is a directive again.
	sanitized, disabled, err := SanitizeConfig([]byte("<ca>\nAAAA\n</ca>junk\nup /tmp/x\n"))
	assert.NoError(t, err)
	assert.Equal(t, []string{`"up"`}, disabled)
	assert.Contains(t, string(sanitized), "# vpngate disabled directive: up /tmp/x")

	// Blocks that aren't allowed don't hide their contents.
	_, disabled, err = SanitizeConfig([]byte("<connection>\nremote 1.2.3.4\nup /tmp/x\n</connection>\n"))
	assert.NoError(t, err)
	assert.Equal(t, []string{`"<connection>"`, `"up"`, `"</connection>"`}, disabled)
}

// TestSanitizeConfigRejects refuses configs OpenVPN could read
// differently from the line-by-line check.
func TestSanitizeConfigRejects(t *testing.T) {
	for name, config := range map[string]string{
		// OpenVPN splits long lines inside a block, which could hide a
		// closing tag after byte 255.
		"long line":    "<ca>\n" + strings.Repeat("A", 255) + "</ca>\nup /tmp/x\n</ca>\n",
		"NUL byte":     "client\x00\nup /tmp/x\n",
		"unterminated": "<ca>\nAAAA\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := SanitizeConfig([]byte(config))
			assert.Error(t, err)
		})
	}
}

// TestSanitizeConfigFixture leaves every real VPNGate config untouched, so
// the allow-list doesn't break real servers.
func TestSanitizeConfigFixture(t *testing.T) {
	dat, err := os.ReadFile("../../test_data/vpn_list.csv")
	assert.NoError(t, err)
	servers, err := parseVpnList(dat)
	assert.NoError(t, err)

	for _, s := range *servers {
		decoded, err := base64.StdEncoding.DecodeString(s.OpenVpnConfigData)
		assert.NoError(t, err)
		sanitized, disabled, err := SanitizeConfig(decoded)
		assert.NoError(t, err, s.HostName)
		assert.Empty(t, disabled, s.HostName)
		assert.Equal(t, decoded, sanitized, s.HostName)
	}
}
