package main

// Serial backend for the TinyOS console.  It speaks the same line protocol as
// tools/tosput: the board's shell prompt is "tos> ", files are written with
// the `rx` receiver (base64 chunks, stop-and-wait ACK/NAK, final CRC32), read
// with `cat`, and build/run commands are just shell lines whose output is
// captured up to the next prompt.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"
)

const (
	prompt     = "tos> "
	promptWait = 6 * time.Second
	cmdWait    = 20 * time.Second
	lineWait   = 6 * time.Second
	ackWait    = 5 * time.Second
)

var (
	errTimeout   = errors.New("timeout")
	errCancelled = errors.New("cancelled")
)

type Serial struct {
	mu   sync.Mutex
	port serial.Port
	name string
}

// ListPorts returns the serial ports the driver reports.
func ListPorts() []string {
	ports, err := serial.GetPortsList()
	if err != nil {
		return nil
	}
	return ports
}

func OpenSerial(name string, baud int) (*Serial, error) {
	mode := &serial.Mode{BaudRate: baud, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit}
	p, err := serial.Open(name, mode)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	// The C3 devkit wires EN/IO0 to DTR/RTS for auto-download; opening the
	// port pulses them and reboots the board, so drop both and let it boot.
	_ = p.SetDTR(false)
	_ = p.SetRTS(false)
	time.Sleep(1 * time.Second)
	_ = p.ResetInputBuffer()
	s := &Serial{port: p, name: name}
	if err := s.drainPrompt(); err != nil {
		p.Close()
		return nil, err
	}
	return s, nil
}

func (s *Serial) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port != nil {
		s.port.Close()
		s.port = nil
	}
}

func (s *Serial) writePaced(b []byte) error {
	const piece = 256
	const gap = 2 * time.Millisecond
	for off := 0; off < len(b); off += piece {
		end := off + piece
		if end > len(b) {
			end = len(b)
		}
		n, err := s.port.Write(b[off:end])
		if err != nil {
			return err
		}
		if n != end-off {
			return fmt.Errorf("short write %d/%d", n, end-off)
		}
		if end < len(b) {
			time.Sleep(gap)
		}
	}
	return nil
}

// readUntil reads bytes until pattern appears (no newline needed).
func (s *Serial) readUntil(pattern string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var acc []byte
	buf := make([]byte, 1)
	for {
		_ = s.port.SetReadTimeout(50 * time.Millisecond)
		n, err := s.port.Read(buf)
		if err == nil && n > 0 {
			acc = append(acc, buf[0])
			if strings.Contains(string(acc), pattern) {
				return string(acc), nil
			}
			if len(acc) > 65536 {
				return string(acc), nil
			}
			continue
		}
		if time.Now().After(deadline) {
			if len(acc) > 0 {
				return string(acc), errTimeout
			}
			return "", errTimeout
		}
	}
}

// readLine reads one \n-terminated line (CR/LF stripped).
func (s *Serial) readLine(timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var acc []byte
	buf := make([]byte, 1)
	for {
		_ = s.port.SetReadTimeout(50 * time.Millisecond)
		n, err := s.port.Read(buf)
		if err == nil && n > 0 {
			acc = append(acc, buf[0])
			if buf[0] == '\n' {
				return strings.TrimRight(string(acc), "\r\n"), nil
			}
			if len(acc) > 8192 {
				return "", fmt.Errorf("line too long")
			}
			continue
		}
		if time.Now().After(deadline) {
			if len(acc) > 0 {
				return "", fmt.Errorf("timeout with partial %q", acc)
			}
			return "", errTimeout
		}
	}
}

func (s *Serial) drainPrompt() error {
	_ = s.port.ResetInputBuffer()
	_, _ = s.port.Write([]byte("\n"))
	if _, err := s.readUntil(prompt, promptWait); err == nil {
		return nil
	}
	_, _ = s.port.Write([]byte("\n"))
	if _, err := s.readUntil(prompt, promptWait); err == nil {
		return nil
	}
	return errors.New("no shell prompt (is the board running TinyOS with the console enabled?)")
}

// RunCommand sends one shell line and returns its output with the echoed
// command and the trailing prompt stripped.
func (s *Serial) RunCommand(cmd string, timeout time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", errors.New("not connected")
	}
	if err := s.drainPrompt(); err != nil {
		return "", err
	}
	if _, err := s.port.Write([]byte(cmd + "\n")); err != nil {
		return "", err
	}
	raw, err := s.readUntil(prompt, timeout)
	clean := cleanOutput(raw, cmd)
	return clean, err
}

func cleanOutput(raw, cmd string) string {
	s := raw
	// Drop the echoed command line (everything up to the first newline).
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, prompt)
	// Drop a trailing echoed prompt remnant.
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "")
	return s
}

