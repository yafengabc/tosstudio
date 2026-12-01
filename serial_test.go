package main

import (
	"strings"
	"testing"
	"time"

	"go.bug.st/serial"
)

// fakePort is a serial.Port backed by a byte slice.  It hands out at most
// block bytes per Read (0 = everything) and counts the calls, which is what
// the batching test asserts on: one console read must be able to yield
// several xfer lines.
type fakePort struct {
	in    []byte
	block int
	reads int
}

func (p *fakePort) SetMode(*serial.Mode) error { return nil }
func (p *fakePort) SetDTR(bool) error          { return nil }
func (p *fakePort) SetRTS(bool) error          { return nil }
func (p *fakePort) GetModemStatusBits() (*serial.ModemStatusBits, error) {
	return &serial.ModemStatusBits{}, nil
}
func (p *fakePort) ResetInputBuffer() error            { return nil }
func (p *fakePort) ResetOutputBuffer() error           { return nil }
func (p *fakePort) SetReadTimeout(time.Duration) error { return nil }
func (p *fakePort) Close() error                       { return nil }
func (p *fakePort) Break(time.Duration) error          { return nil }
func (p *fakePort) Drain() error                       { return nil }

func (p *fakePort) Write(b []byte) (int, error) { return len(b), nil }

func (p *fakePort) Read(b []byte) (int, error) {
	p.reads++
	if len(p.in) == 0 {
		return 0, nil // a read timeout: fill() checks the deadline
	}
	n := len(p.in)
	if p.block > 0 && n > p.block {
		n = p.block
	}
	if n > len(b) {
		n = len(b)
	}
	copy(b, p.in[:n])
	p.in = p.in[n:]
	return n, nil
}

func newTestSerial(in string, block int) (*Serial, *fakePort) {
	p := &fakePort{in: []byte(in), block: block}
	return &Serial{port: p, name: "fake"}, p
}

func TestReadLineBatchesReads(t *testing.T) {
	// Three protocol lines, all delivered by one 4 KiB read.
	s, p := newTestSerial("D 0 4 aGk=\nACK 0\nD 1 4 aGk=\n", 0)
	for _, want := range []string{"D 0 4 aGk=", "ACK 0", "D 1 4 aGk="} {
		got, err := s.readLine(time.Second)
		if err != nil {
			t.Fatalf("readLine(%q): %v", want, err)
		}
		if got != want {
			t.Fatalf("readLine = %q, want %q", got, want)
		}
	}
	if p.reads != 1 {
		t.Fatalf("%d console reads for three lines, want 1", p.reads)
	}
}

func TestReadLineKeepsRemainderAcrossBlocks(t *testing.T) {
	// A line split across two reads, with a second line behind it.
	s, p := newTestSerial("D 0 4 aGk=\nACK 0\n", 5)
	got, err := s.readLine(time.Second)
	if err != nil || got != "D 0 4 aGk=" {
		t.Fatalf("first line = %q, %v", got, err)
	}
	got, err = s.readLine(time.Second)
	if err != nil || got != "ACK 0" {
		t.Fatalf("second line = %q, %v", got, err)
	}
	if p.reads < 2 {
		t.Fatalf("%d reads, want at least 2 with a 5-byte block", p.reads)
	}
}

func TestReadLineStripsCRLF(t *testing.T) {
	s, _ := newTestSerial("ACK 3\r\n", 0)
	got, err := s.readLine(time.Second)
	if err != nil || got != "ACK 3" {
		t.Fatalf("readLine = %q, %v", got, err)
	}
}

func TestReadUntilKeepsBytesAfterPattern(t *testing.T) {
	// The prompt arrives with the first output line already behind it: those
	// bytes belong to the next read, not to the prompt search.
	s, _ := newTestSerial("tos> ACK 0\nD 0 4 aGk=\n", 0)
	got, err := s.readUntil(prompt, time.Second)
	if err != nil || !strings.HasSuffix(got, prompt) {
		t.Fatalf("readUntil = %q, %v", got, err)
	}
	ln, err := s.readLine(time.Second)
	if err != nil || ln != "ACK 0" {
		t.Fatalf("line after prompt = %q, %v", ln, err)
	}
}

func TestReadUntilPatternSplitAcrossBlocks(t *testing.T) {
	s, p := newTestSerial("TinyOS shell (pid 1)\ntos> ", 7)
	got, err := s.readUntil(prompt, time.Second)
	if err != nil || !strings.HasSuffix(got, prompt) {
		t.Fatalf("readUntil = %q, %v", got, err)
	}
	if p.reads < 2 {
		t.Fatalf("%d reads, want the pattern to span blocks", p.reads)
	}
}

func TestReadLineTimeoutWithPartial(t *testing.T) {
	s, _ := newTestSerial("D 0 4 aG", 0)
	_, err := s.readLine(20 * time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("err = %v, want a partial-line timeout", err)
	}
}

func TestReadLineTimeoutEmpty(t *testing.T) {
	s, _ := newTestSerial("", 0)
	_, err := s.readLine(20 * time.Millisecond)
	if err != errTimeout {
		t.Fatalf("err = %v, want errTimeout", err)
	}
}
