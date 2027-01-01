package main

import (
	"slices"
	"testing"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func TestIndirectNameRejectsExpressions(t *testing.T) {
	env := wordEnv{shell: map[string]string{"x": "value", "i": "1"}, arrays: map[string][]string{"a": {"one", "two", "three"}}}
	cfg := &expand.Config{Env: env}
	p := &syntax.ParamExp{Param: &syntax.Lit{Value: "(P)ref"}}
	resolve := func(name string) ([]string, error) {
		env.shell["ref"] = name
		v, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
		return v, err
	}
	for _, name := range []string{"a[$(touch injected)]", "a[\x60touch injected\x60]", "a[i++]", "a[(e)i++]", "a[i=2]", "a\x00b"} {
		if _, err := resolve(name); err == nil {
			t.Errorf("accepted indirect expression %q", name)
		}
	}
	// Zsh reads a leading name and ignores trailing text. Ensure the
	// suffix cannot become another expansion or change the next lookup.
	for ref, plain := range map[string]string{"a[1+2]": "a[3]", "${(P)x}": "$", "(P)x": "", "x;echo hi": "x", "x y": "x", "x=foo": "x", "a\n": "a"} {
		want, err := resolve(plain)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resolve(ref)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: got %q, %v; want %q", ref, got, err, want)
		}
	}
	if env.shell["i"] != "1" || p.Param.Value != "(P)ref" || p.Index != nil {
		t.Fatal("lookup changed the counter or the source expression")
	}
}

func TestIndirectDefaultDoesNotWritePrefix(t *testing.T) {
	for _, ref := range []string{"missing[1]", "missing[key]", "missing suffix", "missing=other", "missing;print bad"} {
		cfg := &expand.Config{Env: wordEnv{shell: map[string]string{"ref": ref}, assignDefault: func(name, value string) error { t.Fatalf("%q wrote %q", ref, name); return nil }}}
		p := &syntax.ParamExp{Param: &syntax.Lit{Value: "(P)ref"}, Exp: &syntax.Expansion{Op: syntax.AssignUnsetOrNull, Word: &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "foo"}}}}}
		if _, _, _, err := arrayParam(cfg, p, nil, false, false, nil); err == nil {
			t.Errorf("accepted assignment to %q", ref)
		}
	}
}

func TestIndirectWriteRejectsPartialOrActiveIndex(t *testing.T) {
	m := &machine{}
	cfg := &expand.Config{Env: wordEnv{machine: m, shell: map[string]string{"i": "1"}, assignDefault: func(name, value string) error { t.Fatalf("unexpected scalar write to %q", name); return nil }}}
	for _, ref := range []string{"missing[1]tail", "missing[1][2]", "missing[i++]", "missing[i=2]", "missing[$(touch injected)]", "missing[999999999]"} {
		target := elementWrite{target: ref}
		if err := target.assign(cfg, "missing", "foo"); err == nil {
			t.Errorf("accepted write via %q", ref)
		}
	}
	if cfg.Env.Get("i").Str != "1" || cfg.Env.Get("missing").IsSet() {
		t.Fatal("failed write changed the environment")
	}
}

func TestForcedIndexSource(t *testing.T) {
	for _, raw := range []string{"[]", "[1][2]", "[1]tail", "[i=2]", "[$(touch injected)]", "[1;exit]", "[1\n2]", "[1 2]", "[1,$(touch injected)]", "[1,2;exit]", "[1,]"} {
		if forcedIndex(raw) != nil {
			t.Errorf("accepted index %q", raw)
		}
	}
	for _, raw := range []string{"[1]", "[$i]", "[i++]", "[i+1]", "[key]", "[1,2]", "[i++ + 0.5]", "[-2,-1]"} {
		if forcedIndex(raw) == nil {
			t.Errorf("rejected index %q", raw)
		}
	}
}
