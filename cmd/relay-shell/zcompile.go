package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Zsh 5.9 stores two images in a digest, one for each byte order. The
// three-byte offset in the preamble bounds the size of one image.
const zwcLimit = 1 << 24
const zwcMagic = 0x04050607

type zwcEntry struct {
	name string
	mode int
	code []uint32
	pool []byte
}

var errZwc = errors.New("invalid zwc file")
var errZwcSyntax = errors.New("unsupported wordcode syntax")
var errZwcSize = errors.New("compiled file too large")

func zwcPath(name string) string {
	if strings.HasSuffix(name, ".zwc") {
		return name
	}
	return name + ".zwc"
}

type zwcDirectory struct {
	names []string
	kind  string
	entry *zwcEntry
}

// Inspect the directory and optionally read one named entry from the same
// open descriptor. All offsets are in words except the byte
// lengths of the program and the instruction section.
func zwcIndex(file, want string) (*zwcDirectory, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, errors.New("can't open zwc file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 152 {
		return nil, errZwc
	}
	var head [52]byte
	if _, err = io.ReadFull(f, head[:]); err != nil {
		return nil, errZwc
	}
	order := binary.ByteOrder(binary.LittleEndian)
	if order.Uint32(head[:]) != zwcMagic {
		order = binary.BigEndian
	}
	if order.Uint32(head[:]) != zwcMagic || !bytes.Equal(head[8:12], []byte("5.9\x00")) {
		return nil, errZwc
	}
	size := int(binary.LittleEndian.Uint32(head[4:]) >> 8)
	start := int(order.Uint32(head[48:]))
	if int64(size)*2 != info.Size() || size%4 != 0 || start < 19 || start > size/4 {
		return nil, errZwc
	}
	data := make([]byte, start*4-48)
	if _, err = f.ReadAt(data, 48); err != nil {
		return nil, errZwc
	}
	index := &zwcDirectory{kind: "read"}
	for len(data) > 0 {
		if len(data) < 28 {
			return nil, errZwc
		}
		length := int(order.Uint32(data[4:]))
		ops := int(order.Uint32(data[12:]))
		words := int(order.Uint32(data[16:]))
		if int(order.Uint32(data)) != start || words < 7 || words > len(data)/4 || ops < 4 || ops%4 != 0 || ops > length || length > size-start*4 {
			return nil, errZwc
		}
		end := bytes.IndexByte(data[24:words*4], 0)
		if end <= 0 {
			return nil, errZwc
		}
		name := string(data[24 : 24+end])
		index.names = append(index.names, name)
		if want != "" && index.entry == nil && filepath.Base(name) == want {
			flags := order.Uint32(data[20:])
			if int(flags>>2) != strings.LastIndexByte(name, '/')+1 || flags&3 == 3 {
				return nil, errZwc
			}
			raw := make([]byte, length)
			if _, err = f.ReadAt(raw, int64(start*4)); err != nil {
				return nil, errZwc
			}
			entry := &zwcEntry{name: name, mode: int(flags & 3), code: make([]uint32, ops/4), pool: raw[ops:]}
			for i := range entry.code {
				entry.code[i] = order.Uint32(raw[4*i:])
			}
			index.entry = entry
		}
		data = data[words*4:]
		start += (length + 3) / 4
	}
	if start*4 != size {
		return nil, errZwc
	}

	if head[4]&1 != 0 {
		index.kind = "mapped"
	}
	return index, nil
}

func (e *zwcEntry) word(data []byte, token bool) uint32 {
	if len(data) == 0 {
		return 6
	}
	var v uint32
	if token {
		v = 1
	}
	if len(data) <= 3 {
		v |= 2
		for i, c := range data {
			v |= uint32(c) << (3 + 8*i)
		}
	} else {
		v |= uint32(len(e.pool)) << 2
		e.pool = append(append(e.pool, data...), 0)
	}
	return v
}

