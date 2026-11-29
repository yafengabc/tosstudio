package main

// tosedit — a native C editor for TinyOS user programs, built on modernc.org's
// cgo-free Tk 9.0.  Tk's Text widget already gives selection, undo/redo,
// smooth scrolling and a system-native look, so the editor is a plain Text
// with colour tags instead of a hand-drawn widget.
//
// It edits C files that live on the board's littlefs over the console serial
// line (read with `cat`, written and fetched with `xfer put/get`), highlights
// C, completes words on Ctrl+Space, and drives the on-board RIR toolchain:
//   Compile      csc <src.c> <src.rir>
//   Run          rvm <src.rir>
//   Native+Run   rcc <src.rir> /bin/<name>   then run /bin/<name>

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	. "modernc.org/tk9.0"
	_ "modernc.org/tk9.0/themes/azure"
)

const (
	pathVar  = "toseditPath"
	fontSize = 11
)

var (
	fontFamily = "Consolas"
	// Preferred programmer monospace fonts, best first. Detection picks the
	// first one actually installed; falls back to Courier New.
	monoPreference = []string{
		"Cascadia Mono", "Cascadia Code", "JetBrains Mono", "Fira Code",
		"Source Code Pro", "Consolas", "DejaVu Sans Mono", "Liberation Mono",
		"Menlo", "Courier New",
	}
)

var (
	ed          *TextWidget
	gutter      *TextWidget
	logw        *TextWidget
	portCb      *TComboboxWidget
	pathE       *TEntryWidget
	statusLb    *TLabelWidget
	statusBar   *TFrameWidget
	btnCancel   *TButtonWidget
	cancelShown bool
	fileList    *ListboxWidget
	dirLabel    *TLabelWidget

	ser      *Serial
	portList []string
	curPath  string
	curDir   = "/"
	gutterN  int
	dirty    bool

	findWin  *ToplevelWidget
	findE    *TEntryWidget
	replE    *TEntryWidget
	regexVar *VariableOpt
	goWin    *ToplevelWidget
	goE      *TEntryWidget

	fileWin    *ToplevelWidget
	filePathE  *TEntryWidget
	fileNewE   *TEntryWidget
	fileMsg    *TLabelWidget
	recentWin  *ToplevelWidget
	recentList *ListboxWidget
	setWin     *ToplevelWidget
	setTabE    *TEntryWidget
	setSpaces  *VariableOpt
	setEOL     *TComboboxWidget

	compWin   *ToplevelWidget
	compList  *ListboxWidget
	compLine  int
	compStart int
	compEnd   int

	jobBusy    bool
	jobLabel   string
	jobDetail  string
	jobCancel  chan struct{}
	jobCh      = make(chan jobResult, 1)
	progressCh = make(chan string, 16)
	polling    bool

	errorLines []int
	errorIdx   int

	preferred     settings
	lostPort      string
	autoReconnect bool

	docs      []*document
	activeDoc int
	tabBar    *TFrameWidget
	tabBtns   []*TButtonWidget
)

type document struct {
	path    string
	text    string
	dirty   bool
	errors  []int
	cursor  string
	pending bool
}

var compileLineRe = regexp.MustCompile(`at line ([0-9]+)`)

// A serial transfer can take seconds.  Tk is single-goroutine, so the work
// runs in a goroutine and only the result crosses back through jobCh; the Tk
// thread polls it with TclAfter and applies the UI change there.
type jobResult struct {
	label string
	out   string
	err   error
	apply func(string, error)
}

var (
	allTags = []string{"cmt", "str", "chr", "num", "kw", "pre"}
	tagFor  = map[spanKind]string{
		spComment: "cmt", spString: "str", spChar: "chr",
		spNumber: "num", spKeyword: "kw", spPreproc: "pre",
	}
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-cli" {
		os.Exit(cliMain(os.Args[2:]))
	}
	preferred = loadSettings()
	if preferred.TabWidth < 1 || preferred.TabWidth > 16 {
		preferred.TabWidth = 4
	}
	if preferred.EOL != "crlf" {
		preferred.EOL = "lf"
	}
	_ = ActivateTheme("azure light")
	buildUI()
	TclAfter(2*time.Second, watchPorts)
	App.WmTitle("tosedit — TinyOS C editor")
	App.Configure(Width(1120), Height(780))
	App.Wait()
}

