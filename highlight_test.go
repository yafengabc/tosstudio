package main

import (
	"strings"
	"testing"
)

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

func TestReindent(t *testing.T) {
	in := "int main(){\nint x;\nif(x){\nx=1;\n}\nreturn 0;\n}\n"
	want := "int main(){\n    int x;\n    if(x){\n        x=1;\n    }\n    return 0;\n}\n"
	if got := reindent(in); got != want {
		t.Fatalf("reindent:/n got %q\nwant %q", got, want)
	}
	if got := reindent("#include <stdio.h>\nint x;\n"); got != "#include <stdio.h>\nint x;\n" {
		t.Fatalf("preproc/global handling: %q", got)
	}
}

func TestClangFormat(t *testing.T) {
	src := "int main(){int x=1;if(x){x=2;}return x;}\n"
	out, err := runClangFormat(src)
	if err != nil {
		t.Skipf("clang-format unavailable: %v", err)
	}
	if !strings.Contains(out, "int main()") {
		t.Fatalf("unexpected output: %q", out)
	}
	if !strings.Contains(out, "    ") {
		t.Fatalf("no indentation produced: %q", out)
	}
}

func TestParseLS(t *testing.T) {
	out := "bin/  etc/  b.txt  a.txt  \\  pytest2.py\nreadme.txt tests/\n"
	got := parseLS(out)
	want := []string{"bin/", "etc/", "tests/", "a.txt", "b.txt", "pytest2.py", "readme.txt"}
	if len(got) != len(want) {
		t.Fatalf("parseLS len %d want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parseLS[%d]=%q want %q (all %v)", i, got[i], want[i], got)
		}
	}
}

func TestDirHelpers(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/a/b", "/a"}, {"/a", "/"}, {"/", "/"}, {"/a/b/", "/a"},
	}
	for _, c := range cases {
		if got := parentDir(c.in); got != c.want {
			t.Errorf("parentDir(%q)=%q want %q", c.in, got, c.want)
		}
	}
	joins := []struct{ d, n, want string }{
		{"/", "x", "/x"}, {"/a", "x", "/a/x"}, {"/a/", "x", "/a/x"}, {"", "x", "/x"},
	}
	for _, c := range joins {
		if got := joinDir(c.d, c.n); got != c.want {
			t.Errorf("joinDir(%q,%q)=%q want %q", c.d, c.n, got, c.want)
		}
	}
}

func TestTextGuard(t *testing.T) {
	if !hasTextExt("a.c") || !hasTextExt("X.TXT") || !hasTextExt("s.sh") {
		t.Error("hasTextExt should accept text extensions")
	}
	if hasTextExt("ls") || hasTextExt("boot.bin") {
		t.Error("hasTextExt should reject non-text")
	}
	if !isBinPath("/bin/ls") || isBinPath("/etc/rc") || isBinPath("/bin/sub/x.c") {
		t.Error("isBinPath wrong")
	}
}
