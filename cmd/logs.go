package cmd

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/davegallant/vpngate/pkg/daemon"
)

var (
	flagLogsFollow bool
	flagLogsLines  int
)

func init() {
	logsCmd.Flags().BoolVarP(&flagLogsFollow, "follow", "f", false, "follow the log as it's written")
	logsCmd.Flags().IntVarP(&flagLogsLines, "lines", "n", 0, "show only the last N lines (0 shows the whole file)")
	rootCmd.AddCommand(logsCmd)
}

var logsCmd = &cobra.Command{
	Use:   "logs",
	Short: "View the log for a background vpn connection started with 'connect -d'",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLogs(cmd.OutOrStdout(), daemon.LogPath(), flagLogsLines, flagLogsFollow)
	},
}

func runLogs(w io.Writer, path string, lines int, follow bool) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			_, err := fmt.Fprintln(w, "No daemon log yet; start one with 'connect -d'.")
			return err
		}
		// daemon.log is root-owned (openvpn itself requires root), so a
		// non-root invocation hits a permission error here rather than
		// "not exist" — report it plainly instead of a raw "permission
		// denied" error, matching status/disconnect.
		if os.IsPermission(err) {
			_, err := fmt.Fprintln(w, "Insufficient permissions to read the daemon log (try with sudo).")
			return err
		}
		return err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if lines > 0 {
		data = []byte(lastLines(data, lines))
	}
	if len(data) > 0 {
		if _, err := w.Write(data); err != nil {
			return err
		}
		if !bytes.HasSuffix(data, []byte("\n")) {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
	}

	if !follow {
		return nil
	}
	// Carry on from where the read above stopped, so nothing written in
	// between is missed.
	return followFile(w, f)
}

// followFile polls f for new content and writes it to w as it arrives,
// like `tail -f`, starting over from the top when the file is truncated
// (each new daemon starts a fresh log). It blocks until the read loop
// hits an error other than EOF (e.g. the caller is interrupted).
func followFile(w io.Writer, f *os.File) error {
	offset, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			offset += int64(len(line))
			if _, werr := io.WriteString(w, line); werr != nil {
				return werr
			}
		}
		if err == nil {
			continue
		}
		if err != io.EOF {
			return err
		}
		if info, serr := f.Stat(); serr == nil && info.Size() < offset {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			reader.Reset(f)
			offset = 0
			continue
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// lastLines returns the last n lines of data, joined with trailing
// newlines preserved.
func lastLines(data []byte, n int) string {
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n") + "\n"
}
