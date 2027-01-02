package main

import "testing"

func TestInheritedInteger(t *testing.T) {
	for raw, want := range map[string]int{
		"": 0, "0": 0, "42": 42, " -0123": -83, "0x1f": 31, "0B10": 2,
		"_010": 10, "0x_10": 16, "-_23": -23, "090": 0, "1_002": 1002, "9abc": 9, "2+2": 2, "$(echo 9)": 0,
		"9223372036854775808": 922337203685477580, "-9223372036854775808": -9223372036854775808,
		"-9999999999999999999999": 8446744073709551617,
	} {
		if got := inheritedInteger(raw); got != want {
			t.Errorf("%q: got %d, want %d", raw, got, want)
		}
	}
}
