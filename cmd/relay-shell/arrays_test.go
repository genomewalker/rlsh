package main

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"slices"
	"strings"
	"testing"
)

func TestNativeArrays(t *testing.T) {
	for _, key := range []string{"a", "i", "v", "b"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct{ src, want string }{
		{`a=(a b); a[1,2]=x; print "$a"`, "x\n"},
		{`a=(one "two words" ""); a+=(four); print "$a[1]:${a[2]}:$a[-1]:${a[-2]}:$#a:${#a}:${#a[@]}:${#a[2]}"`, "one:two words:four::4:4:4:9\n"},
		{`a=(a b); a[4]=d; a[2]+=x; a+=e; for v in "${a[@]}"; do print "<$v>"; done`, "<a>\n<bx>\n<>\n<d>\n<e>\n"},
		{`a=("a b" "" "*" '$(false)'); for v in "$a[@]"; do print "<$v>"; done`, "<a b>\n<>\n<*>\n<$(false)>\n"},
		{`a=(first second); for i in 1 2; do print "$a[$i] ${a[i]}"; done`, "first first\nsecond second\n"},
		{`a=(x y); b=("${a[@]}"); a=(); print "$#a:$b"; unset b; print "<$b>"`, "0:x y\n<>\n"},
		{`a=(x y); a[65537]=bad || print "$a"; a[999999999999999999999]=bad || print "$a"`, "x y\nx y\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
}
func TestNativeArrayFields(t *testing.T) {
	env := wordEnv{pipeline: []string{"1", "0"}, arrays: map[string][]string{"a": {"a b", "", "c"}, "b": {}}}
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{`$a "$a" "${a[@]}" "$b[@]" tail`, []string{"a b", "c", "a b  c", "a b", "", "c", "tail"}},
		{`$pipestatus[1] "${pipestatus[2]}" "$#pipestatus" "$PIPESTATUS"`, []string{"1", "0", "2", "1 0"}},
		{`$a[1`, nil}, {`$a[]`, nil}, {`$a[999999999999999999999]`, nil},
	} {
		file, err := syntax.NewParser().Parse(strings.NewReader("print "+tc.src), "")
		if err != nil {
			t.Fatal(err)
		}
		fields, err := arrayFields(&expand.Config{Env: env}, file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1:]...)
		if (err != nil) != (tc.want == nil) || !slices.Equal(fields, tc.want) {
			t.Errorf("%s: fields %#v err %v", tc.src, fields, err)
		}
	}
}

func TestInvalidIndexArithmeticPreservesArray(t *testing.T) {
	// Quote shifts to exercise the index evaluator. An unquoted << starts a here-document.
	for _, idx := range []string{"1.0/0", "0.0/0", "2.5%0", "1.0e300", "1.2e999", "1.5**32", "(65536.0*65536)+1", "65537.1", "1.9+i++", `"1<<33"`, "65536+1", "2**999", "0**-1", "2**63", "2**64", "2**32+1", "2**32,2", "1,2**32", "65536**2+1", "(-65536)**2+1", "2**-1+i++", "i++", "1,2,3", "1,65537", "1,v", "1,i++", "(65536*65536)+1", "i=2", "v"} {
		src := "i=1; v='1+1'; a=(a b); a[" + idx + "]=x || print rejected; print $a $i"
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "rejected\na b 1\n" {
			t.Errorf("%s: got %q status %d err %v", src, out, status, err)
		}
	}
}

// These are fatal in Zsh, even on the left of ||. Inspect shell
// state directly because no subsequent command should run.
func TestFatalAssignmentIndex(t *testing.T) {
	for _, idx := range []string{"2**-2", "2**32", "65536**2", "2*", "2**", "2+", "2-", "2/", "2%", "2*$empty*", "2*$star*", "2*$at*", "1/0", "1%0", "1,1/0", "$empty", "1+$empty", "1+$empty*2", "1+$empty+2", "+$empty+1", "$bad+1", "$bad", `"1 2"`, "'1'", "a"} {
		m := &machine{vars: map[string]string{"i": "1", "bad": "1 2", "empty": "", "star": "*", "at": "@"}, arrays: map[string][]string{"a": {"first", "second"}}}
		err := m.program("a["+idx+"]=x || i=2; i=3", false)
		if err != nil || m.status != 1 || m.vars["i"] != "1" || !slices.Equal(m.arrays["a"], []string{"first", "second"}) {
			t.Errorf("index %q: status %d, i=%s, a=%q, err=%v", idx, m.status, m.vars["i"], m.arrays["a"], err)
		}
	}
}

func TestNestedAssignmentArithmeticGuards(t *testing.T) {
	for _, idx := range []string{
		"$((i++))", "$((i=2))", "$((key))", "$((1?key:2))", "$((65537))", "$((1<<32))",
		"$((1.0/0))", "$((0.0/0))", "$((1+$(print 1)))", "$(($((i++))+1))",
		`"$((i++))"`, `"$((key)) + 1"`, `"$((1)) + $(print 1)"`,
	} {
		src := "a=(a b); i=1; key='i++'; a[" + idx + "]=X; print -r -- \"$i\" \"$#a\" \"$a[1,2]\""
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "1 2 a b\n" {
			t.Errorf("index %q: got %q status %d err %v", idx, out, status, err)
		}
	}
}

func TestEscapedAssignmentBoundGuards(t *testing.T) {
	for _, idx := range []string{
		`i++\+2`, `key\+1`, `65537\+1`, `1\,key`, `1\,i++`, `1\+$(print 2)`, `1\+$((i++))`, `1\,65537`,
	} {
		src := "a=(a b); i=1; key='i++'; a[" + idx + "]=X; print -r -- \"$i\" \"$#a\" \"$a[1,2]\""
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "1 2 a b\n" {
			t.Errorf("index %q: got %q status %d err %v", idx, out, status, err)
		}
	}
}

func TestAssignmentIndexBranchGuards(t *testing.T) {
	for _, idx := range []string{"1?i++:1", "1?(i=2):1", "key==1", "1?key:2", "1?65537:2", `"1?(i=2):1"`, `"1?i++:1"`, `"1?1<<32:1"`, `"1&&key"`, `"1?key:1"`} {
		src := "a=(a b); i=1; key='i++'; a[" + idx + "]=X; print -r -- \"$i\" \"$#a\" \"$a[1,2]\""
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "1 2 a b\n" {
			t.Errorf("index %q: got %q status %d err %v", idx, out, status, err)
		}
	}
}

func TestInvalidShortIndex(t *testing.T) {
	cfg := &expand.Config{Env: wordEnv{}}
	for _, idx := range []string{"1)", "1;2", "1$(false)", "1/0", "1+", "2**999", "1<<-1", strings.Repeat("1+", 65) + "1"} {
		if _, err := shortIndexText(cfg, idx); err == nil {
			t.Errorf("accepted %q", idx)
		}
	}
}

func TestReadIndexGuards(t *testing.T) {
	for _, src := range []string{
		`n=1; a=(aa bb); v='n++'; print $a[$v] || print $n`,
		`n=1; a=(aa bb); v='1+1'; print $a[v++] || print $n`,
		`n=1; a=(aa bb); v='1]x'; print $a[${v}] || print $n`,
		`n=1; a=(aa bb); print "$a[$((n++))" || print $n`,
		`n=1; a=(aa bb); print $a[$((1/0))] || print $n`,
		`n=1; a=(aa bb); print $a[${v:=2}] || print $n`,
	} {
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "1\n" {
			t.Errorf("%s: got %q status %d err %v", src, out, status, err)
		}
	}
}

func TestPositionalSlices(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`set -- a "b c" "" d; printf "<%s>" "${@:2:2}"`, "<b c><>"},
		{`f() { printf "<%s>" "${@:0:2}" "${@: -8:1}"; }; f a b`, "<f><a><a>"},
		{`set -- a b c; IFS=:; print -r -- "${*:2}" "${argv:1:-1}"`, "b:c a:b\n"},
		{`set -- abc xyz; a=(a b c); print -r -- "${1:1}" "${a:1:1}" "${argv[2]:1}"`, "bc b yz\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	out, status, err := runCaseProgram(t, `set -- a b; print "${@:2:-2}" || print unexpected; print continued`)
	if status != 1 || out != "" {
		t.Errorf("invalid length: got %q status %d err %v", out, status, err)
	}
}

func TestSliceModifiers(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`h=2; v=a/b/c; print -r -- "${v:h}" "${v: h}" "${v:1:h}" "${v:1: h}"`, "a/b b/c /b /b\n"},
		{`a=(a/b c/d e/f); printf "<%s>" "${a:1:t}" "${a[@]:1:t}"`, "<c/d e/f><d><f>"},
		{`f() { print -r -- "${1: i:t}"; }; i=1; f a/b; f c/d`, "b\nd\n"},
		{`if false; then print "${v:i}"; fi; print ok`, "ok\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	for _, expr := range []string{"${@:i++}", "${v:1:i}", "${a[@]:t:2}"} {
		out, status, err := runCaseProgram(t, `i=1; a=(a/b); v=abc; print "`+expr+`" || print failed; print continued`)
		if status != 1 || out != "" {
			t.Errorf("%s: got %q status %d err %v", expr, out, status, err)
		}
	}
}

