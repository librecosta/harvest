package config

import (
	"slices"

	"github.com/librecosta/harvest/internal/provider"
)

func identifiers(values []string) bool {
	if len(values) > 32 {
		return false
	}
	for i, value := range values {
		if !provider.Identifier(value) || slices.Contains(values[:i], value) {
			return false
		}
	}
	return true
}
