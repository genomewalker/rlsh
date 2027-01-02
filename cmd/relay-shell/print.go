package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Run a pipeline stage with argv preserved as data and with the descriptors
// installed by the ordinary job launcher.
const printStage = "--print-stage"

const binaryPrintStage = "--binary-print-stage"

func isPrintStage(args []string) bool {
	return len(args) >= 2 && (args[0] == printStage || args[0] == promptStage || args[0] == binaryPrintStage) && (args[1] == "print" || args[1] == "echo" || args[1] == "printf")
}

// exec cannot carry NUL bytes. Keep the stage and command name visible,
// then encode the remaining arguments individually to retain boundaries,
// including empty words and non-UTF-8 data.
func encodePrintArgs(stage, words []string) []string {
	for _, word := range words {
		if strings.IndexByte(word, 0) < 0 {
			continue
		}
		if stage[0] == printStage {
			stage = append(stage, "null")
		}
		stage[0] = binaryPrintStage
		for _, w := range words {
			stage = append(stage, base64.StdEncoding.EncodeToString([]byte(w)))
		}
		return stage
	}
	return append(stage, words...)
}

func decodePrintArgs(args []string) error {
	if len(args) < 3 {
		return exitStatus(2)
	}
	for i := 3; i < len(args); i++ {
		data, err := base64.StdEncoding.DecodeString(args[i])
		if err != nil {
			return exitStatus(2)
		}
		args[i] = string(data)
	}
	args[0] = promptStage
	return nil
}

type printOptions struct {
	buffer                               bool
	history, lexHistory                  bool
	dest                                 *string
	cols                                 int
	across, auto, match, coprocess, fold bool
	order                                string

	format, tabWidth                                    *string
	allTabs                                             bool
	raw, noEnd, lines, nul, bindkey, prompt, explicitFD bool
	context                                             *promptContext
	fd                                                  int
}

func parsePrint(args []string) (printOptions, []string, error) {
	opt := printOptions{fd: 1}
	bsdEcho := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag := args[0]
		if len(flag) > 1 && flag[1] >= '0' && flag[1] <= '9' {
			break
		}
		args = args[1:]
		switch flag {
		case "-", "--":
			return opt, args, nil
		}
		for i := 1; i < len(flag); i++ {
			switch flag[i] {
			case 'r':
				opt.raw = true
			case 'R':
				opt.raw, bsdEcho = true, true
			case 's':
				opt.history = true
			case 'S':
				opt.lexHistory = true
			case 'z':
				opt.buffer = true
			case 'P':
				opt.prompt = true
			case 'b':
				opt.bindkey = true
			case 'n':
				opt.noEnd = true
			case 'l':
				opt.lines = true
			case 'N':
				opt.nul = true
			case 'c':
				opt.auto = true
			case 'a':
				opt.across = true
			case 'm':
				opt.match = true
			case 'i':
				opt.fold = true
			case 'o', 'O':
				opt.order += string(flag[i])
			case 'v', 'C', 'f', 'x', 'X':
				option := flag[i]
				value := flag[i+1:]
				if value == "" {
					if len(args) == 0 {
						return opt, nil, fmt.Errorf("argument expected: -%c", option)
					}
					value, args = args[0], args[1:]
				}
				switch option {
				case 'x', 'X':
					// -X takes precedence regardless of argument order.
					if option == 'X' || !opt.allTabs {
						opt.allTabs, opt.tabWidth = option == 'X', &value
					}
				case 'v':
					opt.dest = &value
				case 'C':
					n, err := strconv.Atoi(value)
					if err != nil {
						return opt, nil, fmt.Errorf("number expected after -C: %s", value)
					}
					if n < 1 || n > 1<<31-1 {
						return opt, nil, fmt.Errorf("invalid number of columns: %s", value)
					}
					opt.cols = n
				case 'f':
					opt.format = &value
				}
				i = len(flag)
			case 'u':
				opt.explicitFD = true
				value := flag[i+1:]
				if value == "" {
					if len(args) == 0 {
						return opt, nil, fmt.Errorf("argument expected: -u")
					}
					value, args = args[0], args[1:]
				}
				var err error
				if value == "-" || value == "+" {
					value = "0"
				}
				opt.fd, err = strconv.Atoi(value)
				if err != nil {
					return opt, nil, fmt.Errorf("number expected after -u: %s", value)
				}
				i = len(flag)
			case 'p':
				opt.coprocess = true
			default:
				return opt, nil, fmt.Errorf("bad option: -%c", flag[i])
			}
		}
		if bsdEcho {
			for len(args) > 0 && strings.HasPrefix(args[0], "-") && strings.Trim(args[0][1:], "n") == "" {
				opt.noEnd = opt.noEnd || args[0] != "-"
				stop := args[0] == "-"
				args = args[1:]
				if stop {
					break
				}
			}
			break
		}
	}
	return opt, args, nil
}

