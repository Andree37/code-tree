package main

// `ct panel --live`: the panel as a terminal pane (the herdr-ct plugin opens it
// on the right of a tab). It shows the Claude of the pane's own herdr tab,
// redraws when the conversation changes, and acts on lines:
//
//	j/k ↑/↓       move        PgUp/PgDn ctrl-u/ctrl-d   page
//	g/G           top/bottom  Enter (or click a line twice)  act
//	wheel         scroll      q                          close
//	/             search the conversation (Esc leaves the search)
//
// Enter on a chapter opens or closes it; on a prompt or decision it opens
// `ct see` at that prompt in a herdr popup. Until you move, the pane keeps
// Claude's current prompt in view.

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// livePanelTitle is the pane's terminal title.
const livePanelTitle = "code-tree panel"

type livePanel struct {
	fixed   string // --session: always this one
	session string
	w, h    int
	lines   []string // drawn text, one per line
	ids     []string // each line's id ("" none), without the "*"
	anchor  int      // the line of Claude's current prompt, -1 none
	sel     int
	top     int
	follow  bool // keep the anchor in view (until you move)
	focused bool
	note    string
	noteAt  time.Time
	clicked int // the line clicked last, and when (a second click acts)
	clickAt time.Time
	sig     string // what the lines were built from
	ctxKey  string // the transcript's size and time when ctx was read
	ctx     string // the context line
	search  bool   // typing a search
	query   []rune
	drawn   string

	// Another view in the same pane (ct away): its lines (each may end with
	// "\x1f" and an id) and a signature that changes with them, and what Enter
	// does with an id (true closes the pane).
	source  func(w int) (lines []string, sig string)
	onAct   func(id string) bool
	closing bool
}

func cmdPanelLive(a *Args) {
	sc := exec.Command("stty", "-g")
	sc.Stdin = os.Stdin
	saved, err := sc.Output()
	if err != nil {
		die("ct panel --live needs a terminal")
	}
	p := &livePanel{fixed: a.Get("session", ""), follow: true, focused: true, anchor: -1, clicked: -1}
	// the title is what the herdr-ct plugin finds its panels by
	runLivePanel(p, livePanelTitle, saved)
}

// runLivePanel runs p in this terminal until q, Enter that closes, or a signal.
func runLivePanel(p *livePanel, title string, saved []byte) {
	enter := func() {
		stty("-icanon", "-echo", "min", "1")
		// alternate screen, no cursor, mouse clicks and wheel (SGR), focus reports
		fmt.Print("\x1b]2;" + title + "\x07\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[?1004h")
	}
	leave := func() {
		fmt.Print("\x1b[?1004l\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[?1049l")
		stty(strings.TrimSpace(string(saved)))
	}
	enter()
	defer func() {
		leave()
		flushInput(os.Stdin.Fd())
	}()

	keys := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(keys)
				return
			}
			keys <- append([]byte{}, buf[:n]...)
		}
	}()
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, paneSignals...)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	in := newPaneInput()
	p.size()
	p.reload()
	p.draw()
	for {
		select {
		case k, ok := <-keys:
			if !ok {
				return
			}
			if !in.read(k, p.key, func(string) {}) {
				return
			}
		case <-in.wait.C:
			if !in.settle(p.key, func(string) {}) {
				return
			}
		case sg := <-sigs:
			if sg == syscall.SIGTSTP {
				suspend(leave, enter)
			} else if sg != syscall.SIGWINCH {
				return
			}
			p.size()
			p.drawn = ""
		case <-tick.C:
		}
		p.reload()
		p.draw()
	}
}

func (p *livePanel) size() {
	c := exec.Command("stty", "size")
	c.Stdin = os.Stdin
	p.h, p.w = 24, 40
	if out, err := c.Output(); err == nil {
		fmt.Sscan(string(out), &p.h, &p.w)
	}
	p.w, p.h = max(p.w, 16), max(p.h, 1)
}

// tabSession of the pane's own tab; nothing when that Claude has no tree.
func (p *livePanel) current() string {
	if p.fixed != "" {
		return pickSession(p.fixed)
	}
	if tab := os.Getenv("HERDR_TAB_ID"); tab != "" {
		if id, _ := tabSession(tab); isSession(id) {
			return id
		}
		return ""
	}
	if os.Getenv("HERDR_ENV") != "" { // inside herdr but no tab: never another tab's Claude
		return ""
	}
	return pickSession("")
}

