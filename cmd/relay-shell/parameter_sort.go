package main

import (
	"cmp"
	"slices"
	"strings"
)

type sortField struct{ key, order, value string }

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
	if !numeric && !fold && !reverse && !f.has("o") {
		return
	}
	localized := f.collate != "" && f.collate != "C" && f.collate != "POSIX"
	if !localized && !numeric && !fold {
		if reverse {
			slices.SortFunc(values, func(a, b string) int { return strings.Compare(b, a) })
		} else if f.has("o") {
			slices.Sort(values)
		}
		return
	}

	// Preserve the original fields, including spelling and empty elements.
	fields := make([]sortField, len(values))
	for i, value := range values {
		key := value
		if fold {
			key = parameterCase(value, 'L', f.byteMode)
		}
		fields[i] = sortField{key, key, value}
	}
	if localized {
		collateFields(f.collate, fields)
	}
	sortWithTies(fields, func(x, y sortField) int {
		if reverse {
			x, y = y, x
		}
		if numeric {
			return compareDigits(x.key, y.key, signed, x.order, y.order)
		}
		return strings.Compare(x.order, y.order)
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
	return compareDigits(a, b, signed, a, b)
}
func compareDigits(a, b string, signed bool, orderA, orderB string) int {
	for i := 0; i < len(a) && i < len(b); {
		ea, eb := decimalEnd(a, i), decimalEnd(b, i)
		if ea == i || eb == i {
			if a[i] != b[i] {
				return strings.Compare(orderA, orderB)
			}
			i++
			continue
		}
		x, y := a[i:ea], b[i:eb]
		if x != y {
			// At the first differing byte a new negative number sorts
			// before a continuing digit, even in a negative run. This
			// can make Zsh's signed ordering depend on the input order.
			if signed && i > 0 && a[i-1] == '-' {
				if strings.HasPrefix(y, x) && startsNegative(a[ea:]) {
					return -1
				}
				if strings.HasPrefix(x, y) && startsNegative(b[eb:]) {
					return 1
				}
			}
			u, v := strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			order := cmp.Or(cmp.Compare(len(u), len(v)), strings.Compare(u, v))
			if order == 0 {
				return strings.Compare(orderA, orderB)
			}
			if signed && i > 0 && a[i-1] == '-' {
				return -order
			}
			return order
		}
		i = ea
	}
	return strings.Compare(orderA, orderB)
}

func startsNegative(s string) bool {
	return len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
}
