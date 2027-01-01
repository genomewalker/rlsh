//go:build !darwin || !cgo

package main

import "slices"

func sortTiedGlobs(values []string, compare func(string, string) int) {
	slices.SortStableFunc(values, compare)
}
