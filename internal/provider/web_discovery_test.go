package provider

import (
	"encoding/json/jsontext"
	"testing"
)

func TestUnresolvedRedirect(t *testing.T) {
	for _, data := range []jsontext.Value{
		[]byte(`{"url":"https://other.example.com/redirect?secret=x","verified":false}`),
		[]byte(`{"url":"https://other.example.com/redirect","verified":true}`),
		[]byte(`{"url":"http://user:secret@other.example.com/redirect","verified":false}`),
	} {
		if _, err := normalizeDiscoveryDiagnostic("source_redirect", data); err == nil {
			t.Errorf("accepted untrusted diagnostic: %s", data)
		}
	}
}