func TestSliceLengthModifiers(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`a=(a/b/c x/y/zz.x p/q/r.T); printf "<%s>" "${a[@]:1:1:t:r}" "${a[@]:1:t:r}"`, "<zz><zz><r>"},
		{`f() { print -r -- "${1:1: n:u}" "${1:1:$n:t}"; }; n=2; f abc/d; n=4; f abc/d`, "BC bc\nBC/D d\n"},
		{`v=abcd; print -r -- "<${v:1::u}>" "<${v:1: :u}>"`, "<> <>\n"},
		{`if false; then print "${v:1:2:i}"; fi; print ok`, "ok\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	for _, expr := range []string{"${v:1:(i++):u}", "${v:1:$bad:u}", "${v:1:(i=4):t}", "${v:1:2 3:u}"} {
		out, _, _ := runCaseProgram(t, `i=1; v=abc; bad='i++'; print "`+expr+`" || print rejected; print $i`)
		if out != "rejected\n1\n" {
			t.Errorf("%s: got %q", expr, out)
		}
	}
	for _, src := range []string{`${v:1:$(print 2):u}`, "${v:1:`print 2`:u}", `${v:1:2:s/a/$(print b)/}`} {
		if _, mask := modifierMask(src, len(src)-1); mask != "" {
			t.Errorf("masked %s as %q", src, mask)
		}
	}
}