// waitLine skips lines (echoed command, blank lines) until one matches pred,
// within timeout.
func (s *Serial) waitLine(pred func(string) bool, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			return "", errTimeout
		}
		ln, err := s.readLine(remain)
		if err != nil {
			return "", err
		}
		ln = strings.TrimRight(ln, "\r")
		if pred(ln) {
			return ln, nil
		}
	}
}

func cancelled(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// SendFile uploads localPath to remotePath using the rx protocol.
func (s *Serial) SendFile(localPath, remotePath string, logf func(string, ...interface{})) error {
	return s.SendFileProgress(localPath, remotePath, logf, nil, nil)
}

// SendFileProgress is SendFile with a chunk progress callback and a cancel
// channel.  Cancellation is checked between chunks; an in-flight ACK wait is
// bounded by ackWait.
func (s *Serial) SendFileProgress(localPath, remotePath string,
	logf func(string, ...interface{}), progress func(done, total int),
	cancel <-chan struct{}) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return errors.New("not connected")
	}
	if err := s.drainPrompt(); err != nil {
		return err
	}
	if _, err := s.port.Write([]byte(fmt.Sprintf("rx %s\n", remotePath))); err != nil {
		return err
	}
	ready, err := s.waitLine(func(l string) bool { return strings.HasPrefix(l, "READY") }, 8*time.Second)
	if err != nil {
		return fmt.Errorf("no READY from rx (is bin/rx present?): %w", err)
	}
	fields := strings.Fields(ready)
	chunk := 1024
	if len(fields) >= 2 {
		if v, e := strconv.Atoi(fields[1]); e == nil && v > 0 {
			chunk = v
		}
	}
	sum := crc32.ChecksumIEEE(data)
	seq := 0
	total := (len(data) + chunk - 1) / chunk
	for off := 0; off < len(data); off += chunk {
		if cancelled(cancel) {
			return errCancelled
		}
		end := off + chunk
		if end > len(data) {
			end = len(data)
		}
		blk := data[off:end]
		b64 := base64.RawStdEncoding.EncodeToString(blk)
		line := fmt.Sprintf("D %d %d %s\n", seq, len(blk), b64)
		ok := false
		for attempt := 0; attempt < 4 && !ok; attempt++ {
			if err := s.writePaced([]byte(line)); err != nil {
				return err
			}
			resp, err := s.waitLine(func(l string) bool {
				return strings.HasPrefix(l, "ACK") || strings.HasPrefix(l, "NAK")
			}, ackWait)
			if err != nil {
				continue
			}
			if strings.HasPrefix(resp, "ACK") {
				ok = true
			} else if strings.HasPrefix(resp, "NAK") {
				logf("NAK at chunk %d: %s (retry)", seq, resp)
				continue
			}
		}
		if !ok {
			return fmt.Errorf("chunk %d not acknowledged", seq)
		}
		seq++
		if progress != nil {
			progress(seq, total)
		}
	}
	if cancelled(cancel) {
		return errCancelled
	}
	if err := s.writePaced([]byte(fmt.Sprintf("E %08x\n", sum))); err != nil {
		return err
	}
	if _, err := s.waitLine(func(l string) bool { return strings.HasPrefix(l, "DONE") }, 8*time.Second); err != nil {
		return fmt.Errorf("no DONE: %w", err)
	}
	logf("uploaded %s -> %s (%d bytes, crc32 %08x)", localPath, remotePath, len(data), sum)
	return nil
}

// ReadFile fetches a text file with `cat`, but terminates on a unique
// sentinel command queued behind it instead of the shell prompt.  A file
// containing the literal `tos> ` therefore no longer truncates the read.
func (s *Serial) ReadFile(remotePath string) (string, error) {
	if strings.ContainsAny(remotePath, "\r\n") {
		return "", errors.New("bad remote path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", errors.New("not connected")
	}
	if err := s.drainPrompt(); err != nil {
		return "", err
	}
	nonce := fmt.Sprintf("__TOSEDIT_%d_%d__", os.Getpid(), time.Now().UnixNano())
	cmd := "cat " + remotePath + "\necho " + nonce + "\n"
	if _, err := s.port.Write([]byte(cmd)); err != nil {
		return "", err
	}
	marker := prompt + nonce
	raw, err := s.readUntil(marker, 15*time.Second)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", remotePath, err)
	}
	// The prompt immediately before the sentinel is the one the shell prints
	// after cat exits; the sentinel is echoed on the next line.
	if i := strings.LastIndex(raw, marker); i >= 0 {
		raw = raw[:i]
	}
	// Drop the echoed command lines.  The first is `cat <path>`; the
	// sentinel command queued behind it is echoed too, before cat's output.
	for {
		i := strings.IndexByte(raw, '\n')
		if i < 0 {
			break
		}
		first := strings.TrimSpace(raw[:i])
		if strings.HasPrefix(first, "cat ") || strings.Contains(first, nonce) {
			raw = raw[i+1:]
			continue
		}
		break
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "")
	return raw, nil
}
