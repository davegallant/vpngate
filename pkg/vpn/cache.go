package vpn

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"github.com/davegallant/vpngate/pkg/util"
)

const serverCachefile = "servers.json"

// CacheDir returns the directory used for vpngate cache files,
// ~/.vpngate/cache. Running as root, it uses root's home directory from
// the account database rather than $HOME: sudo can keep the invoking
// user's $HOME, and root's openvpn shouldn't run configs from a cache
// that user, or anything running as them, can rewrite.
func CacheDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if os.Geteuid() == 0 {
		if u, uerr := user.Current(); uerr == nil && u.HomeDir != "" {
			homeDir, err = u.HomeDir, nil
		}
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(homeDir, ".vpngate", "cache"), nil
}

func cacheFilePath() (string, error) {
	cacheDir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, serverCachefile), nil
}

func getVpnListCache() (*[]Server, error) {
	cacheFile, err := cacheFilePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(cacheFile)
	if err != nil {
		return nil, err
	}

	var servers []Server
	if err := json.Unmarshal(data, &servers); err != nil {
		return nil, err
	}
	return &servers, nil
}

// ClearCache removes cached vpngate data.
func ClearCache() error {
	cacheDir, err := CacheDir()
	if err != nil {
		return err
	}
	return os.RemoveAll(cacheDir)
}

func writeVpnListToCache(servers []Server) error {
	cacheFile, err := cacheFilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o700); err != nil {
		return err
	}

	data, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	return util.WriteFileAtomic(cacheFile, data, 0o600)
}

func vpnListCacheIsExpired() bool {
	cacheFile, err := cacheFilePath()
	if err != nil {
		return true
	}
	info, err := os.Stat(cacheFile)
	if err != nil {
		return true
	}
	return time.Since(info.ModTime()) > 24*time.Hour
}