func parseEcho(args []string, bsdEcho bool) (printOptions, []string) {
	opt := printOptions{fd: 1}
	enableEscapes := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && strings.Trim(args[0][1:], "neE") == "" {
		flag := args[0]
		args = args[1:]
		if flag == "-" {
			break
		}
		opt.noEnd = opt.noEnd || strings.Contains(flag, "n")
		opt.raw = opt.raw || strings.Contains(flag, "E")
		enableEscapes = enableEscapes || strings.Contains(flag, "e")
	}
	opt.raw = (bsdEcho || opt.raw) && !enableEscapes
	return opt, args
}

func (m *machine) runPrint(argv []string, context *promptContext) int {
	name, args := argv[0], argv[1:]
	var opt printOptions
	var err error
	if name == "printf" {
		return m.runFormat(name, args, os.Stdout, printOptions{})
	}
	if name == "echo" {
		opt, args = parseEcho(args, context != nil && context.BSDEcho)
	} else {
		opt, args, err = parsePrint(args)
	}
	toHistory := opt.history || opt.lexHistory
	if err == nil && opt.lexHistory && len(args) > 1 {
		err = fmt.Errorf("option -S takes a single argument")
	}
	if err == nil && (opt.history && opt.lexHistory || toHistory && opt.buffer || (toHistory || opt.buffer) && opt.dest != nil) {
		err = fmt.Errorf("only one of -s, -S, -v, or -z allowed")
	}
	if err == nil && (opt.buffer || toHistory) && (opt.auto || opt.cols > 0) {
		err = fmt.Errorf("-c or -C not allowed with -s, -S, or -z")
	}
	if err == nil && (opt.dest != nil || opt.buffer || toHistory) && (opt.explicitFD || opt.coprocess) {
		err = fmt.Errorf("-p or -u not allowed with -s, -S, -v, or -z")
	}
	if err == nil && opt.coprocess {
		err = fmt.Errorf("-p: no coprocess")
	}
	if err == nil && opt.match {
		if len(args) == 0 {
			err = fmt.Errorf("no pattern specified")
		} else {
			pattern, patternErr := m.options().compilePattern(args[0])
			if patternErr != nil {
				err = patternErr
			} else {
				var values []string
				for _, arg := range args[1:] {
					if pattern.matches(arg) {
						values = append(values, arg)
					}
				}
				args = values
			}
		}
	}
	if err == nil && opt.order != "" {
		if opt.fold {
			opt.order += "i"
		}
		args = append([]string(nil), args...)
		env := wordEnv{machine: m, shell: m.vars}
		paramFlags{opts: opt.order, byteMode: byteLocale(env), collate: shellLocale(env, "LC_COLLATE")}.sortValues(args)
	}
	out := os.Stdout
	if err == nil {
		switch opt.fd {
		case 0:
			out = os.Stdin
			flags, fdErr := unix.FcntlInt(out.Fd(), unix.F_GETFL, 0)
			if fdErr != nil {
				err = fmt.Errorf("bad file number: 0")
			} else if flags&unix.O_ACCMODE == unix.O_RDONLY {
				err = fmt.Errorf("bad mode on fd 0")
			}
		case 1:
		case 2:
			out = os.Stderr
		default:
			if opt.fd < 3 || opt.fd >= len(m.descriptors) || m.descriptors[opt.fd] == nil {
				err = fmt.Errorf("bad file number: %d", opt.fd)
			} else {
				out = m.descriptors[opt.fd]
				if mode, e := unix.FcntlInt(out.Fd(), unix.F_GETFL, 0); e != nil || mode&unix.O_ACCMODE == unix.O_RDONLY {
					err = fmt.Errorf("bad mode on fd %d", opt.fd)
				}
			}
		}
	}
	if err == nil {
		if opt.format != nil {
			return m.runFormat(name, append([]string{*opt.format}, args...), out, opt)
		}
		opt.context = context
		var text string
		if opt.auto || opt.cols > 0 {
			columns, _ := m.lookupVar("COLUMNS")
			size, _ := strconv.Atoi(columns)
			if context != nil {
				size = context.Columns
			}
			bytes := byteLocale(wordEnv{machine: m, shell: m.vars})
			if context != nil {
				bytes = context.ByteMode
			}
			text, err = printColumns(args, opt, size, bytes)
			if err != nil {
				m.reportCommandError(name, err)
				return 1
			}
		} else {
			// A buffer entry always uses spaces and has no implicit newline.
			if opt.buffer || toHistory {
				opt.lines, opt.nul, opt.noEnd = false, false, true
			}
			// -v drops the ordinary record terminator but retains line-mode endings.
			if opt.dest != nil && !opt.lines {
				opt.noEnd = true
			}
			if opt.history {
				var words []string
				text, err = renderPrintText(args, opt, false, &words)
				if err == nil {
					m.addWordEvent(text, words)
					return 0
				}
			} else {
				text, err = printText(args, opt, name == "echo")
			}
			if err != nil {
				m.reportCommandError(name, err)
				return 1
			}
		}
		if toHistory {
			m.addEvent(text)
			return 0
		}
		if opt.buffer {
			m.bufferStack = append(m.bufferStack, []byte(text))
			return 0
		}
		if opt.dest != nil {
			dest := *opt.dest
			if e := m.storeFormatted(dest, text); e != nil {
				m.reportCommandError("", e)
				if _, blocked := e.(readonlyError); blocked {
					m.interrupted = true
					return 0
				}
				if strings.HasPrefix(e.Error(), "not an identifier:") {
					if !m.tty {
						m.done = true
					}
					return 0
				}
				return 1
			}
			return 0
		}
		if out == nil {
			if opt.explicitFD {
				m.reportCommandError(name, fmt.Errorf("bad file number: %d", opt.fd))
				return 1
			}
			if text != "" {
				m.stdoutFailed = true
			}
			return 0
		}
		// Even a zero-byte write to a closed pipe can raise SIGPIPE.
		if text != "" {
			_, err = io.WriteString(out, text)
		}
	}
	if err != nil {
		m.reportCommandError(name, err)
		return 1
	}
	return 0
}

