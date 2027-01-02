package main

import (
	_ "embed"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
)

//go:embed keymaps.txt
var keymapData string

// Only customized keys travel to subshells. Hex keeps arbitrary key and
// macro bytes (including invalid UTF-8) intact through JSON.
type keyBinding struct {
	Widget string
	Macro  bool
}
type keyMap struct {
	Base    string
	Changes map[string]keyBinding
}
type keyMaps struct {
	// Keymaps are enumerated by hash bucket, newest collision first.
	Order   []string
	Buckets uint32
	Names   map[string]string
	Tables  map[string]*keyMap
}

func keyHex(s string) string   { return hex.EncodeToString([]byte(s)) }
func keyBytes(s string) string { b, _ := hex.DecodeString(s); return string(b) }
func decodeKey(s string) string {
	var b strings.Builder
	printEscapes(&b, s, false, true)
	return b.String()
}

var defaultKeys = func() map[string]map[string]keyBinding {
	out := map[string]map[string]keyBinding{}
	var table map[string]keyBinding
	for line := range strings.SplitSeq(keymapData, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			table = map[string]keyBinding{}
			out[line[1:len(line)-1]] = table
			continue
		}
		spec, widget, _ := strings.Cut(line, " ")
		v := keyBinding{Widget: widget}
		if strings.HasPrefix(widget, "\"") {
			v = keyBinding{Widget: keyHex(decodeKey(widget[1 : len(widget)-1])), Macro: true}
		}
		a, b, r := strings.Cut(spec, "-")
		if !r {
			table[keyBytes(a)] = v
			continue
		}
		for n := int(keyBytes(a)[0]); n <= int(keyBytes(b)[0]); n++ {
			table[string([]byte{byte(n)})] = v
		}
	}
	return out
}()

func (m *machine) initKeys() {
	s := &keyMaps{Names: map[string]string{}, Tables: map[string]*keyMap{}}
	for name := range defaultKeys {
		s.Names[name] = name
		s.Tables[name] = &keyMap{Base: name}
	}
	s.Names["main"] = "emacs"
	s.Order = strings.Fields("visual viopp command .safe vicmd main isearch viins emacs")
	s.Buckets = 7
	m.keys = s
}

func (s *keyMaps) namesInOrder() []string {
	if s.Buckets == 0 {
		// Child state from a shell predating the order metadata.
		s.Buckets = 7
		s.Order = slices.Sorted(maps.Keys(s.Names))
		s.sortNames()
	}
	return slices.Clone(s.Order)
}

func (s *keyMaps) sortNames() {
	slices.SortStableFunc(s.Order, func(a, b string) int {
		return int(parameterHash(a)%s.Buckets) - int(parameterHash(b)%s.Buckets)
	})
}

func (s *keyMaps) addName(name, id string) {
	s.Order = append([]string{name}, s.namesInOrder()...)
	s.Names[name] = id
	s.sortNames()
	// Rehashing walks the old chains and prepends each entry.
	if len(s.Order) >= 2*int(s.Buckets) {
		s.Buckets *= 4
		slices.Reverse(s.Order)
		s.sortNames()
	}
}

func (s *keyMaps) remove(name string) {
	if i := slices.Index(s.Order, name); i >= 0 {
		s.Order = slices.Delete(s.Order, i, i+1)
	}
	id := s.Names[name]
	delete(s.Names, name)
	if id != name {
		return
	}
	t := s.Tables[id]
	delete(s.Tables, id)
	next := ""
	for alias, target := range s.Names {
		if target == id && (next == "" || alias < next) {
			next = alias
		}
	}
	if next != "" {
		s.Tables[next] = t
		for alias, target := range s.Names {
			if target == id {
				s.Names[alias] = next
			}
		}
	}
}
func (s *keyMaps) lookup(name string) (*keyMap, error) {
	t := s.Tables[s.Names[name]]
	if t == nil {
		return nil, fmt.Errorf("no such keymap `%s'", name)
	}
	return t, nil
}

