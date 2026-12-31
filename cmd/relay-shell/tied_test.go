package main

import "testing"

func TestChildTies(t *testing.T) {
	const scalar = "RLSH_TEST_PAIR"
	const array = "rlsh_test_parts"
	valid := parameterTie{scalar, array, ","}
	for _, tc := range []struct {
		name   string
		tie    parameterTie
		value  string
		accept bool
	}{
		{"matching", valid, "x,y", true},
		{"mismatched value", valid, "x:y", false},
		{"missing array", parameterTie{scalar, "rlsh_missing", ","}, "", false},
		{"empty separator", parameterTie{scalar, array, ""}, "xy", false},
		{"long separator", parameterTie{scalar, array, "::"}, "x::y", false},
		{"special", parameterTie{"PATH", array, ","}, "x,y", false},
		{"self", parameterTie{scalar, scalar, ","}, "x,y", false},
		{"invalid name", parameterTie{"a[1]", array, ","}, "x,y", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := machine{vars: map[string]string{tc.tie.Scalar: tc.value}, arrays: map[string][]string{array: {"x", "y"}}}
			m.loadTies([]parameterTie{tc.tie})
			if tc.accept {
				if m.ties[scalar] != valid || m.ties[array] != valid {
					t.Fatalf("missing binding: %v", m.ties)
				}
			} else if len(m.ties) > 0 {
				t.Fatalf("accepted invalid child metadata: %v", m.ties)
			}
		})
	}
}
