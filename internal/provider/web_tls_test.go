package provider

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHTTPUsesVerifiedTLSWithoutAnotherRequest(t *testing.T) {
	const host = "fixture.example.net"
	request := Request{Provider: "web", Kind: "web.http", Key: "https://" + host, Scope: Conditions{EgressRegion: "hk"}}
	certificate := &x509.Certificate{DNSNames: []string{host}, Issuer: pkix.Name{CommonName: "Test TLS CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), Raw: []byte("leaf"), RawSubjectPublicKeyInfo: []byte("spki")}
	calls := 0
	collect := func(verified bool, alpn string, cert *x509.Certificate) Result {
		t.Helper()
		result, err := Collect(t.Context(), request, fixtureClient(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != http.MethodGet || r.URL.String() != request.Key+"/" {
				t.Fatalf("unexpected extra probe %s %s", r.Method, r.URL)
			}
			res := response(r, 200, "text/html", `<!doctype html><title>Verified Site</title>`)
			if alpn == "h2" {
				res.Proto = "HTTP/2.0"
			}
			res.TLS = &tls.ConnectionState{Version: tls.VersionTLS13, NegotiatedProtocol: alpn, PeerCertificates: []*x509.Certificate{cert}}
			if verified {
				res.TLS.VerifiedChains = [][]*x509.Certificate{{cert}}
			}
			return res, nil
		}))
		if err != nil || result.State != "succeeded" {
			t.Fatalf("HTTP observation was incorrectly dependent on optional TLS: %+v (%v)", result, err)
		}
		return result
	}
	verified := collect(true, "h2", certificate)
	index := slices.IndexFunc(verified.Sections, func(section Section) bool { return section.Kind == "tls" })
	if index == -1 || calls != 1 {
		t.Fatalf("single HTTPS request did not provide TLS evidence: %+v, calls=%d", verified, calls)
	}
	section := verified.Sections[index]
	if !section.ObservedAt.Equal(verified.Sections[0].ObservedAt) || !strings.Contains(string(section.Data), `"connection_alpn":"h2"`) {
		t.Fatalf("TLS observation lost handshake facts: %+v", section)
	}
	if _, err := Normalize(request, verified); err != nil {
		t.Fatalf("Center could not independently validate the verified response: %v", err)
	}
	verified.Sections[index].ObservedAt = section.ObservedAt.Add(-time.Second)
	if _, err := Normalize(request, verified); !errors.Is(err, ErrResult) {
		t.Fatalf("accepted TLS attributed to another response time: %v", err)
	}
	if result := collect(false, "", certificate); len(result.Sections) != 2 {
		t.Fatalf("included unverified TLS: %+v", result)
	}
	wrongHost := *certificate
	wrongHost.DNSNames = []string{"other.example.net"}
	if result := collect(true, "", &wrongHost); len(result.Sections) != 2 {
		t.Fatalf("included TLS for another host: %+v", result)
	}
	if result := collect(true, "http/1.1", certificate); result.Sections[2].SemanticHash == section.SemanticHash {
		t.Fatal("ALPN change did not affect the semantic identity of TLS evidence")
	}
}
