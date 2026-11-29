package main

import "testing"

func TestCompileLineRe(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		{"csc: expected ';' at line 42", "42"},
		{"csc: duplicate local variable (block scope not supported) at line 7", "7"},
		{"csc: hello -> /tmp/x.rir", ""},
		{"  at line 3", "3"},
	}
	for _, c := range cases {
		m := compileLineRe.FindStringSubmatch(c.line)
		got := ""
		if len(m) > 1 {
			got = m[1]
		}
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.line, got, c.want)
		}
	}
}
