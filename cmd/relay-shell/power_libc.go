//go:build cgo && (darwin || linux)

package main

/*
#cgo linux LDFLAGS: -lm
#include <math.h>
*/
import "C"

// Match the host Zsh's libm rounding when a power is stored as text.
// Nonnegative integer exponents on integers stay in numericBinary.
func realPower(base, exponent float64) float64 {
	return float64(C.pow(C.double(base), C.double(exponent)))
}
