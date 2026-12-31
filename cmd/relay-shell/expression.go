package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep arithmetic writes subject to the same validation as scalar assignments.
type arithmeticEnv struct {
	wordEnv
	shell *machine
	// Track the last evaluated literal, including short-circuit branches.
	literalBase *int
}

func (e arithmeticEnv) Get(name string) expand.Variable {
	v := e.wordEnv.Get(name)
	if v.Kind == expand.String && strings.Contains(v.Str, "#") {
		if n, err := integerNumber(v.Str); err == nil {
			v.Str = strconv.Itoa(n)
		}
	}
	return v
}

func (e arithmeticEnv) Set(name string, v expand.Variable) error {
	if e.shell == nil || !syntax.ValidName(name) || v.Kind != expand.String {
		return fmt.Errorf("invalid arithmetic variable %q", name)
	}
	if kind := e.Get(name).Kind; kind == expand.Indexed || kind == expand.Associative {
		return fmt.Errorf("expected a scalar arithmetic variable %q", name)
	}
	if e.stageWrites != nil {
		for _, k := range []string{name, pathPeer(name)} {
			if _, saved := e.stageWrites[k]; k != "" && !saved {
				kind, typed := e.shell.types[k]
				e.stageWrites[k] = savedLocal{e.shell.varState(k), kind, typed, e.shell.unique[k], e.shell.caseFlags[k], e.shell.readonly[k]}
			}
		}
	}
	kind := e.shell.types[name]
	// Zsh creates an integer on first arithmetic assignment, but does
	// not change the type of an existing scalar.
	if kind == "" && !e.Get(name).IsSet() {
		kind = arithmeticKind
	}
	if kind == arithmeticKind && e.literalBase != nil {
		return e.shell.assignBase(name, v.Str, kind, *e.literalBase)
	}
	return e.shell.assign(name, v.Str, kind)
}

func (m *machine) expression(s *syntax.Stmt, cfg *expand.Config) {
	if s.Background || len(s.Redirs) != 0 {
		m.fail(fmt.Errorf("run expressions alone in the foreground"))
		return
	}
	var ok bool
	var err error
	switch x := s.Cmd.(type) {
	case *syntax.TestClause:
		ok, err = testExpression(cfg, x.X)
	case *syntax.ArithmCmd:
		cfg.Env = arithmeticEnv{cfg.Env.(wordEnv), m, new(int)}
		var n int
		n, err = arithmetic(cfg, x.X)
		ok = n != 0
		if _, blocked := err.(readonlyError); blocked {
			m.reportCommandError("", err)
			m.status = 2
			return
		}
	}
	if err != nil {
		m.fail(err)
	} else if ok {
		m.status = 0
	} else {
		m.status = 1
	}
}

func testWord(cfg *expand.Config, expr syntax.TestExpr) (string, error) {
	w, ok := expr.(*syntax.Word)
	if !ok {
		return "", fmt.Errorf("expected a conditional operand")
	}
	return arrayLiteral(cfg, w)
}

