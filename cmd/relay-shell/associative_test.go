package main

import "testing"

func TestAssocOrderSnapshot(t *testing.T) {
	a := map[string]string{"a": "first", "r": "second"}
	for _, o := range []assocOrder{
		{[]string{"a", "r"}, 0},
		{[]string{"a", "r"}, 18},
		{[]string{"a", "r"}, 1 << 31},
		{[]string{"a", "a"}, 17},
		{[]string{"a", "x"}, 17},
		{[]string{"a"}, 17},
	} {
		if o.valid(a) {
			t.Fatalf("invalid snapshot accepted: %#v", o)
		}
	}
	for _, n := range []uint32{17, 68, 272} {
		if !(assocOrder{[]string{"r", "a"}, n}).valid(a) {
			t.Errorf("valid snapshot rejected after growth to %d buckets", n)
		}
	}
}
