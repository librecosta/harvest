package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/librecosta/harvest/internal/egress"
)

type V2Worker struct {
	Name            string         `mapstructure:"name"`
	Center          V2WorkerCenter `mapstructure:"center"`
	HTTP            HTTP           `mapstructure:"http"`
	Concurrency     int            `mapstructure:"concurrency"`
	Egress          egress.Config  `mapstructure:"egress"`
	SteamCatalogKey string         `mapstructure:"steam_catalog_key"`
	StateFile       string         `mapstructure:"state_file"`
}

type V2WorkerCenter struct {
	URL   string `mapstructure:"url"`
	Token string `mapstructure:"token"`
}

func LoadV2Worker(path string) (V2Worker, error) {
	var cfg V2Worker
	if err := decode(path, &cfg, map[string]any{
		"http.listen": "127.0.0.1:18083",
		"concurrency": 4,
	}); err != nil {
		return cfg, err
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	if cfg.StateFile == "" {
		cfg.StateFile = filepath.Join(filepath.Dir(path), ".harvest", "worker-"+cfg.Name+"-cooldowns.json")
	}
	cfg.Center.URL = strings.TrimSuffix(cfg.Center.URL, "/")
	return cfg, nil
}

func (cfg V2Worker) Validate() error {
	if !v2Name.MatchString(cfg.Name) || cfg.Concurrency < 1 || cfg.Concurrency > 32 {
		return errors.New("worker name or concurrency is invalid")
	}
	u, err := url.Parse(cfg.Center.URL)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || strings.Contains(cfg.Center.URL, "#") {
		return errors.New("center.url must identify the Center HTTP origin")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !PrivateControlHost(u.Hostname())) {
		return errors.New("center.url requires HTTPS or a private address")
	}
	if u.Port() != "" || strings.HasSuffix(u.Host, ":") {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return errors.New("center.url port must be from 1 to 65535")
		}
	}
	if !workerToken(cfg.Center.Token, 32, 512) ||
		(cfg.SteamCatalogKey != "" && !workerToken(cfg.SteamCatalogKey, 1, 512)) {
		return errors.New("worker or Steam Catalog credential is invalid")
	}
	if cfg.StateFile != "" && (!strings.EqualFold(filepath.Ext(cfg.StateFile), ".json") ||
		strings.ContainsRune(cfg.StateFile, 0)) {
		return errors.New("worker state_file must name a JSON file")
	}
	listenHost, portText, listenErr := net.SplitHostPort(cfg.HTTP.Listen)
	ip, ipErr := netip.ParseAddr(listenHost)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if listenErr != nil || ipErr != nil || ip.Zone() != "" || portErr != nil || port == 0 ||
		(!ip.IsPrivate() && !ip.IsLoopback() && !ip.IsUnspecified()) {
		return errors.New("worker http.listen must be a loopback, private, or wildcard IP and port")
	}
	if len(cfg.Egress.Profiles) == 0 {
		return errors.New("worker requires at least one egress profile")
	}
	if err := validateEgress(cfg.Egress); err != nil {
		return err
	}
	for _, profile := range cfg.Egress.Profiles {
		if (profile.Mode == egress.Direct || profile.AllowDirect) && profile.DirectRegion == "" {
			return errors.New("worker direct paths require a region")
		}
	}
	for _, path := range cfg.Egress.Endpoints {
		if path.Region == "" {
			return errors.New("worker proxy paths require a region")
		}
	}
	return nil
}

// PrivateControlHost allows private IPs or simple service labels for explicit
// cleartext control connections. The transport still checks the pinned dial IP.
func PrivateControlHost(name string) bool {
	if ip, err := netip.ParseAddr(name); err == nil {
		ip = ip.Unmap()
		return ip.Zone() == "" && (ip.IsLoopback() || ip.IsPrivate() || tailnetAddresses.Contains(ip))
	}
	return v2Name.MatchString(name) && !strings.ContainsRune(name, '_') && !strings.HasSuffix(name, "-")
}

var tailnetAddresses = netip.MustParsePrefix("100.64.0.0/10")

func workerToken(value string, minSize, maxSize int) bool {
	return len(value) >= minSize && len(value) <= maxSize &&
		strings.IndexFunc(value, func(r rune) bool { return r < '!' || r > '~' }) == -1
}
