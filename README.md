# tosstudio — a native C editor for TinyOS

`tosstudio` is a small **native desktop code editor** for writing TinyOS user
programs, built on **`modernc.org/tk9.0`** — the cgo-free Go binding to Tcl/Tk
9.0. Tk's `Text` widget already provides selection, undo/redo, smooth scrolling
and a system-native look, so the editor is a plain `Text` with colour tags
rather than a hand-drawn widget.

It edits C files that live on the board's littlefs over the console serial
line, highlights C, completes words on **Ctrl+Space**, and drives the on-board
RIR toolchain.

```
   +------------------------------- tosstudio (Tk 9.0 window) ----------------+
   |  [COM▾] Connect Path [____] New Open Get Save Close Compile Run Native+Run Format Find Settings |
   |  +-----------------------------------------------------------------+   |
   |  |  C editor (colour tags, selection, undo, scrollbars)            |   |
   |  +-----------------------------------------------------------------+   |
   |  +------------------------------ log -------------------------------+   |
   |  +------------------------------ status ----------------------------+   |
   +---------------------------------|--------------------------------------+
                                     |  USB serial (115200 8N1), prompt "tos> "
                     +---------------v----------------+
                     |  TinyOS board (littlefs + RIR) |
                     |  cat / xfer / csc / rvm / rcc |
                     +--------------------------------+
```

## Features

- **Native window**, cgo-free (pure Go). ~14 MB binary vs the 44 MB Fyne build.
- **System look** via the `azure light` ttk theme.
- **Programmer monospace font**: on startup it picks the first installed of
  Cascadia Mono/Code, JetBrains Mono, Fira Code, Source Code Pro, Consolas,
  DejaVu Sans Mono, Liberation Mono, Menlo (falls back to Courier New), so the
  editor is not stuck with Tk's Courier default.
- **C syntax highlighting**: keywords, preprocessor lines, strings/chars,
  numbers, `//` comments and `/* ... */` block comments (across lines). Tags
  are recomputed on each key release.
- **Completion on Ctrl+Space**: finds the word before the caret, matches it
  against C keywords, common libc names and identifiers already in the buffer.
  One candidate is inserted directly; several open a list (Up/Down, Enter,
  double-click, Esc).
- **Selection, undo/redo, cut/copy/paste, horizontal+vertical scrollbars** —
  supplied by the Tk `Text` widget.
- **Line-number gutter**, kept in sync with the editor's vertical scroll.
- **Current-line highlight and bracket matching**: the caret line is shaded and
  the bracket pair around the caret is marked.
- **Multiple open files**: tabs above the editor; the toolbar **New** button
  (or `Ctrl+N`) opens a new buffer, **Close** (or `Ctrl+W`) closes the active
  tab with an unsaved-changes prompt.  The open tab paths and active tab are
  restored on the next start; they are marked `…` until Connect loads them
  from the board.
- **Editor settings**: Tab width, tabs-vs-spaces, and LF/CRLF line endings
  (the board keeps CRLF files readable; the editor buffer is always LF).
- **Recent files**: a list of the last successful Open/Save paths; double-click
  to reopen.
- **Auto-indent on Enter**: the new line copies the current line's leading
  whitespace, plus one 4-space level when the code before the caret ends in `{`.
- **One-click Format** (toolbar **Format**): runs `clang-format` with LLVM style,
  4-space indent, column limit 100 on the buffer. If `clang-format` is not found
  it falls back to a built-in brace re-indenter (normalises leading whitespace,
  leaves preprocessor lines at column 0).
- **Unsaved-change guard**: the title/status show `*`, and Open/window close
  ask before discarding, so a stray click cannot lose the board-only copy.
- **Find / replace** (`Ctrl+F`, `Ctrl+H`, `F3`): forward search, replace one,
  replace all, with a small non-modal dialog and an optional Regex checkbox.
- **Compile error navigation**: `csc: ... at line N` marks the line, click the
  log line or press `F4` to jump; markers clear on open or a clean compile.
