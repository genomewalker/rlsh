package main

import (
	"reflect"
	"testing"
	"time"
)

func TestWatchSnapshots(t *testing.T) {
	now := time.Unix(100, 0)
	a := loginRecord{"a", "tty", "host", now}
	b := loginRecord{"b", "console", "", now}
	c := loginRecord{"c", "tty", "host", now.Add(time.Second)}
	var w loginWatch
	var got []string
	emit := func(r loginRecord, on bool) { got = append(got, r.format("%n %(a:in:out) %D{%s}", on, "")) }
	w.update([]loginRecord{a, b}, now, emit)
	w.update([]loginRecord{b, a}, now.Add(time.Second), emit)
	w.update([]loginRecord{c, b}, now.Add(2*time.Second), emit)
	w.update([]loginRecord{c, b}, now.Add(3*time.Second), emit)
	if !reflect.DeepEqual(got, []string{"a out 102", "c in 101"}) {
		t.Fatal(got)
	}
}

func TestWatchFilterAndFormat(t *testing.T) {
	r := loginRecord{"alice", "pts/1", "a.example.net", time.Unix(100, 0)}
	for pattern, want := range map[string]bool{"a*%pts/*@a.*": true, "@a.*%pts/2": false, "notme": false, "all": true, "bob": false, "": false, "^(bob|eve)": true} {
		env := wordEnv{opts: optionState{extendedGlob: true}}
		if r.matches([]string{pattern}, "alice", env) != want {
			t.Error(pattern)
		}
	}
	if got := r.format("%(a|in|%(m:%m %M:none)) %l %n %%", false, ""); got != "a a.example.net pts/1 alice %" {
		t.Fatal(got)
	}
	r.host = "10.1.2.3"
	r.name = "%D{%s}"
	if got := r.format("%m %n", true, ""); got != "10.1.2.3 %D{%s}" {
		t.Fatal(got)
	}
}
