//go:build !cgo || (!darwin && !linux)

package main

// Builds without platform locale support retain byte ordering.
func collateFields(_ string, _ []sortField) {}
