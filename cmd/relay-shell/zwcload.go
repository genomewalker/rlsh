package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type zwcProgram struct {
	body  *syntax.Stmt
	lines []int
	mode  int
	err   error
}

// Search newest first, preferring the directory digest on ties. Zsh
// compares second-resolution mtimes. A directly named digest stands alone.
func compiledEntry(dir, name string, source os.FileInfo) *zwcProgram {
	if source != nil && !source.Mode().IsRegular() {
		return nil
	}
	path := name
	if dir != "" {
		path = dir + "/" + name
	}
	var best *zwcEntry
	var newest int64
	if source != nil {
		newest = source.ModTime().Unix()
	}
	consider := func(file string) {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || (best != nil || source != nil) && info.ModTime().Unix() < newest {
			return
		}
		idx, err := zwcIndex(file, filepath.Base(name))
		if err == nil && idx.entry != nil {
			best = idx.entry
			newest = info.ModTime().Unix()
		}
	}
	if strings.HasSuffix(dir, ".zwc") {
		consider(dir)
	} else {
		if !strings.HasSuffix(path, ".zwc") {
			consider(path + ".zwc")
		}
		if dir != "" {
			consider(strings.TrimRight(dir, "/") + ".zwc")
		}
	}
	if best == nil {
		return nil
	}
	var origin functionOrigin
	body, err := best.program(&origin)
	// Keep source scripts usable when Zsh compiled a construct we cannot
	// represent yet. Never execute a prefix of a partially decoded list.
	if err == errZwcSyntax && source != nil {
		return nil
	}
	return &zwcProgram{body: body, lines: origin.Lines, mode: best.mode, err: err}
}

// Bound the expanded size independently of file size. Long words can
// reference the same pool string many times.
type zwcReader struct {
	*zwcEntry
	parser *syntax.Parser
	left   int
	pos    syntax.Pos
}

func (r *zwcReader) word(v uint32) (*syntax.Word, error) {
	var data []byte
	if v&2 != 0 {
		if v != 6 {
			if v&4 != 0 || v>>27 != 0 {
				return nil, errZwc
			}
			for v := v >> 3; v != 0; v >>= 8 {
				if byte(v) == 0 {
					return nil, errZwc
				}
				data = append(data, byte(v))
			}
		}
	} else {
		off := int(v >> 2)
		if off >= len(r.pool) || off > 0 && r.pool[off-1] != 0 {
			return nil, errZwc
		}
		tail := r.pool[off:]
		n := bytes.IndexByte(tail, 0)
		if n < 0 {
			return nil, errZwc
		}
		data = tail[:n]
	}
	r.left -= len(data) + 128
	if r.left < 0 {
		return nil, errZwcSize
	}
	if len(data) == 0 {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Left: r.pos, Right: r.pos}}}, nil
	}
	// Reconstruct just one word. Check its parsed tokens against the input
	// before admitting it to the AST. Never evaluate text from the pool.
	// Bound parser recursion and the number of word parts, including
	// adversarial nesting that would be rejected only after parsing.
	special := 0
	var s strings.Builder
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch c {
		case 0x83:
			i++
			if i == len(data) {
				return nil, errZwc
			}
			c = data[i] ^ 32
			if c < 0x83 || c > 0xa2 {
				return nil, errZwc
			}
		case 0x84:
			c = '#'
		case 0x85, 0x8c:
			c = '$'
		case 0x87:
			c = '*'
		case 0x8d:
			c = '='
		case 0x8f:
			c = '{'
		case 0x90:
			c = '}'
		case 0x97:
			c = '?'
		case 0x98:
			c = '~'
		case 0x9b:
			c = '-'
		case 0x9d:
			c = 39
		case 0x9e:
			c = '"'
		default:
			if c >= 0x83 && c <= 0xa2 {
				return nil, errZwcSyntax
			}
		}
		if strings.IndexByte("\"'\x60$(){}[]<>\\", c) >= 0 {
			special++
			if special > 1024 {
				return nil, errZwcSyntax
			}
			r.left -= 64
			if r.left < 0 {
				return nil, errZwcSize
			}
		}
		s.WriteByte(c)
	}
	var word *syntax.Word
	err := r.parser.Words(strings.NewReader(s.String()), func(w *syntax.Word) bool {
		if word != nil {
			word = nil
			return false
		}
		word = w
		return true
	})
	if err != nil || word == nil {
		return nil, errZwcSyntax
	}
	raw, tok, err := zwcArg(word)
	if err != nil || tok != (v&1 != 0) || !bytes.Equal(raw, data) {
		return nil, errZwcSyntax
	}
	return word, nil
}

// Decode the entire list before running the first command. Accept only the
// LIST/SUBLIST/ASSIGN/SIMPLE forms emitted by the compiler.
func (e *zwcEntry) program(origin *functionOrigin) (*syntax.Stmt, error) {
	r := zwcReader{zwcEntry: e, parser: syntax.NewParser(), left: zwcLimit}
	block := &syntax.Block{}
	line := uint(1)
	for code := e.code; ; {
		if len(code) == 1 && code[0] == 0 {
			break
		}
		if len(code) < 4 {
			return nil, errZwc
		}
		list, sub := code[0], code[1]
		assignOnly := list&0x400 != 0
		size := int(sub>>10) + 2
		at := 3
		if assignOnly {
			size = int(list>>11) + 1
			at = 2
			if sub != 2 || list&0x7ff&^0x200 != 0x441 {
				return nil, errZwcSyntax
			}
		} else {
			if list&^0x200 != 0x41 || sub&1023 != 2 || code[2]&63 != 3 || code[2]>>6 < 2 {
				return nil, errZwcSyntax
			}
			line = uint(code[2]>>6) - 1
		}
		if size <= at || size >= len(code) || (list&0x200 != 0) != (size == len(code)-1) {
			return nil, errZwc
		}
		r.pos = syntax.NewPos(0, line, 1)
		call := &syntax.CallExpr{}
		for at < size && code[at] == 5 {
			if at+3 >= size {
				return nil, errZwc
			}
			name, err := r.word(code[at+1])
			if err != nil || !syntax.ValidName(name.Lit()) {
				return nil, errZwc
			}
			value, err := r.word(code[at+2])
			if err != nil {
				return nil, err
			}
			call.Assigns = append(call.Assigns, &syntax.Assign{Name: name.Parts[0].(*syntax.Lit), Value: value})
			at += 3
		}
		count := size - at - 1
		if code[at] != uint32(count)<<5|6 || (count == 0) != assignOnly || count == 0 && len(call.Assigns) == 0 {
			return nil, errZwcSyntax
		}
		for _, v := range code[at+1 : size] {
			w, err := r.word(v)
			if err != nil {
				return nil, err
			}
			call.Args = append(call.Args, w)
		}
		block.Stmts = append(block.Stmts, &syntax.Stmt{Position: r.pos, Cmd: call})
		origin.Lines = append(origin.Lines, int(line))
		code = code[size:]
	}
	return &syntax.Stmt{Cmd: block}, nil
}