// cliMain exercises the same serial backend without a GUI, for hardware tests:
//
//	tosedit -cli COM4 ls
//	tosedit -cli COM4 cat /etc/rc
//	tosedit -cli COM4 put local.c /local.c
//	tosedit -cli COM4 get /local.c local.c
//	tosedit -cli COM4 run "free"
func cliMain(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tosedit -cli <port> ls|dir [path]|cat <path>|put <local> <remote>|get <remote> <local>|run <cmd...>")
		return 2
	}
	port, cmd, rest := args[0], args[1], args[2:]
	s, err := OpenSerial(port, 115200)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		return 1
	}
	defer s.Close()
	switch cmd {
	case "ls":
		out, err := s.RunCommand("ls", cmdWait)
		fmt.Print(out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
	case "dir":
		p := "/"
		if len(rest) > 0 {
			p = rest[0]
		}
		out, err := s.RunCommand("ls "+p, cmdWait)
		if err != nil && out == "" {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
		for _, e := range parseLS(out) {
			fmt.Println(e)
		}
	case "cat":
		if len(rest) < 1 {
			return 2
		}
		out, err := s.ReadFile(rest[0])
		fmt.Print(out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
	case "put":
		if len(rest) < 2 {
			return 2
		}
		if err := s.SendFile(rest[0], rest[1], func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }); err != nil {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
	case "get":
		if len(rest) < 2 {
			return 2
		}
		if err := s.ReceiveFile(rest[0], rest[1], func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }); err != nil {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
	case "run":
		if len(rest) < 1 {
			return 2
		}
		out, err := s.RunCommand(strings.Join(rest, " "), cmdWait)
		fmt.Print(out)
		if err != nil && out == "" {
			fmt.Fprintln(os.Stderr, "err:", err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", cmd)
		return 2
	}
	return 0
}

func buildUI() {
	docs = nil
	for _, p := range preferred.Tabs {
		if p != "" {
			docs = append(docs, &document{path: p, pending: true, cursor: "1.0"})
		}
	}
	if len(docs) == 0 && preferred.Path != "" {
		docs = []*document{{path: preferred.Path, pending: true, cursor: "1.0"}}
	}
	if len(docs) == 0 {
		docs = []*document{{}}
	}
	activeDoc = preferred.Active
	if activeDoc < 0 || activeDoc >= len(docs) {
		activeDoc = 0
	}
	fontFamily = detectMonoFont()
	fmt.Fprintln(os.Stderr, "tosedit: editor font =", fontFamily)
	var vs, hs *TScrollbarWidget
	gutter = Text(Font(fontFamily, fontSize), Width(5), Wrap("none"),
		State("disabled"), Background("#f3f3f3"), Padx("1m"), Pady("1m"), Borderwidth(0))
	ed = Text(Font(fontFamily, fontSize), Setgrid(true), Wrap("none"),
		Undo(true), Maxundo(-1), Insertwidth(2), Padx("1m"), Pady("1m"),
		Xscrollcommand(func(e *Event) { e.ScrollSet(hs) }),
		Yscrollcommand(func(e *Event) {
			e.ScrollSet(vs)
			syncGutterScroll()
		}))
	installTags(ed)
	vs = TScrollbar(Command(func(e *Event) { e.Yview(ed) }))
	hs = TScrollbar(Orient("horizontal"), Command(func(e *Event) { e.Xview(ed) }))

	logw = Text(Font(fontFamily, fontSize-1), Height(9), Wrap("none"),
		Background("#fbfbfb"), Padx("1m"), Pady("1m"))
	logw.Configure(State("disabled"))

	tb := TFrame()
	row0 := tb.Window.TFrame()
	row1 := tb.Window.TFrame()
	portList = ListPorts()
	portCb = row0.Window.TCombobox(Values(strings.Join(portList, " ")), Width(9))
	selectPort(preferred.Port)
	if portCb.Current(nil) == "" && len(portList) > 0 {
		portCb.Current(0)
	}
	btnPorts := row0.Window.TButton(Txt("↻"), Command(refreshPorts))
	btnConnect := row0.Window.TButton(Txt("Connect"), Command(doConnect))
	lblPath := row0.Window.TLabel(Txt(" Path "))
	pathE = row0.Window.TEntry(Width(30), Textvariable(pathVar))
	if preferred.Path != "" {
		pathE.Configure(Textvariable(preferred.Path))
	}
	btnNew := row0.Window.TButton(Txt("New"), Command(newDoc))
	btnOpen := row0.Window.TButton(Txt("Open"), Command(doOpen))
	btnGet := row0.Window.TButton(Txt("Get"), Command(doGet))
	btnSave := row0.Window.TButton(Txt("Save"), Command(doSave))
	btnClose := row0.Window.TButton(Txt("Close"), Command(closeActiveDoc))
	btnCompile := row1.Window.TButton(Txt("Compile"), Command(doCompile))
	btnRun := row1.Window.TButton(Txt("Run"), Command(doRun))
	btnNative := row1.Window.TButton(Txt("Native+Run"), Command(doNative))
	btnFormat := row1.Window.TButton(Txt("Format"), Command(doFormat))
	btnFind := row1.Window.TButton(Txt("Find"), Command(func() { showFind(false) }))
	btnSettings := row1.Window.TButton(Txt("Settings"), Command(func() { showSettings() }))

	col := 0
	put0 := func(w Widget) {
		Grid(w, In(row0), Row(0), Column(col), Padx("0.35m"), Pady("0.35m"), Sticky("w"))
		col++
	}
	put0(portCb)
	put0(btnPorts)
	put0(btnConnect)
	put0(lblPath)
	put0(pathE)
	put0(btnNew)
	put0(btnOpen)
	put0(btnGet)
	put0(btnSave)
	put0(btnClose)

	col = 0
	put1 := func(w Widget) {
		Grid(w, In(row1), Row(0), Column(col), Padx("0.35m"), Pady("0.35m"), Sticky("w"))
		col++
	}
	put1(btnCompile)
	put1(btnRun)
	put1(btnNative)
	put1(btnFormat)
	put1(btnFind)
	put1(btnSettings)

	/* Fixed-size rows, left aligned: maximising the window must not stretch
	 * the path entry and push the first row's buttons away from the second
	 * row's.  The empty space stays at the right. */
	Grid(row0, In(tb), Row(0), Column(0), Sticky("w"))
	Grid(row1, In(tb), Row(1), Column(0), Sticky("w"))
	GridColumnConfigure(tb.Window, 0, Weight(1))

	tabBar = tb.Window.TFrame()
	Grid(tabBar, In(tb), Row(2), Column(0), Sticky("w"))

	statusBar = TFrame()
	statusLb = statusBar.Window.TLabel(Txt("not connected"))
	btnCancel = statusBar.Window.TButton(Txt("Cancel"), Command(cancelJob))
	Grid(statusLb, In(statusBar), Row(0), Column(0), Sticky("w"))
	GridColumnConfigure(statusBar.Window, 0, Weight(1))

	// Left sidebar: a browser of the board's files (ls of curDir).
	sb := TFrame()
	dirLabel = sb.Window.TLabel(Txt(curDir))
	refreshBtn := sb.Window.TButton(Txt("↻"), Command(func() { refreshDir() }))
	filesBtn := sb.Window.TButton(Txt("Files"), Command(func() { showFiles() }))
	recentBtn := sb.Window.TButton(Txt("Recent"), Command(func() { showRecent() }))
	fileList = sb.Window.Listbox(Width(24), Font(fontFamily, fontSize-1))
	Grid(dirLabel, Row(0), Column(0), Sticky("w"), Padx("0.3m"), Pady("0.2m"))
	Grid(refreshBtn, Row(0), Column(1), Sticky("e"), Pady("0.2m"))
	Grid(filesBtn, Row(0), Column(2), Sticky("e"), Pady("0.2m"))
	Grid(recentBtn, Row(0), Column(3), Sticky("e"), Pady("0.2m"))
	Grid(fileList, Row(1), Column(0), Columnspan(4), Sticky("nsew"))
	GridRowConfigure(sb.Window, 1, Weight(1))
	GridColumnConfigure(sb.Window, 0, Weight(1))

	Grid(tb, Row(0), Column(0), Columnspan(4), Sticky("ew"), Padx("0.4m"))
	Grid(sb, Row(1), Column(0), Rowspan(2), Sticky("nsew"), Padx("0.4m"), Pady("0.2m"))
	Grid(gutter, Row(1), Column(1), Sticky("ns"))
	Grid(ed, Row(1), Column(2), Sticky("news"))
	Grid(vs, Row(1), Column(3), Sticky("ns"))
	Grid(hs, Row(2), Column(2), Sticky("ew"))
	Grid(logw, Row(3), Column(0), Columnspan(4), Sticky("ew"), Padx("0.4m"), Pady("0.2m"))
	Grid(statusBar, Row(4), Column(0), Columnspan(4), Sticky("ew"), Padx("0.5m"), Pady("0.2m"))
	GridRowConfigure(App, 1, Weight(1))
	GridColumnConfigure(App, 2, Weight(1))
	GridColumnConfigure(tb.Window, 0, Weight(1))

	Bind(ed, "<KeyRelease>", Command(func() { onEdit() }))
	Bind(ed, "<ButtonRelease-1>", Command(func() { updateStatus() }))
	Bind(ed, "<Control-space>", Command(func() { complete() }))
	Bind(ed, "<Control-s>", Command(func() { doSave() }))
	Bind(ed, "<Control-o>", Command(func() { doOpen() }))
	Bind(ed, "<Control-f>", Command(func() { showFind(false) }))
	Bind(ed, "<Control-h>", Command(func() { showFind(true) }))
	Bind(ed, "<Control-g>", Command(func() { showGoToLine() }))
	Bind(ed, "<Control-n>", Command(func(e *Event) { newDoc(); e.SetReturnCodeBreak() }))
	Bind(ed, "<Control-w>", Command(func(e *Event) { closeActiveDoc(); e.SetReturnCodeBreak() }))
	Bind(pathE, "<Control-n>", Command(func(e *Event) { newDoc(); e.SetReturnCodeBreak() }))
	Bind(pathE, "<Control-w>", Command(func(e *Event) { closeActiveDoc(); e.SetReturnCodeBreak() }))
	Bind(ed, "<F3>", Command(func() { findNext() }))
	Bind(ed, "<F4>", Command(func() { nextError() }))
	Bind(logw, "<F4>", Command(func() { nextError() }))
	Bind(ed, "<F5>", Command(func() { doCompile() }))
	Bind(ed, "<F6>", Command(func() { doRun() }))
	Bind(ed, "<F7>", Command(func() { doNative() }))
	Bind(ed, "<Escape>", Command(func() { cancelJob() }))
	Bind(logw, "<Button-1>", Command(func(e *Event) { jumpFromLog(e) }))
	Bind(ed, "<Tab>", Command(func(e *Event) { insertTab(e) }))
	Bind(ed, "<Return>", Command(func(e *Event) { autoIndent(e) }))
	Bind(fileList, "<Double-Button-1>", Command(func(e *Event) { listActivate() }))
	Bind(fileList, "<Return>", Command(func(e *Event) { listActivate() }))
	WmProtocol(App, "WM_DELETE_WINDOW", doExit)
	loadDoc(activeDoc)
	Focus(ed)
	updateStatus()
	refreshDir()
}

// detectMonoFont returns the first installed font from monoPreference, so the
// editor uses a real programmer monospace font instead of Tk's Courier default.
func detectMonoFont() string {
	fams := FontFamilies()
	if len(fams) == 0 {
		return "Courier New"
	}
	have := make(map[string]bool, len(fams))
	for _, f := range fams {
		have[strings.ToLower(f)] = true
	}
	for _, want := range monoPreference {
		if have[strings.ToLower(want)] {
			return want
		}
	}
	return "Courier New"
}

func installTags(t *TextWidget) {
	t.TagConfigure("kw", Foreground("#0033b3"), Font(fontFamily, fontSize, "bold"))
	t.TagConfigure("cmt", Foreground("#7c7c7c"), Font(fontFamily, fontSize, "italic"))
	t.TagConfigure("str", Foreground("#067d17"))
	t.TagConfigure("chr", Foreground("#067d17"))
	t.TagConfigure("num", Foreground("#1750eb"))
	t.TagConfigure("pre", Foreground("#9e880d"))
	t.TagConfigure("err", Background("#ffd7d7"), Underline(true))
	t.TagConfigure("cur", Background("#f5f5f5"))
	t.TagConfigure("brace", Background("#cfe8ff"), Font(fontFamily, fontSize, "bold"))
}

func onEdit() {
	// Keystroke path: keep it O(current line) - a full-buffer re-tag on every
	// key made large files feel unresponsive.
	highlightCurrentLine()
	updateCursorDecorations()
	if ed.Modified() {
		setDirty(true)
	} else {
		updateStatus()
	}
	growGutterIfNeeded()
}

func updateCursorDecorations() {
	if ed == nil {
		return
	}
	ed.TagRemove("cur", "1.0", "end")
	ed.TagRemove("brace", "1.0", "end")
	ln, col := parseIdx(ed.Index("insert"))
	ed.TagAdd("cur", fmt.Sprintf("%d.0", ln), fmt.Sprintf("%d.end", ln))
	matchBrackets(ln, col)
}

// matchBrackets highlights the pair around the cursor.  It is a plain
// depth scan over the buffer, not a full C lexer: strings/comments are not
// excluded, which is acceptable for a visual hint.
func matchBrackets(ln, col int) {
	pairs := map[rune]rune{')': '(', ']': '[', '}': '{', '(': ')', '[': ']', '{': '}'}
	line := ed.Get(fmt.Sprintf("%d.0", ln), fmt.Sprintf("%d.end", ln))
	if len(line) == 0 {
		return
	}
	runes := []rune(line[0])
	pick := func(i int) (rune, int) {
		if i >= 0 && i < len(runes) {
			if _, ok := pairs[runes[i]]; ok {
				return runes[i], i
			}
		}
		return 0, -1
	}
	ch, at := pick(col)
	if at < 0 {
		ch, at = pick(col - 1)
	}
	if at < 0 {
		return
	}
	text := []rune(ed.Text())
	off := 0
	lines := strings.Split(string(text), "\n")
	for i := 0; i < ln-1 && i < len(lines); i++ {
		off += len([]rune(lines[i])) + 1
	}
	start := off + at
	open, close := ch, pairs[ch]
	forward := true
	if ch == ')' || ch == ']' || ch == '}' {
		open, close = pairs[ch], ch
		forward = false
	}
	depth := 1
	step := 1
	if !forward {
		step = -1
	}
	for i := start + step; i >= 0 && i < len(text); i += step {
		switch text[i] {
		case open:
			depth++
		case close:
			depth--
		}
		if depth == 0 {
			a, b := offsetLineCol(text, start)
			c, d := offsetLineCol(text, i)
			ed.TagAdd("brace", fmt.Sprintf("%d.%d", a, b),
				fmt.Sprintf("%d.%d", a, b+1))
			ed.TagAdd("brace", fmt.Sprintf("%d.%d", c, d),
				fmt.Sprintf("%d.%d", c, d+1))
			return
		}
	}
}

func offsetLineCol(text []rune, off int) (int, int) {
	ln, col := 1, 0
	if off > len(text) {
		off = len(text)
	}
	for i := 0; i < off; i++ {
		if text[i] == '\n' {
			ln++
			col = 0
		} else {
			col++
		}
	}
	return ln, col
}

func highlightCurrentLine() {
	if ed == nil {
		return
	}
	ln, _ := parseIdx(ed.Index("insert"))
	if ln < 1 {
		return
	}
	got := ed.Get(fmt.Sprintf("%d.0", ln), fmt.Sprintf("%d.end", ln))
	line := ""
	if len(got) > 0 {
		line = got[0]
	}
	spans := highlightLines([]string{line})
	if len(spans) == 0 {
		return
	}
	start := fmt.Sprintf("%d.0", ln)
	end := fmt.Sprintf("%d.end", ln)
	for _, name := range allTags {
		ed.TagRemove(name, start, end)
	}
	for _, s := range spans[0] {
		name, ok := tagFor[s.kind]
		if !ok {
			continue
		}
		ed.TagAdd(name, fmt.Sprintf("%d.%d", ln, s.start), fmt.Sprintf("%d.%d", ln, s.end))
	}
}

func growGutterIfNeeded() {
	if ed == nil {
		return
	}
	n, _ := parseIdx(ed.Index("end-1c"))
	if n < 1 {
		n = 1
	}
	if n != gutterN {
		refreshGutter()
	}
}

func rehighlight() {
	if ed == nil {
		return
	}
	txt := ed.Text()
	lines := strings.Split(txt, "\n")
	spans := highlightLines(lines)
	for _, name := range allTags {
		ed.TagRemove(name, "1.0", "end")
	}
	for li, sp := range spans {
		for _, s := range sp {
			name, ok := tagFor[s.kind]
			if !ok {
				continue
			}
			start := fmt.Sprintf("%d.%d", li+1, s.start)
			end := fmt.Sprintf("%d.%d", li+1, s.end)
			ed.TagAdd(name, start, end)
		}
	}
	refreshGutter()
}

// ---- status / log ---------------------------------------------------------

// ---- documents / tabs -----------------------------------------------------

func saveActiveDoc() {
	if activeDoc < 0 || activeDoc >= len(docs) || ed == nil {
		return
	}
	d := docs[activeDoc]
	d.text = ed.Text()
	d.path = curPath
	d.dirty = dirty
	d.errors = append([]int{}, errorLines...)
	d.cursor = ed.Index("insert")
}

func loadDoc(i int) {
	if i < 0 || i >= len(docs) {
		return
	}
	activeDoc = i
	d := docs[i]
	ed.Delete("1.0", "end")
	ed.Insert("1.0", d.text)
	curPath = d.path
	dirty = d.dirty
	errorLines = append([]int{}, d.errors...)
	errorIdx = 0
	pathE.Configure(Textvariable(d.path))
	ed.SetModified(false)
	paintErrorLines(errorLines)
	if d.cursor == "" {
		d.cursor = "1.0"
	}
	ed.MarkSet("insert", d.cursor)
	ed.See(d.cursor)
	rehighlight()
	setDirty(d.dirty)
	refreshTabs()
}

func switchDoc(i int) {
	if i == activeDoc || i < 0 || i >= len(docs) {
		return
	}
	saveActiveDoc()
	loadDoc(i)
	persist()
}

func findDoc(path string) int {
	for i, d := range docs {
		if d.path == path {
			return i
		}
	}
	return -1
}

func persist() {
	preferred.Tabs = preferred.Tabs[:0]
	for _, d := range docs {
		if d.path != "" {
			preferred.Tabs = append(preferred.Tabs, d.path)
		}
	}
	preferred.Active = activeDoc
	if curPath != "" {
		preferred.Path = curPath
	}
	saveSettings(preferred)
}

func addRecent(p string) {
	if p == "" {
		return
	}
	out := []string{p}
	for _, old := range preferred.Recent {
		if old != p && len(out) < 10 {
			out = append(out, old)
		}
	}
	preferred.Recent = out
}

func tabLabel(d *document) string {
	name := baseName(d.path)
	if name == "" {
		name = "untitled"
	}
	if d.dirty {
		name = "*" + name
	}
	if d.pending {
		name = "… " + name
	}
	return name
}

func refreshTabs() {
	if tabBar == nil {
		return
	}
	for len(tabBtns) < len(docs) && len(tabBtns) < 8 {
		idx := len(tabBtns)
		b := tabBar.Window.TButton(Width(14), Command(func() { switchDoc(idx) }))
		tabBtns = append(tabBtns, b)
	}
	for i, b := range tabBtns {
		if i >= len(docs) {
			GridRemove(b.Window)
			continue
		}
		txt := tabLabel(docs[i])
		if i == activeDoc {
			txt = "» " + txt
		}
		b.Configure(Txt(txt))
		Grid(b, In(tabBar), Row(0), Column(i), Padx("0.1m"), Pady("0.1m"), Sticky("w"))
	}
}

func newDoc() {
	saveActiveDoc()
	docs = append(docs, &document{})
	loadDoc(len(docs) - 1)
	persist()
	Focus(ed)
}

func closeActiveDoc() {
	if activeDoc < 0 || activeDoc >= len(docs) {
		return
	}
	saveActiveDoc()
	if docs[activeDoc].dirty {
		r := MessageBox(Icon("warning"), Type("okcancel"),
			Title("Unsaved changes"),
			Msg("Discard the changes in "+tabLabel(docs[activeDoc])+"?"))
		if r != "ok" {
			return
		}
	}
	docs = append(docs[:activeDoc], docs[activeDoc+1:]...)
	if len(docs) == 0 {
		docs = []*document{{}}
	}
	if activeDoc >= len(docs) {
		activeDoc = len(docs) - 1
	}
	loadDoc(activeDoc)
	persist()
}

func confirmAllDiscard() bool {
	saveActiveDoc()
	for _, d := range docs {
		if !d.dirty {
			continue
		}
		r := MessageBox(Icon("warning"), Type("okcancel"),
			Title("Unsaved changes"),
			Msg("Discard the changes in "+tabLabel(d)+"?"))
		if r != "ok" {
			return false
		}
	}
	return true
}

func updateStatus() {
	conn := "not connected"
	if ser != nil {
		conn = "connected " + ser.name
	}
	ln, col := parseIdx(ed.Index("insert"))
	p := curPath
	if p == "" {
		p = "(no file)"
	}
	mark := ""
	if dirty {
		mark = " *"
	}
	busy := ""
	if jobBusy {
		busy = "   |   busy: " + jobLabel
		if jobDetail != "" {
			busy += " " + jobDetail
		}
	}
	statusLb.Configure(Txt(fmt.Sprintf("%s   |   %s%s   |   Ln %d, Col %d%s", conn, p, mark, ln, col, busy)))

	/* Cancel only exists while it can do something: Save/Get install a
	 * channel, compile/run and the file commands do not. */
	show := jobBusy && jobCancel != nil
	if show != cancelShown && btnCancel != nil {
		cancelShown = show
		if show {
			Grid(btnCancel, In(statusBar), Row(0), Column(1), Sticky("e"), Padx("0.3m"))
		} else {
			GridRemove(btnCancel.Window)
		}
	}
}

// setDirty updates the title bar and status line.  It is deliberately kept
// separate from onEdit(): open/save/format also change content without a key.
func setDirty(v bool) {
	dirty = v
	if activeDoc >= 0 && activeDoc < len(docs) {
		docs[activeDoc].dirty = v
		docs[activeDoc].path = curPath
	}
	title := "tosedit — TinyOS C editor"
	if curPath != "" {
		title = curPath + " — " + title
	}
	if v {
		title = "* " + title
	}
	App.WmTitle(title)
	if ed != nil && !v {
		ed.SetModified(false)
	}
	updateStatus()
	refreshTabs()
}

// confirmDiscard asks before replacing a modified buffer.  There is no
// autosave: the board's littlefs is the only copy, so a stray Open/Exit must
// not silently throw the current text away.
func confirmDiscard() bool {
	if !dirty {
		return true
	}
	r := MessageBox(Icon("warning"), Type("okcancel"),
		Title("Unsaved changes"),
		Msg("Discard the changes in the editor?"))
	return r == "ok"
}

func doExit() {
	if jobBusy {
		logf("busy: %s (wait for it to finish)", jobLabel)
		return
	}
	if !confirmAllDiscard() {
		return
	}
	persist()
	Destroy(App)
}

func logf(format string, a ...any) {
	logw.Configure(State("normal"))
	logw.Insert("end", fmt.Sprintf(format, a...)+"\n")
	logw.See("end")
	logw.Configure(State("disabled"))
}

// ---- compile diagnostics -------------------------------------------------

func paintErrorLines(lines []int) {
	if ed == nil {
		return
	}
	ed.TagRemove("err", "1.0", "end")
	for _, n := range lines {
		ed.TagAdd("err", fmt.Sprintf("%d.0", n), fmt.Sprintf("%d.end", n))
	}
}

func clearCompileErrors() {
	errorLines = nil
	errorIdx = 0
	paintErrorLines(nil)
}

// applyCompileErrors finds `csc: ... at line N` lines, marks those lines and
// leaves the first one selected.  The log click handler uses the same regexp.
func applyCompileErrors(out string) {
	clearCompileErrors()
	seen := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		m := compileLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 || seen[n] {
			continue
		}
		seen[n] = true
		errorLines = append(errorLines, n)
		ed.TagAdd("err", fmt.Sprintf("%d.0", n), fmt.Sprintf("%d.end", n))
	}
	if activeDoc >= 0 && activeDoc < len(docs) {
		docs[activeDoc].errors = append([]int{}, errorLines...)
	}
	if len(errorLines) == 0 {
		return
	}
	logf("csc: %d error line(s); F4 jumps to the next", len(errorLines))
	gotoError(0)
}

func gotoError(i int) {
	if len(errorLines) == 0 {
		return
	}
	if i < 0 || i >= len(errorLines) {
		i = 0
	}
	errorIdx = i
	ln := errorLines[i]
	idx := fmt.Sprintf("%d.0", ln)
	ed.MarkSet("insert", idx)
	ed.See(idx)
	ed.TagRemove("sel", "1.0", "end")
	ed.TagAdd("sel", idx, fmt.Sprintf("%d.end", ln))
	Focus(ed)
	updateStatus()
}

func nextError() {
	if len(errorLines) == 0 {
		logf("no compile errors")
		return
	}
	gotoError((errorIdx + 1) % len(errorLines))
}

// jumpFromLog maps a click in the log to the first `at line N` on that line.
func jumpFromLog(e *Event) {
	idx := logw.Index(fmt.Sprintf("@%d,%d", e.X, e.Y))
	if idx == "" {
		return
	}
	text := logw.Get(fmt.Sprintf("%s linestart", idx),
		fmt.Sprintf("%s lineend", idx))
	if len(text) == 0 || text[0] == "" {
		return
	}
	m := compileLineRe.FindStringSubmatch(text[0])
	if m == nil {
		return
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return
	}
	for i, ln := range errorLines {
		if ln == n {
			gotoError(i)
			return
		}
	}
	gotoError(0)
}

// ---- background jobs ------------------------------------------------------

// startJob runs a serial operation without freezing Tk.  The worker touches
// only Serial and its own locals; apply() is called on the Tk thread when the
// result is polled.
func startJob(label string, work func() (string, error), apply func(string, error)) bool {
	return startJobCancel(label, work, apply, nil)
}

func startJobCancel(label string, work func() (string, error), apply func(string, error), cancel chan struct{}) bool {
	if jobBusy {
		logf("busy: %s", jobLabel)
		return false
	}
	jobBusy = true
	jobLabel = label
	jobDetail = ""
	jobCancel = cancel
	updateStatus()
	go func() {
		out, err := work()
		jobCh <- jobResult{label: label, out: out, err: err, apply: apply}
	}()
	if !polling {
		polling = true
		TclAfter(40*time.Millisecond, pollJobs)
	}
	return true
}

func pollJobs() {
	for {
		select {
		case d := <-progressCh:
			jobDetail = d
			updateStatus()
			continue
		default:
		}
		break
	}
	select {
	case r := <-jobCh:
		jobBusy = false
		jobLabel = ""
		jobDetail = ""
		jobCancel = nil
		if r.apply != nil {
			r.apply(r.out, r.err)
		}
		updateStatus()
	default:
	}
	if jobBusy {
		TclAfter(40*time.Millisecond, pollJobs)
	} else {
		polling = false
	}
}

// cancelJob cancels a running transfer (currently Save) at the next chunk.
func cancelJob() {
	if !jobBusy {
		return
	}
	if jobCancel == nil {
		logf("busy: %s cannot be cancelled", jobLabel)
		return
	}
	close(jobCancel)
	jobCancel = nil
	logf("cancelling %s ...", jobLabel)
}

// ---- find / replace -------------------------------------------------------

const (
	findVar = "toseditFind"
	replVar = "toseditReplace"
)

func showFind(withReplace bool) {
	if findWin == nil {
		findWin = Toplevel()
		findWin.WmTitle("Find / replace")
		findE = findWin.Window.TEntry(Textvariable(findVar), Width(30))
		replE = findWin.Window.TEntry(Textvariable(replVar), Width(30))
		regexVar = Variable("")
		regexCb := findWin.Window.TCheckbutton(Txt("Regex"), regexVar)
		findLabel := findWin.Window.TLabel(Txt("Find:"))
		replLabel := findWin.Window.TLabel(Txt("Replace:"))
		nextBtn := findWin.Window.TButton(Txt("Find next"),
			Command(func() { findNext() }))
		oneBtn := findWin.Window.TButton(Txt("Replace"),
			Command(func() { replaceOne() }))
		allBtn := findWin.Window.TButton(Txt("Replace all"),
			Command(func() { replaceAll() }))
		closeBtn := findWin.Window.TButton(Txt("Close"),
			Command(func() { WmWithdraw(findWin.Window) }))

		Grid(findLabel, In(findWin), Row(0), Column(0), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(findE, In(findWin), Row(0), Column(1), Columnspan(3), Sticky("ew"), Padx("0.2m"), Pady("0.2m"))
		Grid(replLabel, In(findWin), Row(1), Column(0), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(replE, In(findWin), Row(1), Column(1), Columnspan(3), Sticky("ew"), Padx("0.2m"), Pady("0.2m"))
		Grid(regexCb, In(findWin), Row(2), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(nextBtn, In(findWin), Row(3), Column(0), Sticky("w"), Padx("0.4m"), Pady("0.2m"))
		Grid(oneBtn, In(findWin), Row(3), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(allBtn, In(findWin), Row(3), Column(2), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(closeBtn, In(findWin), Row(3), Column(3), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		GridColumnConfigure(findWin.Window, 1, Weight(1))

		Bind(findE, "<Return>", Command(func() { findNext() }))
		Bind(replE, "<Return>", Command(func() { replaceOne() }))
		Bind(findWin, "<Escape>", Command(func() { WmWithdraw(findWin.Window) }))
		WmProtocol(findWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(findWin.Window) })
	}
	WmDeiconify(findWin.Window)
	if withReplace {
		Focus(replE)
	} else {
		Focus(findE)
	}
}

func showGoToLine() {
	if goWin == nil {
		goWin = Toplevel()
		goWin.WmTitle("Go to line")
		goE = goWin.Window.TEntry(Textvariable("toseditGoLine"), Width(12))
		ok := goWin.Window.TButton(Txt("Go"), Command(func() { acceptGoToLine() }))
		Grid(goE, In(goWin), Row(0), Column(0), Sticky("ew"), Padx("0.4m"), Pady("0.3m"))
		Grid(ok, In(goWin), Row(0), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.3m"))
		Bind(goE, "<Return>", Command(func() { acceptGoToLine() }))
		Bind(goWin, "<Escape>", Command(func() { WmWithdraw(goWin.Window); Focus(ed) }))
		WmProtocol(goWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(goWin.Window); Focus(ed) })
	}
	WmDeiconify(goWin.Window)
	Focus(goE)
}

func acceptGoToLine() {
	n, err := strconv.Atoi(strings.TrimSpace(goE.Textvariable()))
	if err != nil || n < 1 {
		return
	}
	last, _ := parseIdx(ed.Index("end-1c"))
	if n > last {
		n = last
	}
	idx := fmt.Sprintf("%d.0", n)
	ed.MarkSet("insert", idx)
	ed.See(idx)
	ed.TagRemove("sel", "1.0", "end")
	ed.TagAdd("sel", idx, fmt.Sprintf("%d.end", n))
	WmWithdraw(goWin.Window)
	Focus(ed)
	updateStatus()
}

func findPattern() string {
	if findE == nil {
		return ""
	}
	return findE.Textvariable()
}

func regexMode() bool {
	return regexVar != nil && regexVar.Get() == "1"
}

func searchForward(pat, from string) string {
	args := []any{Forward()}
	if regexMode() {
		args = append(args, Regexp())
	}
	args = append(args, pat, from, "end")
	return ed.Search(args...)
}

func matchEnd(start, pat string) string {
	if regexMode() {
		text := ed.Get(start, "end")
		if len(text) > 0 {
			if re, err := regexp.Compile(pat); err == nil {
				if loc := re.FindStringIndex(text[0]); loc != nil && loc[0] == 0 {
					return ed.Index(fmt.Sprintf("%s + %d chars", start, loc[1]))
				}
			}
		}
	}
	return ed.Index(fmt.Sprintf("%s + %d chars", start, len([]rune(pat))))
}

func findNext() {
	pat := findPattern()
	if pat == "" {
		return
	}
	from := ed.Index("insert")
	if ranges := ed.TagRanges("sel"); len(ranges) >= 2 {
		from = ranges[1]
	}
	start := searchForward(pat, from)
	if start == "" {
		// Wrap once; keep the current selection if the file has no match.
		start = searchForward(pat, "1.0")
	}
	if start == "" {
		logf("find: %q not found", pat)
		return
	}
	selectMatch(start, pat)
}

func selectMatch(start, pat string) {
	end := matchEnd(start, pat)
	ed.TagRemove("sel", "1.0", "end")
	ed.TagAdd("sel", start, end)
	ed.MarkSet("insert", start)
	ed.See(start)
}

func replaceOne() {
	pat := findPattern()
	if pat == "" {
		return
	}
	ranges := ed.TagRanges("sel")
	if len(ranges) >= 2 {
		ed.Delete(ranges[0], ranges[1])
		ed.Insert(ranges[0], replE.Textvariable())
		ed.MarkSet("insert", ranges[0])
		setDirty(true)
	}
	findNext()
}

func replaceAll() {
	pat := findPattern()
	if pat == "" {
		return
	}
	repl := replE.Textvariable()
	pos := "1.0"
	n := 0
	for {
		start := searchForward(pat, pos)
		if start == "" {
			break
		}
		end := matchEnd(start, pat)
		ed.Delete(start, end)
		ed.Insert(start, repl)
		n++
		pos = ed.Index(fmt.Sprintf("%s + %d chars", start, len([]rune(repl))))
		if pos == "" {
			break
		}
	}
	if n > 0 {
		setDirty(true)
		logf("replaced %d occurrence(s)", n)
	} else {
		logf("find: %q not found", pat)
	}
}

// ---- serial actions -------------------------------------------------------

func doConnect() {
	if jobBusy {
		logf("busy: %s", jobLabel)
		return
	}
	if ser != nil {
		autoReconnect = false
		lostPort = ""
		ser.Close()
		ser = nil
		logf("disconnected")
		refreshDir()
		updateStatus()
		return
	}
	name := selectedPort()
	if name == "" {
		logf("pick a COM port first")
		return
	}
	connectTo(name)
}

func connectTo(name string) {
	logf("opening %s ...", name)
	var opened *Serial
	startJob("connect "+name,
		func() (string, error) {
			s, err := OpenSerial(name, 115200)
			opened = s
			return "", err
		},
		func(_ string, err error) {
			if err != nil {
				logf("connect failed: %v", err)
				lostPort = ""
				return
			}
			ser = opened
			autoReconnect = true
			lostPort = ""
			preferred.Port = name
			persist()
			logf("connected to %s", name)
			restoreNext()
		})
}

// watchPorts notices an unplugged console and reopens the same port when it
// comes back.  It runs on the Tk thread (TclAfter) and only starts a
// background job; no serial call is made here.
func watchPorts() {
	ports := ListPorts()
	if len(ports) > 0 {
		if ser != nil && !containsPort(ports, ser.name) {
			logf("serial port %s disappeared", ser.name)
			lostPort = ser.name
			ser.Close()
			ser = nil
			updateStatus()
		} else if ser == nil && autoReconnect && lostPort != "" &&
			!jobBusy && containsPort(ports, lostPort) {
			connectTo(lostPort)
		}
	}
	TclAfter(2*time.Second, watchPorts)
}

func containsPort(ports []string, name string) bool {
	for _, p := range ports {
		if p == name {
			return true
		}
	}
	return false
}

func selectPort(name string) {
	if portCb == nil || name == "" {
		return
	}
	for i, p := range portList {
		if p == name {
			portCb.Current(i)
			return
		}
	}
}

// refreshPorts re-enumerates COM ports without closing an active connection.
func refreshPorts() {
	old := selectedPort()
	portList = ListPorts()
	portCb.Configure(Values(strings.Join(portList, " ")))
	for i, p := range portList {
		if p == old {
			portCb.Current(i)
			return
		}
	}
	if len(portList) > 0 {
		portCb.Current(0)
	}
}

func selectedPort() string {
	if len(portList) == 0 {
		return ""
	}
	cur := portCb.Current(nil)
	if i, err := strconv.Atoi(cur); err == nil && i >= 0 && i < len(portList) {
		return portList[i]
	}
	return portList[0]
}

func requireSerial() bool {
	if ser == nil {
		logf("not connected — press Connect")
		return false
	}
	return true
}

func remotePath() string {
	return strings.TrimSpace(pathE.Textvariable())
}

func doOpen() {
	p := remotePath()
	if p == "" {
		logf("pick a file in the sidebar, or type a path and press Open")
		return
	}
	openPath(p)
}

// openPath loads a file from the board into the editor.
func openPath(p string) {
	if !requireSerial() {
		return
	}
	if i := findDoc(p); i >= 0 {
		switchDoc(i)
		if docs[i].pending {
			loadPending(i)
		}
		return
	}
	s := ser
	startJob("open "+p, func() (string, error) {
		return s.ReadFile(p)
	}, func(txt string, err error) {
		if err != nil {
			logf("open %s failed: %v", p, err)
			return
		}
		saveActiveDoc()
		// Reuse the initial empty document rather than keeping an "untitled"
		// tab around forever.
		if len(docs) == 1 && docs[0].path == "" && !docs[0].dirty {
			docs[0] = &document{path: p, text: txt, cursor: "1.0"}
			activeDoc = 0
		} else {
			docs = append(docs, &document{path: p, text: txt, cursor: "1.0"})
			activeDoc = len(docs) - 1
		}
		loadDoc(activeDoc)
		preferred.Path = p
		addRecent(p)
		persist()
		logf("opened %s (%d chars)", p, len(txt))
	})
}

func loadPending(i int) {
	if i < 0 || i >= len(docs) || !docs[i].pending || ser == nil {
		return
	}
	d := docs[i]
	s, path := ser, d.path
	startJob("restore "+path, func() (string, error) {
		return s.ReadFile(path)
	}, func(txt string, err error) {
		d.pending = false
		if err != nil {
			logf("restore %s failed: %v", path, err)
			restoreNext()
			return
		}
		d.text = txt
		addRecent(path)
		if i == activeDoc {
			loadDoc(i)
		}
		persist()
		restoreNext()
	})
}

// restoreNext loads saved tabs one at a time after a connection; a serial
// backend has only one operation in flight.
func restoreNext() {
	if ser == nil {
		refreshDir()
		return
	}
	for i, d := range docs {
		if !d.pending {
			continue
		}
		loadPending(i)
		return
	}
	refreshDir()
}

// ---- sidebar file browser -------------------------------------------------

func refreshDir() {
	dirLabel.Configure(Txt(curDir))
	if ser == nil {
		setList(nil)
		return
	}
	if jobBusy {
		/* A connect/open/save is already using the port; its apply will
		 * refresh the sidebar when it finishes. */
		return
	}
	s, dir := ser, curDir
	startJob("ls "+dir, func() (string, error) {
		return s.RunCommand("ls "+dir, cmdWait)
	}, func(out string, err error) {
		if err != nil && out == "" {
			logf("ls %s: %v", dir, err)
			setList(nil)
			return
		}
		setList(parseLS(out))
	})
}

// selectedRemote returns the sidebar's current entry as a remote path.
func selectedRemote() string {
	sel := fileList.Curselection()
	if len(sel) == 0 {
		return ""
	}
	got := fileList.Get(sel[0])
	if len(got) == 0 || got[0] == ".." {
		return ""
	}
	if strings.HasSuffix(got[0], "/") {
		return joinDir(curDir, strings.TrimSuffix(got[0], "/")) + "/"
	}
	return joinDir(curDir, got[0])
}

// showFiles opens the small board-side file manager.  The board has no `mv`,
// so rename is copy + remove; that is why the operation is not called atomic.
func showFiles() {
	if fileWin == nil {
		fileWin = Toplevel()
		fileWin.WmTitle("Board files")
		filePathE = fileWin.Window.TEntry(Textvariable("toseditFilePath"), Width(34))
		fileNewE = fileWin.Window.TEntry(Textvariable("toseditFileNew"), Width(34))
		pathLabel := fileWin.Window.TLabel(Txt("Path:"))
		newLabel := fileWin.Window.TLabel(Txt("New name:"))
		fileMsg = fileWin.Window.TLabel(Txt(""))
		mkFile := fileWin.Window.TButton(Txt("New file"),
			Command(func() { fileNewFile() }))
		mkDir := fileWin.Window.TButton(Txt("New folder"),
			Command(func() { fileNewDir() }))
		del := fileWin.Window.TButton(Txt("Delete"),
			Command(func() { fileDelete() }))
		ren := fileWin.Window.TButton(Txt("Rename"),
			Command(func() { fileRename() }))
		close := fileWin.Window.TButton(Txt("Close"),
			Command(func() { WmWithdraw(fileWin.Window) }))

		Grid(pathLabel, In(fileWin), Row(0), Column(0), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(filePathE, In(fileWin), Row(0), Column(1), Columnspan(4), Sticky("ew"), Padx("0.2m"), Pady("0.2m"))
		Grid(newLabel, In(fileWin), Row(1), Column(0), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(fileNewE, In(fileWin), Row(1), Column(1), Columnspan(4), Sticky("ew"), Padx("0.2m"), Pady("0.2m"))
		Grid(mkFile, In(fileWin), Row(2), Column(0), Sticky("w"), Padx("0.4m"), Pady("0.2m"))
		Grid(mkDir, In(fileWin), Row(2), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(ren, In(fileWin), Row(2), Column(2), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(del, In(fileWin), Row(2), Column(3), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(close, In(fileWin), Row(2), Column(4), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(fileMsg, In(fileWin), Row(3), Column(0), Columnspan(5), Sticky("w"), Padx("0.4m"), Pady("0.2m"))
		GridColumnConfigure(fileWin.Window, 1, Weight(1))
		Bind(fileWin, "<Escape>", Command(func() { WmWithdraw(fileWin.Window) }))
		WmProtocol(fileWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(fileWin.Window) })
	}
	p := selectedRemote()
	if p == "" {
		p = curPath
	}
	if p == "" {
		p = curDir
		if p != "/" {
			p += "/"
		}
	}
	filePathE.Configure(Textvariable(p))
	fileNewE.Configure(Textvariable(""))
	fileMsg.Configure(Txt(""))
	WmDeiconify(fileWin.Window)
	Focus(filePathE)
}

func fileField(e *TEntryWidget) string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Textvariable())
}

func filePath() string { return fileField(filePathE) }

func editablePath(p string) bool {
	if p == "" || p == "/" {
		logf("file: give a path")
		return false
	}
	if strings.ContainsAny(p, " \t\r\n") {
		logf("file: spaces are not supported in board paths")
		return false
	}
	if p == "/bin" || strings.HasPrefix(p, "/bin/") {
		logf("file: refusing to modify %s (programs live under /bin)", p)
		return false
	}
	return true
}

func fileNewFile() {
	p := filePath()
	if !editablePath(p) || strings.HasSuffix(p, "/") {
		logf("file: New file needs a file path")
		return
	}
	if !requireSerial() {
		return
	}
	tmp, err := os.CreateTemp("", "tosedit-new-*")
	if err != nil {
		logf("file: temp: %v", err)
		return
	}
	tmp.Close()
	s := ser
	ok := startJob("new "+p, func() (string, error) {
		return "", s.SendFile(tmp.Name(), p, func(string, ...any) {})
	}, func(_ string, err error) {
		os.Remove(tmp.Name())
		if err != nil {
			logf("file: create %s: %v", p, err)
			return
		}
		logf("file: created %s", p)
		refreshDir()
	})
	if !ok {
		os.Remove(tmp.Name())
	}
}

func fileNewDir() {
	p := strings.TrimSuffix(filePath(), "/")
	if !editablePath(p) || p == "" {
		return
	}
	if !requireSerial() {
		return
	}
	s := ser
	startJob("mkdir "+p, func() (string, error) {
		return s.RunCommand("mkdir "+p, cmdWait)
	}, func(out string, err error) {
		if strings.Contains(out, "mkdir:") || (err != nil && out == "") {
			logf("file: mkdir %s failed: %v %s", p, err, strings.TrimSpace(out))
			return
		}
		logf("file: created folder %s", p)
		refreshDir()
	})
}

func fileDelete() {
	p := strings.TrimSuffix(filePath(), "/")
	if !editablePath(p) || p == "" {
		return
	}
	if !requireSerial() {
		return
	}
	r := MessageBox(Icon("warning"), Type("yesno"), Title("Delete"),
		Msg("Delete "+p+" from the board?"))
	if r != "yes" {
		return
	}
	s := ser
	startJob("rm "+p, func() (string, error) {
		return s.RunCommand("rm "+p, cmdWait)
	}, func(out string, err error) {
		if strings.Contains(out, "rm:") || (err != nil && out == "") {
			logf("file: delete %s failed: %v %s", p, err, strings.TrimSpace(out))
			return
		}
		if curPath == p {
			curPath = ""
		}
		logf("file: deleted %s", p)
		refreshDir()
	})
}

func fileRename() {
	old := strings.TrimSuffix(filePath(), "/")
	newp := strings.TrimSuffix(fileField(fileNewE), "/")
	if !editablePath(old) || !editablePath(newp) || old == newp {
		if old == newp && old != "" {
			logf("file: old and new name are the same")
		}
		return
	}
	if !requireSerial() {
		return
	}
	s := ser
	startJob("rename "+old, func() (string, error) {
		out, err := s.RunCommand("cp "+old+" "+newp, cmdWait)
		if err != nil && out == "" {
			return out, err
		}
		if strings.Contains(out, "cp:") {
			return out, fmt.Errorf("cp failed")
		}
		out2, err2 := s.RunCommand("rm "+old, cmdWait)
		return out + out2, err2
	}, func(out string, err error) {
		if err != nil || strings.Contains(out, "rm:") {
			logf("file: rename %s -> %s failed: %v %s", old, newp, err, strings.TrimSpace(out))
			return
		}
		if curPath == old {
			curPath = newp
			pathE.Configure(Textvariable(newp))
		}
		logf("file: renamed %s -> %s", old, newp)
		refreshDir()
	})
}

func showRecent() {
	if recentWin == nil {
		recentWin = Toplevel()
		recentWin.WmTitle("Recent files")
		recentList = recentWin.Window.Listbox(Height(10), Width(44), Font(fontFamily, fontSize))
		open := recentWin.Window.TButton(Txt("Open"), Command(func() { openRecent() }))
		close := recentWin.Window.TButton(Txt("Close"),
			Command(func() { WmWithdraw(recentWin.Window) }))
		Grid(recentList, In(recentWin), Row(0), Column(0), Columnspan(2), Sticky("nsew"))
		Grid(open, In(recentWin), Row(1), Column(0), Sticky("w"), Padx("0.4m"), Pady("0.2m"))
		Grid(close, In(recentWin), Row(1), Column(1), Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		GridRowConfigure(recentWin.Window, 0, Weight(1))
		GridColumnConfigure(recentWin.Window, 0, Weight(1))
		Bind(recentList, "<Double-Button-1>", Command(func() { openRecent() }))
		Bind(recentList, "<Return>", Command(func() { openRecent() }))
		Bind(recentWin, "<Escape>", Command(func() { WmWithdraw(recentWin.Window) }))
		WmProtocol(recentWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(recentWin.Window) })
	}
	recentList.Delete(0, "end")
	if len(preferred.Recent) > 0 {
		items := make([]any, len(preferred.Recent))
		for i, p := range preferred.Recent {
			items[i] = p
		}
		recentList.Insert("end", items...)
		recentList.SelectionSet(0)
	}
	WmDeiconify(recentWin.Window)
	Focus(recentList)
}

func openRecent() {
	sel := recentList.Curselection()
	if len(sel) == 0 {
		return
	}
	got := recentList.Get(sel[0])
	if len(got) == 0 {
		return
	}
	WmWithdraw(recentWin.Window)
	pathE.Configure(Textvariable(got[0]))
	openPath(got[0])
}

func tabWidth() int {
	if preferred.TabWidth < 1 || preferred.TabWidth > 16 {
		return 4
	}
	return preferred.TabWidth
}

func editorEOL() string {
	if preferred.EOL == "crlf" {
		return "crlf"
	}
	return "lf"
}

func showSettings() {
	if setWin == nil {
		setWin = Toplevel()
		setWin.WmTitle("Editor settings")
		setTabE = setWin.Window.TEntry(Textvariable("toseditTabWidth"), Width(6))
		setSpaces = Variable("")
		/* Pass the handle itself.  The widget links this object to a Tcl
		 * variable; wrapping it in Variable(setSpaces) would link a copy,
		 * and Set/Get on the original then panic "not linked". */
		spacesCb := setWin.Window.TCheckbutton(Txt("Insert spaces instead of tabs"),
			setSpaces)
		setEOL = setWin.Window.TCombobox(Values("LF CRLF"), Width(6))
		apply := setWin.Window.TButton(Txt("Apply"), Command(func() { applySettings() }))
		close := setWin.Window.TButton(Txt("Close"),
			Command(func() { WmWithdraw(setWin.Window) }))
		Grid(setWin.Window.TLabel(Txt("Tab width:")), In(setWin), Row(0), Column(0),
			Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(setTabE, In(setWin), Row(0), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(spacesCb, In(setWin), Row(1), Column(0), Columnspan(2), Sticky("w"),
			Padx("0.4m"), Pady("0.2m"))
		Grid(setWin.Window.TLabel(Txt("Line endings:")), In(setWin), Row(2), Column(0),
			Sticky("e"), Padx("0.4m"), Pady("0.2m"))
		Grid(setEOL, In(setWin), Row(2), Column(1), Sticky("w"), Padx("0.2m"), Pady("0.2m"))
		Grid(apply, In(setWin), Row(3), Column(0), Sticky("w"), Padx("0.4m"), Pady("0.3m"))
		Grid(close, In(setWin), Row(3), Column(1), Sticky("e"), Padx("0.4m"), Pady("0.3m"))
		Bind(setWin, "<Escape>", Command(func() { WmWithdraw(setWin.Window) }))
		WmProtocol(setWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(setWin.Window) })
	}
	setTabE.Configure(Textvariable(strconv.Itoa(tabWidth())))
	spaces := "0"
	if preferred.Spaces {
		spaces = "1"
	}
	setSpaces.Set(spaces)
	setEOL.Current(0)
	if editorEOL() == "crlf" {
		setEOL.Current(1)
	}
	WmDeiconify(setWin.Window)
	Focus(setTabE)
}

func applySettings() {
	n, err := strconv.Atoi(strings.TrimSpace(setTabE.Textvariable()))
	if err == nil && n >= 1 && n <= 16 {
		preferred.TabWidth = n
	}
	preferred.Spaces = setSpaces.Get() == "1"
	if setEOL.Current(nil) == "1" {
		preferred.EOL = "crlf"
	} else {
		preferred.EOL = "lf"
	}
	persist()
	logf("settings: tab=%d spaces=%v eol=%s", tabWidth(), preferred.Spaces, editorEOL())
}

func insertTab(e *Event) {
	n := tabWidth()
	if preferred.Spaces {
		ed.Insert("insert", strings.Repeat(" ", n))
	} else {
		ed.Insert("insert", "\t")
	}
	setDirty(true)
	if e != nil {
		e.SetReturnCodeBreak()
	}
}

// parseLS splits `ls` output into directories (trailing '/') then files.
func parseLS(out string) []string {
	var dirs, files []string
	for _, t := range strings.Fields(out) {
		if strings.HasPrefix(t, "ls:") || t == "\\" {
			continue
		}
		if strings.HasSuffix(t, "/") {
			dirs = append(dirs, t)
		} else {
			files = append(files, t)
		}
	}
	sort.Strings(dirs)
	sort.Strings(files)
	return append(dirs, files...)
}

func setList(entries []string) {
	fileList.Delete(0, "end")
	items := make([]any, 0, len(entries)+1)
	if curDir != "/" {
		items = append(items, "..")
	}
	for _, e := range entries {
		items = append(items, e)
	}
	if len(items) > 0 {
		fileList.Insert("end", items...)
	}
}

func listActivate() {
	sel := fileList.Curselection()
	if len(sel) == 0 {
		return
	}
	got := fileList.Get(sel[0])
	if len(got) == 0 {
		return
	}
	name := got[0]
	switch {
	case name == "..":
		curDir = parentDir(curDir)
		refreshDir()
	case strings.HasSuffix(name, "/"):
		curDir = joinDir(curDir, strings.TrimSuffix(name, "/"))
		refreshDir()
	default:
		p := joinDir(curDir, name)
		if isBinPath(p) && !hasTextExt(name) {
			logf("skip %s — looks like a program in /bin (run it from the shell)", p)
			return
		}
		pathE.Configure(Textvariable(p))
		openPath(p)
	}
}

func parentDir(d string) string {
	d = strings.TrimRight(d, "/")
	if i := strings.LastIndexByte(d, '/'); i > 0 {
		return d[:i]
	}
	return "/"
}

func joinDir(d, name string) string {
	if d == "/" || d == "" {
		return "/" + name
	}
	return strings.TrimRight(d, "/") + "/" + name
}

func extOf(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[i:]
	}
	return ""
}

func hasTextExt(name string) bool {
	switch strings.ToLower(extOf(name)) {
	case ".c", ".h", ".txt", ".sh", ".py", ".md", ".conf", ".cfg", ".ini", ".rc", ".json", ".ld", ".s":
		return true
	}
	return false
}

// isBinPath reports whether p lives directly in a directory named "bin".
func isBinPath(p string) bool {
	d := p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		d = p[:i]
	}
	if i := strings.LastIndexByte(d, '/'); i >= 0 {
		d = d[i+1:]
	}
	return d == "bin"
}

func saveText() string {
	s := strings.ReplaceAll(ed.Text(), "\r\n", "\n")
	if editorEOL() == "crlf" {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}

// doGet saves a board file to the PC.  The remote path is the one in the
// path box (same field Open/Save use); the local name comes from a save
// dialog so a download never silently overwrites something.
func doGet() {
	if !requireSerial() {
		return
	}
	p := remotePath()
	if p == "" {
		p = curPath
	}
	if p == "" {
		logf("type a remote path first")
		return
	}
	local := GetSaveFile(Title("Save board file as"), Initialfile(fileName(p)))
	if local == "" {
		return
	}
	s := ser
	var notes []string
	cancel := make(chan struct{})
	startJobCancel("get "+p, func() (string, error) {
		return "", s.ReceiveFileProgress(p, local, func(f string, a ...any) {
			notes = append(notes, fmt.Sprintf(f, a...))
		}, func(done, total int) {
			if total > 0 {
				select {
				case progressCh <- fmt.Sprintf("%d/%d", done, total):
				default:
				}
			}
		}, cancel)
	}, func(_ string, err error) {
		for _, n := range notes {
			logf("%s", n)
		}
		if err != nil {
			logf("download failed: %v", err)
			return
		}
		addRecent(p)
		persist()
		logf("saved %s", local)
	}, cancel)
}

func doSave() {
	if !requireSerial() {
		return
	}
	p := remotePath()
	if p == "" {
		p = curPath
	}
	if p == "" {
		logf("type a remote path first")
		return
	}
	tmp, err := os.CreateTemp("", "tosedit-*.c")
	if err != nil {
		logf("temp: %v", err)
		return
	}
	name := tmp.Name()
	_, _ = tmp.WriteString(saveText())
	tmp.Close()
	s := ser
	var notes []string
	cancel := make(chan struct{})
	ok := startJobCancel("save "+p, func() (string, error) {
		return "", s.SendFileProgress(name, p, func(f string, a ...any) {
			notes = append(notes, fmt.Sprintf(f, a...))
		}, func(done, total int) {
			select {
			case progressCh <- fmt.Sprintf("%d/%d", done, total):
			default:
			}
		}, cancel)
	}, func(_ string, err error) {
		os.Remove(name)
		for _, n := range notes {
			logf("%s", n)
		}
		if err != nil {
			logf("upload failed: %v", err)
			return
		}
		curPath = p
		preferred.Path = p
		addRecent(p)
		persist()
		setDirty(false)
		logf("saved %s", p)
	}, cancel)
	if !ok {
		os.Remove(name)
	}
}

func currentSrc() string {
	p := remotePath()
	if p == "" {
		p = curPath
	}
	if p == "" {
		logf("open or name a .c file first")
	}
	return p
}

func doCompile() {
	if !requireSerial() {
		return
	}
	src := currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	s := ser
	startJob("csc "+src, func() (string, error) {
		return s.RunCommand("csc "+src+" "+rir, cmdWait)
	}, func(out string, err error) {
		logf("$ csc %s %s\n%s", src, rir, out)
		applyCompileErrors(out)
		if err != nil && out == "" {
			logf("compile failed: %v", err)
		}
	})
}

func doRun() {
	if !requireSerial() {
		return
	}
	src := currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	s := ser
	startJob("rvm "+rir, func() (string, error) {
		return s.RunCommand("rvm "+rir, cmdWait)
	}, func(out string, err error) {
		logf("$ rvm %s\n%s", rir, out)
		if err != nil && out == "" {
			logf("run failed: %v", err)
		}
	})
}

func doNative() {
	if !requireSerial() {
		return
	}
	src := currentSrc()
	if src == "" {
		return
	}
	rir := withExt(src, ".rir")
	bin := "/bin/" + baseName(src)
	s := ser
	startJob("rcc "+src, func() (string, error) {
		out, err := s.RunCommand("rcc "+rir+" "+bin, cmdWait)
		if err != nil && out == "" {
			return out, err
		}
		out2, err2 := s.RunCommand(bin, cmdWait)
		return "$ rcc " + rir + " " + bin + "\n" + out +
			"\n$ " + bin + "\n" + out2, err2
	}, func(out string, err error) {
		logf("%s", out)
		if err != nil && out == "" {
			logf("rcc/run failed: %v", err)
		}
	})
}

// ---- completion -----------------------------------------------------------

func complete() {
	ln, col := parseIdx(ed.Index("insert"))
	txt := ed.Text()
	lines := strings.Split(txt, "\n")
	if ln < 1 || ln > len(lines) {
		return
	}
	cur := []rune(lines[ln-1])
	if col > len(cur) {
		col = len(cur)
	}
	start := col
	for start > 0 && isWord(cur[start-1]) {
		start--
	}
	prefix := string(cur[start:col])
	if prefix == "" {
		return
	}
	cands := candidates(prefix)
	if len(cands) == 0 {
		return
	}
	if len(cands) == 1 {
		compLine, compStart, compEnd = ln, start, col
		applyCompletion(cands[0])
		return
	}
	showCompletion(ln, start, col, cands)
}

func showCompletion(ln, start, end int, cands []string) {
	if compWin == nil {
		compWin = Toplevel()
		compWin.WmTitle("Complete")
		compList = Listbox(Height(8), Width(28), Font(fontFamily, fontSize))
		Grid(compList, In(compWin), Row(0), Column(0), Sticky("nsew"))
		Bind(compList, "<Return>", Command(func() { acceptCompletion() }))
		Bind(compList, "<Double-Button-1>", Command(func() { acceptCompletion() }))
		Bind(compList, "<Escape>", Command(func() { WmWithdraw(compWin.Window); Focus(ed) }))
		WmProtocol(compWin.Window, "WM_DELETE_WINDOW",
			func() { WmWithdraw(compWin.Window); Focus(ed) })
	}
	compLine, compStart, compEnd = ln, start, end
	compList.Delete(0, "end")
	items := make([]any, len(cands))
	for i, c := range cands {
		items[i] = c
	}
	compList.Insert("end", items...)
	h := len(cands)
	if h > 10 {
		h = 10
	}
	compList.Configure(Height(h))
	compList.SelectionClear(0, "end")
	compList.SelectionSet(0)
	compList.Activate(0)
	compList.See(0)
	WmGeometry(compWin.Window, "+260+240")
	WmDeiconify(compWin.Window)
	Focus(compList)
}

func acceptCompletion() {
	sel := compList.Curselection()
	if len(sel) == 0 {
		return
	}
	got := compList.Get(sel[0])
	if len(got) == 0 {
		return
	}
	applyCompletion(got[0])
	WmWithdraw(compWin.Window)
	Focus(ed)
}

func applyCompletion(ins string) {
	if ins == "" {
		return
	}
	ed.Delete(fmt.Sprintf("%d.%d", compLine, compStart),
		fmt.Sprintf("%d.%d", compLine, compEnd))
	ed.Insert(fmt.Sprintf("%d.%d", compLine, compStart), ins)
	ed.MarkSet("insert", fmt.Sprintf("%d.%d", compLine, compStart+len([]rune(ins))))
	rehighlight()
	setDirty(true)
}

func candidates(prefix string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(w string) {
		if len(w) > len(prefix) && strings.HasPrefix(w, prefix) && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for w := range cKeywords {
		add(w)
	}
	for _, w := range cLibWords {
		add(w)
	}
	for _, w := range identWords(ed.Text()) {
		add(w)
	}
	sort.Strings(out)
	return out
}

func identWords(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		if isWord(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func commonPrefix(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	p := ss[0]
	for _, s := range ss[1:] {
		for !strings.HasPrefix(s, p) && p != "" {
			p = p[:len(p)-1]
		}
	}
	return p
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func parseIdx(s string) (int, int) {
	if i := strings.IndexByte(s, '.'); i >= 0 {
		a, _ := strconv.Atoi(s[:i])
		b, _ := strconv.Atoi(s[i+1:])
		return a, b
	}
	return 0, 0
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

// fileName is the last path element with its extension kept (the save
// dialog default for a board download).
func fileName(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if p == "" {
		p = "file.bin"
	}
	return p
}

func withExt(p, ext string) string {
	if i := strings.LastIndexByte(p, '.'); i > 0 {
		return p[:i] + ext
	}
	return p + ext
}

// ---- line-number gutter ---------------------------------------------------

func syncGutterScroll() {
	if gutter == nil || ed == nil {
		return
	}
	if f := strings.Fields(ed.Yview()); len(f) > 0 {
		gutter.Yviewmoveto(f[0])
	}
}

func refreshGutter() {
	if gutter == nil || ed == nil {
		return
	}
	n, _ := parseIdx(ed.Index("end-1c"))
	if n < 1 {
		n = 1
	}
	if n == gutterN {
		syncGutterScroll()
		return
	}
	gutterN = n
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(strconv.Itoa(i))
		if i < n {
			b.WriteByte('\n')
		}
	}
	gutter.Configure(State("normal"))
	gutter.Delete("1.0", "end")
	gutter.Insert("1.0", b.String())
	gutter.Configure(State("disabled"))
	syncGutterScroll()
}

// ---- auto indent on Enter -------------------------------------------------

func leadingWS(r []rune) string {
	i := 0
	for i < len(r) && (r[i] == ' ' || r[i] == '\t') {
		i++
	}
	return string(r[:i])
}

func autoIndent(e *Event) {
	ln, col := parseIdx(ed.Index("insert"))
	prefix, extra := "", ""
	got := ed.Get(fmt.Sprintf("%d.0", ln), fmt.Sprintf("%d.end", ln))
	if len(got) > 0 {
		cur := []rune(got[0])
		if col > len(cur) {
			col = len(cur)
		}
		prefix = leadingWS(cur)
		// Extra level when the code before the caret ends with an opening brace.
		if strings.HasSuffix(strings.TrimRight(string(cur[:col]), " \t"), "{") {
			extra = "    "
		}
	}
	ins := "\n" + prefix + extra
	p := ed.Index("insert")
	ed.Insert(p, ins)
	ed.MarkSet("insert", fmt.Sprintf("%s + %d chars", p, len([]rune(ins))))
	ed.See("insert")
	setDirty(true)
	rehighlight() // structural change: full pass fixes cross-line comment state
	if e != nil {
		e.SetReturnCodeBreak() // suppress the Text class <Return> newline
	}
}

// ---- one-click format -----------------------------------------------------

func doFormat() {
	if ed == nil {
		return
	}
	src := ed.Text()
	out, err := runClangFormat(src)
	if err != nil || strings.TrimSpace(out) == "" {
		out = reindent(src)
		logf("formatted with built-in reindenter (%v)", err)
	} else {
		logf("formatted with clang-format")
	}
	line, _ := parseIdx(ed.Index("insert"))
	ed.Delete("1.0", "end")
	ed.Insert("1.0", out)
	ed.MarkSet("insert", fmt.Sprintf("%d.0", line))
	ed.See("insert")
	rehighlight()
	setDirty(true)
}

func runClangFormat(src string) (string, error) {
	exe := findClangFormat()
	if exe == "" {
		return "", fmt.Errorf("clang-format not found")
	}
	cmd := exec.Command(exe,
		"-style={BasedOnStyle: LLVM, IndentWidth: 4, ColumnLimit: 100, AllowShortFunctionsOnASingleLine: None}",
		"-assume-filename=a.c")
	cmd.Stdin = strings.NewReader(src)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("clang-format: %v %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func findClangFormat() string {
	if p, err := exec.LookPath("clang-format"); err == nil {
		return p
	}
	for _, p := range []string{
		`C:/msys64/ucrt64/bin/clang-format.exe`,
		`C:/msys64/mingw64/bin/clang-format.exe`,
		`C:/Program Files/LLVM/bin/clang-format.exe`,
	} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// reindent is the offline fallback: it normalises leading whitespace from brace
// depth and leaves preprocessor lines at column 0. It does not reflow lines.
func reindent(src string) string {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	depth := 0
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			out = append(out, "")
			continue
		}
		if strings.HasPrefix(t, "#") {
			out = append(out, t)
			continue
		}
		lead := 0
		for lead < len(t) && t[lead] == '}' {
			lead++
		}
		ind := depth - lead
		if ind < 0 {
			ind = 0
		}
		out = append(out, strings.Repeat("    ", ind)+t)
		depth += strings.Count(t, "{") - strings.Count(t, "}")
		if depth < 0 {
			depth = 0
		}
	}
	return strings.Join(out, "\n")
}