func printText(args []string, opt printOptions, echo bool) (string, error) {
	return renderPrintText(args, opt, echo, nil)
}

// When recording print -s, capture argument boundaries after rendering
// escapes and prompts. Spaces inside one argument remain part of that word.
func renderPrintText(args []string, opt printOptions, echo bool, words *[]string) (string, error) {
	sep, end := byte(' '), byte('\n')
	if opt.nul {
		sep, end = 0, 0
	}
	if opt.lines {
		sep = '\n'
	}
	width, col := 0, 0
	if opt.tabWidth != nil && !opt.buffer && !opt.history && !opt.lexHistory {
		n, err := strconv.ParseInt(strings.TrimLeft(*opt.tabWidth, " \t\r\n\v\f"), 10, 32)
		if err != nil || n <= 0 {
			return "", fmt.Errorf("positive integer expected after -x: %s", *opt.tabWidth)
		}
		width = int(n)
	}
	var text strings.Builder
	prompt := opt.prompt && opt.context != nil
	for i, arg := range args {
		if i > 0 {
			text.WriteByte(sep)
			if sep == '\n' {
				col = 0
			} else if sep == ' ' {
				col++
			}
		}
		start := text.Len()
		if words == nil && width == 0 && !prompt && !opt.raw {
			if !printEscapes(&text, arg, echo, opt.bindkey) {
				return text.String(), nil
			}
			continue
		}
		more := true
		if !opt.raw {
			var decoded strings.Builder
			more = printEscapes(&decoded, arg, echo, opt.bindkey)
			arg = decoded.String()
		}
		if prompt {
			arg = opt.context.render(arg)
		}
		if width == 0 {
			text.WriteString(arg)
		} else {
			var err error
			col, err = opt.expandTabs(&text, arg, width, col)
			if err != nil {
				return "", err
			}
		}
		if words != nil {
			*words = append(*words, text.String()[start:])
		}
		if !more {
			return text.String(), nil
		}
	}
	if !opt.noEnd {
		text.WriteByte(end)
	}
	if width > 0 && text.Len() > maxFormatted {
		return "", fmt.Errorf("formatted output too large")
	}
	return text.String(), nil
}

