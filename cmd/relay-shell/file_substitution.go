package main

import (
	"fmt"
	"io"
	"os"

	"mvdan.cc/sh/v3/syntax"
)

func substitutionFile(sub *syntax.CmdSubst) *syntax.Word {
	if len(sub.Stmts) != 1 {
		return nil
	}
	s := sub.Stmts[0]
	if s.Cmd != nil || s.Negated || s.Background || len(s.Redirs) != 1 {
		return nil
	}
	r := s.Redirs[0]
	if r.Op != syntax.RdrIn || r.N != nil && r.N.Value != "0" {
		return nil
	}
	return r.Word
}

func readSubstitution(w io.Writer, name string) error {
	f, err := os.Open(name)
	if err != nil {
		return fmt.Errorf("%v: %s", pathCause(err), name)
	}
	defer f.Close()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("error when reading %s: %v", name, pathCause(err))
	}
	return nil
}

func pathCause(err error) error {
	if e, ok := err.(*os.PathError); ok {
		return e.Err
	}
	return err
}
