package main

// Serial backend for the TinyOS console.  It speaks the same line protocol as
// tools/tosput: the board's shell prompt is "tos> ", files are moved with the
// `xfer` program (base64 chunks, stop-and-wait ACK/NAK, final CRC32), read
// with `cat`, and build/run commands are just shell lines whose output is
// captured up to the next prompt.
//
// `xfer put` is host -> board and `xfer get` is board -> host.  A board from
// before the rename has only `rx`, which is the receive half under its old
// name; SendFileProgress falls back to it so an old image can still be
// updated, and ReceiveFile requires the current image.

import (
	"bytes"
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
	"go.bug.st/serial/enumerator"
)

const (
	prompt     = "tos> "
	promptWait = 6 * time.Second
	cmdWait    = 20 * time.Second
	lineWait   = 6 * time.Second
	ackWait    = 5 * time.Second
)

var (
	errTimeout       = errors.New("timeout")
	errCancelled     = errors.New("cancelled")
	errNoSuchProgram = errors.New("board has no such program")
)

type Serial struct {
	mu   sync.Mutex
	port serial.Port
	name string
	// rx holds bytes the port delivered beyond what the last line or pattern
	// needed.  A console read is a syscall: on Windows every Read() opens an
	// overlapped event and issues a ReadFile, so asking for one byte at a
	// time put a kernel round trip behind every character of a 1377-byte
	// xfer line.  Read in blocks and keep the remainder instead.
	rx []byte
}

// ListPorts returns the serial ports the driver reports.
func ListPorts() []string {
	ports, err := serial.GetPortsList()
	if err != nil {
		return nil
	}
	return ports
}

// isRP2CDC reports whether name is a Raspberry Pi USB CDC port.  Those gate
// console output on DTR: with DTR low the board sees "no host" and drops it.
// The C3 devkit's CH343 is the opposite - DTR/RTS drive its auto-download
// circuit - so the VID is the discriminator, not the port name.
func isRP2CDC(name string) bool {
	ports, err := enumerator.GetDetailedPortsList()
	if err != nil {
		return false
	}
	for _, p := range ports {
		if strings.EqualFold(p.Name, name) && p.IsUSB &&
			strings.EqualFold(strings.TrimPrefix(p.VID, "0x"), "2e8a") {
			return true
		}
	}
	return false
}

func OpenSerial(name string, baud int) (*Serial, error) {
	mode := &serial.Mode{BaudRate: baud, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit}
	p, err := serial.Open(name, mode)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	// The C3 devkit wires EN/IO0 to DTR/RTS for auto-download; opening the
	// port pulses them and reboots the board, so drop both and let it boot.
	// A native RP2 CDC is the opposite: DTR low reads as "no host" and the
	// board drops console output, so assert it there.
	_ = p.SetDTR(isRP2CDC(name))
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

// rxBlock is the read size.  The board answers in 1377-byte xfer lines, so a
// block covers one line plus the ACK of the one before it; 4 KiB keeps the
// syscall count per line near one.
const rxBlock = 4096

// xfer chunk request: 4 KiB is the board's new default and the largest
// frame it builds; an older image ignores the argument and answers with
// its 1024, which is accepted and used.
const defaultChunk = 4096
const minChunk = 64

// The Windows driver completes a Read when the buffer is full or the per-call
// timeout expires - go.bug.st sets ReadIntervalTimeout to MAXDWORD, so "some
// bytes are available" does not end the call.  A 50 ms timeout therefore sat
// between the board's line and the ACK that unblocks the next one: with
// stop-and-wait that latency is on the critical path of every chunk.  The
// carry buffer makes partial reads free, so wait for a few milliseconds only.
const rxTimeout = 4 * time.Millisecond

// fill reads one more block into s.rx.  It returns errTimeout when the
// deadline passed with nothing new, nil otherwise; a port error is returned
// as is.
func (s *Serial) fill(deadline time.Time) error {
	var buf [rxBlock]byte

	_ = s.port.SetReadTimeout(rxTimeout)
	n, err := s.port.Read(buf[:])
	if err != nil {
		return err
	}
	if n > 0 {
		s.rx = append(s.rx, buf[:n]...)
		return nil
	}
	if time.Now().After(deadline) {
		return errTimeout
	}
	return nil
}

// readUntil reads bytes until pattern appears (no newline needed).
func (s *Serial) readUntil(pattern string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if i := bytes.Index(s.rx, []byte(pattern)); i >= 0 {
			end := i + len(pattern)
			out := string(s.rx[:end])
			s.rx = s.rx[end:]
			return out, nil
		}
		if len(s.rx) > 65536 {
			out := string(s.rx)
			s.rx = nil
			return out, nil
		}
		if err := s.fill(deadline); err != nil {
			if err == errTimeout && len(s.rx) > 0 {
				return string(s.rx), errTimeout
			}
			return "", err
		}
	}
}

