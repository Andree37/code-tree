package main

// `ct panel --live`: the panel as a terminal pane (the herdr-ct plugin opens it
// on the right of a tab). It shows the Claude of the pane's own herdr tab,
// redraws when the conversation changes, and acts on lines:
//
//	j/k ↑/↓       move        PgUp/PgDn ctrl-u/ctrl-d   page
//	g/G           top/bottom  Enter (or click a line twice)  act
//	wheel         scroll      q                          close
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
	drawn   string
}

func cmdPanelLive(a *Args) {
	sc := exec.Command("stty", "-g")
	sc.Stdin = os.Stdin
	saved, err := sc.Output()
	if err != nil {
		die("ct panel --live needs a terminal")
	}
	p := &livePanel{fixed: a.Get("session", ""), follow: true, focused: true, anchor: -1, clicked: -1}
	enter := func() {
		stty("-icanon", "-echo", "min", "1")
		// the title the herdr-ct plugin finds its panels by; alternate screen, no
		// cursor, mouse clicks and wheel (SGR), focus reports
		fmt.Print("\x1b]2;" + livePanelTitle + "\x07\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[?1004h")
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
	id := p.current()
	if id != p.session {
		p.session, p.sel, p.top, p.follow = id, 0, 0, true
	}
	noteOn := p.note != "" && time.Since(p.noteAt) < 6*time.Second
	sig := fmt.Sprintf("%s|%d|%v|%s", id, p.w, noteOn, panelSignature(id))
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
	for _, l := range panelLines(id, p.w-1, 0) {
		text, ref, _ := strings.Cut(l, "\x1f")
		if strings.HasPrefix(ref, "*") {
			ref = ref[1:]
			p.anchor = len(lines)
		}
		lines, ids = append(lines, text), append(ids, ref)
	}
	p.lines, p.ids = lines, ids
	if p.follow && p.anchor >= 0 {
		p.sel = p.anchor
	}
	p.clamp(p.follow)
}

// clamp keeps sel on a line and the view on the text; with show, sel in view
// (not after a wheel scroll, which moves only the view).
func (p *livePanel) clamp(show bool) {
	p.sel = min(max(p.sel, 0), max(len(p.lines)-1, 0))
	if show && p.sel < p.top {
		p.top = p.sel
	}
	if show && p.sel >= p.top+p.h {
		p.top = p.sel - p.h + 1
		if p.follow { // the current prompt with some of what follows it
			p.top = min(p.sel-p.h/3, len(p.lines)-p.h)
		}
	}
	p.top = min(max(p.top, 0), max(len(p.lines)-p.h, 0))
}

func (p *livePanel) draw() {
	var out []string
	for i := p.top; i < len(p.lines) && i < p.top+p.h; i++ {
		lead := " "
		if i == p.sel && p.ids[i] != "" {
			lead = pHere + "▌" + pReset
			if !p.focused {
				lead = pDim + "▏" + pReset
			}
		}
		out = append(out, lead+p.lines[i])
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
	if i < 0 || i >= len(p.ids) || p.ids[i] == "" || p.session == "" {
		return
	}
	if note := panelAction(p.session, p.ids[i]); note != "" {
		p.note, p.noteAt = note, time.Now()
	}
}

// key handles one key; false closes the pane.
func (p *livePanel) key(k string) bool {
	page := max(p.h-2, 1)
	switch k {
	case "q":
		return false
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
		if p.sel < p.h { // and the headings above it
			p.top = 0
		}
	case "G", "\x1b[F":
		p.move(len(p.lines))
	case "\r", "\n":
		if p.sel >= p.top && p.sel < p.top+p.h {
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
	return true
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
			p.top = min(p.top+3, max(len(p.lines)-p.h, 0))
		}
		if p.sel < p.top || p.sel >= p.top+p.h {
			p.sel = -1
			for i := p.top; i < len(p.ids) && i < p.top+p.h; i++ {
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
