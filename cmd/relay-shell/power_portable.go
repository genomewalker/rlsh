//go:build !cgo || (!darwin && !linux)

package main

import "math"

func realPower(base, exponent float64) float64 {
	return math.Pow(base, exponent)
}