// Evaluate only the selected branch. A substitution in a skipped test must
// never run. Test operands do not undergo field splitting or pathname expansion.
func testExpression(cfg *expand.Config, expr syntax.TestExpr) (bool, error) {
	switch x := expr.(type) {
	case *syntax.ParenTest:
		return testExpression(cfg, x.X)
	case *syntax.Word:
		v, err := arrayLiteral(cfg, x)
		return v != "", err
	case *syntax.UnaryTest:
		if x.Op == syntax.TsNot {
			v, err := testExpression(cfg, x.X)
			return !v, err
		}
		v, err := testWord(cfg, x.X)
		if err != nil {
			return false, err
		}
		switch x.Op {
		case syntax.TsOptSet:
			env, _ := cfg.Env.(wordEnv)
			return env.opts.enabled(v), nil
		case syntax.TsNempStr:
			return v != "", nil
		case syntax.TsEmpStr:
			return v == "", nil
		case syntax.TsVarSet:
			return cfg.Env.Get(v).Set, nil
		case syntax.TsSmbLink:
			f, err := os.Lstat(v)
			return err == nil && f.Mode()&os.ModeSymlink != 0, nil
		case syntax.TsRead, syntax.TsWrite, syntax.TsExec:
			mode := map[syntax.UnTestOperator]uint32{syntax.TsRead: 4, syntax.TsWrite: 2, syntax.TsExec: 1}[x.Op]
			return syscall.Access(v, mode) == nil, nil
		case syntax.TsExists, syntax.TsRegFile, syntax.TsDirect, syntax.TsNoEmpty, syntax.TsSocket, syntax.TsNmPipe:
			f, err := os.Stat(v)
			if err != nil {
				return false, nil
			}
			switch x.Op {
			case syntax.TsRegFile:
				return f.Mode().IsRegular(), nil
			case syntax.TsDirect:
				return f.IsDir(), nil
			case syntax.TsNoEmpty:
				return f.Size() > 0, nil
			case syntax.TsSocket:
				return f.Mode()&os.ModeSocket != 0, nil
			case syntax.TsNmPipe:
				return f.Mode()&os.ModeNamedPipe != 0, nil
			}
			return true, nil
		}
		return false, fmt.Errorf("unsupported test %s", x.Op)
	case *syntax.BinaryTest:
		op := x.Op.String()
		if op == "&&" || op == "||" {
			a, err := testExpression(cfg, x.X)
			if err != nil || a == (op == "||") {
				return a, err
			}
			return testExpression(cfg, x.Y)
		}
		a, err := testWord(cfg, x.X)
		if err != nil {
			return false, err
		}
		if op == "=" || op == "==" || op == "!=" {
			w, ok := x.Y.(*syntax.Word)
			if !ok {
				return false, fmt.Errorf("expected a pattern")
			}
			match, err := matchWord(cfg, w, a)
			if err != nil {
				return false, err
			}
			return match != (op == "!="), nil
		}
		b, err := testWord(cfg, x.Y)
		if err != nil {
			return false, err
		}
		switch op {
		case "<":
			return a < b, nil
		case ">":
			return a > b, nil
		case "=~":
			return regexp.MatchString(b, a)
		case "-nt", "-ot", "-ef":
			f, e := os.Stat(a)
			g, h := os.Stat(b)
			if e != nil || h != nil {
				return false, nil
			}
			if op == "-ef" {
				return os.SameFile(f, g), nil
			}
			if op == "-nt" {
				return f.ModTime().After(g.ModTime()), nil
			}
			return f.ModTime().Before(g.ModTime()), nil
		case "-eq", "-ne", "-ge", "-gt", "-le", "-lt":
			i, err := integerNumber(a)
			if err != nil {
				return false, err
			}
			j, err := integerNumber(b)
			if err != nil {
				return false, err
			}
			switch op {
			case "-eq":
				return i == j, nil
			case "-ne":
				return i != j, nil
			case "-ge":
				return i >= j, nil
			case "-gt":
				return i > j, nil
			case "-le":
				return i <= j, nil
			case "-lt":
				return i < j, nil
			}
		}
		return false, fmt.Errorf("unsupported comparison %s", op)
	}
	return false, fmt.Errorf("unsupported conditional")
}

func arithmeticWrite(node syntax.Node) bool {
	switch x := node.(type) {
	case *syntax.UnaryArithm:
		return x.Op == syntax.Inc || x.Op == syntax.Dec
	case *syntax.BinaryArithm:
		switch x.Op {
		case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn, syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
			return true
		}
	}
	return false
}

// Only explicit arithmetic gets a writable environment. Copy the config so
// the following words still see a wordEnv, including their parameter flags.
func expandArithmetic(cfg *expand.Config, expr syntax.ArithmExpr) (int, error) {
	local := *cfg
	if e, ok := cfg.Env.(wordEnv); ok && e.machine != nil {
		local.Env = arithmeticEnv{e, e.machine, new(int)}
	}
	expr, err := nestedArithmetic(&local, expr)
	if err != nil {
		return 0, err
	}
	return arithmetic(&local, expr)
}

// Zsh reads base markers even in skipped branches. Inspect only literal
// tokens, without expanding words, resolving names or performing writes.
func skippedBases(cfg *expand.Config, expr syntax.ArithmExpr) {
	e, ok := cfg.Env.(arithmeticEnv)
	if !ok || e.literalBase == nil {
		return
	}
	syntax.Walk(expr, func(node syntax.Node) bool {
		if w, ok := node.(*syntax.Word); ok {
			if _, base, err := numberLiteral(w.Lit(), true); base != 0 && err == nil {
				*e.literalBase = base
			}
			return false
		}
		return true
	})
}

