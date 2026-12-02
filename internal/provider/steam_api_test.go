package provider

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/gofurry/steam-go/web/storefront"
)

func TestSteamContentMalformedRestriction(t *testing.T) {
	details := storefront.AppDetailsData{Ratings: []byte(`{"esrb":{"rating":"E10+"}}`)}
	if got := readSteamContent(details, jsontext.Value(`"0"`)); got == nil || got.ESRB != "E10+" || got.RequiredAge == nil || *got.RequiredAge != 0 {
		t.Fatalf("expected the valid board rating and minimum age, got %+v", got)
	}
	if readSteamContent(details, jsontext.Value(`"unknown"`)) != nil {
		t.Fatal("a malformed minimum age must not yield positive rating evidence")
	}
	details.ContentDescriptors = &storefront.StoreContentDescriptors{IDs: []int{3, -1}}
	if readSteamContent(details, nil) != nil {
		t.Fatal("malformed descriptor IDs must not yield positive rating evidence")
	}
}

func BenchmarkSteamNewsProjection(b *testing.B) {
}
