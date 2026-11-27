package main

// C syntax highlighter: turns each source line into a list of coloured spans.
// It handles block comments that cross lines, string/char literals with
// escapes, numbers, preprocessor directives and C keywords.

import "unicode"

type spanKind int

const (
	spPlain spanKind = iota
	spComment
	spString
	spChar
	spNumber
	spKeyword
	spPreproc
	spIdent
)

type span struct {
	start, end int // rune offsets within the line, [start,end)
	kind       spanKind
}

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extern": true, "float": true, "for": true, "goto": true,
	"if": true, "inline": true, "int": true, "long": true, "register": true,
	"restrict": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "struct": true, "switch": true, "typedef": true, "union": true,
	"unsigned": true, "void": true, "volatile": true, "while": true,
	"_Bool": true, "bool": true, "true": true, "false": true, "NULL": true,
}

// C library identifiers get the "ident" colour but are also completion words.
var cLibWords = []string{
	"printf", "puts", "putchar", "putint", "sprintf", "snprintf", "vsnprintf",
	"malloc", "free", "calloc", "realloc", "memcpy", "memmove", "memset", "memcmp",
	"strlen", "strcmp", "strncmp", "strcpy", "strncpy", "strcat", "strchr", "strstr",
	"atoi", "atol", "exit", "abort", "getchar", "read", "write", "open", "close",
	"sbrk", "sleep", "uptime", "clock_ms", "getpid", "yield", "ready",
	"size_t", "ssize_t", "uint8_t", "uint16_t", "uint32_t", "int8_t", "int16_t", "int32_t",
}

// highlightLines returns, for every line, the spans covering it.
func highlightLines(lines []string) [][]span {
	out := make([][]span, len(lines))
	inBlock := false
	inPre := false
	for li, line := range lines {
		r := []rune(line)
		var sp []span
		add := func(s, e int, k spanKind) {
			if e > s {
				sp = append(sp, span{s, e, k})
			}
		}
		i := 0
		// A continuation line of a multi-line preprocessor directive stays
		// coloured as preprocessor until the trailing backslash stops.
		if inPre {
			add(0, len(r), spPreproc)
			if !endsWithBackslash(r) {
				inPre = false
			}
			out[li] = sp
			continue
		}
		// A line that starts inside a block comment keeps consuming it.
		if inBlock {
			j := indexStr(r, 0, "*/")
			if j < 0 {
				add(0, len(r), spComment)
				out[li] = sp
				continue
			}
			add(0, j+2, spComment)
			i = j + 2
			inBlock = false
		}
		// Preprocessor: first non-space rune is '#'.
		first := i
		for first < len(r) && (r[first] == ' ' || r[first] == '\t') {
			first++
		}
		if first < len(r) && r[first] == '#' {
			cstart := -1
			for p := first; p+1 < len(r); p++ {
				if r[p] == '/' && r[p+1] == '/' {
					cstart = p
					break
				}
			}
			if cstart >= 0 {
				add(i, cstart, spPreproc)
				add(cstart, len(r), spComment)
			} else {
				add(i, len(r), spPreproc)
				if endsWithBackslash(r) {
					inPre = true
				}
			}
			out[li] = fillGaps(sp, len(r))
			continue
		}
		for i < len(r) {
			c := r[i]
			switch {
			case c == '/' && i+1 < len(r) && r[i+1] == '/':
				add(i, len(r), spComment)
				i = len(r)
			case c == '/' && i+1 < len(r) && r[i+1] == '*':
				j := indexStr(r, i+2, "*/")
				if j < 0 {
					add(i, len(r), spComment)
					inBlock = true
					i = len(r)
				} else {
					add(i, j+2, spComment)
					i = j + 2
				}
			case c == '"':
				j := scanQuoted(r, i, '"')
				add(i, j, spString)
				i = j
			case c == '\'':
				j := scanQuoted(r, i, '\'')
				add(i, j, spChar)
				i = j
			case c >= '0' && c <= '9':
				j := i + 1
				for j < len(r) && (unicode.IsDigit(r[j]) || r[j] == '.' ||
					(r[j] >= 'a' && r[j] <= 'f') || (r[j] >= 'A' && r[j] <= 'F') ||
					r[j] == 'x' || r[j] == 'X' || r[j] == 'u' || r[j] == 'U' || r[j] == 'l' || r[j] == 'L') {
					j++
				}
				add(i, j, spNumber)
				i = j
			case c == '_' || unicode.IsLetter(c):
				j := i + 1
				for j < len(r) && (r[j] == '_' || unicode.IsLetter(r[j]) || unicode.IsDigit(r[j])) {
					j++
				}
				word := string(r[i:j])
				k := spIdent
				if cKeywords[word] {
					k = spKeyword
				}
				add(i, j, k)
				i = j
			default:
				j := i + 1
				for j < len(r) && !isWordStart(r[j]) && r[j] != '"' && r[j] != '\'' &&
					r[j] != '/' && !(r[j] >= '0' && r[j] <= '9') && r[j] != '#' {
					j++
				}
				add(i, j, spPlain)
				i = j
			}
		}
		// Fill gaps with plain so rendering never drops characters.
		out[li] = fillGaps(sp, len(r))
	}
	return out
}

func isWordStart(c rune) bool { return c == '_' || unicode.IsLetter(c) }

func endsWithBackslash(r []rune) bool {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' || r[i] == '\t' || r[i] == '\r' {
			continue
		}
		return r[i] == '\\'
	}
	return false
}

func indexStr(r []rune, from int, s string) int {
	pat := []rune(s)
	for i := from; i+len(pat) <= len(r); i++ {
		ok := true
		for k := range pat {
			if r[i+k] != pat[k] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func scanQuoted(r []rune, i int, q rune) int {
	j := i + 1
	for j < len(r) {
		if r[j] == '\\' {
			j += 2
			continue
		}
		if r[j] == q {
			return j + 1
		}
		j++
	}
	return len(r)
}

func fillGaps(sp []span, n int) []span {
	if len(sp) == 0 {
		return []span{{0, n, spPlain}}
	}
	out := make([]span, 0, len(sp)+2)
	pos := 0
	for _, s := range sp {
		if s.start > pos {
			out = append(out, span{pos, s.start, spPlain})
		}
		out = append(out, s)
		pos = s.end
	}
	if pos < n {
		out = append(out, span{pos, n, spPlain})
	}
	return out
}
