package vpn

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestGetListWithOptions fetches and parses a local fixture served over
// HTTP, exercising the same code path as a real fetch without depending on
// vpngate.net being reachable.
func TestGetListWithOptions(t *testing.T) {
	dat, err := os.ReadFile("../../test_data/vpn_list.csv")
	assert.NoError(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(dat)
	}))
	defer server.Close()

	originalVpnList := vpnList
	vpnList = server.URL
	defer func() { vpnList = originalVpnList }()

	servers, err := GetListWithOptions("", "", ListOptions{NoCache: true})
	assert.NoError(t, err)
	assert.Equal(t, 98, len(*servers))
}

// TestParseVpnList parses a local copy of vpn list csv
func TestParseVpnList(t *testing.T) {
	dat, err := os.ReadFile("../../test_data/vpn_list.csv")
	assert.NoError(t, err)

	servers, err := parseVpnList(dat)
	assert.NoError(t, err)

	assert.Equal(t, len(*servers), 98)

	assert.Equal(t, (*servers)[0].CountryLong, "Japan")
	assert.Equal(t, (*servers)[0].CountryShort, "jp")
	assert.Equal(t, (*servers)[0].HostName, "public-vpn-227")
	assert.Equal(t, (*servers)[0].Ping, "13")
	assert.Equal(t, (*servers)[0].Score, 2086924)

	for _, s := range *servers {
		assert.NotEqual(t, "Korea Republic of", s.CountryLong, "CountryLong should be aliased to South Korea")
	}
}

// TestParseVpnListBareQuotes parses a row whose unquoted Message field contains bare quotes.
func TestParseVpnListBareQuotes(t *testing.T) {
	dat := []byte("*vpn_servers\r\n" +
		"#HostName,IP,Score,Ping,Speed,CountryLong,CountryShort,NumVpnSessions,Uptime,TotalUsers,TotalTraffic,LogType,Operator,Message,OpenVPN_ConfigData_Base64\r\n" +
		"public-vpn-1,1.2.3.4,100,10,1000,Japan,JP,1,1,1,1,2weeks,Op,Hello,YQ==\r\n" +
		"2i6,103.152.178.63,1409289,21,32856872,Japan,JP,142,1,1,1,2weeks,DNC,We recommend connectiong using \"vpngate.dnc.ne.jp\",YQ==\r\n" +
		"*\r\n")

	servers, err := parseVpnList(dat)
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, len(*servers), 2)
	assert.Equal(t, (*servers)[1].IPAddr, "103.152.178.63")
	assert.Equal(t, (*servers)[1].OpenVpnConfigData, "YQ==")
}
