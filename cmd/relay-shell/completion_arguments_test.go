package main

import (
	"strings"
	"testing"
)

func TestArgumentCompletion(t *testing.T) {
	for _, tc := range []struct {
		input, tag, line, format, attached string
		normal, status                     int
	}{
		{"demo app", "argument-1", "app", "", "", 2, 0},
		{"demo -r -- -f", "argument-1", "-f", "", "", 4, 1},
		{"demo -f app", "option-f-1", "", "app", "", 3, 2},
		{"demo -fabc", "option-f-1", "", "abc", "-f", 2, 0},
		{"demo -rf", "option-f-1", "", "", "-rf", 2, 0},
		{"demo -rfabc", "option-f-1", "", "rfabc", "-rf", 2, 0},
		{"demo -fabc foo app", "argument-rest", "foo app", "abc", "", 3, 1},
		{"demo --output=file", "option--output-1", "", "", "--output=", 2, 0},
	} {
		t.Run(tc.input, func(t *testing.T) {
			a := parseArgumentSpecs([]string{"", "-s", "-A", "-*", "-S", ":", "(-n)-r[raw]", "-n[new]", "-f+[format]:format:->printfformat", "--output=[write]:file:_files", "1:one:_first", "*: :_default"})
			words := strings.Fields(tc.input)
			a.scan(words, len(words))
			if a.current.tag != tc.tag || strings.Join(a.line, " ") != tc.line || strings.Join(a.values["-f"], ":") != tc.format || a.attached != tc.attached || a.normal != tc.normal || a.optionStatus != tc.status {
				t.Fatalf("unexpected completion state: %+v", a)
			}
			if a.excluded["-n"] != strings.Contains(tc.input, "-r") {
				t.Error("wrong exclusion for -n")
			}
		})
	}
}
