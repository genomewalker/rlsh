package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOutputFailureDoesNotTruncateOtherFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "copied")
	bad, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	good, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	src, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("complete"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := copyOutputs(src, []*os.File{bad, good}); err == nil {
		t.Fatal("missing write failure")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "complete" {
		t.Fatalf("%q %v", b, err)
	}
}
