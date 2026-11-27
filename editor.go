package main

// CodeEditor is a minimal but real code editor widget for Fyne: line numbers,
// C syntax highlighting (coloured canvas.Text spans), a blinking cursor,
// scrolling, and as-you-type word completion.  It is deliberately small: no
// selection, no undo, no multi-cursor.  Fyne has no editable rich-text widget,
// so the text is drawn from a rune buffer and key events mutate it directly.

import (
	"image/color"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

type CodeEditor struct {
	widget.BaseWidget

	lines     []string
	cursorLn  int // 0-based line
	cursorCol int // 0-based rune column

	topLine  int
	lastSize fyne.Size
	visLines int

	filePath string
	dirty    bool
	canvas   fyne.Canvas

	onChange func()
	onStatus func(string)

	spans      [][]span
	textSize   float32
	charW      float32
	lineH      float32
	focused    bool
	cursorOn   bool
	cursorStop chan struct{}

	// completion
	compActive bool
	compItems  []string
	compSel    int
	compPrefix string
	compX      float32 // rune column where the word starts
}

func NewCodeEditor() *CodeEditor {
	e := &CodeEditor{
		lines:    []string{""},
		textSize: 14,
		cursorOn: true,
	}
	e.ExtendBaseWidget(e)
	e.measureFont()
	e.spans = highlightLines(e.lines)
	e.startBlink()
	return e
}

func (e *CodeEditor) measureFont() {
	style := fyne.TextStyle{Monospace: true}
	e.charW = fyne.MeasureText("M", e.textSize, style).Width
	e.lineH = fyne.MeasureText("Mg", e.textSize, style).Height + 2
	if e.charW < 1 {
		e.charW = 8
	}
	if e.lineH < 1 {
		e.lineH = e.textSize + 4
	}
}

func (e *CodeEditor) startBlink() {
	e.cursorStop = make(chan struct{})
	go func() {
		t := time.NewTicker(530 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-e.cursorStop:
				return
			case <-t.C:
				e.cursorOn = !e.cursorOn
				e.Refresh()
			}
		}
	}()
}

func (e *CodeEditor) SetCanvas(c fyne.Canvas) { e.canvas = c }

// ---- data model -----------------------------------------------------------

func (e *CodeEditor) Text() string { return strings.Join(e.lines, "\n") }

func (e *CodeEditor) SetText(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	e.lines = strings.Split(s, "\n")
	if len(e.lines) == 0 {
		e.lines = []string{""}
	}
	e.cursorLn, e.cursorCol, e.topLine = 0, 0, 0
	e.dirty = false
	e.rehighlight()
	e.Refresh()
}

func (e *CodeEditor) FilePath() string { return e.filePath }
func (e *CodeEditor) SetFilePath(p string) {
	e.filePath = p
	e.dirty = false
}
func (e *CodeEditor) Dirty() bool     { return e.dirty }
func (e *CodeEditor) ClearDirty()     { e.dirty = false }
func (e *CodeEditor) rehighlight()    { e.spans = highlightLines(e.lines) }
func (e *CodeEditor) curLine() []rune { return []rune(e.lines[e.cursorLn]) }

func (e *CodeEditor) notify() {
	e.dirty = true
	e.rehighlight()
	e.ensureVisible()
	if e.onChange != nil {
		e.onChange()
	}
	e.Refresh()
}

func (e *CodeEditor) insertRune(r rune) {
	ln := e.curLine()
	nc := e.cursorCol
	if nc > len(ln) {
		nc = len(ln)
	}
	nl := make([]rune, 0, len(ln)+1)
	nl = append(nl, ln[:nc]...)
	nl = append(nl, r)
	nl = append(nl, ln[nc:]...)
	e.lines[e.cursorLn] = string(nl)
	e.cursorCol = nc + 1
	e.notify()
}