func (p *livePanel) reload() {
	if p.source != nil {
		p.reloadSource()
		return
	}
	id := p.current()
	if id != p.session {
		p.session, p.sel, p.top, p.follow = id, 0, 0, true
	}
	noteOn := p.note != "" && time.Since(p.noteAt) < 6*time.Second
	if tr := readConvo(id)["transcript"]; id != "" {
		key := ""
		if info, err := os.Stat(tr); err == nil {
			key = fmt.Sprintf("%s%d%d", tr, info.Size(), info.ModTime().UnixNano())
		}
		if key != p.ctxKey {
			p.ctxKey, p.ctx = key, contextLine(id, p.w-1)
		}
	} else {
		p.ctxKey, p.ctx = "", ""
	}
	sig := fmt.Sprintf("%s|%d|%v|%s|%s|%v|%s", id, p.w, noteOn, p.ctx, panelSignature(id), p.search, string(p.query))
	if sig == p.sig {
		p.clamp(p.follow)
		return
	}
	p.sig = sig
	var lines, ids []string
	if noteOn {
		for _, l := range wrapText(p.note, p.w-2, 3) {
			lines, ids = append(lines, pWait+l+pReset), append(ids, "")
		}
	}
	p.anchor = -1
	if p.ctx != "" && !p.search {
		lines, ids = append(lines, p.ctx), append(ids, "")
	}
	src := panelLines(id, p.w-1, 0)
	if p.search {
		src = searchLines(id, string(p.query), p.w-1)
	}
	for _, l := range src {
		text, ref, _ := strings.Cut(l, "\x1f")
		if strings.HasPrefix(ref, "*") {
			ref = ref[1:]
			p.anchor = len(lines)
		}
		lines, ids = append(lines, text), append(ids, ref)
	}
	p.lines, p.ids = lines, ids
	if p.search && (p.sel >= len(ids) || p.sel < 0 || ids[p.sel] == "") { // on the first result
		for i, x := range ids {
			if x != "" {
				p.sel = i
				break
			}
		}
	}
	if p.follow && p.anchor >= 0 {
		p.sel = p.anchor
	}
	p.clamp(p.follow)
}

// reloadSource: the lines of another view (p.source), rebuilt when its
// signature changes; the cursor starts on the first line it can act on.
func (p *livePanel) reloadSource() {
	src, sig := p.source(p.w - 1)
	sig = fmt.Sprintf("%d|%s", p.w, sig)
	if sig == p.sig {
		p.clamp(false)
		return
	}
	first := p.sig == ""
	p.sig = sig
	p.lines, p.ids = nil, nil
	for _, l := range src {
		text, ref, _ := strings.Cut(l, "\x1f")
		p.lines, p.ids = append(p.lines, text), append(p.ids, ref)
	}
	if first || p.sel >= len(p.ids) || p.ids[p.sel] == "" {
		p.sel = -1
		p.move(1)
		p.top = 0
	}
	p.clamp(true)
}

// view: the rows that show lines (the search prompt takes the last one).
func (p *livePanel) view() int {
	if p.search {
		return max(p.h-1, 1)
	}
	return p.h
}

// clamp keeps sel on a line and the view on the text; with show, sel in view
// (not after a wheel scroll, which moves only the view).
func (p *livePanel) clamp(show bool) {
	p.sel = min(max(p.sel, 0), max(len(p.lines)-1, 0))
	if show && p.sel < p.top {
		p.top = p.sel
	}
	if show && p.sel >= p.top+p.view() {
		p.top = p.sel - p.view() + 1
		if p.follow { // the current prompt with some of what follows it
			p.top = min(p.sel-p.view()/3, len(p.lines)-p.view())
		}
	}
	p.top = min(max(p.top, 0), max(len(p.lines)-p.view(), 0))
}

func (p *livePanel) draw() {
	var out []string
	h := p.view()
	for i := p.top; i < len(p.lines) && i < p.top+h; i++ {
		lead := " "
		if i == p.sel && p.ids[i] != "" {
			lead = pHere + "▌" + pReset
			if !p.focused {
				lead = pDim + "▏" + pReset
			}
		}
		out = append(out, lead+p.lines[i])
	}
	if p.search {
		for len(out) < p.h-1 {
			out = append(out, "")
		}
		out = append(out, pBold+"/"+pReset+cutLeft(string(p.query), p.w-3)+pHere+"▏"+pReset)
	}
	s := safeLines(out)
	if s == p.drawn {
		return
	}
	p.drawn = s
	fmt.Print("\x1b[H\x1b[2J" + s)
}

// move goes d lines, onto the nearest line Enter acts on (headings and notes
// are skipped), and shows it.
func (p *livePanel) move(d int) {
	p.follow = false
	to := min(max(p.sel+d, 0), max(len(p.lines)-1, 0))
	step := 1
	if d < 0 {
		step = -1
	}
	for i := to; i >= 0 && i < len(p.ids); i += step {
		if p.ids[i] != "" {
			p.sel = i
			p.clamp(true)
			return
		}
	}
	for i := to; i >= 0 && i < len(p.ids); i -= step { // none further: the nearest back
		if p.ids[i] != "" {
			p.sel = i
			break
		}
	}
	p.clamp(true)
}

