package cmd

import (
	"os"
	"strconv"
	"strings"

	tw "github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(listCmd)
	addServerListFlags(listCmd, "listing")
	listCmd.Flags().StringVar(&flagSort, "sort", "none", "sort by one of none, score, ping, country, hostname")
	listCmd.Flags().StringVarP(&flagOutput, "output", "o", outputTable, "output format: table, json, csv")
}

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List all available vpn servers",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := validateSortFlag(); err != nil {
			return err
		}
		if err := validateOutputFlag(); err != nil {
			return err
		}

		vpnServers, err := getServerList()
		if err != nil {
			return err
		}

		vpnServers = filterServers(vpnServers)
		sortServers(vpnServers)

		switch strings.ToLower(flagOutput) {
		case outputJSON:
			return writeServersJSON(vpnServers)
		case outputCSV:
			return writeServersCSV(vpnServers)
		}

		table := tw.NewWriter(os.Stdout)
		table.Header([]string{"#", "HostName", "Country", "Ping", "Score"})

		for i, v := range *vpnServers {
			if err := table.Append([]string{strconv.Itoa(i + 1), v.HostName, v.CountryLong, v.Ping, strconv.Itoa(v.Score)}); err != nil {
				return err
			}
		}
		return table.Render()
	},
}