- **Responsive serial work**: Open/Save/Compile/Run/Connect run on a
  goroutine; the Tk thread only polls the result, so the window keeps painting
  and the status line shows `busy: <operation>`.
- **Upload progress + Cancel**: Save/Get report `done/total`; a **Cancel**
  button appears in the status bar only while a transfer can still be
  cancelled (Esc in the editor does the same).
- **Port refresh** (`↻` beside the COM box): re-enumerates ports without
  closing an active connection.
- **Remembers the last COM port and board path** in a small user settings
  file.  If a connected port disappears (unplug/reboot) and comes back, it
  reconnects automatically; a manual Disconnect disables that.
- **Left sidebar file browser**: lists the current directory on the board
  (`ls`, directories first, then files); double-click a folder to enter it,
  `..` to go up, double-click a text file to open it. `↻` refreshes; the list
  populates on Connect. Files in `/bin` without a source extension are skipped
  (they are programs, not text).
- **Board file manager** (`Files`): New file, New folder, Delete and Rename.
  Rename is `cp` + `rm` because the board has no `mv`; `/bin` edits are
  refused. Paths with spaces are rejected (the board shell has no quoting).
- **Edit files on the board over COM**:
  - read with `cat <path>` terminated by a unique `echo` sentinel (a file
    containing `tos> ` is safe);
  - write with `xfer put` (base64 chunks, stop-and-wait ACK/NAK, final CRC32
    over the bytes written to flash); an image from before the rename still
    works through the old `rx` name;
  - **Get** downloads any file, binary included, with `xfer get`; the local
    copy is written as `<name>.part` and only renamed after the CRC matches.
- **Compile / run on the board** (RIR toolchain):
  - **Compile** → `csc <src.c> <src.rir>`
  - **Run** → `rvm <src.rir>` (interpret)
  - **Native+Run** → `rcc <src.rir> /bin/<name>` then run `/bin/<name>`

## Build

Requirements: Go 1.26+. **No cgo and no C compiler** — `modernc.org/tk9.0`
is pure Go and bundles Tcl/Tk 9.0.

```sh
CGO_ENABLED=0 go build -o tosstudio.exe .      # first build fetches tk9.0 + deps
# or: sh build.sh
```

If the module cache already holds `modernc.org/tk9.0` and its dependencies the
build is offline. The first build needs network to fetch them (a large pure-Go
tree: modernc.org/libtcl9.0, libtk9.0, libc, …).

## CI / releases

`.github/workflows/build.yml` runs `go test`/`go vet` and builds
`tosstudio.exe` on every push. Pushing a `v*` tag also attaches the exe to a
GitHub Release, so a tag is the whole release process.

## Use

1. Pick the COM port in the dropdown, press **Connect** (opening pulses DTR/RTS
   and the board reboots, so it waits for the `tos> ` shell prompt).  A
   Raspberry Pi USB CDC port (`2e8a`) gets DTR asserted automatically, because
   DTR low reads as "no host" there; the C3 devkit's CH343 keeps it low so the
   auto-download circuit is not triggered.
2. Select a file in the **left sidebar** (double-click to open; double-click a
   `dir/` to enter, `..` to go up), or type a remote path and press **Open**.
3. Edit. **Ctrl+Space** completes the word before the caret.
4. **Save** pushes the buffer back with `xfer put`; **Get** saves a board file
   to the PC with `xfer get` (binary files included).
5. **Compile** / **Run** / **Native+Run** drive the on-board RIR chain and show
   the output in the log.

Shortcuts: `Ctrl+O` open, `Ctrl+S` save, `Ctrl+Space` complete,
`Ctrl+N` new tab, `Ctrl+W` close tab, `Ctrl+F` find, `Ctrl+H` find/replace,
`Ctrl+G` go to line, `F3` find next, `F4` next compile error, `F5` compile,
`F6` run, `F7` native+run.

