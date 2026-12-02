package provider

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"time"

	steam "github.com/gofurry/steam-go"

	"github.com/librecosta/harvest/internal/egress"
)

// steamTransport borrows the scoped Worker client. Its method set deliberately
// omits CloseIdleConnections: the Worker owns its shared transport pool.
type steamTransport struct {
	client   egress.Client
	maxBytes int64
}

func (t steamTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.client.Do(r)
	if err != nil || res.StatusCode != http.StatusOK {
		return res, err
	}
	defer res.Body.Close()
	body, err := egress.ReadBounded(res, t.maxBytes, false)
	if err != nil {
		return nil, err
	}
	if !jsontext.Value(body).IsValid() {
		return nil, errSteamJSON
	}
	// The guarded body has already released its request slot. The SDK still owns
	// endpoint decoding and Storefront identity resolution.
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

func newSteamClient(ctx context.Context, network egress.Client, maxBytes int64) (*steam.Client, error) {
	client := &http.Client{
		Transport: steamTransport{client: network, maxBytes: maxBytes},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	timeout := 2 * time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		timeout = max(time.Millisecond, time.Until(deadline))
	}
	opts := []steam.Option{
		steam.WithHTTPClient(client),
		steam.WithTimeout(timeout),
		steam.WithMaxResponseBodyBytes(maxBytes),
		steam.WithProxySelector(nil),
		steam.WithRetry(0),
	}
	for _, class := range []steam.TrafficClass{steam.TrafficClassOfficialAPI, steam.TrafficClassPublicStorePage} {
		opts = append(opts, steam.WithTrafficPolicy(class, steam.TrafficPolicy{
			Retry: &steam.TrafficRetryPolicy{Retry: 0, Backoff: steam.DefaultRetryBackoffConfig()},
		}))
	}
	return steam.NewClient(opts...)
}
