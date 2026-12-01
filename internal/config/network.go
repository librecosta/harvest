package config

import (
	"errors"
	"net/url"

	"strings"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/provider"
)

func region(s string) bool {
	return s == "" || (len(s) <= 16 && provider.Identifier(s))
}

func validateEgress(c egress.Config) error {
	if len(c.Profiles) > 8 || len(c.Endpoints) > 16 {
		return errors.New("too many worker egress profiles or endpoints")
	}
	endpoints := make(map[string]bool)
	for _, endpoint := range c.Endpoints {
		u, err := url.Parse(endpoint.URL)
		if err != nil || !egress.ProxyKind(u.Scheme) || !egress.ValidHostPort(u) || u.Port() == "" ||
			u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery ||
			strings.Contains(endpoint.URL, "#") ||
			!provider.Identifier(endpoint.ID) || endpoint.ID == egress.Direct || endpoints[endpoint.ID] ||
			!region(endpoint.Region) || endpoint.Concurrency < 1 || endpoint.Concurrency > 16 ||
			endpoint.CooldownSeconds < 2 || endpoint.CooldownSeconds > 300 ||
			endpoint.BytesPerMinute < 32<<10 || endpoint.BytesPerMinute > 1<<30 ||
			(endpoint.HealthTarget != "" && endpoint.HealthTarget != u.Host) {
			return errors.New("invalid or duplicate worker egress endpoint")
		}
		if u.User != nil {
			password, ok := u.User.Password()
			user := u.User.Username()
			if !ok || len(user) == 0 || len(user) > 128 || len(password) == 0 || len(password) > 128 ||
				strings.ContainsAny(user+password, "\r\n\x00") || strings.ContainsRune(user, ':') {
				return errors.New("invalid worker proxy credentials")
			}
		}
		endpoints[endpoint.ID] = true
	}
	names := make(map[string]bool)
	paths := 0
	for _, profile := range c.Profiles {
		if !provider.Identifier(profile.Name) || names[profile.Name] || !egress.Mode(profile.Mode) ||
			!region(profile.DirectRegion) || !identifiers(profile.Endpoints) ||
			(profile.Mode != egress.PreferProxy && profile.AllowDirect) ||
			(profile.Mode == egress.Direct && len(profile.Endpoints) != 0) ||
			(profile.Mode != egress.Direct && len(profile.Endpoints) == 0) ||
			(profile.Mode != egress.Direct && !profile.AllowDirect && profile.DirectRegion != "") {
			return errors.New("invalid or duplicate worker egress profile")
		}
		names[profile.Name] = true
		paths += len(profile.Endpoints)
		if profile.Mode == egress.Direct || profile.AllowDirect {
			paths++
		}
		for _, id := range profile.Endpoints {
			if !endpoints[id] {
				return errors.New("worker profile references an unknown endpoint")
			}
		}
	}
	if paths > egress.MaxPaths {
		return errors.New("too many worker egress paths")
	}
	return nil
}