// Each argument starts a new leading run for -x. Even tabs left intact
// advance to the next stop when aligning a later argument.
func (opt printOptions) expandTabs(out *strings.Builder, s string, width, col int) (int, error) {
	leading := true
	bytes := opt.context != nil && opt.context.ByteMode
	if len(s) > maxFormatted-out.Len() {
		return 0, fmt.Errorf("formatted output too large")
	}
	for len(s) > 0 {
		r, n := rune(s[0]), 1
		if !bytes && r >= utf8.RuneSelf {
			r, n = utf8.DecodeRuneInString(s)
		}
		switch r {
		case '\n', '\r':
			col, leading = 0, true
		case '\t':
			spaces := width - col%width
			col += spaces
			if leading || opt.allTabs {
				if spaces > maxFormatted-out.Len()-(len(s)-1) {
					return 0, fmt.Errorf("formatted output too large")
				}
				out.WriteString(strings.Repeat(" ", spaces))
				s = s[1:]
				continue
			}
		default:
			leading = false
			if r >= 32 && r != 127 {
				col += padMeasure{}.cells(r)
			}
		}
		out.WriteString(s[:n])
		s = s[n:]
	}
	return col, nil
}

// Return false for \c, which ends the entire output, including separators
// and the final newline.
func printEscapes(out *strings.Builder, value string, echo, bindkey bool) bool {
	return decodeEscapes(out, value, echo, bindkey, false)
}

// A (p) separator accepts print escapes but neither ^X notation nor
// print's stop-output instruction. In a separator, \c means literal c.
type printEscapeMode int

const (
	ordinaryEscapes printEscapeMode = iota
	formatLiteral
	formatArgument
	parameterDefaultOctal
	parameterShortOctal
)

type escapeWriter interface {
	WriteByte(byte) error
	WriteRune(rune) (int, error)
}

func decodeEscapes(out escapeWriter, value string, echo, bindkey, separator bool) bool {
	return decodePrintBytes(out, value, echo, bindkey, separator, ordinaryEscapes)
}

// The (g) flag selects octal width, caret controls and extended
// escapes independently. It never uses print's output terminator.
type parameterEscapeWriter struct {
	unicodeQuote
	byteMode bool
}

func (w *parameterEscapeWriter) WriteRune(r rune) (int, error) {
	if w.byteMode && uint32(r) >= 128 {
		return 0, errCharacterRange
	}
	return w.unicodeQuote.WriteRune(r)
}

func parameterEscapes(s, opts string, byteMode bool) (string, error) {
	w := parameterEscapeWriter{byteMode: byteMode}
	mode := parameterDefaultOctal
	if strings.Contains(opts, "o") {
		mode = parameterShortOctal
	}
	if !decodePrintBytes(&w, s, !strings.Contains(opts, "e"), strings.Contains(opts, "c"), true, mode) {
		return "", errCharacterRange
	}
	return w.String(), nil
}

