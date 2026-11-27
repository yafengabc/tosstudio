package main

// tosedit - a small native code editor for TinyOS user programs.
//
// It edits C files on a TinyOS board over the console serial line (read with
// `cat`, write with the `rx` protocol), highlights C, completes words as you
// type, and drives the on-board RIR toolchain: `csc` compiles a .c to .rir,
// `rvm` interprets it, `rcc` compiles it to a native binary and runs it.
//
// No fyne dialog package: that pulls github.com/FyshOS/fancyfs which is not
// needed here, so paths come from a plain Entry in the toolbar.

import (
	"fmt"
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

type ui struct {
	app    fyne.App
	win    fyne.Window
	editor *CodeEditor
	port   *widget.Select
	path   *widget.Entry
	status *widget.Label
	logLab *widget.Label
	serial *Serial

	btnConnect *widget.Button
	btnOpen    *widget.Button
	btnSave    *widget.Button
	btnCompile *widget.Button
	btnRun     *widget.Button
	btnNative  *widget.Button
	btnLs      *widget.Button
}

func main() {
	u := &ui{}
	u.app = app.NewWithID("tos.edit")
	u.win = u.app.NewWindow("tosedit — TinyOS C editor")
	u.editor = NewCodeEditor()
	u.editor.SetCanvas(u.win.Canvas())
	u.editor.onChange = func() { u.refreshStatus() }

	u.status = widget.NewLabel("not connected")
	u.logLab = widget.NewLabel("")
	u.logLab.Wrapping = fyne.TextWrapWord

	u.port = widget.NewSelect(ListPorts(), func(string) {})
	u.port.PlaceHolder = "COM port"
	if len(u.port.Options) > 0 {
		u.port.SetSelectedIndex(0)
	}
	u.path = widget.NewEntry()
	u.path.SetPlaceHolder("remote path  e.g. /src.c")

	u.btnConnect = widget.NewButton("Connect", u.doConnect)
	refresh := widget.NewButton("↻", func() {
		u.port.Options = ListPorts()
		u.port.Refresh()
	})
	u.btnOpen = widget.NewButton("Open", u.doOpen)
	u.btnSave = widget.NewButton("Save", u.doSave)
	u.btnCompile = widget.NewButton("Compile", u.doCompile)
	u.btnRun = widget.NewButton("Run", u.doRun)
	u.btnNative = widget.NewButton("Native+Run", u.doNative)
	u.btnLs = widget.NewButton("ls", u.doLs)

	top := container.NewHBox(u.port, refresh, u.btnConnect, widget.NewSeparator(), u.path,
		u.btnOpen, u.btnSave, widget.NewSeparator(),
		u.btnCompile, u.btnRun, u.btnNative, widget.NewSeparator(), u.btnLs)

	logScroll := container.NewScroll(u.logLab)
	logScroll.SetMinSize(fyne.NewSize(0, 140))
	split := container.NewVSplit(u.editor, logScroll)
	split.SetOffset(0.72)

	head := container.NewVBox(top, u.status)
	u.win.SetContent(container.NewBorder(head, nil, nil, nil, split))
	u.win.Resize(fyne.NewSize(1100, 800))

	u.setConnected(false)
	u.win.Canvas().Focus(u.editor)
	u.win.ShowAndRun()
}

func (u *ui) setConnected(on bool) {
	for _, b := range []*widget.Button{u.btnOpen, u.btnSave, u.btnCompile, u.btnRun, u.btnNative, u.btnLs} {
		if on {
			b.Enable()
		} else {
			b.Disable()
		}
	}
	if on {
		u.btnConnect.SetText("Disconnect")
	} else {
		u.btnConnect.SetText("Connect")
	}
	u.refreshStatus()
}

func (u *ui) refreshStatus() {
	conn := "not connected"
	if u.serial != nil {
		conn = "connected " + u.serial.name
	}
	path := u.editor.FilePath()
	if path == "" {
		path = "(no file)"
	}
	dot := ""
	if u.editor.Dirty() {
		dot = " *"
	}
	u.status.SetText(fmt.Sprintf("%s   |   %s%s   |   %d lines", conn, path, dot, len(u.editor.lines)))
}

func (u *ui) logf(format string, args ...interface{}) {
	line := fmt.Sprintf(format, args...)
	fyne.Do(func() {
		cur := u.logLab.Text
		if cur != "" {
			cur += "\n"
		}
		u.logLab.SetText(cur + line)
		u.logLab.Refresh()
	})
}

func (u *ui) doConnect() {
	if u.serial != nil {
		u.serial.Close()
		u.serial = nil
		u.setConnected(false)
		u.logf("disconnected")
		return
	}
	name := u.port.Selected
	if name == "" {
		u.logf("pick a COM port first")
		return
	}
	u.logf("opening %s ...", name)
	go func() {
		s, err := OpenSerial(name, 115200)
		if err != nil {
			u.logf("connect failed: %v", err)
			return
		}
		u.serial = s
		fyne.Do(func() { u.setConnected(true) })
		u.logf("connected to %s", name)
	}()
}

func (u *ui) requireSerial() bool {
	if u.serial == nil {
		u.logf("not connected — press Connect")
		return false
	}
	return true
}

func (u *ui) doLs() {
	if !u.requireSerial() {
		return
	}
	go func() {
		out, err := u.serial.RunCommand("ls", cmdWait)
		if err != nil && out == "" {
			u.logf("ls failed: %v", err)
			return
		}
		u.logf("$ ls\n%s", out)
	}()
}

func (u *ui) remotePath() string {
	p := strings.TrimSpace(u.path.Text)
	return p
}

func (u *ui) doOpen() {
	if !u.requireSerial() {
		return
	}
	p := u.remotePath()
	if p == "" {
		u.logf("type a remote path first (e.g. /src.c)")
		return
	}
	go func() {
		txt, err := u.serial.ReadFile(p)
		if err != nil {
			u.logf("open %s failed: %v", p, err)
			return
		}
		fyne.Do(func() {
			u.editor.SetText(txt)
			u.editor.SetFilePath(p)
			u.refreshStatus()
		})
		u.logf("opened %s (%d bytes)", p, len(txt))
	}()
}

func (u *ui) doSave() {
	if !u.requireSerial() {
		return
	}
	p := u.remotePath()
	if p == "" {
		p = u.editor.FilePath()
	}
	if p == "" {
		u.logf("type a remote path first")
		return
	}
	tmp, err := os.CreateTemp("", "tosedit-*.c")
	if err != nil {
		u.logf("temp: %v", err)
		return
	}
	path := tmp.Name()
	_, _ = tmp.WriteString(u.editor.Text())
	tmp.Close()
	go func() {
		defer os.Remove(path)
		if err := u.serial.SendFile(path, p, u.logf); err != nil {
			u.logf("upload failed: %v", err)
			return
		}
		fyne.Do(func() {
			u.editor.SetFilePath(p)
			u.editor.ClearDirty()
			u.refreshStatus()
		})
		u.logf("saved %s", p)
	}()
}

func (u *ui) currentSrc() string {
	p := u.remotePath()
	if p == "" {
		p = u.editor.FilePath()
	}
	if p == "" {
		u.logf("open or name a .c file first")
	}
	return p
}

func (u *ui) doCompile() {
	if !u.requireSerial() {
		return
	}
	src := u.currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	go func() {
		out, err := u.serial.RunCommand("csc "+src+" "+rir, cmdWait)
		u.logf("$ csc %s %s\n%s", src, rir, out)
		if err != nil && out == "" {
			u.logf("compile failed: %v", err)
		}
	}()
}

func (u *ui) doRun() {
	if !u.requireSerial() {
		return
	}
	src := u.currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	go func() {
		out, err := u.serial.RunCommand("rvm "+rir, cmdWait)
		u.logf("$ rvm %s\n%s", rir, out)
		if err != nil && out == "" {
			u.logf("run failed: %v", err)
		}
	}()
}

func (u *ui) doNative() {
	if !u.requireSerial() {
		return
	}
	src := u.currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	base := baseName(src)
	bin := "/bin/" + base
	go func() {
		out, err := u.serial.RunCommand("rcc "+rir+" "+bin, cmdWait)
		u.logf("$ rcc %s %s\n%s", rir, bin, out)
		if err != nil && out == "" {
			u.logf("rcc failed: %v", err)
			return
		}
		out2, err := u.serial.RunCommand(bin, cmdWait)
		u.logf("$ %s\n%s", bin, out2)
		if err != nil && out2 == "" {
			u.logf("run failed: %v", err)
		}
	}()
}

func baseName(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if i := strings.LastIndexByte(p, '.'); i > 0 {
		p = p[:i]
	}
	return p
}

func withExt(p, ext string) string {
	if i := strings.LastIndexByte(p, '.'); i > 0 {
		return p[:i] + ext
	}
	return p + ext
}
