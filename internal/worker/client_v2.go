package worker

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/protocol"
)

const (
	centerRequestTimeout = 8 * time.Second
	maxCenterResponse    = 256 << 10
)

var (
	errCenterTransport = errors.New("worker Center request failed")
	errCenterResponse  = errors.New("worker Center response is invalid")
)

type workerClient struct {
	http  *http.Client
	base  string
	token string
}

func newWorkerClient(cfg config.V2WorkerCenter) *workerClient {
	dialer := &net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}
	base, _ := url.Parse(cfg.URL)
	if base != nil && base.Scheme == "http" {
		dialer.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			ip, parseErr := netip.ParseAddr(host)
			if err != nil || parseErr != nil || !config.PrivateControlHost(ip.String()) {
				return errCenterTransport
			}
			return nil
		}
	}
	return &workerClient{
		base: strings.TrimSuffix(cfg.URL, "/"), token: cfg.Token,
		http: &http.Client{
			Timeout:       centerRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext:       dialer.DialContext,
				ForceAttemptHTTP2: true, TLSHandshakeTimeout: 3 * time.Second, MaxResponseHeaderBytes: 16 << 10,
				MaxIdleConns: 4, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second,
			},
		},
	}
}

func (c *workerClient) request(ctx context.Context, path string, in, out any) (int, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, errCenterResponse
	}
	return c.send(ctx, path, body, out)
}

func (c *workerClient) send(ctx context.Context, path string, body []byte, out any) (int, error) {
	if path == protocol.ResultsPath && len(body) > protocol.MaxResultBody {
		return 0, errCenterResponse
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, errCenterTransport
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return 0, errCenterTransport
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, errCenterResponse
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxCenterResponse+1))
	if err != nil || len(raw) > maxCenterResponse ||
		json.Unmarshal(raw, out, json.RejectUnknownMembers(true)) != nil {
		return res.StatusCode, errCenterResponse
	}
	return res.StatusCode, nil
}

func Probe(ctx context.Context, cfg config.V2Worker) error {
	probe, cancel := context.WithTimeout(ctx, config.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probe, http.MethodGet, "http://"+cfg.HTTP.ProbeAddress()+"/readyz", nil)
	if err != nil {
		return errors.New("worker readiness request failed")
	}
	client := newWorkerClient(cfg.Center)
	defer client.http.CloseIdleConnections()
	res, err := client.http.Do(req)
	if err != nil {
		return errors.New("worker readiness request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("worker is not ready")
	}
	return nil
}
