package vpn

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/jszwec/csvutil"
	"github.com/rs/zerolog/log"
	"golang.org/x/net/proxy"

	"github.com/davegallant/vpngate/pkg/util"
)

const (
	httpClientTimeout = 30 * time.Second
	dialTimeout       = 10 * time.Second
	fetchRetryDelay   = time.Second
	fetchRetryCount   = 5
	// maxListSize caps how much of the server list response is read, so
	// a misbehaving endpoint or proxy can't exhaust memory. The real list
	// is a few MB.
	maxListSize = 32 << 20
)

// vpnList is the URL of the vpngate server list API. It is a var so tests
// can point it at a local httptest.Server instead of the real endpoint.
var vpnList = "https://www.vpngate.net/api/iphone/"

// Server holds information about a vpn relay server
type Server struct {
	HostName          string `csv:"#HostName"`
	CountryLong       string `csv:"CountryLong"`
	CountryShort      string `csv:"CountryShort"`
	Score             int    `csv:"Score"`
	IPAddr            string `csv:"IP"`
	OpenVpnConfigData string `csv:"OpenVPN_ConfigData_Base64"`
	Ping              string `csv:"Ping"`
}

// parseVpnList parses the VPN server list from CSV format
func parseVpnList(serverList []byte) (*[]Server, error) {
	var servers []Server

	// Trim known invalid rows
	serverList = bytes.TrimPrefix(serverList, []byte("*vpn_servers\r\n"))
	serverList = bytes.TrimSuffix(serverList, []byte("*\r\n"))
	serverList = bytes.ReplaceAll(serverList, []byte(`\"`), []byte{})

	// Operator messages sometimes contain unescaped quotes in unquoted
	// fields, which a strict CSV reader rejects.
	r := csv.NewReader(bytes.NewReader(serverList))
	r.LazyQuotes = true

	dec, err := csvutil.NewDecoder(r)
	if err != nil {
		return nil, fmt.Errorf("unable to parse CSV: %w", err)
	}
	if err := dec.Decode(&servers); err != nil {
		return nil, fmt.Errorf("unable to parse CSV: %w", err)
	}

	for i := range servers {
		if alias, ok := countryAliases[servers[i].CountryLong]; ok {
			servers[i].CountryLong = alias
		}
	}

	return &servers, nil
}

// countryAliases maps vpngate.net's CountryLong values to more familiar
// country names.
var countryAliases = map[string]string{
	"Korea Republic of":  "South Korea",
	"Russian Federation": "Russia",
}

// baseTransport returns a copy of http.DefaultTransport so proxy
// configurations keep sane timeouts (TLS handshake, response header,
// idle connections) instead of a zero-value transport.
func baseTransport() *http.Transport {
	return http.DefaultTransport.(*http.Transport).Clone()
}

// createHTTPClient creates an HTTP client with optional proxy configuration
func createHTTPClient(httpProxy string, socks5Proxy string) (*http.Client, error) {
	if httpProxy != "" {
		proxyURL, err := url.Parse(httpProxy)
		if err != nil {
			return nil, fmt.Errorf("error parsing HTTP proxy %q: %w", httpProxy, err)
		}
		transport := baseTransport()
		transport.Proxy = http.ProxyURL(proxyURL)
		return &http.Client{
			Transport: transport,
			Timeout:   httpClientTimeout,
		}, nil
	}

	if socks5Proxy != "" {
		dialer, err := proxy.SOCKS5("tcp", socks5Proxy, nil, &net.Dialer{})
		if err != nil {
			return nil, fmt.Errorf("error creating SOCKS5 dialer: %w", err)
		}
		contextDialer, ok := dialer.(proxy.ContextDialer)
		if !ok {
			return nil, fmt.Errorf("SOCKS5 dialer does not support contexts")
		}

		// Bound the whole dial (proxy connection and SOCKS handshake):
		// the SOCKS dialer applies the context's deadline to both.
		transport := baseTransport()
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return contextDialer.DialContext(ctx, network, addr)
		}
		return &http.Client{
			Transport: transport,
			Timeout:   httpClientTimeout,
		}, nil
	}

	transport := baseTransport()
	transport.DialContext = (&net.Dialer{
		Timeout: dialTimeout,
	}).DialContext
	return &http.Client{
		Timeout:   httpClientTimeout,
		Transport: transport,
	}, nil
}

// ListOptions controls how the vpn server list is fetched.
type ListOptions struct {
	Refresh bool
	NoCache bool
}

// GetListWithOptions returns the list of vpn servers: from the cache
// while it is fresh, otherwise fetched from vpngate.net (and cached). If
// the fetch fails it falls back to an expired cached list, with a
// warning, rather than failing outright.
func GetListWithOptions(httpProxy string, socks5Proxy string, opts ListOptions) (*[]Server, error) {
	switch {
	case opts.NoCache:
		log.Info().Msg("Bypassing the vpn server list cache")
	case opts.Refresh:
		log.Info().Msg("Refreshing the vpn server list")
	case vpnListCacheIsExpired():
		log.Info().Msg("The vpn server list cache has expired")
	default:
		servers, err := getVpnListCache()
		if err == nil {
			return servers, nil
		}
		log.Info().Msg("Unable to retrieve vpn list from cache")
	}

	servers, err := fetchVpnList(httpProxy, socks5Proxy)
	if err != nil {
		if !opts.NoCache {
			if cached, cacheErr := getVpnListCache(); cacheErr == nil {
				log.Warn().Err(err).Msg("Unable to fetch the latest server list; using the cached list")
				return cached, nil
			}
		}
		return nil, err
	}

	if !opts.NoCache {
		if err := writeVpnListToCache(*servers); err != nil {
			log.Warn().Msgf("Unable to write servers to cache: %s", err)
		}
	}
	return servers, nil
}

// fetchVpnList downloads and parses the server list, retrying failures
// that another attempt might fix.
func fetchVpnList(httpProxy string, socks5Proxy string) (*[]Server, error) {
	log.Info().Msg("Fetching the latest server list")

	client, err := createHTTPClient(httpProxy, socks5Proxy)
	if err != nil {
		return nil, err
	}

	var servers *[]Server
	err = util.Retry(fetchRetryCount, fetchRetryDelay, func() error {
		resp, err := client.Get(vpnList)
		if err != nil {
			return err
		}
		defer func() {
			_ = resp.Body.Close()
		}()

		if resp.StatusCode != http.StatusOK {
			err := fmt.Errorf("unexpected status code when retrieving vpn list: %d", resp.StatusCode)
			// A client error won't go away on retry; a server error might.
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				return util.Permanent(err)
			}
			return err
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, maxListSize+1))
		if err != nil {
			return fmt.Errorf("unable to read stream: %w", err)
		}
		if len(body) > maxListSize {
			return util.Permanent(fmt.Errorf("vpn list is larger than %d bytes", maxListSize))
		}

		parsed, err := parseVpnList(body)
		if err != nil {
			return util.Permanent(err)
		}
		servers = parsed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return servers, nil
}