func TestArithmeticSliceBounds(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`f() { print -r -- "${1:$((i)):$((i+1)):u}" "<${1:$((i)): }>"; }; i=1; f abcdef; i=2; f abcdef`, "BC <>\nCDE <>\n"},
		{`v=abcdef; i=1; print -r -- "${v:1:$((1+$((i)))):u}" "${v:$((1+i)):2}"`, "BC cd\n"},
		{`if false; then print "${v:1:2:s/b/a/:x}" "${v:1:2:s/b}" "${v:1:}"; fi; print ok`, "ok\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	for _, expr := range []string{"${v:$((i++))}", "${v:1:$((i=4)):t}", "${v:1:$((bad)):u}", "${v:1:$((1+$((i++)))):u}", "${v:$((2**40)):1}", "${v:$((i++)): }"} {
		out, _, _ := runCaseProgram(t, `i=1; v=abc; bad='i++'; print "`+expr+`" || print rejected; print $i`)
		if out != "rejected\n1\n" {
			t.Errorf("%s: got %q", expr, out)
		}
	}
	for _, src := range []string{`${v:1:$((1+$(print 2))):u}`, `${v:$(print 2): }`, `${v:1:$((i)):s/a/$(print b)/}`, `${v:1:$((i)):s/$(print 2)}`} {
		if _, mask := modifierMask(src, len(src)-1); mask != "" {
			t.Errorf("masked %s as %q", src, mask)
		}
	}
}

