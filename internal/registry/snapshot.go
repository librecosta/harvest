package registry

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/provider"
)

const (
	syncOK                    = "ok"
	syncCredentialUnavailable = "credential_unavailable"
	syncRequestFailed         = "request_failed"
	syncInvalidSnapshot       = "invalid_snapshot"
	syncInvalidMember         = "invalid_member"
	syncSnapshotTooLarge      = "snapshot_too_large"
	maxSnapshotSize           = 8 << 20
	maxSnapshotMembers        = 100_000
)

var (
	snapshotProviders = provider.Builtins()
	serviceLabel      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	bearerToken       = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

type snapshotClient struct {
	privateHTTP *http.Client
	secureHTTP  *http.Client
}

func newSnapshotClient() snapshotClient {
	return snapshotClient{privateHTTP: newHTTPClient(true), secureHTTP: newHTTPClient(false)}
}

func newHTTPClient(cleartext bool) *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	if cleartext {
		dialer.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil || !config.PrivateControlHost(host) {
				return errors.New("product source HTTP requires a private address")
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    3 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			IdleConnTimeout:        30 * time.Second,
			MaxIdleConns:           8,
			DisableCompression:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func validEndpoint(raw string) bool {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawPath != "" || strings.HasSuffix(u.Host, ":") ||
		(u.Scheme != "https" && u.Scheme != "http") || u.String() != raw {
		return false
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return false
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		if u.Scheme == "http" {
			return config.PrivateControlHost(host)
		}
		return ip.Zone() == "" && (ip.Unmap().IsLoopback() || ip.Unmap().IsGlobalUnicast())
	}
	if len(host) > 253 || (u.Scheme == "http" && strings.Contains(host, ".")) {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !serviceLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validCredential(value string) bool {
	return len(value) <= 512 && bearerToken.MatchString(value)
}

// A snapshot is a single unpaged v1 document with exactly one Provider-owned
// array. Empty arrays are authoritative. Unknown fields (including pagination
// markers), duplicate fields, and any invalid member invalidate the entire set.
func (c snapshotClient) snapshot(ctx context.Context, name, endpoint, credential string) ([]string, string) {
	if !validEndpoint(endpoint) {
		return nil, syncRequestFailed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, syncRequestFailed
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Authorization", "Bearer "+credential)
	client := c.secureHTTP
	if req.URL.Scheme == "http" {
		client = c.privateHTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, syncRequestFailed
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, syncRequestFailed
	}
	mediaType, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	enc := resp.Header.Get("Content-Encoding")
	if mediaErr != nil || mediaType != "application/json" || (enc != "" && enc != "identity") {
		return nil, syncInvalidSnapshot
	}
	if resp.ContentLength > maxSnapshotSize {
		return nil, syncSnapshotTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotSize+1))
	if err != nil {
		return nil, syncRequestFailed
	}
	return decodeSnapshot(name, body)
}

func decodeSnapshot(name string, body []byte) ([]string, string) {
	if len(body) > maxSnapshotSize {
		return nil, syncSnapshotTooLarge
	}
	var values []*string
	var resource string
	switch name {
	case "steam":
		var in struct {
			AppIDs []*string `json:"app_ids"`
		}
		if err := json.Unmarshal(body, &in, json.RejectUnknownMembers(true)); err != nil {
			return nil, syncInvalidSnapshot
		}
		values, resource = in.AppIDs, "app"
	case "web":
		var in struct {
			URLs []*string `json:"urls"`
		}
		if err := json.Unmarshal(body, &in, json.RejectUnknownMembers(true)); err != nil {
			return nil, syncInvalidSnapshot
		}
		values, resource = in.URLs, "origin"
	default:
		return nil, syncInvalidSnapshot
	}
	if values == nil {
		return nil, syncInvalidSnapshot
	}
	if len(values) > maxSnapshotMembers {
		return nil, syncSnapshotTooLarge
	}
	normalize := resourceNormalizer(name, resource)
	if normalize == nil {
		return nil, syncInvalidSnapshot
	}
	keys := make([]string, 0, len(values))
	for _, input := range values {
		if input == nil || len(*input) > 1024 {
			return nil, syncInvalidMember
		}
		key, err := normalize(*input)
		if err != nil || (name == "steam" && key != *input) {
			return nil, syncInvalidMember
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys), syncOK
}

func resourceNormalizer(name, resource string) func(string) (string, error) {
	for _, manifest := range snapshotProviders {
		if manifest.Name == name {
			for _, entry := range manifest.Resources {
				if entry.Name == resource {
					return entry.Normalize
				}
			}
		}
	}
	return nil
}
