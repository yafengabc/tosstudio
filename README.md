# tosedit — a native C editor for TinyOS

`tosedit` is a small **native desktop code editor** (Go + Fyne) for writing
TinyOS user programs. It edits C files that live on the board's littlefs over
the console serial line, highlights C, completes words as you type, and drives
the on-board RIR toolchain.

```
   +----------------------------- tosedit (host, Fyne window) --------------+
   |  toolbar: COM port · path · Open · Save · Compile · Run · Native+Run   |
   |  +------------------------+  +--------------------------------------+  |
   |  |  C editor (highlight)  |  |  output log                           |  |
   |  +------------------------+  +--------------------------------------+  |
   +---------------------------------|--------------------------------------+
                                     |  USB serial (115200 8N1), prompt "tos> "
                     +---------------v----------------+
                     |  TinyOS board (littlefs + RIR) |
                     |  cat / rx / csc / rvm / rcc    |
                     +--------------------------------+
```

## Features

- **Native window** built with Fyne (no browser, no Electron).
- **C syntax highlighting**: keywords, preprocessor, strings/chars, numbers,
  comments (block comments span lines), with a line-number gutter.
- **As-you-type word completion**: after 2+ characters it lists matching C
  keywords, common libc names, and identifiers already in the buffer;
  ↑/↓ to move, Enter/Tab to accept, Esc to dismiss.
- **Edit files on the board over COM**:
  - read with `cat <path>` up to the next `tos> ` prompt;
  - write with the same `rx` protocol `tools/tosput` uses (base64 chunks,
    stop-and-wait ACK/NAK, final CRC32 over the bytes written to flash).
- **Compile / run on the board** (RIR toolchain):
  - **Compile** → `csc <src.c> <src.rir>`
  - **Run** → `rvm <src.rir>` (interpret)
  - **Native+Run** → `rcc <src.rir> /bin/<name>` then run `/bin/<name>`

## Build

Requirements: Go 1.24+, a C compiler + cgo (Fyne's GL driver), and the Fyne
and `go.bug.st/serial` modules. On this machine they are already in the module
cache, so an offline build works:

```sh
# if the module cache already has fyne + go.bug.st/serial:
GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod CGO_ENABLED=1 go build -o tosedit.exe .
```

or with network available:

```sh
go mod tidy && go build -o tosedit.exe .
```

(No `fyne.io/fyne/v2/dialog` package is used: it pulls
`github.com/FyshOS/fancyfs`, so remote paths come from a toolbar `Entry`.)

## Use

1. Pick the COM port in the dropdown, press **Connect** (the open pulses DTR/RTS
   and the board reboots, so it waits for the `tos> ` shell prompt).
2. Type a remote path (e.g. `/src.c`) and press **Open** to pull the file.
3. Edit. Completion pops up as you type identifiers.
4. **Save** pushes the buffer back with `rx`.
5. **Compile** / **Run** / **Native+Run** drive `csc` / `rvm` / `rcc` and show
   their output in the log.

## Board prerequisites

The image must contain:

- the console shell with the `tos> ` prompt, and `bin/rx` (file receiver) — for
  reading and writing files;
- the RIR toolchain `csc`, `rvm`, `rcc` — built with `[features] rir = true`
  (the default release image uses `csa`/`pvm` instead, see `docs/TOOLCHAIN.md`).

## Protocol notes

- Shell prompt is exactly `tos> ` (no newline); command output is read until it.
- `rx` writes: `rx <path>` → `READY <chunk>`; then `D <seq> <len> <b64>`
  (base64 **raw**, no padding, 1024-byte chunks) → `ACK`/`NAK`; finally
  `E <crc32hex>` → `DONE <crc32hex> <total>`. Writes are paced at 256 B / 2 ms
  so the board's erase stalls do not overrun its console queue.
- Read uses `cat <path>` and captures up to the next prompt, so it is for
  **text** files (C sources). Binary round-tripping would need a `get` command
  on the board, which is not implemented yet.

## Limitations (v1)

- No selection, undo, or multi-cursor.
- Reading via `cat` is line/prompt based; a file containing the literal `tos> `
  would confuse it.
- A command that does not return to the shell (an interactive or infinite
  program) blocks that operation until the read timeout.
- Writing to a subdirectory depends on the board's `rx` handling of remote
  paths (an older `rx` wrote `/bin/x` to `/x`); prefer root paths if unsure.
