# tosstudio roadmap

One item at a time; each item gets its own commit and `go test`/`go vet`/build.

## Done

- [x] Native Tk editor, C highlighting, line gutter, auto-indent, format
- [x] Left sidebar file browser
- [x] Unsaved-change guard (`*`, confirm on open/exit/close)
- [x] Find / replace (`Ctrl+F`, `Ctrl+H`, `F3`)
- [x] Serial work off the Tk thread (`busy: ...`)
- [x] COM-port refresh button

## P0

- [x] Compile error navigation
  - parse `csc: ... at line N`
  - mark error line(s) in the editor
  - click an error in the log to jump
  - `F4` next error, clear markers on open/successful compile

## P1

- [x] File management: New, Delete, Rename, New folder
  - guard `/bin`; rename is `cp` + `rm` (the board has no `mv`)
- [x] Upload progress + Cancel
  - chunk counter from `SendFile`, status/progress line
  - cancel between chunks; an in-flight ACK wait is bounded by ackWait
- [x] Completion popup
  - small fixed-position list; Up/Down, Enter, double-click, Esc
- [x] Robust text read
  - read until a unique sentinel, not the shell prompt
  - keep `cat` as fallback
- [x] Binary GET
  - board `xfer get` (length in READY, CRC32, OK/DONE handshake)
  - toolbar **Get** + `-cli get`; writes `.part` until the CRC matches

## P2

- [x] Multi-buffer tabs (Ctrl+N/Ctrl+W)
- [x] Recent files / tab session restore
- [x] Go to line
- [x] Tab width, tabs/spaces, LF/CRLF save setting
- [x] Regex find
- [x] Bracket matching, current-line highlight
- [x] Auto-reconnect after unplug; remember COM port and last path
- [x] Compile/Run shortcuts: F5 compile, F6 run, F7 native+run

## Out of scope until the board changes

- Transfer windowing (send several chunks before an ACK) would raise the
  7-8 KiB/s ceiling, but needs out-of-order handling on both ends.
