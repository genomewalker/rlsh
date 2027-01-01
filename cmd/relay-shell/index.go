package main

import (
	"errors"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errIndex = errors.New("invalid or oversized array index")

// Restrict every intermediate to signed 32 bits. Products and left shifts
// then fit in int64. Reads never execute code or interpret a variable as an
// expression, and writes still enforce maxArraySize before allocating.
func indexNumber(cfg *expand.Config, expr syntax.ArithmExpr, depth int) (int64, error) {
	if depth > 64 {
		return 0, errIndex
	}
	eval := func(child syntax.ArithmExpr) (int64, error) { return indexNumber(cfg, child, depth+1) }
	var n int64
	switch x := expr.(type) {
	case *syntax.Word:
		if len(x.Parts) != 1 {
			return 0, errIndex
		}
		var raw string
		var length, positional bool
		switch p := x.Parts[0].(type) {
		case *syntax.Lit:
			raw = p.Value
		case *syntax.ParamExp:
			positional = p.Param.Value != "" && strings.Trim(p.Param.Value, "0123456789") == ""
			if p.Index != nil || p.Exp != nil || p.Repl != nil || p.Slice != nil || p.Excl || !positional && !namePattern.MatchString(p.Param.Value) {
				return 0, errIndex
			}
			raw, length = p.Param.Value, p.Length
		default:
			return 0, errIndex
		}
		if positional || namePattern.MatchString(raw) {
			v := cfg.Env.Get(raw)
			if !v.IsSet() && cfg.NoUnset {
				return 0, errors.New("unset array index variable")
			}
			if length {
				switch v.Kind {
				case expand.Indexed:
					return int64(len(v.List)), nil
				case expand.Associative:
					return int64(len(v.Map)), nil
				default:
					return int64(utf8.RuneCountInString(v.Str)), nil
				}
			}
			if v.Kind == expand.Indexed || v.Kind == expand.Associative {
				return 0, errIndex
			}
			raw = v.Str
			if raw == "" {
				return 0, nil
			}
		}
		n, err := integerNumber(raw)
		v := int64(n)
		if err != nil || v < -1<<31 || v > 1<<31-1 {
			return 0, errIndex
		}
		return v, nil
	case *syntax.ParenArithm:
		return eval(x.X)
	case *syntax.UnaryArithm:
		a, err := eval(x.X)
		if err != nil {
			return 0, err
		}
		switch x.Op.String() {
		case "+":
			n = a
		case "-":
			n = -a
		case "~":
			n = ^a
		case "!":
			if a == 0 {
				n = 1
			}
		default:
			return 0, errIndex
		}
	case *syntax.BinaryArithm:
		a, err := eval(x.X)
		if err != nil {
			return 0, err
		}
		b, err := eval(x.Y)
		if err != nil {
			return 0, err
		}
		switch x.Op.String() {
		case "+":
			n = a + b
		case "-":
			n = a - b
		case "*":
			n = a * b
		case "/", "%":
			if b == 0 {
				return 0, errIndex
			}
			if x.Op.String() == "/" {
				n = a / b
			} else {
				n = a % b
			}
		case "**":
			if b < 0 || b > 31 {
				return 0, errIndex
			}
			n = 1
			for ; b > 0; b-- {
				n *= a
				if n < -1<<31 || n >= 1<<31 {
					return 0, errIndex
				}
			}
		case "<<", ">>":
			if b < 0 || b > 31 {
				return 0, errIndex
			}
			if x.Op.String() == "<<" {
				n = a << b
			} else {
				n = a >> b
			}
		case "&":
			n = a & b
		case "|":
			n = a | b
		case "^":
			n = a ^ b
		default:
			return 0, errIndex
		}
	default:
		return 0, errIndex
	}
	if n < -1<<31 || n >= 1<<31 {
		return 0, errIndex
	}
	return n, nil
}

func arrayIndexText(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	n, err := indexNumber(cfg, expr, 0)
	return strconv.FormatInt(n, 10), err
}

// Locate a literal closing bracket before permitting arithmetic side
// effects. Only decimal results and variable names enter the index parser.
func shortIndex(cfg *expand.Config, parts []syntax.WordPart) (*syntax.Lit, int, error) {
	end := -1
	for i, part := range parts {
		if i > 128 {
			break
		}
		switch x := part.(type) {
		case *syntax.Lit:
			if strings.Contains(x.Value, "]") {
				end = i
			}
		case *syntax.ParamExp:
			if !namePattern.MatchString(x.Param.Value) || x.Length || x.Width || x.Excl || x.Names != 0 || x.Index != nil || x.Exp != nil || x.Repl != nil || x.Slice != nil {
				return nil, 0, errIndex
			}
		case *syntax.ArithmExp:
		default:
			return nil, 0, errIndex
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return nil, 0, errIndex
	}
	var s strings.Builder
	for _, part := range parts[:end+1] {
		if s.Len() > 4096 {
			return nil, 0, errIndex
		}
		switch x := part.(type) {
		case *syntax.Lit:
			s.WriteString(x.Value)
		case *syntax.ArithmExp:
			n, err := expandArithmetic(cfg, x.X)
			if err != nil {
				return nil, 0, err
			}
			s.WriteString(strconv.Itoa(n))
		case *syntax.ParamExp:
			s.WriteByte('$')
			s.WriteString(x.Param.Value)
		}
	}
	return &syntax.Lit{Value: s.String()}, end, nil
}

func shortIndexText(cfg *expand.Config, s string) (string, error) {
	if len(s) > 4096 || strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_$+-*/%&|^~<>,() \t") != "" {
		return "", errIndex
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(s, " \t")) {
		return "", errIndex
	}
	return readIndex(cfg, expr)
}

// Bash rejects the inner bracket of table[$keys[1]]. Mask only a
// signed decimal subscript that ends the outer key.
func nestedKeyIndex(src string, at int) string {
	if at < 3 || at >= len(src) || src[at] != '[' {
		return ""
	}
	prefix := src[max(0, at-4096):at]
	start := strings.LastIndex(prefix, "[$")
	if start < 0 || !namePattern.MatchString(prefix[start+2:]) {
		return ""
	}
	end := strings.Index(src[at:min(len(src), at+4096)], "]]")
	if end < 2 {
		return ""
	}
	digits := strings.TrimPrefix(src[at+1:at+end], "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	return src[at : at+end+1]
}

var dashedKey = regexp.MustCompile(`^-?[a-zA-Z_][a-zA-Z0-9_-]*-$`)

// Restore a complete literal key or the suffix of a single short
// expansion. Normal array expansion supplies the text key.
func restoreKeyIndex(expr syntax.ArithmExpr, indexes map[int]string) {
	if len(indexes) == 0 {
		return
	}
	w, ok := expr.(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return
	}
	if lit, ok := w.Parts[0].(*syntax.Lit); ok {
		at := int(lit.Pos().Offset())
		if key := indexes[at]; key != "" && dashedKey.MatchString(key) && lit.Value == strings.Repeat("_", len(key)) {
			lit.Value = key
			delete(indexes, at)
		}
		return
	}
	p, ok := w.Parts[0].(*syntax.ParamExp)
	if !ok || !p.Short || p.Index != nil {
		return
	}
	end := p.Param.End()
	for at, s := range indexes {
		n := at - int(p.Param.Pos().Offset())
		if n > 0 && at+len(s) == int(end.Offset()) && n+len(s) == len(p.Param.Value) && p.Param.Value[n:] == strings.Repeat("_", len(s)) {
			pos := syntax.NewPos(uint(at), end.Line(), end.Col()-uint(len(s)))
			p.Param.Value, p.Param.ValueEnd = p.Param.Value[:n], pos
			w.Parts = append(w.Parts, &syntax.Lit{ValuePos: pos, ValueEnd: end, Value: s})
			delete(indexes, at)
			return
		}
	}
}

// Only allow simple literal, positional and variable reads with an
// optional constant offset. The parser still builds the real index AST.
const simpleIndexPattern = `(-?[0-9]+|[@*]|(\$[0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*)([-+][0-9]+)?)`

var mathIndex = regexp.MustCompile("^" + simpleIndexPattern + "$")

// The arithmetic parser accepts a[i] but rejects $a[i]. Give it a name
// with the same byte length and require the complete indexed parameter
// on the final parse. Keep ordinary index expressions in the parser.
func maskMathName(src string, at int, names, masks map[int]string, searches map[int]bool) bool {
	if at < 2 || at >= len(src) || src[at] != '[' {
		return false
	}
	pos := strings.LastIndexByte(src[max(0, at-4096):at], '$')
	if pos < 0 {
		return false
	}
	pos += max(0, at-4096)
	name := src[pos+1 : at]
	base := strings.TrimPrefix(name, "#")
	if !namePattern.MatchString(base) || names[pos] != "" || masks[pos] != "" {
		return false
	}
	if sub := searchSubscript(src[at:]); sub != "" {
		if masks[at+1] != "" {
			return false
		}
		masks[at+1] = sub
		searches[at+1] = true
	} else {
		raw, _, ok := strings.Cut(src[at+1:min(len(src), at+4097)], "]")
		if !ok || !mathIndex.MatchString(raw) {
			return false
		}
	}
	names[pos] = name
	return true
}

func restoreMathName(p *syntax.ParamExp, names map[int]string) {
	start := p.Param.Pos()
	at := int(start.Offset())
	name := names[at]
	base := strings.TrimPrefix(name, "#")
	width := 1 + len(name) - len(base)
	if name != "" && p.Short && p.Index != nil && p.Param.Value == strings.Repeat("_", width)+base {
		p.Param.Value = base
		p.Param.ValuePos = syntax.NewPos(start.Offset()+uint(width), start.Line(), start.Col()+uint(width))
		if base != name {
			// A short indexed expression prints as a bare a[i] without
			// the length operator. Preserve it in child commands by
			// printing the equivalent braced form, ending at the ']'.
			p.Length, p.Short, p.Rbrace = true, false, p.Index.End()
		}
		delete(names, at)
	}
}
