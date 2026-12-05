package traceimport

import (
	"maps"
	"slices"
)

func sortedStringKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