// Preserve quoting in the token stream. Never expand arguments or
// execute substitutions at compilation time.
func zwcArg(w *syntax.Word) ([]byte, bool, error) {
	if w == nil {
		return nil, false, nil
	}
	var buf []byte
	token := false
	mark := func(b byte) { buf = append(buf, b); token = true }
	literal := func(s string, quote byte) error {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == 0 {
				return errZwcSyntax
			}
			if c >= 0x83 && c <= 0xa2 {
				buf = append(buf, 0x83, c^32)
				continue
			}
			if quote != 0x9d && c == '\\' {
				return errZwcSyntax
			}
			if quote == 0 {
				switch c {
				case '-':
					mark(0x9b)
					continue
				case '=':
					mark(0x8d)
					continue
				case '*':
					mark(0x87)
					continue
				case '?':
					mark(0x97)
					continue
				case '~':
					mark(0x98)
					continue
				case '#', '[', ']', '{', '}', '$', '^', '(', ')', '|', '<', '>', '`':
					return errZwcSyntax
				}
			}
			buf = append(buf, c)
		}
		return nil
	}
	var parts func([]syntax.WordPart, byte) error
	parts = func(list []syntax.WordPart, q byte) error {
		for _, part := range list {
			switch p := part.(type) {
			case *syntax.Lit:
				if err := literal(p.Value, q); err != nil {
					return err
				}
			case *syntax.SglQuoted:
				if p.Dollar {
					return errZwcSyntax
				}
				mark(0x9d)
				if err := literal(p.Value, 0x9d); err != nil {
					return err
				}
				mark(0x9d)
			case *syntax.DblQuoted:
				if p.Dollar {
					return errZwcSyntax
				}
				mark(0x9e)
				if err := parts(p.Parts, 0x9e); err != nil {
					return err
				}
				mark(0x9e)
			case *syntax.ParamExp:
				if p.Param == nil || p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || p.Exp != nil {
					return errZwcSyntax
				}
				if q != 0 {
					mark(0x8c)
				} else {
					mark(0x85)
				}
				if !p.Short {
					mark(0x8f)
				}
				if q == 0 && p.Param.Value == "#" {
					mark(0x84)
				} else if q == 0 && p.Param.Value == "$" {
					mark(0x85)
				} else if err := literal(p.Param.Value, q); err != nil {
					return err
				}
				if !p.Short {
					mark(0x90)
				}
			default:
				return errZwcSyntax
			}
		}
		return nil
	}
	err := parts(w.Parts, 0)
	return buf, token, err
}

func (e *zwcEntry) compile(stmts []*syntax.Stmt, lines []int) error {
	add := func(w *syntax.Word) error {
		data, tok, err := zwcArg(w)
		if err != nil {
			return err
		}
		e.code = append(e.code, e.word(data, tok))
		return nil
	}
	for i, s := range stmts {
		c, ok := s.Cmd.(*syntax.CallExpr)
		if !ok || s.Negated || s.Background || s.Coprocess || len(s.Redirs) > 0 {
			return errZwcSyntax
		}
		// LIST, SUBLIST, optional line number, assignments, SIMPLE, arguments.
		base := len(e.code)
		e.code = append(e.code, 0x41, 2)
		if i == len(stmts)-1 {
			e.code[base] |= 0x200
		}
		if len(c.Args) > 0 {
			line := s.Pos().Line()
			if i < len(lines) {
				line = uint(lines[i])
			}
			e.code = append(e.code, uint32(line+1)<<6|3)
		}
		for _, a := range c.Assigns {
			if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || !syntax.ValidName(a.Name.Value) {
				return errZwcSyntax
			}
			e.code = append(e.code, 5, e.word([]byte(a.Name.Value), false))
			if err := add(a.Value); err != nil {
				return err
			}
		}
		e.code = append(e.code, uint32(len(c.Args))<<5|6)
		for _, w := range c.Args {
			if err := add(w); err != nil {
				return err
			}
		}
		n := len(e.code) - base
		if n >= 1<<21 || len(e.code)*4+len(e.pool) >= zwcLimit {
			return errZwcSize
		}
		if len(c.Args) == 0 {
			e.code[base] |= 0x400 | uint32(n-1)<<11
		} else {
			e.code[base+1] |= uint32(n-2) << 10
		}
	}
	e.code = append(e.code, 0)
	return nil
}

func (e *zwcEntry) length() int { return 4*len(e.code) + len(e.pool) }
func (e *zwcEntry) header() int { return 6 + (len(e.name)+4)/4 }