func (e *CodeEditor) insertText(s string) {
	for _, r := range s {
		ln := e.curLine()
		nc := e.cursorCol
		if nc > len(ln) {
			nc = len(ln)
		}
		nl := make([]rune, 0, len(ln)+1)
		nl = append(nl, ln[:nc]...)
		nl = append(nl, r)
		nl = append(nl, ln[nc:]...)
		e.lines[e.cursorLn] = string(nl)
		e.cursorCol = nc + 1
	}
	e.notify()
}

func (e *CodeEditor) newline() {
	ln := e.curLine()
	nc := e.cursorCol
	if nc > len(ln) {
		nc = len(ln)
	}
	before := string(ln[:nc])
	after := string(ln[nc:])
	e.lines[e.cursorLn] = before
	rest := make([]string, len(e.lines)-e.cursorLn-1)
	copy(rest, e.lines[e.cursorLn+1:])
	e.lines = append(e.lines[:e.cursorLn+1], append([]string{after}, rest...)...)
	e.cursorLn++
	e.cursorCol = 0
	e.notify()
}

func (e *CodeEditor) backspace() {
	ln := e.curLine()
	if e.cursorCol > 0 && e.cursorCol <= len(ln) {
		nc := e.cursorCol
		nl := append([]rune{}, ln[:nc-1]...)
		nl = append(nl, ln[nc:]...)
		e.lines[e.cursorLn] = string(nl)
		e.cursorCol--
		e.notify()
		return
	}
	if e.cursorCol == 0 && e.cursorLn > 0 {
		prev := e.lines[e.cursorLn-1]
		cur := e.lines[e.cursorLn]
		e.lines[e.cursorLn-1] = prev + cur
		e.lines = append(e.lines[:e.cursorLn], e.lines[e.cursorLn+1:]...)
		e.cursorLn--
		e.cursorCol = len([]rune(prev))
		e.notify()
	}
}

func (e *CodeEditor) deleteAt() {
	ln := e.curLine()
	if e.cursorCol < len(ln) {
		nc := e.cursorCol
		nl := append([]rune{}, ln[:nc]...)
		nl = append(nl, ln[nc+1:]...)
		e.lines[e.cursorLn] = string(nl)
		e.notify()
		return
	}
	if e.cursorLn+1 < len(e.lines) {
		e.lines[e.cursorLn] = e.lines[e.cursorLn] + e.lines[e.cursorLn+1]
		e.lines = append(e.lines[:e.cursorLn+1], e.lines[e.cursorLn+2:]...)
		e.notify()
	}
}

func (e *CodeEditor) ensureVisible() {
	if e.visLines <= 0 {
		return
	}
	if e.cursorLn < e.topLine {
		e.topLine = e.cursorLn
	}
	if e.cursorLn >= e.topLine+e.visLines {
		e.topLine = e.cursorLn - e.visLines + 1
	}
	if e.topLine < 0 {
		e.topLine = 0
	}
}

// ---- completion -----------------------------------------------------------

func (e *CodeEditor) wordBeforeCursor() (string, int) {
	ln := e.curLine()
	col := e.cursorCol
	if col > len(ln) {
		col = len(ln)
	}
	i := col
	for i > 0 && (ln[i-1] == '_' || isLetterDigit(ln[i-1])) {
		i--
	}
	return string(ln[i:col]), i
}