// readLine reads one \n-terminated line (CR/LF stripped).
func (s *Serial) readLine(timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if i := bytes.IndexByte(s.rx, '\n'); i >= 0 {
			ln := strings.TrimRight(string(s.rx[:i]), "\r")
			s.rx = s.rx[i+1:]
			if len(ln) > 8192 {
				return "", fmt.Errorf("line too long")
			}
			return ln, nil
		}
		if len(s.rx) > 8192 {
			return "", fmt.Errorf("line too long")
		}
		if err := s.fill(deadline); err != nil {
			if err == errTimeout && len(s.rx) > 0 {
				return "", fmt.Errorf("timeout with partial %q", s.rx)
			}
			return "", err
		}
	}
}

func (s *Serial) drainPrompt() error {
	_ = s.port.ResetInputBuffer()
	s.rx = nil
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

// startTransfer sends one board command and waits for its READY line.  The
// chunk size is the protocol version and is checked by the callers; a
// second field, when present, is the file size `xfer get` reports for the
// progress bar.  A shell line containing "not found" means this image does
// not have that program (the kernel reports exec failures itself), which is
// how SendFileProgress detects a board that still has only `rx`.
func (s *Serial) startTransfer(command, remotePath string, requestChunk bool) (chunk, size int, err error) {
	line := fmt.Sprintf("%s %s", command, remotePath)
	if requestChunk {
		line += fmt.Sprintf(" %d", defaultChunk)
	}
	if _, err := s.port.Write([]byte(line + "\n")); err != nil {
		return 0, 0, err
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		ln, err := s.readLine(time.Until(deadline))
		if err != nil {
			return 0, 0, fmt.Errorf("no READY from xfer: %w", err)
		}
		switch {
		case strings.HasPrefix(ln, "READY"):
			f := strings.Fields(ln)
			if len(f) < 2 {
				return 0, 0, errors.New("board's xfer does not report its chunk size (stale filesystem image)")
			}
			v, err := strconv.Atoi(f[1])
			if err != nil || v < minChunk {
				return 0, 0, fmt.Errorf("bad chunk size %q", f[1])
			}
			if requestChunk && v > defaultChunk {
				return 0, 0, fmt.Errorf("board speaks %d-byte chunks, this tool asked for at most %d",
					v, defaultChunk)
			}
			chunk = v
			if len(f) >= 3 {
				if z, err := strconv.Atoi(f[2]); err == nil && z >= 0 {
					size = z
				}
			}
			return chunk, size, nil
		case strings.Contains(ln, "not found") || strings.Contains(ln, "unknown applet"):
			return 0, 0, errNoSuchProgram
		case strings.HasPrefix(ln, "ERR"):
			return 0, 0, fmt.Errorf("board: %s", ln)
		}
	}
	return 0, 0, errors.New("no READY from xfer")
}

// SendFile uploads localPath to remotePath using the xfer protocol.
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
	if logf == nil {
		logf = func(string, ...interface{}) {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return errors.New("not connected")
	}
	if err := s.drainPrompt(); err != nil {
		return err
	}
	chunk, _, err := s.startTransfer("xfer put", remotePath, true)
	if err == errNoSuchProgram {
		// An image from before the rename: it has user/rx.c and no xfer.
		// The protocol is the same, only the program name differs.
		logf("board has no xfer; falling back to the legacy rx receiver")
		// The legacy receiver predates the chunk argument.
		chunk, _, err = s.startTransfer("rx", remotePath, false)
	}
	if err != nil {
		return err
	}
	if chunk <= 0 || chunk > 4096 {
		return fmt.Errorf("board announced %d-byte chunks", chunk)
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

// ReceiveFile fetches remotePath into localPath using `xfer get`.  It writes
// localPath+".part" while the transfer runs and only renames it over the
// destination after the CRC matches, so a failed get never truncates the
// file the user already has.
func (s *Serial) ReceiveFile(remotePath, localPath string, logf func(string, ...interface{})) error {
	return s.ReceiveFileProgress(remotePath, localPath, logf, nil, nil)
}

// ReceiveFileProgress is ReceiveFile with a byte progress callback and a
// cancel channel.  Cancellation is checked between chunks and is also sent
// to the board as ABORT, so the board stops instead of blocking on an ACK
// nobody will send.
func (s *Serial) ReceiveFileProgress(remotePath, localPath string,
	logf func(string, ...interface{}), progress func(done, total int),
	cancel <-chan struct{}) error {
	if strings.ContainsAny(remotePath, "\r\n") {
		return errors.New("bad remote path")
	}
	if logf == nil {
		logf = func(string, ...interface{}) {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return errors.New("not connected")
	}
	if err := s.drainPrompt(); err != nil {
		return err
	}
	chunk, size, err := s.startTransfer("xfer get", remotePath, true)
	if err == errNoSuchProgram {
		return errors.New("board has no xfer get (reflash with a current image)")
	}
	if err != nil {
		return err
	}
	if chunk <= 0 || chunk > 4096 {
		return fmt.Errorf("board announced %d-byte chunks", chunk)
	}

	part := localPath + ".part"
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	abort := func(format string, a ...interface{}) error {
		_, _ = s.port.Write([]byte("ABORT\n"))
		f.Close()
		f = nil
		os.Remove(part)
		return fmt.Errorf(format, a...)
	}

	sum := crc32.NewIEEE()
	expected, received := 0, 0
	for {
		if cancelled(cancel) {
			return abort("cancelled")
		}
		ln, err := s.readLine(8 * time.Second)
		if err != nil {
			return abort("read failed at %d bytes: %v", received, err)
		}
		ln = strings.TrimRight(ln, "\r")
		switch {
		case strings.HasPrefix(ln, "E "):
			var boardCRC, boardTotal uint32
			if _, err := fmt.Sscanf(ln, "E %8x %d", &boardCRC, &boardTotal); err != nil {
				return abort("bad E line %q", ln)
			}
			f.Close()
			f = nil
			hostCRC := sum.Sum32()
			if int64(boardTotal) != int64(received) {
				os.Remove(part)
				_, _ = s.port.Write([]byte(fmt.Sprintf("FAIL size %d\n", received)))
				return fmt.Errorf("size mismatch: board %d, host %d", boardTotal, received)
			}
			if boardCRC != hostCRC {
				os.Remove(part)
				_, _ = s.port.Write([]byte(fmt.Sprintf("FAIL crc %08x\n", hostCRC)))
				return fmt.Errorf("crc mismatch: board %08x, host %08x", boardCRC, hostCRC)
			}
			if _, err := s.port.Write([]byte(fmt.Sprintf("OK %08x %d\n", boardCRC, boardTotal))); err != nil {
				os.Remove(part)
				return err
			}
			if _, err := s.waitLine(func(l string) bool {
				return strings.HasPrefix(l, "DONE") || strings.HasPrefix(l, "ERR")
			}, 8*time.Second); err != nil {
				os.Remove(part)
				return fmt.Errorf("no DONE from xfer: %w", err)
			}
			if err := os.Rename(part, localPath); err != nil {
				os.Remove(part)
				return err
			}
			logf("downloaded %s -> %s (%d bytes, crc32 %08x)", remotePath, localPath, received, hostCRC)
			return nil
		case strings.HasPrefix(ln, "D "):
			var seq, blen int
			var b64 string
			if _, err := fmt.Sscanf(ln, "D %d %d %s", &seq, &blen, &b64); err != nil {
				return abort("bad D line: %v", err)
			}
			if seq < expected {
				// The board missed our ACK and resent; ACK again but do
				// not write the block twice.
				_, _ = s.port.Write([]byte(fmt.Sprintf("ACK %d\n", seq)))
				continue
			}
			if seq != expected {
				return abort("chunk %d out of order (want %d)", seq, expected)
			}
			blk, err := base64.RawStdEncoding.DecodeString(b64)
			if err != nil || len(blk) != blen {
				return abort("bad chunk %d (%d bytes decoded, %d announced)", seq, len(blk), blen)
			}
			if _, err := f.Write(blk); err != nil {
				return abort("local write: %v", err)
			}
			sum.Write(blk)
			received += len(blk)
			expected++
			_, _ = s.port.Write([]byte(fmt.Sprintf("ACK %d\n", seq)))
			if progress != nil {
				progress(received, size)
			}
		default:
			// Echoed command line or stale shell output.
		}
	}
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
