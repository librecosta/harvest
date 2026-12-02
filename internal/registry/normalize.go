package registry

import "errors"

var errInvalidCollectionSource = errors.New("invalid collection source")

// NormalizeCollectionSource uses the same Provider resources as inventory synchronization.
func NormalizeCollectionSource(provider, resource, key string) (string, error) {
	normalize := resourceNormalizer(provider, resource)
	if normalize == nil {
		return "", errInvalidCollectionSource
	}
	return normalize(key)
}
