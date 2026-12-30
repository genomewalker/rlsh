package main

import (
	"cmp"
	"slices"
	"strings"
)

func (f paramFlags) sortValues(values []string) {
	if len(values) < 2 {
		return
	}
	reverse := f.has("O")
	if f.has("a") {
		if reverse {
			slices.Reverse(values)
		}
		return
	}
	signed := f.has("-")
	numeric := signed || f.has("n")
	fold := f.has("i")
	if !numeric && !fold {
		if reverse {
			slices.SortFunc(values, func(a, b string) int { return strings.Compare(b, a) })
		} else if f.has("o") {
			slices.Sort(values)
		}
		return
	}

	// Preserve the original fields, including spelling and empty elements.
	type field struct{ key, value string }
	fields := make([]field, len(values))
	for i, value := range values {
		key := value
		if fold {
			key = strings.ToLower(value)
		}
		fields[i] = field{key, value}
	}
	slices.SortStableFunc(fields, func(x, y field) int {
		a, b := x.key, y.key
		if reverse {
			a, b = b, a
		}
		if numeric {
			return compareNumbered(a, b, signed)
		}
		return strings.Compare(a, b)
	})
	for i, v := range fields {
		values[i] = v.value
	}
}

func decimalEnd(s string, i int) int {
	for i < len(s) && '0' <= s[i] && s[i] <= '9' {
		i++
	}
	return i
}

// Compare digit runs without converting them to machine integers. For
// equal magnitudes with different padding, the spelling breaks the tie.
func compareNumbered(a, b string, signed bool) int {
	for i := 0; i < len(a) && i < len(b); {
		ea, eb := decimalEnd(a, i), decimalEnd(b, i)
		if ea == i || eb == i {
			if a[i] != b[i] {
				return cmp.Compare(a[i], b[i])
			}
			i++
			continue
		}
		x, y := a[i:ea], b[i:eb]
		if x != y {
			u, v := strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			order := cmp.Or(cmp.Compare(len(u), len(v)), strings.Compare(u, v))
			if order == 0 {
				return strings.Compare(a, b)
			}
			if signed && i > 0 && a[i-1] == '-' {
				return -order
			}
			return order
		}
		i = ea
	}
	return cmp.Compare(len(a), len(b))
}
