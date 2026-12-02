// Package provider executes Steam and Web collection operations.
package provider

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"regexp"
	"strings"

	"github.com/librecosta/harvest/internal/egress"
)

const MaxValueSize = 12 << 10

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func Identifier(s string) bool { return identifier.MatchString(s) }

type Scope struct {
	Locale       string `json:"locale,omitempty"`
	Region       string `json:"region,omitempty"`
	EgressRegion string `json:"egress_region,omitempty"`
}

func (s Scope) Valid() bool {
	for _, value := range []string{s.Locale, s.Region, s.EgressRegion} {
		if len(value) > 35 || strings.IndexFunc(value, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) >= 0 {
			return false
		}
	}
	return true
}

type SourceRequest struct {
	Kind        string
	ExternalKey string
	Params      jsontext.Value
	Scope       Scope
}

type Operation struct {
	Kind            string
	Class           string
	NormalizeSource func(string) (string, error)
	NormalizeParams func(jsontext.Value) (jsontext.Value, error)
	Policy          *ResultPolicy
	Network         *egress.Source
	Execute         func(context.Context, SourceRequest, egress.Client) Result
}

// Typed normalizers can share the strict wire decoder without accepting
// arbitrary objects or reflection-based request rules.
func Object[T any](value jsontext.Value) (T, error) {
	var dst T
	data := bytes.TrimSpace(value)
	if len(data) < 2 || data[0] != '{' || len(data) > MaxValueSize ||
		json.Unmarshal(data, &dst, json.RejectUnknownMembers(true)) != nil {
		return dst, errors.New("invalid typed JSON object")
	}
	return dst, nil
}

func NormalizeObject[T any](value jsontext.Value) (jsontext.Value, error) {
	dst, err := Object[T](value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(dst)
}
