package main

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"testing"
)

func TestIndirectNameRejectsExpressions(t *testing.T) {
	for _, name := range []string{"a[1+2]", "a[$(touch injected)]", "${(P)x}", "(P)x", "x;echo hi", "x y", "x=foo", "a\x00b", "a\n"} {
		cfg := &expand.Config{Env: wordEnv{shell: map[string]string{"ref": name}}}
		p := &syntax.ParamExp{Param: &syntax.Lit{Value: "(P)ref"}}
		if _, _, _, err := arrayParam(cfg, p, nil, false, false, nil); err == nil {
			t.Errorf("accepted indirect expression %q", name)
		}
	}
}