func TestSliceConditions(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`f() { print -r -- "${1:1:$((${i}?1:2)):u}" "${1:${i}:$[i+1]:u}"; }; i=0; f abcdef; i=1; f abcdef`, "BC A\nB BC\n"},
		{`v=abcd; print -r -- "${v:1:$((2.0))/3*3:u}" "${v:0:$((1?2:1/0)):u}"`, "BC AB\n"},
		{`v=abcdef; i=1; print -r -- "${v:1:$((1?2:i++)):u}" "${v:1:(0&&i++):u}" "$i"`, "BC  1\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	for _, expr := range []string{"${v:1:$((1?i++:0)):u}", "${v:1:$[i=4]:u}", "${v:1:$((1||$((i++)))):u}", "${v:1:${bad}:u}", "${v:1:$((0?1:2**40)):u}"} {
		out, _, _ := runCaseProgram(t, `i=1; v=abc; bad='i++'; print "`+expr+`" || print rejected; print $i`)
		if out != "rejected\n1\n" {
			t.Errorf("%s: got %q", expr, out)
		}
	}
	for _, src := range []string{`${v:1:$[1+$(print 2)]:u}`, `${v:1:${i:-$(print 2)}:u}`, `${v:1:$((1?2:$(print 2))):u}`, `${v:1:${i}:s/a/$(print b)/}`, `${v:1:${i[1]}:u}`} {
		if _, mask := modifierMask(src, len(src)-1); mask != "" {
			t.Errorf("masked %s as %q", src, mask)
		}
	}
}

func TestSlicePrecedence(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`f() { print -r -- "${1:1:(i+1<<1):u}" "${1:1:((i+1)<<1):u}"; }; i=1; f abcdefghi; i=2; f abcdefghi`, "BCD BCDE\nBCDE BCDEFG\n"},
		{`v=abcdefghi; print -r -- "${v:1:$((2**2>>1**2)):u}" "${v:1:$[1+2<<1+1]:u}"`, "BC BCDEFG\n"},
		{`v=abcdefghi; print -r -- "${v:1:$((1+1<<1<4?2:1/0)):u}" "${v:$((1+2&1)):2:u}"`, "BC BC\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
}

func TestSliceFloatingZero(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`v=abcdef; print -r -- "${v:1:(1.0/0):u}" "<${v:$((1/0.0)):2}>" "${v:$((-1.0/0)):2}"`, "BCDEF <> ab\n"},
		{`v=abcdef; print -r -- "<${v:1:$[0.0/0]}>" "${v:1:((1.0/0)>2)}" "${v:1:((1.0%0)!=0)}"`, "<> b b\n"},
	} {
		out, status, err := runCaseProgram(t, tc.src)
		if err != nil || status != 0 || out != tc.want {
			t.Errorf("%s: got %q status %d err %v", tc.src, out, status, err)
		}
	}
	for _, src := range []string{`print "${v:1:($bad)}"`, `print "${v:1:$(((1.0/0)<<1))}"`, `print "${v:1:$((2**40))}"`, `a["1.0/0>3"]=no`, `a[0.0/0!=0]=no`} {
		out, _, _ := runCaseProgram(t, `a=(one two); v=abcdef; bad=+Inf; `+src+` || print rejected; print $a`)
		if out != "rejected\none two\n" {
			t.Errorf("%s: got %q", src, out)
		}
	}
}

