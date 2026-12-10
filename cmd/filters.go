package cmd

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/davegallant/vpngate/pkg/vpn"
)

const (
	outputTable = "table"
	outputJSON  = "json"
	outputCSV   = "csv"
)

var (
	flagProxy       string
	flagSocks5Proxy string
	flagCountry     string
	flagMaxPing     int
	flagMinScore    int
	flagSort        string
	flagOutput      string
	flagRefresh     bool
	flagNoCache     bool
)

// addServerListFlags registers the flags shared by commands that fetch
// and filter the server list; verb completes "refresh the vpn server list
// cache before ...".
func addServerListFlags(cmd *cobra.Command, verb string) {
	fs := cmd.Flags()
	fs.StringVarP(&flagProxy, "proxy", "p", "", "provide a http/https proxy server to make requests through (i.e. http://127.0.0.1:8080)")
	fs.StringVarP(&flagSocks5Proxy, "socks5", "s", "", "provide a socks5 proxy server to make requests through (i.e. 127.0.0.1:1080)")
	fs.StringVar(&flagCountry, "country", "", "filter by country name or country code (i.e. Japan or jp)")
	fs.IntVar(&flagMaxPing, "max-ping", 0, "filter out servers with ping higher than this value")
	fs.IntVar(&flagMinScore, "min-score", 0, "filter out servers with score lower than this value")
	fs.BoolVar(&flagRefresh, "refresh", false, "refresh the vpn server list cache before "+verb)
	fs.BoolVar(&flagNoCache, "no-cache", false, "do not read from or write to the vpn server list cache")
}

// getServerList fetches the server list with the shared list flags.
func getServerList() (*[]vpn.Server, error) {
	return vpn.GetListWithOptions(flagProxy, flagSocks5Proxy, vpn.ListOptions{Refresh: flagRefresh, NoCache: flagNoCache})
}

func filterServers(servers *[]vpn.Server) *[]vpn.Server {
	filtered := make([]vpn.Server, 0, len(*servers))

	for _, server := range *servers {
		if flagMinScore > 0 && server.Score < flagMinScore {
			continue
		}

		if flagMaxPing > 0 {
			ping, err := strconv.Atoi(server.Ping)
			if err != nil || ping > flagMaxPing {
				continue
			}
		}

		filtered = append(filtered, server)
	}

	if country := strings.ToLower(flagCountry); country != "" {
		// Prefer exact matches on the country code or full name:
		// substring matching makes "--country us" match "russia".
		matched := filterByCountry(filtered, func(s vpn.Server) bool {
			return strings.ToLower(s.CountryShort) == country || strings.ToLower(s.CountryLong) == country
		})
		if len(matched) == 0 {
			matched = filterByCountry(filtered, func(s vpn.Server) bool {
				return strings.Contains(strings.ToLower(s.CountryLong), country)
			})
		}
		return &matched
	}

	return &filtered
}

func filterByCountry(servers []vpn.Server, match func(vpn.Server) bool) []vpn.Server {
	matched := make([]vpn.Server, 0)
	for _, server := range servers {
		if match(server) {
			matched = append(matched, server)
		}
	}
	return matched
}

// serverSorts holds the --sort keys (besides none) and their orderings.
var serverSorts = map[string]func(a, b vpn.Server) int{
	"score":    func(a, b vpn.Server) int { return cmp.Compare(b.Score, a.Score) },
	"ping":     func(a, b vpn.Server) int { return cmp.Compare(pingSortValue(a.Ping), pingSortValue(b.Ping)) },
	"country":  func(a, b vpn.Server) int { return strings.Compare(a.CountryLong, b.CountryLong) },
	"hostname": func(a, b vpn.Server) int { return strings.Compare(a.HostName, b.HostName) },
}

func sortServers(servers *[]vpn.Server) {
	if compare, ok := serverSorts[strings.ToLower(flagSort)]; ok {
		slices.SortStableFunc(*servers, compare)
	}
}

func pingSortValue(ping string) int {
	value, err := strconv.Atoi(ping)
	if err != nil {
		return math.MaxInt
	}
	return value
}

func writeServersJSON(servers *[]vpn.Server) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(servers)
}

func writeServersCSV(servers *[]vpn.Server) error {
	writer := csv.NewWriter(os.Stdout)
	defer writer.Flush()

	if err := writer.Write([]string{"HostName", "CountryLong", "CountryShort", "IP", "Ping", "Score"}); err != nil {
		return err
	}

	for _, server := range *servers {
		if err := writer.Write([]string{server.HostName, server.CountryLong, server.CountryShort, server.IPAddr, server.Ping, strconv.Itoa(server.Score)}); err != nil {
			return err
		}
	}

	return writer.Error()
}

func validateSortFlag() error {
	sortKey := strings.ToLower(flagSort)
	if _, ok := serverSorts[sortKey]; ok || sortKey == "" || sortKey == "none" {
		return nil
	}
	return fmt.Errorf("invalid sort %q: must be one of none, score, ping, country, hostname", flagSort)
}

func validateOutputFlag() error {
	switch strings.ToLower(flagOutput) {
	case outputTable, outputJSON, outputCSV:
		return nil
	default:
		return fmt.Errorf("invalid output %q: must be one of table, json, csv", flagOutput)
	}
}