func decodePrintBytes(out escapeWriter, value string, echo, bindkey, separator bool, mode printEscapeMode) bool {
	parameter := mode == parameterDefaultOctal || mode == parameterShortOctal
	var meta, control bool
	for len(value) != 0 {
		c := value[0]
		value = value[1:]
		if c == '\\' && len(value) != 0 {
			escape := value
			c, value = value[0], value[1:]
			switch c {
			case 'a':
				c = '\a'
			case 'b':
				c = '\b'
			case 'c':
				if parameter && echo {
					out.WriteByte('\\')
				}
				if !bindkey && !separator {
					return false
				}
			case 'e':
				c = 27
			case 'E':
				if echo {
					out.WriteByte('\\')
				} else {
					c = 27
				}
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'v':
				c = '\v'
			case '\\':
			case 'x', 'u', 'U':
				width := 2
				if c == 'u' {
					width = 4
				} else if c == 'U' {
					width = 8
				}
				var n rune
				n, value = printDigits(value, 16, width)
				if c != 'x' {
					if _, err := out.WriteRune(n); err == errCharacterRange {
						return mode == formatArgument
					}
					continue
				}
				c = byte(n)
			case '0', '1', '2', '3', '4', '5', '6', '7':
				var n rune
				switch {
				case mode == formatArgument && c == '0' && strings.HasPrefix(value, "x"):
					n, value = printDigits(value[1:], 16, 2)
					c = byte(n)
				case mode == formatLiteral || mode == parameterShortOctal:
					n, value = printDigits(escape, 8, 3)
					c = byte(n)
				case (echo || mode == parameterDefaultOctal) && c != '0':
					out.WriteByte('\\')
				case echo || mode == parameterDefaultOctal:
					n, value = printDigits(value, 8, 3)
					c = byte(n)
				default:
					n, value = printDigits(escape, 8, 3)
					c = byte(n)
				}
			case 'C', 'M':
				if !echo {
					meta = meta || c == 'M'
					control = control || c == 'C'
					value = strings.TrimPrefix(value, "-")
					continue
				}
				out.WriteByte('\\')
			default:
				if echo {
					out.WriteByte('\\')
				}
			}
		} else if bindkey && c == '^' && len(value) != 0 && (!parameter || !control) {
			if parameter {
				control = true
				continue
			}
			c, value = printControl(value[0]), value[1:]
		}
		if control {
			c = printControl(c)
		}
		if meta {
			c |= 128
		}
		control, meta = false, false
		out.WriteByte(c)
	}
	return true
}

func printControl(c byte) byte {
	if c == '?' {
		return 127
	}
	return c & 31
}

func printDigits(value string, base, width int) (rune, string) {
	var n rune
	i := 0
	for i < len(value) && i < width {
		c := value[i]
		var digit byte
		switch {
		case c >= '0' && c <= '9':
			digit = c - '0'
		case c >= 'a' && c <= 'f':
			digit = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			digit = c - 'A' + 10
		default:
			return n, value[i:]
		}
		if int(digit) >= base {
			break
		}
		n = n*rune(base) + rune(digit)
		i++
	}
	return n, value[i:]
}

// normalizeDollarQuote uses Zsh's escape rules for $'...'. mvdan v3.12.0
// reads past short numeric escapes at EOF and truncates hex NULs. Retain
// the quoted AST node and use complete octal escapes so a printer round
// trip through a child shell cannot turn decoded bytes into program text.
func normalizeDollarQuote(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var encoded dollarQuoteWriter
	decodeEscapes(&encoded, s, false, false, true)
	return encoded.String()
}

type dollarQuoteWriter struct{ strings.Builder }

func (w *dollarQuoteWriter) WriteByte(c byte) error {
	if c >= ' ' && c < 127 && c != '\'' && c != '\\' {
		return w.Builder.WriteByte(c)
	}
	w.Builder.WriteByte('\\')
	w.Builder.WriteByte('0' + c>>6)
	w.Builder.WriteByte('0' + (c>>3)&7)
	return w.Builder.WriteByte('0' + c&7)
}

// Leave non-ASCII Unicode escapes distinct from literal bytes. The locale
// can change between parsing and expansion, including across function calls.
func (w *dollarQuoteWriter) WriteRune(r rune) (int, error) {
	if uint32(r) < 128 {
		return 1, w.WriteByte(byte(r))
	}
	return fmt.Fprintf(&w.Builder, "\\U%08x", uint32(r))
}

// Zsh emits the original extended UTF-8 byte sequence even for surrogate
// values and numbers above U+10FFFF. Keep those bytes in the quoted word.
type unicodeQuote struct{ strings.Builder }

func (w *unicodeQuote) WriteRune(r rune) (int, error) {
	if utf8.ValidRune(r) {
		return w.Builder.WriteRune(r)
	}
	n := uint32(r)
	size := 3
	for size < 6 && n >= 1<<(5*size+1) {
		size++
	}
	var b [6]byte
	for i := size - 1; i > 0; i-- {
		b[i] = 0x80 | byte(n&63)
		n >>= 6
	}
	b[0] = byte(0xff<<(8-size)) | byte(n)
	return w.Write(b[:size])
}