func TestArraySliceGuards(t *testing.T) {
	for _, stmt := range []string{"a[i++]=(x)", "a[1,2,3]=(x)", "a[1,v]=()", "a[65536]=(x y)", "a[65536]+=(x)", "a[1,65537]=()"} {
		src := "i=1; v='1+1'; a=(a b); " + stmt + " || print rejected; print $a $i"
		out, status, err := runCaseProgram(t, src)
		if err != nil || status != 0 || out != "rejected\na b 1\n" {
			t.Errorf("%s: got %q status %d err %v", src, out, status, err)
		}
	}
	for _, stmt := range []string{"a[0]=bad", "a[0]+=(x)", "a[0,0]=()"} {
		out, status, err := runCaseProgram(t, "a=(a b); "+stmt+" || print unexpected; print continued")
		if status != 1 || out != "" {
			t.Errorf("%s: got %q status %d err %v", stmt, out, status, err)
		}
	}
}

func TestNestedKeyIndex(t *testing.T) {
	for _, sub := range []string{"1", "-2", "0", "12"} {
		if got := nestedKeyIndex("a[$match["+sub+"]]=ok", 8); got != "["+sub+"]" {
			t.Errorf("nested index %q: got %q", sub, got)
		}
	}
	for _, bad := range []string{"a[$match[1]", "a[$match[]]", "a[$match[-]]", "a[$match[$(echo x)]]", "a[$match[i++]]", "a[$match[1]x]", "a[$match[1;exit]]", "a[+match[1]]", "a[$match[" + strings.Repeat("1", 4096) + "]]"} {
		if got := nestedKeyIndex(bad, 8); got != "" {
			t.Errorf("accepted %.40q", bad)
		}
	}
}

func TestMaskMathName(t *testing.T) {
	for _, sub := range []string{"1", "-2", "i", "$i", "(I)$name", "(i)[ab]*"} {
		src := "(( $a[" + sub + "] ))"
		names := map[int]string{}
		if !maskMathName(src, 5, names, map[int]string{}, map[int]bool{}) || names[3] != "a" {
			t.Errorf("failed to recognize %q", src)
		}
	}
	for _, bad := range []string{"$a[]", "$a[", "$a[$(echo x)]", "$a[(I)$(echo x)]", "$a[i++]", "$a[1;exit]", "$a[(I)foo;exit]", "$a[" + strings.Repeat("1", 4096) + "]", "ab[1]", "$1[i]"} {
		if maskMathName(bad, 2, map[int]string{}, map[int]string{}, map[int]bool{}) {
			t.Errorf("accepted %.40q", bad)
		}
	}
}

func TestCommandParameterContinuation(t *testing.T) {
	first := "print \"${$(print 'a)}"
	last := "b')[1]}\"; print tail"
	reads := 0
	list, src, err := parseCommand(first, func() (string, error) {
		reads++
		if reads > 1 {
			t.Fatal("read past complete substitution")
		}
		return last, nil
	})
	if err != nil || len(list) != 2 || reads != 1 || src != first+"\n"+last {
		t.Fatalf("got %q, %d statements, %d reads, %v", src, len(list), reads, err)
	}
	pos := list[1].Pos()
	if pos.Line() != 2 || int(pos.Col()) != strings.Index(last, "print tail")+1 || int(pos.Offset()) != strings.Index(src, "print tail") {
		t.Fatalf("bad suffix position %v (offset %d)", pos, pos.Offset())
	}
	for _, raw := range []string{"$(print abc)bad}\"", "$((1+2))}", "$(print a)$(print b)}", "$(print a); print b)}/"} {
		in := &commandInput{next: func() (string, error) { t.Fatalf("unexpected continuation for %q", raw); return "", nil }}
		in.source.WriteString(raw)
		if got := in.nestedMask(0); got != "" {
			t.Errorf("accepted %q from %q", got, raw)
		}
	}
}

func TestIndirectSubscriptRejectsExecutableText(t *testing.T) {
	for _, sub := range []string{"$(print 1)", "`print 1`", "$((i++))", "++i", "i--", "(e)i++", "(w)++i", "i=2", "${i:=1}", "1;print bad", "a[2]", strings.Repeat("1", 4097)} {
		if _, err := indirectSubscript("["+sub+"]", false); err == nil {
			t.Errorf("accepted indirect subscript %.50q", sub)
		}
	}
}