func isLetterDigit(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func (e *CodeEditor) updateCompletion() {
	prefix, start := e.wordBeforeCursor()
	if len(prefix) < 2 {
		e.compActive = false
		return
	}
	seen := map[string]bool{}
	var items []string
	for w := range cKeywords {
		if strings.HasPrefix(w, prefix) && w != prefix {
			seen[w] = true
			items = append(items, w)
		}
	}
	for _, w := range cLibWords {
		if strings.HasPrefix(w, prefix) && w != prefix && !seen[w] {
			seen[w] = true
			items = append(items, w)
		}
	}
	for _, ln := range e.lines {
		for _, w := range identWords(ln) {
			if len(w) >= 2 && strings.HasPrefix(w, prefix) && w != prefix && !seen[w] {
				seen[w] = true
				items = append(items, w)
			}
		}
	}
	if len(items) == 0 {
		e.compActive = false
		return
	}
	sort.Strings(items)
	if len(items) > 12 {
		items = items[:12]
	}
	e.compItems = items
	e.compSel = 0
	e.compPrefix = prefix
	e.compX = float32(start)
	e.compActive = true
}

func identWords(ln string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range ln {
		if isLetterDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func (e *CodeEditor) acceptCompletion() {
	if !e.compActive || e.compSel >= len(e.compItems) {
		return
	}
	word := e.compItems[e.compSel]
	ln := e.curLine()
	start := int(e.compX)
	col := e.cursorCol
	if col > len(ln) || start > len(ln) {
		e.compActive = false
		return
	}
	nl := append([]rune{}, ln[:start]...)
	nl = append(nl, []rune(word)...)
	nl = append(nl, ln[col:]...)
	e.lines[e.cursorLn] = string(nl)
	e.cursorCol = start + len([]rune(word))
	e.compActive = false
	e.notify()
}

// ---- input ----------------------------------------------------------------

func (e *CodeEditor) FocusGained()  { e.focused = true; e.cursorOn = true; e.Refresh() }
func (e *CodeEditor) FocusLost()    { e.focused = false; e.Refresh() }
func (e *CodeEditor) Focused() bool { return e.focused }

func (e *CodeEditor) TypedRune(r rune) {
	if e.compActive && isLetterDigit(r) {
		e.insertRune(r)
		e.updateCompletion()
		return
	}
	e.compActive = false
	e.insertRune(r)
	if isLetterDigit(r) {
		e.updateCompletion()
	}
}

func (e *CodeEditor) TypedKey(ev *fyne.KeyEvent) {
	if e.compActive {
		switch ev.Name {
		case fyne.KeyDown:
			if e.compSel < len(e.compItems)-1 {
				e.compSel++
			}
			e.Refresh()
			return
		case fyne.KeyUp:
			if e.compSel > 0 {
				e.compSel--
			}
			e.Refresh()
			return
		case fyne.KeyEnter, fyne.KeyTab:
			e.acceptCompletion()
			return
		case fyne.KeyEscape:
			e.compActive = false
			e.Refresh()
			return
		}
	}
	switch ev.Name {
	case fyne.KeyEnter:
		e.newline()
	case fyne.KeyBackspace:
		e.backspace()
	case fyne.KeyDelete:
		e.deleteAt()
	case fyne.KeyTab:
		e.insertText("    ")
	case fyne.KeyLeft:
		if e.cursorCol > 0 {
			e.cursorCol--
		} else if e.cursorLn > 0 {
			e.cursorLn--
			e.cursorCol = len(e.curLine())
		}
		e.ensureVisible()
		e.Refresh()
	case fyne.KeyRight:
		if e.cursorCol < len(e.curLine()) {
			e.cursorCol++
		} else if e.cursorLn+1 < len(e.lines) {
			e.cursorLn++
			e.cursorCol = 0
		}
		e.ensureVisible()
		e.Refresh()
	case fyne.KeyUp:
		if e.cursorLn > 0 {
			e.cursorLn--
			if e.cursorCol > len(e.curLine()) {
				e.cursorCol = len(e.curLine())
			}
		}
		e.ensureVisible()
		e.Refresh()
	case fyne.KeyDown:
		if e.cursorLn+1 < len(e.lines) {
			e.cursorLn++
			if e.cursorCol > len(e.curLine()) {
				e.cursorCol = len(e.curLine())
			}
		}
		e.ensureVisible()
		e.Refresh()
	case fyne.KeyHome:
		e.cursorCol = 0
		e.Refresh()
	case fyne.KeyEnd:
		e.cursorCol = len(e.curLine())
		e.Refresh()
	}
}

func (e *CodeEditor) MouseDown(me *desktop.MouseEvent) {
	if e.canvas != nil {
		e.canvas.Focus(e)
	}
	_, _ = e.cursorFromPoint(me.Position)
	e.compActive = false
	e.Refresh()
}

func (e *CodeEditor) MouseUp(me *desktop.MouseEvent) {}

func (e *CodeEditor) cursorFromPoint(p fyne.Position) (int, int) {
	gw := e.gutterWidth()
	ln := e.topLine + int((p.Y)/e.lineH)
	if ln < 0 {
		ln = 0
	}
	if ln >= len(e.lines) {
		ln = len(e.lines) - 1
	}
	col := int((p.X - gw) / e.charW)
	if col < 0 {
		col = 0
	}
	if col > len([]rune(e.lines[ln])) {
		col = len([]rune(e.lines[ln]))
	}
	e.cursorLn, e.cursorCol = ln, col
	return ln, col
}

func (e *CodeEditor) gutterWidth() float32 {
	n := len(e.lines)
	digits := 1
	for n >= 10 {
		n /= 10
		digits++
	}
	return float32(digits)*e.charW + 10
}

// ---- rendering ------------------------------------------------------------

var (
	colPlain   = color.NRGBA{0x24, 0x29, 0x2e, 0xff}
	colComment = color.NRGBA{0x8c, 0x8c, 0x8c, 0xff}
	colString  = color.NRGBA{0x06, 0x7d, 0x17, 0xff}
	colChar    = color.NRGBA{0x06, 0x7d, 0x17, 0xff}
	colNumber  = color.NRGBA{0x17, 0x50, 0xeb, 0xff}
	colKeyword = color.NRGBA{0x00, 0x33, 0xb3, 0xff}
	colPreproc = color.NRGBA{0x9e, 0x88, 0x0d, 0xff}
	colIdent   = color.NRGBA{0x00, 0x00, 0x00, 0xff}
	colBg      = color.NRGBA{0xff, 0xff, 0xff, 0xff}
	colGutter  = color.NRGBA{0xf3, 0xf3, 0xf3, 0xff}
	colGutterT = color.NRGBA{0x9a, 0x9a, 0x9a, 0xff}
	colCursor  = color.NRGBA{0x14, 0x14, 0x14, 0xff}
	colCompBg  = color.NRGBA{0xf7, 0xf7, 0xf7, 0xff}
	colCompBd  = color.NRGBA{0xc0, 0xc0, 0xc0, 0xff}
	colCompSel = color.NRGBA{0x33, 0x66, 0xcc, 0xff}
	colCompTxt = color.NRGBA{0x1a, 0x1a, 0x1a, 0xff}
)

func spanColor(k spanKind) color.Color {
	switch k {
	case spComment:
		return colComment
	case spString:
		return colString
	case spChar:
		return colChar
	case spNumber:
		return colNumber
	case spKeyword:
		return colKeyword
	case spPreproc:
		return colPreproc
	case spIdent:
		return colIdent
	default:
		return colPlain
	}
}

func (e *CodeEditor) MinSize() fyne.Size { return fyne.NewSize(640, 360) }

func (e *CodeEditor) CreateRenderer() fyne.WidgetRenderer {
	r := &editorRenderer{e: e}
	r.box = container.NewWithoutLayout()
	r.bg = canvas.NewRectangle(colBg)
	r.gutter = canvas.NewRectangle(colGutter)
	r.box.Add(r.bg)
	r.box.Add(r.gutter)
	return r
}

type editorRenderer struct {
	e      *CodeEditor
	box    *fyne.Container
	bg     *canvas.Rectangle
	gutter *canvas.Rectangle
	dyn    []fyne.CanvasObject
}

func (r *editorRenderer) MinSize() fyne.Size { return r.e.MinSize() }

func (r *editorRenderer) Layout(size fyne.Size) {
	r.box.Move(fyne.NewPos(0, 0))
	r.box.Resize(size)
	r.e.lastSize = size
	r.rebuild(size)
}

func (r *editorRenderer) Refresh()                     { r.rebuild(r.e.lastSize) }
func (r *editorRenderer) Destroy()                     {}
func (r *editorRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.box} }

func (r *editorRenderer) rebuild(size fyne.Size) {
	e := r.e
	if size.Width <= 0 || size.Height <= 0 {
		size = e.MinSize()
	}
	for _, o := range r.dyn {
		r.box.Remove(o)
	}
	r.dyn = r.dyn[:0]

	r.bg.Resize(size)
	r.bg.Move(fyne.NewPos(0, 0))
	gw := e.gutterWidth()
	r.gutter.Resize(fyne.NewSize(gw, size.Height))
	r.gutter.Move(fyne.NewPos(0, 0))

	e.visLines = int(size.Height / e.lineH)
	if e.visLines < 1 {
		e.visLines = 1
	}
	style := fyne.TextStyle{Monospace: true}

	add := func(o fyne.CanvasObject) {
		r.box.Add(o)
		r.dyn = append(r.dyn, o)
	}

	last := e.topLine + e.visLines
	if last > len(e.lines) {
		last = len(e.lines)
	}
	for li := e.topLine; li < last; li++ {
		y := float32(li-e.topLine) * e.lineH
		// line number
		num := canvas.NewText(itoa(li+1), colGutterT)
		num.TextSize = e.textSize
		num.TextStyle = style
		nw := fyne.MeasureText(itoa(li+1), e.textSize, style).Width
		num.Move(fyne.NewPos(gw-6-nw, y))
		add(num)

		// code spans
		x := gw + 4
		sp := e.spans[li]
		runes := []rune(e.lines[li])
		for _, s := range sp {
			if s.start >= len(runes) {
				break
			}
			end := s.end
			if end > len(runes) {
				end = len(runes)
			}
			txt := string(runes[s.start:end])
			t := canvas.NewText(txt, spanColor(s.kind))
			t.TextSize = e.textSize
			t.TextStyle = style
			t.Move(fyne.NewPos(x, y))
			add(t)
			x += float32(end-s.start) * e.charW
		}
	}

	// cursor
	if e.focused && e.cursorOn {
		cur := canvas.NewRectangle(colCursor)
		cx := gw + 4 + float32(e.cursorCol)*e.charW
		cy := float32(e.cursorLn-e.topLine) * e.lineH
		cur.Resize(fyne.NewSize(1.5, e.lineH))
		cur.Move(fyne.NewPos(cx, cy))
		add(cur)
	}

	// completion popup
	if e.compActive && len(e.compItems) > 0 {
		bw := float32(180)
		bh := float32(len(e.compItems))*e.lineH + 6
		px := gw + 4 + e.compX*e.charW
		py := float32(e.cursorLn-e.topLine+1) * e.lineH
		if px+bw > size.Width {
			px = size.Width - bw
		}
		if py+bh > size.Height {
			py = float32(e.cursorLn-e.topLine)*e.lineH - bh
		}
		bd := canvas.NewRectangle(colCompBd)
		bd.Resize(fyne.NewSize(bw, bh))
		bd.Move(fyne.NewPos(px, py))
		add(bd)
		bgp := canvas.NewRectangle(colCompBg)
		bgp.Resize(fyne.NewSize(bw-2, bh-2))
		bgp.Move(fyne.NewPos(px+1, py+1))
		add(bgp)
		for i, it := range e.compItems {
			col := colCompTxt
			if i == e.compSel {
				sel := canvas.NewRectangle(colCompSel)
				sel.Resize(fyne.NewSize(bw-2, e.lineH))
				sel.Move(fyne.NewPos(px+1, py+2+float32(i)*e.lineH))
				add(sel)
				col = color.NRGBA{0xff, 0xff, 0xff, 0xff}
			}
			tt := canvas.NewText(it, col)
			tt.TextSize = e.textSize
			tt.TextStyle = style
			tt.Move(fyne.NewPos(px+6, py+2+float32(i)*e.lineH))
			add(tt)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