// Preserve short-circuiting even in assignments and nested arithmetic.
// The expansion library evaluates both operands of logical operators.
func arithmetic(cfg *expand.Config, expr syntax.ArithmExpr) (int, error) {
	literal := func(n int) *syntax.Word {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: strconv.Itoa(n)}}}
	}
	switch x := expr.(type) {
	case *syntax.Word:
		if raw := x.Lit(); raw != "" {
			if n, base, err := numberLiteral(raw, true); base != 0 || err != nil || decimalToken(raw) {
				if e, ok := cfg.Env.(arithmeticEnv); ok && e.literalBase != nil && base != 0 && err == nil {
					*e.literalBase = base
				}
				return n, err
			}
		}
		if len(x.Parts) == 1 {
			if p, ok := x.Parts[0].(*syntax.ParamExp); ok {
				if strings.HasPrefix(p.Param.Value, "+") {
					return presenceNumber(cfg, p)
				}
				// Resolve Zsh-specific numeric reads in the selected branch only.
				// Keep the result as data, never parse it as arithmetic source.
				flags, name := parseFlags(p.Param.Value)
				idx, _ := p.Index.(*syntax.Word)
				if p.Length && cfg.Env.Get(name).Kind == expand.Indexed || flags.has("+") || (name != p.Param.Value && strings.HasPrefix(name, "#") && len(name) > 1) || (idx != nil && (strings.HasPrefix(idx.Lit(), "(i)") || strings.HasPrefix(idx.Lit(), "(I)"))) {
					vals, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
					if err != nil || len(vals) == 0 {
						return 0, err
					}
					return integerNumber(vals[0])
				}
			}
		}
	case *syntax.ParenArithm:
		return arithmetic(cfg, x.X)
	case *syntax.UnaryArithm:
		if x.Op == syntax.Inc || x.Op == syntax.Dec {
			return expand.Arithm(cfg, x)
		}
		v, err := arithmetic(cfg, x.X)
		if err != nil {
			return 0, err
		}
		copy := *x
		copy.X = literal(v)
		return expand.Arithm(cfg, &copy)
	case *syntax.BinaryArithm:
		if joined, err := signedRadix(x); err != nil {
			return 0, err
		} else if joined != nil {
			return arithmetic(cfg, joined)
		}
		copy := *x
		if !arithmeticWrite(x) {
			a, err := arithmetic(cfg, x.X)
			if err != nil {
				return 0, err
			}
			switch x.Op.String() {
			case "&&":
				if a == 0 {
					skippedBases(cfg, x.Y)
					return 0, nil
				}
			case "||":
				if a != 0 {
					skippedBases(cfg, x.Y)
					return 1, nil
				}
			case "?":
				branches, ok := x.Y.(*syntax.BinaryArithm)
				if !ok {
					return 0, fmt.Errorf("expected conditional branches")
				}
				if a != 0 {
					n, err := arithmetic(cfg, branches.X)
					skippedBases(cfg, branches.Y)
					return n, err
				}
				skippedBases(cfg, branches.X)
				return arithmetic(cfg, branches.Y)
			}
			copy.X = literal(a)
		}
		b, err := arithmetic(cfg, x.Y)
		if err != nil {
			return 0, err
		}
		copy.Y = literal(b)
		return expand.Arithm(cfg, &copy)
	}
	return expand.Arithm(cfg, expr)
}

// Zsh expands explicit nested $((...)) before looking up bare names in
// the enclosing expression. Copy nodes so a loop can reuse the parsed tree.
func nestedArithmetic(cfg *expand.Config, expr syntax.ArithmExpr) (syntax.ArithmExpr, error) {
	var err error
	switch x := expr.(type) {
	case *syntax.BinaryArithm:
		v := *x
		v.X, err = nestedArithmetic(cfg, x.X)
		if err == nil {
			v.Y, err = nestedArithmetic(cfg, x.Y)
		}
		return &v, err
	case *syntax.UnaryArithm:
		v := *x
		v.X, err = nestedArithmetic(cfg, x.X)
		return &v, err
	case *syntax.ParenArithm:
		v := *x
		v.X, err = nestedArithmetic(cfg, x.X)
		return &v, err
	case *syntax.Word:
		var parts []syntax.WordPart
		for i, part := range x.Parts {
			if sub, ok := part.(*syntax.ArithmExp); ok {
				n, err := expandArithmetic(cfg, sub.X)
				if err != nil {
					return nil, err
				}
				if parts == nil {
					parts = append([]syntax.WordPart(nil), x.Parts...)
				}
				parts[i] = &syntax.Lit{Value: strconv.Itoa(n)}
			}
		}
		if parts != nil {
			return &syntax.Word{Parts: parts}, nil
		}
	}
	return expr, nil
}
