package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

type V2Center struct {
	Runtime  *Runtime `mapstructure:"runtime"`
	HTTP     HTTP     `mapstructure:"http"`
	Database Database `mapstructure:"database"`
	Auth     V2Auth   `mapstructure:"auth"`
}

type V2Auth struct {
	Operators []V2Credential `mapstructure:"operators"`
	Products  []V2Credential `mapstructure:"products"`
	Workers   []V2Credential `mapstructure:"workers"`

	SourceKeys []V2Credential `mapstructure:"source_credentials"`
}

type V2Credential struct {
	Name   string `mapstructure:"name"`
	Token  string `mapstructure:"token"`
	Origin string `mapstructure:"origin"`
}

func LoadV2Center(path string) (V2Center, error) {
	var cfg V2Center
	if err := decode(path, &cfg, map[string]any{
		"http.listen":              "127.0.0.1:18080",
		"database.port":            5432,
		"database.tls_mode":        "verify-full",
		"database.max_connections": 8,
	}); err != nil {
		return cfg, err
	}
	if err := cfg.Runtime.Validate(); err != nil {
		return cfg, err
	}
	if err := validateCenterEndpoint(cfg.HTTP, cfg.Database); err != nil {
		return cfg, err
	}
	host, _, _ := net.SplitHostPort(cfg.HTTP.Listen)
	address, _ := netip.ParseAddr(host)
	if !address.IsLoopback() && !address.IsPrivate() && !address.IsUnspecified() {
		return cfg, errors.New("Harvest V2 http.listen must be loopback, private, or an explicitly isolated wildcard bind")
	}
	if len(cfg.Auth.Operators) == 0 {
		return cfg, errors.New("auth.operators must have at least one management credential")
	}
	seen := make(map[string]struct{})
	for role, credentials := range [][]V2Credential{cfg.Auth.Operators, cfg.Auth.Products, cfg.Auth.SourceKeys, cfg.Auth.Workers} {
		names := make(map[string]struct{})
		for _, credential := range credentials {
			nameValid := v2Name.MatchString(credential.Name)
			if role == 1 {
				key, region, ok := strings.Cut(credential.Name, "/")
				nameValid = ok && v2Name.MatchString(key) && (region == "cn" || region == "intl")
			}
			originValid := credential.Origin == ""
			if role == 2 {
				origin, err := url.Parse(credential.Origin)
				originValid = err == nil && origin.Hostname() != "" && (origin.Scheme == "http" || origin.Scheme == "https") &&
					origin.User == nil && (origin.Path == "" || origin.Path == "/") &&
					origin.RawQuery == "" && !origin.ForceQuery && origin.Fragment == ""
			}
			if !nameValid || !originValid || len(credential.Token) < 32 ||
				len(credential.Token) > 512 || strings.ContainsAny(credential.Token, " \t\r\n\x00") {
				return cfg, errors.New("invalid Harvest V2 credential name or token")
			}
			if _, duplicate := names[credential.Name]; duplicate {
				return cfg, errors.New("duplicate Harvest V2 credential name")
			}
			if _, duplicate := seen[credential.Token]; duplicate {
				return cfg, errors.New("Harvest V2 credentials must be distinct")
			}
			names[credential.Name] = struct{}{}
			seen[credential.Token] = struct{}{}
		}
	}
	return cfg, nil
}

var v2Name = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