## Board prerequisites

The image must contain:

- the console shell with the `tos> ` prompt, and `bin/xfer` (file mover) — for
  reading, writing and downloading files;
- the RIR toolchain `csc`, `rvm`, `rcc` — built with `[features] rir = true`
  (the default release image uses `csa`/`pvm` instead, see `docs/TOOLCHAIN.md`).

## Headless CLI (hardware tests)

The same serial backend is available without the GUI:

```sh
tosstudio -cli COM4 ls
tosstudio -cli COM4 dir /        # sidebar's listing: dirs first, then files
tosstudio -cli COM4 dir /etc
tosstudio -cli COM4 cat /s.sh
tosstudio -cli COM4 put local.c /local.c
tosstudio -cli COM4 get /local.c local.c
tosstudio -cli COM4 run "free"
```

## Verified on hardware

On a real board (COM4): `ls`; `cat /s.sh`; `put` of a 29-byte file (crc32
`b9e06eee`) with `cat` back identical; `csc` compiled `/tos_t.c` →
`/tos_t.rir`; `rvm /tos_t.rir` printed `result=7`; test files removed. The
sidebar listing uses the same ls+parse path (`dir /` → `bin/ dev/ etc/ proc/
tests/` then files; `dir /etc` → `demo.sh rc`). The GUI builds, passes
`go test`/`go vet`, and launches without Tcl errors; its exact appearance was
not screenshotted here.

## Protocol notes

- Shell prompt is exactly `tos> ` (no newline); command output is read until it.
- `xfer put`: `xfer put <path>` → `READY <chunk>`; then `D <seq> <len> <b64>`
  (base64 **raw**, no padding, 1024-byte chunks) → `ACK`/`NAK`; finally
  `E <crc32hex>` → `DONE <crc32hex> <total>`. Writes are paced at 256 B / 2 ms
  so the board's erase stalls do not overrun its console queue.
- `xfer get`: `xfer get <path>` → `READY <chunk> <size>`; the board sends the
  same `D` frames and waits for `ACK`; it ends with `E <crc32hex> <total>`,
  the host answers `OK <crc32hex> <total>`, and the board prints `DONE`.
- Console input is read in 4 KiB blocks and split into lines locally; asking
  the port for one byte per `Read` made every character a kernel round trip
  (Windows opens an overlapped event per call). Each read waits 4 ms, not the
  50 ms an idle line would otherwise cost: the Windows driver only completes a
  `Read` when the buffer is full or the timeout expires, and with stop-and-wait
  that delay sits between every xfer chunk and its ACK.
- The text reader still uses `cat <path>` followed by a unique `echo` sentinel,
  so a file containing the literal `tos> ` does not truncate.  Use **Get** for
  binary files.
- One serial operation runs at a time; a second click while `busy:` is shown is
  ignored instead of queued.

## Limitations (v1)

- The completion list is a small fixed-position window, not a caret-anchored
  popup; it still supports Up/Down, Enter, double-click and Esc.
- Regex mode uses Tk's search for the start and Go's regexp for the match
  length; exotic Tcl-only syntax may highlight a shorter span.
- A keystroke re-tags only the current line (the whole buffer is re-coloured on
  the next Enter, open, or Format), so editing stays responsive on large files.
- Reading via `cat` is line/prompt based; a file containing the literal `tos> `
  would confuse it.
- A command that does not return to the shell (interactive or infinite program)
  blocks that operation until the read timeout.

## Layout

| file | what |
|------|------|
| `main.go` | Tk UI (toolbar, Text editor, log, status), completion, actions |
| `highlight.go` | C tokenizer producing per-line colour spans |
| `highlight_test.go` | unit test for the tokenizer bounds/kinds |
| `serial.go` | console backend: xfer put/get, cat read, command capture |

## License

Apache-2.0; see `LICENSE` and `NOTICE`.  Third-party modules are listed in
`THIRD_PARTY_NOTICES.md`.
