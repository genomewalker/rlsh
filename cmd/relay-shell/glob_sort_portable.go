//go:build !darwin || !cgo

package main

import "slices"

func sortWithTies[T any](values []T, compare func(T, T) int) {
	slices.SortStableFunc(values, compare)
}