func (p *livePanel) act(i int) {
	if i < 0 || i >= len(p.ids) || p.ids[i] == "" {
		return
	}
	if p.onAct != nil {
		p.closing = p.onAct(p.ids[i])
		return
	}
	if p.session == "" {
		return
	}
	if note := panelAction(p.session, p.ids[i]); note != "" {
		p.note, p.noteAt = note, time.Now()
	}
}

// key handles one key; false closes the pane.
func (p *livePanel) key(k string) bool {
	if p.search && p.searchKey(k) {
		return true
	}
	page := max(p.view()-2, 1)
	switch k {
	case "/":
		if p.source == nil {
			p.search, p.query, p.sel, p.top, p.follow = true, nil, 0, 0, false
		}
	case "q":
		return false
	case "\x1b": // a popup view closes with Esc too
		if p.source != nil {
			return false
		}
	case "j", "\x1b[B", "\x1bOB":
		p.move(1)
	case "k", "\x1b[A", "\x1bOA":
		p.move(-1)
	case "\x1b[6~", "\x04", " ":
		p.move(page)
	case "\x1b[5~", "\x15":
		p.move(-page)
	case "g", "\x1b[H":
		p.move(-len(p.lines))
		if p.sel < p.view() { // and the headings above it
			p.top = 0
		}
	case "G", "\x1b[F":
		p.move(len(p.lines))
	case "\r", "\n":
		if p.sel >= p.top && p.sel < p.top+p.view() {
			p.act(p.sel)
		}
	case "\x1b[I":
		p.focused = true
	case "\x1b[O":
		p.focused = false
	default:
		if strings.HasPrefix(k, "\x1b[<") {
			p.mouse(k)
		}
	}
	return !p.closing
}

// mouse: "\x1b[<button;col;rowM" (press) or "...m" (release).
func (p *livePanel) mouse(k string) {
	if !strings.HasSuffix(k, "M") {
		return
	}
	f := strings.Split(k[3:len(k)-1], ";")
	if len(f) != 3 {
		return
	}
	b, _ := strconv.Atoi(f[0])
	row, _ := strconv.Atoi(f[2])
	switch b {
	case 64, 65: // wheel: scroll the view; a selection scrolled out comes along
		p.follow = false
		if b == 64 {
			p.top = max(p.top-3, 0)
		} else {
			p.top = min(p.top+3, max(len(p.lines)-p.view(), 0))
		}
		if p.sel < p.top || p.sel >= p.top+p.view() {
			p.sel = -1
			for i := p.top; i < len(p.ids) && i < p.top+p.view(); i++ {
				if p.ids[i] != "" && (p.sel < 0 || b == 65) {
					p.sel = i
					if b == 64 {
						break
					}
				}
			}
			if p.sel < 0 { // nothing to act on in view: keep the view, drop the selection
				p.sel = p.top
			}
		}
	case 0:
		i := p.top + row - 1
		if i < 0 || i >= len(p.lines) {
			return
		}
		p.follow = false
		// a second click on the same line, soon after the first, acts on it
		if i == p.clicked && time.Since(p.clickAt) < 600*time.Millisecond {
			p.act(i)
			p.clicked = -1
		} else {
			p.clicked, p.clickAt = i, time.Now()
		}
		p.sel = i
	}
}

// panelSignature changes when anything the panel is built from changes: the
// session's files (convo, chapters, open chapters) and its tree's nodes. Stat
// calls only, so an idle panel costs little.
func panelSignature(id string) string {
	if id == "" {
		return ""
	}
	var b strings.Builder
	stamp := func(dir string) {
		entries, _ := os.ReadDir(dir)
		fmt.Fprintf(&b, "%d;", len(entries))
		for _, e := range entries {
			if info, err := e.Info(); err == nil && !info.IsDir() {
				fmt.Fprintf(&b, "%s%d;", e.Name(), info.ModTime().UnixNano())
			}
		}
	}
	stamp(sessionDir(id))
	t := filepath.Join(sessionDir(id), treeDir)
	stamp(t)
	stamp(filepath.Join(t, "nodes"))
	return b.String()
}

// searchKey: typing in the search. It takes the key when it is text, a
// deletion or Esc; moving keys and Enter go on to key.
func (p *livePanel) searchKey(k string) bool {
	switch {
	case k == "\x1b":
		p.search, p.query, p.sel, p.top, p.follow = false, nil, 0, 0, true
	case k == "\x7f" || k == "\b":
		if len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
		}
		p.sel, p.top = 0, 0
	case k == "\x15": // ctrl-u: clear
		p.query, p.sel, p.top = nil, 0, 0
	case len([]rune(k)) == 1 && !isControl([]rune(k)[0]):
		p.query = append(p.query, []rune(k)...)
		p.sel, p.top = 0, 0
	default:
		return false
	}
	p.sig = "" // rebuild now
	return true
}