func zwcWrite(file string, entries []zwcEntry, opts map[byte]bool) error {
	words, size := 12, 0
	for _, e := range entries {
		words += e.header()
		size += (e.length() + 3) &^ 3
		if size+words*4 >= zwcLimit {
			return errZwcSize
		}
	}
	size += words * 4
	buf := make([]byte, size*2)
	for i, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		p := buf[i*size:]
		binary.LittleEndian.PutUint32(p[4:], uint32(size)<<8)
		p[4] = byte(i * 2)
		if opts['M'] || !opts['R'] && size > 4096 {
			p[4] |= 1
		}
		copy(p[8:], "5.9")
		order.PutUint32(p, zwcMagic)
		pos, off := 48, words*4
		for _, e := range entries {
			flags := e.mode | ((strings.LastIndexByte(e.name, '/') + 1) << 2)
			for _, v := range []int{off / 4, e.length(), 0, 4 * len(e.code), e.header(), flags} {
				order.PutUint32(p[pos:], uint32(v))
				pos += 4
			}
			copy(p[pos:], e.name)
			pos += (e.header() - 6) * 4
			for _, v := range e.code {
				order.PutUint32(p[off:], v)
				off += 4
			}
			copy(p[off:], e.pool)
			off += (len(e.pool) + 3) &^ 3
		}
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".rlsh-zwc-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(buf)
	if err == nil {
		err = f.Chmod(0400)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func (m *machine) zcompile(args []string) int {
	fail := func(format string, values ...any) int {
		m.reportCommandError("zcompile", fmt.Errorf(format, values...))
		return 1
	}
	opts := map[byte]bool{}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		a := args[0]
		args = args[1:]
		if a == "-" || a == "--" {
			break
		}
		for _, o := range a[1:] {
			if !strings.ContainsRune("UzkRMcamt", o) {
				return fail("bad option: -%c", o)
			}
			opts[byte(o)] = true
		}
	}
	funcs := opts['a'] || opts['c']
	if opts['k'] && opts['z'] || opts['R'] && opts['M'] || opts['m'] && !funcs || opts['c'] && (opts['U'] || opts['z'] || opts['k']) {
		return fail("illegal combination of options")
	}
	if len(args) == 0 {
		return fail("too few arguments")
	}
	file := zwcPath(args[0])
	names := args[1:]
	if opts['t'] {
		index, err := zwcIndex(file, "")
		if err != nil {
			return fail("%s: %s", err, file)
		}
		if len(names) == 0 {
			fmt.Printf("zwc file (%s) for zsh-5.9\n", index.kind)
			for _, n := range index.names {
				fmt.Println(n)
			}
			return 0
		}
		seen := map[string]bool{}
		for _, n := range index.names {
			seen[filepath.Base(n)] = true
		}
		for _, n := range names {
			if !seen[n] {
				return 1
			}
		}
		return 0
	}
	mode := 0
	if opts['k'] {
		mode = 1
	} else if opts['z'] || funcs {
		mode = 2
	}
	if funcs && (len(names) == 0 || opts['m']) {
		patterns := names
		names = nil
		for _, n := range m.functionNames() {
			loaded := m.procedures[n] != nil
			if loaded && !opts['c'] || !loaded && !opts['a'] {
				continue
			}
			if len(patterns) == 0 {
				names = append(names, n)
				continue
			}
			for _, pat := range patterns {
				if ok, _ := filepath.Match(pat, n); ok {
					names = append(names, n)
					break
				}
			}
		}
		if len(names) == 0 {
			return fail("no functions")
		}
	} else if !funcs && len(names) == 0 {
		names = []string{strings.TrimSuffix(file, ".zwc")}
	}
	var entries []zwcEntry
	total := 0
	for _, n := range names {
		path := n
		e := zwcEntry{name: n, mode: mode}
		var body *syntax.Stmt
		var origin functionOrigin
		if funcs {
			if !m.hasFunction(n) {
				return fail("unknown function: %s", n)
			}
			body = m.procedures[n]
			if body != nil {
				if !opts['c'] {
					return fail("function is already loaded: %s", n)
				}
			} else {
				if !opts['a'] {
					return fail("function is not loaded: %s", n)
				}
				dir, compiled, err := m.functionDir(n, m.lazy[n].dir)
				if err != nil {
					return fail("can't load function: %s", n)
				}
				if compiled != nil {
					body, origin.Lines, err = compiled.body, compiled.lines, compiled.err
					if err != nil {
						return fail("can't load function: %s", n)
					}
				}
				path = dir + "/" + n
			}
		}
		if body == nil {
			if path == file {
				return fail("can't read file: %s", path)
			}
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				return fail("can't open file: %s", path)
			}
			if info.Size() >= zwcLimit {
				return fail("%s", errZwcSize)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return fail("can't read file: %s", path)
			}
			body, err = m.functionFile("", string(data), true, &origin)
			if err != nil {
				return fail("can't read file: %s", path)
			}
			if !opts['U'] {
				if err = m.expandAliases([]*syntax.Stmt{body}); err != nil {
					return fail("%s", err)
				}
			}
		}
		block, ok := body.Cmd.(*syntax.Block)
		if !ok || len(body.Redirs) > 0 {
			return fail("%s: %s", errZwcSyntax, n)
		}
		if err := e.compile(block.Stmts, origin.Lines); err != nil {
			return fail("%s: %s", err, n)
		}
		total += e.length() + e.header()*4
		if total >= zwcLimit {
			return fail("%s", errZwcSize)
		}
		entries = append(entries, e)
	}
	if err := zwcWrite(file, entries, opts); err != nil {
		return fail("can't write zwc file: %s", file)
	}
	return 0
}
