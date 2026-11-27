package main

import "testing"

func hasKind(sp []span, k spanKind) bool {
	for _, s := range sp {
		if s.kind == k {
			return true
		}
	}
	return false
}

func kindAt(sp []span, col int) spanKind {
	for _, s := range sp {
		if col >= s.start && col < s.end {
			return s.kind
		}
	}
	return spPlain
}

func TestHighlight(t *testing.T) {
	lines := []string{
		"#include <stdio.h>",
		"int main(void) {",
		"  // comment",
		"  char *s = \"hi\\n\";",
		"  /* multi",
		"     line */",
		"  return 42;",
		"  x = 'a';",
	}
	spans := highlightLines(lines)
	if len(spans) != len(lines) {
		t.Fatalf("span lines %d != %d", len(spans), len(lines))
	}
	for i, sp := range spans {
		n := len([]rune(lines[i]))
		pos := 0
		for _, s := range sp {
			if s.start < 0 || s.end > n || s.start > s.end {
				t.Fatalf("line %d bad span %+v (len %d)", i, s, n)
			}
			if s.start < pos {
				t.Fatalf("line %d overlapping span at %d", i, s.start)
			}
			pos = s.end
		}
	}
	if !hasKind(spans[0], spPreproc) {
		t.Error("preprocessor line not spPreproc")
	}
	if kindAt(spans[1], 0) != spKeyword {
		t.Errorf("'int' not keyword, got %v", kindAt(spans[1], 0))
	}
	if !hasKind(spans[2], spComment) {
		t.Error("// comment not spComment")
	}
	if !hasKind(spans[3], spString) {
		t.Error("string literal not spString")
	}
	if !hasKind(spans[4], spComment) || !hasKind(spans[5], spComment) {
		t.Error("block comment not spanning both lines")
	}
	if !hasKind(spans[7], spChar) {
		t.Error("char literal not spChar")
	}
	if !hasKind(spans[6], spNumber) {
		t.Error("42 not spNumber")
	}
}
