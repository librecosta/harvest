package provider

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
)

const (
	MaxSegmentData    = 512 << 10
	MaxSegments       = 16
	MaxCompletionBody = 2 << 20
)

type SectionScope struct {
	Kind       string
	Dimensions map[string]string
}

type ResultPolicy struct {
	Scopes                  func(SourceRequest) []SectionScope
	NormalizeScopedData     func(SourceRequest, SectionScope, string, jsontext.Value) (data, semantic jsontext.Value, err error)
	NormalizeDiagnosticData func(string, jsontext.Value) (jsontext.Value, error)
	DiagnosticEvidence      []string
	EmptyEvidence           string
	MaxDataBytes            int
	ScopeBudget             func(SectionScope) int
}

// ResultObject decodes the typed value strictly. The capability
// policy additionally constrains the encoded size and semantic value.
func ResultObject[T any](data jsontext.Value) (T, error) {
	var value T
	if len(data) == 0 || len(data) > MaxSegmentData || data[0] != '{' {
		return value, errors.New("invalid typed observation object")
	}
	err := json.Unmarshal(data, &value, json.RejectUnknownMembers(true))
	return value, err
}
