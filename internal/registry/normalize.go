package registry

import (
	"errors"

	"github.com/librecosta/harvest/internal/provider"
)

var errInvalidCollectionSource = errors.New("invalid collection source")

// NormalizeCollectionSource uses the same Provider resources as inventory synchronization.
func NormalizeCollectionSource(name, resource, key string) (string, error) {
	normalize := provider.SourceNormalizer(name, resource)
	if normalize == nil {
		return "", errInvalidCollectionSource
	}
	return normalize(key)
}