func (t *keyMap) bindings() map[string]keyBinding {
	b := map[string]keyBinding{}
	maps.Copy(b, defaultKeys[t.Base])
	for k, v := range t.Changes {
		key := keyBytes(k)
		if v.Widget == "undefined-key" && !v.Macro {
			delete(b, key)
		} else {
			b[key] = v
		}
	}
	return b
}

func quotedKey(key string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c >= 128 {
			b.WriteString("\\M-")
			c -= 128
		}
		if c < 32 || c == 127 {
			b.WriteByte('^')
			c ^= 64
		} else if c == '^' {
			b.WriteByte('\\')
		}
		switch c {
		case '\\':
			b.WriteString("\\\\\\\\")
		case '"', '$', 96:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func bindWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func showKey(name, key, last string, v keyBinding, list bool) {
	text := quotedKey(key)
	if key != last {
		text += "-" + quotedKey(last)
	}
	widget := v.Widget
	if v.Macro {
		widget = quotedKey(keyBytes(widget))
	} else if widget == "" {
		widget = "undefined-key"
	} else if list {
		widget = bindWord(widget)
	}
	if list {
		fmt.Print("bindkey ")
		if key != last {
			fmt.Print("-R ")
		}
		if v.Macro {
			fmt.Print("-s ")
		}
		switch name {
		case "main":
		case "vicmd":
			fmt.Print("-a ")
		default:
			fmt.Printf("-M %s ", bindWord(name))
		}
		if strings.HasPrefix(key, "-") {
			fmt.Print("-- ")
		}
	}
	fmt.Println(text, widget)
}

func showKeys(name string, keys map[string]keyBinding, prefix string, list bool) {
	sorted := slices.Sorted(maps.Keys(keys))
	for i := 0; i < len(sorted); i++ {
		k := sorted[i]
		if !strings.HasPrefix(k, prefix) || prefix != "" && k == prefix {
			continue
		}
		for len(sorted[i]) == 1 && i+1 < len(sorted) && len(sorted[i+1]) == 1 && int(sorted[i][0])+1 == int(sorted[i+1][0]) && keys[sorted[i+1]] == keys[k] {
			i++
		}
		showKey(name, k, sorted[i], keys[k], list)
	}
}

func (m *machine) bindkey(args []string) error {
	var op, sel byte
	name := "main"
	var list, ranges, prefix bool
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0][1:]
		args = args[1:]
		if opt == "-" || opt == "" {
			break
		}
		for len(opt) > 0 {
			c := opt[0]
			opt = opt[1:]
			switch c {
			case 'l', 'd', 'D', 'N', 'A', 'r', 's':
				if op != 0 && op != c {
					return fmt.Errorf("incompatible operation selection options")
				}
				op = c
			case 'M', 'a', 'e', 'v':
				if sel != 0 && sel != c {
					return fmt.Errorf("incompatible keymap selection options")
				}
				sel = c
				switch c {
				case 'M':
					if opt != "" {
						name, opt = opt, ""
					} else if len(args) != 0 {
						name, args = args[0], args[1:]
					} else {
						return fmt.Errorf("argument expected: -M")
					}
				case 'a':
					name = "vicmd"
				case 'e':
					name = "emacs"
				case 'v':
					name = "viins"
				}
			case 'L':
				list = true
			case 'R':
				ranges = true
			case 'p':
				prefix = true
			default:
				return fmt.Errorf("bad option: -%c", c)
			}
		}
	}
	if sel != 0 && strings.ContainsRune("ldDNA", rune(op)) {
		return fmt.Errorf("keymap cannot be selected with -%c", op)
	}
	min, max := 0, -1
	switch op {
	case 'd':
		max = 0
	case 'N':
		min, max = 1, 2
	case 'A':
		min, max = 2, 2
	case 'D', 'r':
		min = 1
	case 's':
		min = 2
	}
	if len(args) < min {
		return fmt.Errorf("not enough arguments for -%c", op)
	}
	if max >= 0 && len(args) > max {
		return fmt.Errorf("too many arguments for -%c", op)
	}
	if m.keys == nil || op == 'd' {
		m.initKeys()
	}
	s := m.keys
	switch op {
	case 'd':
		return nil
	case 'l':
		if len(args) == 0 {
			args = slices.Sorted(maps.Keys(s.Names))
		}
		for _, n := range args {
			id, ok := s.Names[n]
			if !ok {
				return fmt.Errorf("no such keymap: `%s'", n)
			}
			if !list {
				fmt.Println(n)
			} else if n != id {
				fmt.Println("bindkey -A", bindWord(id), bindWord(n))
			} else if n != ".safe" {
				fmt.Println("bindkey -N", bindWord(n))
			}
		}
		return nil
	case 'D':
		for _, n := range args {
			if _, err := s.lookup(n); err != nil {
				return err
			}
			if n == ".safe" {
				return fmt.Errorf("keymap name `.safe' is protected")
			}
			s.remove(n)
		}
		return nil
	case 'N', 'A':
		dst := args[0]
		if op == 'A' {
			dst = args[1]
		}
		if dst == ".safe" {
			return fmt.Errorf("keymap name `.safe' is protected")
		}
		var t keyMap
		if len(args) == 2 {
			src := args[1]
			if op == 'A' {
				src = args[0]
			}
			from, err := s.lookup(src)
			if err != nil {
				return err
			}
			if op == 'A' {
				if s.Names[dst] != s.Names[src] {
					s.remove(dst)
					s.addName(dst, s.Names[src])
				}
				return nil
			}
			t = *from
			t.Changes = maps.Clone(t.Changes)
		}
		s.remove(dst)
		s.addName(dst, dst)
		s.Tables[dst] = &t
		return nil
	}
	t, err := s.lookup(name)
	if err != nil {
		return err
	}
	if sel == 'e' || sel == 'v' {
		if s.Names["main"] != s.Names[name] {
			s.remove("main")
			s.addName("main", s.Names[name])
		}
		if op == 0 {
			return nil
		}
	}
	if prefix && len(args) == 0 {
		return fmt.Errorf("option -p requires a prefix string")
	}
	if op == 0 && len(args) <= 1 {
		keys := t.bindings()
		if len(args) == 0 {
			showKeys(name, keys, "", list)
		} else {
			k := decodeKey(args[0])
			if prefix {
				showKeys(name, keys, k, list)
			} else {
				showKey(name, k, k, keys[k], list)
			}
		}
		return nil
	}
	if s.Names[name] == ".safe" {
		return fmt.Errorf("keymap `.safe' is protected")
	}
	if op != 'r' && len(args)%2 != 0 {
		return fmt.Errorf("even number of arguments required")
	}
	if t.Changes == nil {
		t.Changes = map[string]keyBinding{}
	}
	for len(args) > 0 {
		raw := args[0]
		args = args[1:]
		k := decodeKey(raw)
		if k == "" {
			return fmt.Errorf("cannot bind to an empty key sequence")
		}
		v := keyBinding{Widget: "undefined-key"}
		if op != 'r' {
			v.Widget, args = args[0], args[1:]
			if op == 's' {
				v.Macro = true
				v.Widget = keyHex(decodeKey(v.Widget))
			}
		}
		switch {
		case ranges:
			if (len(k) != 2 && (len(k) != 3 || k[1] != '-')) || k[0] > k[len(k)-1] {
				return fmt.Errorf("malformed key range `%s'", raw)
			}
			for n := int(k[0]); n <= int(k[len(k)-1]); n++ {
				t.Changes[keyHex(string([]byte{byte(n)}))] = v
			}
		case prefix && op == 'r':
			for key := range t.bindings() {
				if key != k && strings.HasPrefix(key, k) {
					t.Changes[keyHex(key)] = v
				}
			}
		default:
			t.Changes[keyHex(k)] = v
		}
	}
	return nil
}
