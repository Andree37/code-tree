package main

// `ct see`: the conversation tree of the Claude session in this herdr tab, as
// an indented list. Every prompt you sent is a row; a run of prompts that just
// follow each other stays at one depth, and only a real branch (a rewind, an
// edit, or + in this pane) indents. The selected prompt's question, answer,
// files and decisions are shown below the list, and enter shows all of it.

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

type seer struct {
	session string // Claude session id being followed
	auto    bool   // no --session given: follow whichever Claude is in this tab now
	ended   bool   // the Claude in this tab has exited
	st      convoState
	tree    string
	g       *Graph
	rows    []treeRow
	sel     string
	top     int // first list row on screen
	folded  map[string]bool
	open    map[string]bool // chapters shown open, by the id of their first prompt
	groups  []group         // the chapters, in reading order
	filter  int             // index into filters
	search  string          // only rows whose text has this (and the prompts they follow)
	w, h    int
	msg     string
	sig     string
	last    string // the newest prompt seen, to follow Claude to new ones

	overlay    []string // full text of a prompt, or help
	overlayTop int

	inputOn bool
	prompt  string
	input   []rune
	submit  func(string)

	pickOn   bool
	pickSel  int
	pickRows []sessionInfo

	stty    string
	results chan string
	serve   *exec.Cmd
}

var filters = []string{"everything", "waiting for you", "with decisions", "that edited files"}

func cmdSee(a *Args) {
	id := pickSession(a.Get("session", ""))
	if id == "" {
		die("no Claude session with a code-tree yet. Run `ct install claude`, then talk to Claude for a turn.")
	}
	sc := exec.Command("stty", "-g")
	sc.Stdin = os.Stdin
	saved, err := sc.Output()
	if err != nil {
		die("ct see needs a terminal")
	}
	s := &seer{session: id, auto: a.Get("session", "") == "", stty: strings.TrimSpace(string(saved)),
		results: make(chan string, 8), folded: map[string]bool{}}
	enter := func() {
		stty("-icanon", "-echo", "min", "1")
		fmt.Print("\x1b[?1049h\x1b[?25l\x1b[?2004h") // alternate screen, no cursor, bracketed paste
	}
	leave := func() {
		fmt.Print("\x1b[?2004l\x1b[?25h\x1b[?1049l")
		stty(s.stty)
	}
	enter()
	defer func() {
		waitChildren(5 * time.Second) // a message being sent finishes first
		if s.serve != nil && s.serve.Process != nil {
			_ = s.serve.Process.Kill()
		}
		leave()
		flushInput(os.Stdin.Fd()) // keys typed for the pane never reach the shell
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
	tick := time.NewTicker(800 * time.Millisecond)
	defer tick.Stop()

	in := newPaneInput()
	s.size()
	s.reload()
	s.goTo(a.Get("at", ""))
	s.render()
	for {
		select {
		case k, ok := <-keys:
			if !ok {
				return
			}
			if !in.read(k, s.key, s.paste) {
				return
			}
		case <-in.wait.C:
			if !in.settle(s.key, s.paste) {
				return
			}
		case sg := <-sigs:
			if sg == syscall.SIGTSTP {
				suspend(leave, enter)
			} else if sg != syscall.SIGWINCH {
				return
			}
			s.size()
		case r := <-s.results:
			s.msg = r
		case <-tick.C:
			if s.signature() == s.sig {
				continue
			}
			s.reload()
		}
		s.render()
	}
}

// goTo selects a prompt and opens its chapter (`ct see --at p012`).
func (s *seer) goTo(id string) {
	if id == "" || s.g == nil || s.g.Nodes[id] == nil {
		return
	}
	if k := s.chapterOf(id); k != "" {
		if s.open == nil {
			s.open = map[string]bool{}
		}
		s.open[k] = true
	}
	s.sel = id
	s.layout()
}

// pickSession: the given one, else the Claude session in this herdr tab, else
// the session whose tree changed last.
func pickSession(want string) string {
	entries, _ := os.ReadDir(filepath.Join(convoHome(), "sessions"))
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.Name())
	}
	if want != "" {
		for _, id := range ids {
			if id == want || strings.HasPrefix(id, want) || strings.EqualFold(icSession(id)["name"], want) {
				return id
			}
		}
		return ""
	}
	if tab := os.Getenv("HERDR_TAB_ID"); tab != "" {
		if id, _ := tabSession(tab); id != "" {
			return id
		}
	}
	return latestSession(ids)
}

// tabSession is the Claude session in a herdr tab: the live one seen last, or,
// when none is live, the one that ended last (ended is then true). Inside herdr
// the pane only ever follows its own tab, never another tab's Claude.
func tabSession(tab string) (id string, ended bool) {
	live, liveSeen, gone, goneSeen := "", "", "", ""
	icEntries, _ := os.ReadDir(filepath.Join(icHome(), "sessions"))
	for _, e := range icEntries {
		kv := icSession(e.Name())
		if kv["tab"] != tab || kv["kind"] != "claude" {
			continue
		}
		if kv["ended"] == "" && kv["seen"] > liveSeen {
			live, liveSeen = kv["id"], kv["seen"]
		}
		if kv["ended"] != "" && kv["seen"] > goneSeen {
			gone, goneSeen = kv["id"], kv["seen"]
		}
	}
	if live != "" {
		return live, false
	}
	return gone, gone != ""
}

// latestSession is the session whose tree changed last.
func latestSession(ids []string) string {
	best, when := "", ""
	for _, id := range ids {
		if u := readConvo(id)["updated"]; u > when {
			best, when = id, u
		}
	}
	return best
}

func (s *seer) size() {
	c := exec.Command("stty", "size")
	c.Stdin = os.Stdin
	s.h, s.w = 24, 80
	if out, err := c.Output(); err == nil {
		fmt.Sscan(string(out), &s.h, &s.w)
	}
}

func (s *seer) signature() string {
	var b strings.Builder
	if s.auto {
		id, ended := s.follow()
		fmt.Fprintf(&b, "%s%v;", id, ended) // a new session in this tab, or its Claude ended
	}
	if info, err := os.Stat(filepath.Join(sessionDir(s.session), "convo")); err == nil {
		fmt.Fprintf(&b, "%d;", info.ModTime().UnixNano())
	}
	if s.tree != "" {
		if info, err := os.Stat(filepath.Join(s.tree, "GRAPH.md")); err == nil {
			fmt.Fprintf(&b, "%d;", info.ModTime().UnixNano())
		}
	}
	return b.String()
}

// follow is the session the pane should show now. Inside herdr that is this
// tab's Claude, even after it ended (so nothing typed here reaches another
// tab's Claude); outside herdr, the session whose tree changed last.
func (s *seer) follow() (id string, ended bool) {
	if tab := os.Getenv("HERDR_TAB_ID"); tab != "" {
		id, ended = tabSession(tab)
		if id == "" { // no Claude in this tab yet: stay on what the pane started with
			return s.session, false
		}
		return id, ended
	}
	return pickSession(""), false
}

func (s *seer) reload() {
	if s.auto { // after /clear or /resume the tab runs a new session: follow it
		id, ended := s.follow()
		if id != "" && id != s.session {
			s.session, s.sel, s.last, s.top = id, "", "", 0
			s.folded = map[string]bool{}
		}
		s.ended = ended
	}
	s.sig = s.signature()
	s.st = readConvo(s.session)
	s.tree = filepath.Join(sessionDir(s.session), treeDir)
	s.g = load(s.tree)
	cleanGraph(s.g) // what agents wrote never reaches the terminal raw
	for _, n := range s.g.Nodes {
		for k, v := range n.Extra {
			n.Extra[k] = clean(v)
		}
	}
	// follow Claude: a new prompt becomes the selection
	newPrompt := false
	if cur := s.st["current"]; cur != "" && cur != s.last && s.g.Nodes[cur] != nil {
		s.sel, s.last, newPrompt = cur, cur, true
	}
	s.layout()
	if newPrompt && s.open != nil { // follow Claude into its chapter
		if k := s.chapterOf(s.sel); k != "" && !s.open[k] {
			s.open[k] = true
			s.layout()
		}
	}
}

// group is one chapter: its title and its prompts in reading order.
type group struct {
	key, title string
	rows       []treeRow
}

// chapterOf is the key of the chapter a prompt is in.
func (s *seer) chapterOf(id string) string {
	for _, gr := range s.groups {
		for _, r := range gr.rows {
			if r.id == id {
				return gr.key
			}
		}
	}
	return ""
}

func (s *seer) group(key string) *group {
	for i := range s.groups {
		if s.groups[i].key == key {
			return &s.groups[i]
		}
	}
	return nil
}

// layout lists what is on screen: each chapter as one row, with its prompts
// under it when it is open. A filter or search shows only matching prompts
// (with the prompts they follow, so a match never floats without context),
// inside their chapters.
func (s *seer) layout() {
	all := treeRows(s.g, s.folded)
	chs, _ := readChapters(s.session)
	titles := map[string]string{}
	for _, c := range chs {
		titles[c.first] = c.title
	}
	s.groups = nil
	for _, r := range all {
		if t, ok := titles[r.id]; ok || len(s.groups) == 0 {
			s.groups = append(s.groups, group{key: r.id, title: t})
		}
		s.groups[len(s.groups)-1].rows = append(s.groups[len(s.groups)-1].rows, r)
	}
	if len(chs) > 0 && len(s.groups) > 0 && s.groups[0].title == "" {
		s.groups[0].title = "Start"
	}
	filtering := s.filter != 0 || s.search != ""
	keep := map[string]bool{}
	if filtering {
		for _, r := range all {
			if s.matches(r.id) {
				keep[r.id] = true
				for _, a := range s.g.Info[r.id].Ancestors {
					keep[a] = true
				}
			}
		}
	}
	if s.open == nil {
		s.open = map[string]bool{}
		if len(s.groups) > 0 { // start with the chapter Claude is in open
			s.open[s.groups[len(s.groups)-1].key] = true
		}
	}
	s.rows = nil
	for _, gr := range s.groups {
		var rows []treeRow
		for _, r := range gr.rows {
			if !filtering || keep[r.id] {
				rows = append(rows, r)
			}
		}
		if filtering && len(rows) == 0 {
			continue
		}
		if gr.title == "" { // no chapters yet: just the prompts
			s.rows = append(s.rows, rows...)
			continue
		}
		s.rows = append(s.rows, treeRow{id: "#" + gr.key})
		if filtering || s.open[gr.key] {
			s.rows = append(s.rows, rows...)
		}
	}
	if s.index(s.sel) < 0 && s.sel != "" && !strings.HasPrefix(s.sel, "#") {
		if k := s.chapterOf(s.sel); k != "" && s.index("#"+k) >= 0 {
			s.sel = "#" + k // inside a closed chapter: the chapter is selected
		}
	}
	if s.index(s.sel) < 0 && len(s.rows) > 0 {
		s.sel = s.rows[len(s.rows)-1].id
	}
}

func (s *seer) matches(id string) bool {
	n := s.g.Nodes[id]
	switch s.filter {
	case 1:
		if n.Status != "needs-you" {
			return false
		}
	case 2:
		if len(n.Decisions) == 0 {
			return false
		}
	case 3:
		if len(n.Touches) == 0 {
			return false
		}
	}
	if s.search != "" {
		q := strings.ToLower(s.search)
		return strings.Contains(strings.ToLower(n.Title+" "+n.Outcome+" "+n.Body), q)
	}
	return true
}

func (s *seer) index(id string) int {
	for i, r := range s.rows {
		if r.id == id {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------- drawing

var (
	colSel     = rgb{44, 49, 60}
	colHere    = rgb{229, 192, 74}
	colWait    = rgb{255, 150, 60}
	colDone    = rgb{120, 190, 130}
	colMuted   = rgb{140, 146, 156}
	colDecided = rgb{150, 180, 255}
)

// mark is a prompt's state at a glance: where Claude is, waiting for you, settled.
func (s *seer) mark(n *Node) (string, string) {
	switch {
	case n.Status == "needs-you":
		return "?", fg(colWait) + cBold
	case n.ID == s.st["current"]:
		return "●", fg(colHere)
	case n.Status == "done":
		return "✓", fg(colDone)
	}
	return "·", fg(colMuted)
}

func (s *seer) render() {
	if s.g == nil {
		s.g = &Graph{Nodes: map[string]*Node{}, Info: map[string]*Info{}}
	}
	if s.overlay != nil {
		s.renderOverlay()
		return
	}
	var out []string
	add := func(line string) { out = append(out, line+cReset) }

	// header: whose tree, how big, what waits, what Claude is doing
	waiting := 0
	for _, n := range s.g.Nodes {
		if n.Status == "needs-you" {
			waiting++
		}
	}
	state := "Claude is idle"
	switch {
	case s.ended:
		state = "Claude in this tab has ended"
	case s.st["busy"] != "":
		state = "Claude is working…"
	}
	head := fmt.Sprintf(" %scode-tree%s · %s · %d prompts", cBold, cReset, filepath.Base(s.st["repo"]), len(s.g.IDs))
	if waiting > 0 {
		head += fmt.Sprintf(" · %s%d waiting for you%s", fg(colWait), waiting, cReset)
	}
	add(padRight(head, state, s.w))
	view := " showing " + filters[s.filter] + "  (f to change)"
	if s.search != "" {
		view += fmt.Sprintf("  matching “%s”  (/ to change)", s.search)
	}
	add(cDim + cut(view, s.w))

	detail := s.detailLines()
	listH := max(1, s.h-len(out)-len(detail)-2)
	if s.pickOn {
		for _, l := range s.pickerLines(listH) {
			add(l)
		}
	} else {
		s.drawList(listH, add)
	}
	add(cDim + strings.Repeat("─", s.w))
	for _, l := range detail {
		add(l)
	}
	if s.inputOn {
		add(fg(colWait) + cut(" "+s.prompt+" › "+string(s.input)+"▏", s.w))
	} else {
		help := "↑↓ move · enter open/read · c all chapters · D all decisions · + branch here · g go back here · t ask about it · x settle · d decide · f filter · / search · ? help"
		if s.msg != "" {
			add(cut(" "+s.msg+cDim+"   "+help, s.w))
		} else {
			add(cDim + cut(" "+help, s.w))
		}
	}
	s.flush(out)
}

func (s *seer) drawList(listH int, add func(string)) {
	if len(s.rows) == 0 {
		msg := " Nothing yet: every prompt you send Claude in this tab becomes a row here."
		if s.filter != 0 || s.search != "" {
			msg = " Nothing matches. f changes the filter, / clears the search."
		}
		add(cDim + cut(msg, s.w))
		for i := 1; i < listH; i++ {
			add("")
		}
		return
	}
	i := s.index(s.sel)
	if i < s.top {
		s.top = i
	}
	if i >= s.top+listH {
		s.top = i - listH + 1
	}
	s.top = max(0, min(s.top, len(s.rows)-listH))
	for k := 0; k < listH; k++ {
		if s.top+k >= len(s.rows) {
			add("")
			continue
		}
		add(s.rowLine(s.rows[s.top+k]))
	}
}

// rowLine: tree drawing, state mark, title, then what Claude answered, dimmed;
// counts on the right: files edited, decisions.
func (s *seer) rowLine(r treeRow) string {
	if strings.HasPrefix(r.id, "#") {
		return s.chapterLine(r.id)
	}
	n := s.g.Nodes[r.id]
	selected := r.id == s.sel
	base := ""
	if selected {
		base = bg(colSel)
	}
	mark, markCol := s.mark(n)
	fold := " "
	if s.folded[r.id] {
		fold = "▸"
	}
	var right []string
	if len(n.Touches) > 0 {
		right = append(right, plural(len(n.Touches), "file"))
	}
	if len(n.Decisions) > 0 {
		right = append(right, plural(len(n.Decisions), "decision"))
	}
	rightText := strings.Join(right, " · ")
	left := " " + r.prefix
	if len(s.groups) > 0 && s.groups[0].title != "" {
		left = "   " + r.prefix // inside a chapter
	}
	titleW := s.w - visible(left) - 4 - visible(rightText) - 2
	title := cut(n.Title, max(8, min(titleW, 60)))
	rest := titleW - visible(title) - 3
	answer := ""
	if n.Status == "needs-you" && n.Extra["question"] != "" {
		answer = "asks: " + n.Extra["question"]
	} else if n.Outcome != "" {
		answer = n.Outcome
	}
	if rest > 8 && answer != "" {
		answer = "  " + cut(answer, rest)
	} else {
		answer = ""
	}
	titleStyle := ""
	if selected {
		titleStyle = cBold
	}
	if n.Status == "needs-you" {
		titleStyle += fg(colWait)
	}
	line := base + fg(colMuted) + left + cReset + base + fold + markCol + mark + cReset + base + " " + titleStyle + title + cReset + base + fg(colMuted) + answer
	pad := s.w - visible(left) - 2 - 1 - visible(title) - visible(answer) - visible(rightText) - 1
	if pad < 1 {
		pad = 1
	}
	rightCol := fg(colMuted)
	if len(n.Decisions) > 0 {
		rightCol = fg(colDecided)
	}
	return line + base + strings.Repeat(" ", pad) + rightCol + rightText + base + " "
}

// chapterLine: open or closed, its title, and on the right how many prompts,
// decisions and questions waiting for you it holds.
func (s *seer) chapterLine(id string) string {
	gr := s.group(strings.TrimPrefix(id, "#"))
	if gr == nil {
		return ""
	}
	base := ""
	if id == s.sel {
		base = bg(colSel)
	}
	arrow := "▸ "
	if s.open[gr.key] || s.filter != 0 || s.search != "" {
		arrow = "▾ "
	}
	decisions, waiting, here := 0, 0, false
	for _, r := range gr.rows {
		n := s.g.Nodes[r.id]
		decisions += len(n.Decisions)
		if n.Status == "needs-you" {
			waiting++
		}
		if r.id == s.st["current"] {
			here = true
		}
	}
	right := plural(len(gr.rows), "prompt")
	if decisions > 0 {
		right += " · " + plural(decisions, "decision")
	}
	mark := "  "
	if here {
		mark = fg(colHere) + "● " + cReset + base
	}
	wait := ""
	if waiting > 0 {
		wait = fg(colWait) + cBold + fmt.Sprintf("  %d waiting for you", waiting) + cReset + base
	}
	title := cut(gr.title, max(8, s.w-visible(right)-30))
	left := " " + arrow + mark + cBold + title + cReset + base + wait
	pad := s.w - visible(stripSGR(left)) - visible(right) - 1
	if pad < 1 {
		pad = 1
	}
	rightCol := fg(colMuted)
	if decisions > 0 {
		rightCol = fg(colDecided)
	}
	return base + left + strings.Repeat(" ", pad) + rightCol + right + base + " "
}

// detailLines is what the selected prompt was, below the list: your words,
// Claude's answer, the question it waits on, decisions and files.
func (s *seer) detailLines() []string {
	n := s.g.Nodes[s.sel]
	const lines = 6
	var out []string
	if gr := s.group(strings.TrimPrefix(s.sel, "#")); strings.HasPrefix(s.sel, "#") && gr != nil && !s.pickOn {
		first, last := s.g.Nodes[gr.rows[0].id], s.g.Nodes[gr.rows[len(gr.rows)-1].id]
		out = append(out, fmt.Sprintf(" %s%-7s%s %s", cBold, "chapter", cReset, cut(fmt.Sprintf("%d prompts, from “%s” to “%s”", len(gr.rows), first.Title, last.Title), s.w-10)))
		for _, r := range gr.rows {
			for _, d := range s.g.Nodes[r.id].Decisions {
				if len(out) < lines {
					out = append(out, fmt.Sprintf(" %s%-7s%s %s", fg(colDecided), "decided", cReset, cut(d, s.w-10)))
				}
			}
		}
		for len(out) < lines {
			out = append(out, "")
		}
		return out
	}
	if n == nil || s.pickOn {
		for len(out) < lines {
			out = append(out, "")
		}
		return out
	}
	you, claude := sections(n.Body)
	w := s.w - 10
	put := func(label, col, text string, max int) {
		for k, l := range wrapText(text, w, max) {
			if k == 0 {
				out = append(out, fmt.Sprintf(" %s%-7s%s %s", col, label, cReset, l))
			} else {
				out = append(out, "         "+l)
			}
		}
	}
	put("you", cBold, oneLine(you), 2)
	if n.Status == "needs-you" && n.Extra["question"] != "" {
		put("asks", fg(colWait)+cBold, n.Extra["question"], 2)
	} else {
		ans := n.Outcome
		if ans == "" {
			ans = firstSentence(claude)
		}
		put("claude", fg(colHere), ans, 2)
	}
	if len(n.Decisions) > 0 {
		put("decided", fg(colDecided), strings.Join(n.Decisions, " · "), 1)
	}
	if len(n.Touches) > 0 && len(out) < lines {
		put("edited", fg(colMuted), strings.Join(n.Touches, ", "), 1)
	}
	if len(out) > lines {
		out = out[:lines]
	}
	for len(out) < lines {
		out = append(out, "")
	}
	return out
}

// sections splits a prompt node's body into what you said and what Claude said.
func sections(body string) (you, claude string) {
	part := ""
	var y, c []string
	for _, l := range strings.Split(body, "\n") {
		switch strings.TrimSpace(l) {
		case "## You":
			part = "you"
			continue
		case "## Claude":
			part = "claude"
			continue
		case "## Log":
			part = ""
			continue
		}
		switch part {
		case "you":
			y = append(y, l)
		case "claude":
			c = append(c, l)
		}
	}
	return strings.TrimSpace(strings.Join(y, "\n")), strings.TrimSpace(strings.Join(c, "\n"))
}

// wrapText breaks text into lines of at most width columns, at most max lines.
func wrapText(t string, width, max int) []string {
	var out []string
	for _, para := range strings.Split(t, "\n") {
		cur := ""
		for _, word := range strings.Fields(para) {
			if cur != "" && visible(cur)+1+visible(word) > width {
				out = append(out, cur)
				cur = ""
			}
			if cur != "" {
				cur += " "
			}
			cur += word
		}
		out = append(out, cur)
	}
	if max > 0 && len(out) > max {
		out = out[:max]
		out[max-1] = cut(out[max-1]+" …", width)
	}
	for i := range out {
		out[i] = cut(out[i], width)
	}
	return out
}

func padRight(left, right string, w int) string {
	pad := w - visible(stripSGR(left)) - visible(right) - 1
	if pad < 1 {
		return cut(left, w)
	}
	return left + strings.Repeat(" ", pad) + cDim + right
}

// full is everything about one prompt, for the enter overlay.
func (s *seer) full(id string) []string {
	n := s.g.Nodes[id]
	you, claude := sections(n.Body)
	w := s.w - 4
	var out []string
	out = append(out, cBold+n.Title+cReset+cDim+"   "+n.ID+" · "+n.Created)
	if n.Status == "needs-you" && n.Extra["question"] != "" {
		out = append(out, "", fg(colWait)+cBold+"Waiting for you:"+cReset)
		for _, l := range wrapText(n.Extra["question"], w, 0) {
			out = append(out, "  "+l)
		}
	}
	out = append(out, "", cBold+"You said:"+cReset)
	for _, l := range wrapText(you, w, 0) {
		out = append(out, "  "+l)
	}
	out = append(out, "", fg(colHere)+cBold+"Claude:"+cReset)
	for _, l := range wrapText(claude, w, 0) {
		out = append(out, "  "+l)
	}
	if len(n.Decisions) > 0 {
		out = append(out, "", fg(colDecided)+cBold+"Decided:"+cReset)
		for _, d := range n.Decisions {
			out = append(out, "  - "+d)
		}
	}
	if len(n.Touches) > 0 {
		out = append(out, "", cBold+"Edited:"+cReset)
		for _, f := range n.Touches {
			out = append(out, "  "+f)
		}
	}
	var hist []string
	for _, l := range strings.Split(n.Body, "\n") {
		if m := logLine.FindStringSubmatch(l); m != nil {
			hist = append(hist, "  "+m[2])
		}
	}
	if len(hist) > 0 {
		out = append(out, "", cBold+"History:"+cReset)
		out = append(out, hist...)
	}
	return out
}

func (s *seer) renderOverlay() {
	body := max(1, s.h-1)
	s.overlayTop = max(0, min(s.overlayTop, len(s.overlay)-body))
	var out []string
	for i := s.overlayTop; i < len(s.overlay) && len(out) < body; i++ {
		out = append(out, " "+cut(s.overlay[i], s.w-1)+cReset)
	}
	for len(out) < body {
		out = append(out, "")
	}
	more := ""
	if len(s.overlay) > body {
		more = fmt.Sprintf("  %d–%d of %d · ↑↓ / space to scroll", s.overlayTop+1, min(len(s.overlay), s.overlayTop+body), len(s.overlay))
	}
	out = append(out, cDim+cut(" q / esc closes"+more, s.w)+cReset)
	s.flush(out)
}

func (s *seer) flush(lines []string) {
	if len(lines) > s.h {
		lines = lines[:s.h]
	}
	fmt.Print("\x1b[H\x1b[2J" + safeLines(lines))
}

// ---------------------------------------------------------------- sessions picker

func (s *seer) openPicker() {
	s.pickRows = listSessions(s.st["repo"])
	s.pickOn, s.pickSel = true, 0
	for i, r := range s.pickRows {
		if r.id == s.session {
			s.pickSel = i
		}
	}
}

func (s *seer) pickerLines(h int) []string {
	out := []string{cBold + " Sessions in " + filepath.Base(s.st["repo"]) + cReset + cDim + "   enter: show it · esc: back"}
	for i, r := range s.pickRows {
		if len(out) >= h {
			break
		}
		line := fmt.Sprintf(" %-18s %4d prompts  %s", cut(r.agent, 18), r.prompts, r.updated)
		if r.waiting > 0 {
			line += fmt.Sprintf("  %s%d waiting for you", fg(colWait), r.waiting)
		}
		if r.id == s.session {
			line += cDim + "  (shown)"
		}
		if i == s.pickSel {
			line = bg(colSel) + cBold + line
		}
		out = append(out, cut(line, s.w))
	}
	for len(out) < h {
		out = append(out, "")
	}
	return out
}

// ---------------------------------------------------------------- keys

func (s *seer) key(k string) bool {
	if s.inputOn {
		switch {
		case k == "\x03":
			return false
		case k == "\x1b":
			s.inputOn, s.msg = false, "cancelled"
		case k == "\r" || k == "\n":
			s.inputOn = false
			s.submit(strings.TrimSpace(string(s.input)))
		case k == "\x7f" || k == "\b":
			if len(s.input) > 0 {
				s.input = s.input[:len(s.input)-1]
			}
		case strings.HasPrefix(k, "\x1b"):
		default:
			for _, r := range k {
				if r >= 32 {
					s.input = append(s.input, r)
				}
			}
		}
		return true
	}
	if k == "\x03" {
		return false
	}
	if s.overlay != nil {
		switch k {
		case "\x1b[A", "k":
			s.overlayTop--
		case "\x1b[B", "j":
			s.overlayTop++
		case " ", "\x1b[6~":
			s.overlayTop += s.h - 2
		case "\x1b[5~", "b":
			s.overlayTop -= s.h - 2
		default:
			s.overlay = nil
		}
		return true
	}
	if k == "q" {
		return false
	}
	if s.pickOn {
		switch k {
		case "\x1b[A", "k":
			s.pickSel = max(0, s.pickSel-1)
		case "\x1b[B", "j":
			s.pickSel = max(0, min(len(s.pickRows)-1, s.pickSel+1))
		case "\r", "\n":
			if s.pickSel < len(s.pickRows) {
				s.session, s.auto, s.sel, s.last, s.top = s.pickRows[s.pickSel].id, false, "", "", 0
				s.folded = map[string]bool{}
				s.reload()
				s.msg = "showing that session (f follows this tab's Claude again)"
			}
			s.pickOn = false
		case "\x1b", "s":
			s.pickOn = false
		}
		return true
	}
	if strings.HasPrefix(s.sel, "#") { // a chapter row
		key := strings.TrimPrefix(s.sel, "#")
		switch k {
		case "\r", "\n", " ":
			s.open[key] = !s.open[key]
			s.layout()
			return true
		case "\x1b[C", "l":
			if !s.open[key] {
				s.open[key] = true
				s.layout()
				return true
			}
		case "\x1b[D", "h":
			s.open[key] = false
			s.layout()
			return true
		case "+", "=", "g", "t", "x", "d":
			s.msg = "open the chapter (enter) and pick a prompt in it"
			return true
		}
	}
	var n *Node
	if s.g != nil {
		n = s.g.Nodes[s.sel]
	}
	switch k { // keys about the selected prompt need one
	case "\r", "\n", "+", "=", "g", "t", "x", "d":
		if n == nil {
			s.msg = "nothing to pick yet: every prompt you send becomes a row"
			return true
		}
	}
	i := s.index(s.sel)
	switch k {
	case "\x1b":
		if s.search != "" || s.filter != 0 {
			s.search, s.filter = "", 0
			s.layout()
			return true
		}
		return false
	case "\x1b[A", "k":
		if i > 0 {
			s.sel = s.rows[i-1].id
		}
	case "\x1b[B", "j":
		if i >= 0 && i+1 < len(s.rows) {
			s.sel = s.rows[i+1].id
		}
	case "\x1b[5~":
		if i >= 0 {
			s.sel = s.rows[max(0, i-(s.h-12))].id
		}
	case "\x1b[6~":
		if i >= 0 {
			s.sel = s.rows[min(len(s.rows)-1, i+(s.h-12))].id
		}
	case "\x1b[H", "<":
		if len(s.rows) > 0 {
			s.sel = s.rows[0].id
		}
	case "\x1b[F", ">":
		if len(s.rows) > 0 {
			s.sel = s.rows[len(s.rows)-1].id
		}
	case "\x1b[D", "h":
		s.foldOrUp()
	case "\x1b[C", "l":
		if s.folded[s.sel] {
			delete(s.folded, s.sel)
			s.layout()
		} else if i >= 0 && i+1 < len(s.rows) {
			s.sel = s.rows[i+1].id
		}
	case "\r", "\n":
		s.overlay, s.overlayTop = s.full(s.sel), 0
	case "+", "=": // = is + without shift
		s.ask("new idea, branching off “"+n.Title+"”", func(t string) {
			if t == "" {
				s.msg = "nothing sent"
				return
			}
			s.goBack(n, "New idea, branching off this point: "+t)
		})
	case "g":
		s.ask("go back to “"+n.Title+"” and say (enter alone: just pick it up)", func(t string) {
			if t == "" {
				t = "Let's go back to this point and pick it up from there. Where it stood: " + n.Outcome
			}
			s.goBack(n, t)
		})
	case "t":
		s.ask("ask Claude about “"+n.Title+"”", func(t string) {
			if t != "" {
				s.send(fmt.Sprintf("[code-tree · %s · %s]\n%s", n.ID, n.Title, t))
			}
		})
	case "x":
		s.toggleSettled()
	case "d":
		s.ask("your decision for “"+n.Title+"” (it holds for what follows)", func(t string) {
			if t != "" {
				s.change(n.ID, func(m *Node) {
					m.Decisions = append(m.Decisions, oneLine(t))
					appendLog(m, "you decided: "+oneLine(t), "human")
				})
				s.msg = "decision noted"
			}
		})
	case "D":
		s.overlay, s.overlayTop = s.allDecisions(), 0
	case "c": // open or close every chapter
		anyClosed := false
		for _, gr := range s.groups {
			if !s.open[gr.key] {
				anyClosed = true
			}
		}
		for _, gr := range s.groups {
			s.open[gr.key] = anyClosed
		}
		s.layout()
	case "f":
		s.filter = (s.filter + 1) % len(filters)
		s.layout()
	case "/":
		s.ask("search (enter alone clears it)", func(t string) {
			s.search = t
			s.layout()
		})
	case "s":
		s.openPicker()
	case "F":
		s.auto = true
		s.reload()
		s.msg = "following this tab's Claude"
	case "b":
		s.browser()
	case "?":
		s.overlay, s.overlayTop = helpText(), 0
	}
	return true
}

// foldOrUp folds the branches under a prompt, or, when there is nothing to
// fold, goes to the prompt it follows.
func (s *seer) foldOrUp() {
	if s.g == nil {
		return
	}
	f := s.g.Info[s.sel]
	if f == nil {
		return
	}
	if len(f.Children) > 1 && !s.folded[s.sel] {
		if s.folded == nil {
			s.folded = map[string]bool{}
		}
		s.folded[s.sel] = true
		s.layout()
		return
	}
	if k := s.chapterOf(s.sel); k != "" && s.index("#"+k) >= 0 {
		s.sel = "#" + k // ← on a prompt goes to its chapter
		return
	}
	if len(f.Parents) > 0 && s.index(f.Parents[0]) >= 0 {
		s.sel = f.Parents[0]
	}
}

// allDecisions lists every decision in the session in conversation order.
func (s *seer) allDecisions() []string {
	out := []string{cBold + "Decisions in this session" + cReset, ""}
	k := 0
	chs, _ := readChapters(s.session)
	titles := map[string]string{}
	for _, c := range chs {
		titles[c.first] = c.title
	}
	chapter, shown := "", ""
	for _, r := range treeRows(s.g, nil) {
		if t, ok := titles[r.id]; ok {
			chapter = t
		}
		n := s.g.Nodes[r.id]
		if len(n.Decisions) == 0 {
			continue
		}
		if chapter != shown { // the chapter it is in, once
			out = append(out, cBold+"── "+chapter+cReset)
			shown = chapter
		}
		out = append(out, fg(colMuted)+n.ID+"  "+cReset+n.Title)
		for _, d := range n.Decisions {
			for j, l := range wrapText(d, s.w-8, 0) {
				lead := "  " + fg(colDecided) + "• " + cReset
				if j > 0 {
					lead = "    "
				}
				out = append(out, lead+l)
			}
			k++
		}
		out = append(out, "")
	}
	if k == 0 {
		out = append(out, "No decisions yet. Your answers to Claude's questions, Claude's `ct here decide`,",
			"d in this pane and choices you approve in a prompt all land here.")
	}
	return out
}

func helpText() []string {
	return []string{
		cBold + "code-tree" + cReset,
		"  Your conversation with the Claude in this tab, as a tree. Every prompt you send is a row,",
		"  grouped into chapters by topic (a small model only says where a chapter starts).",
		"  Prompts that just follow each other stay in one column; a branch indents.",
		"  A branch comes from a rewind or an edit in Claude, or from + / g here.",
		"",
		"  ●  where Claude is now      ?  Claude asked you something and is waiting",
		"  ✓  settled",
		"  On the right: how many files Claude edited there and how many decisions were made.",
		"",
		"  Below the list: what you said, what Claude answered, and what was decided.",
		"  Decisions come from your answers to Claude's multiple-choice questions (word for word),",
		"  from Claude (`ct here decide`), from you (d), and from the small model that titles each",
		"  prompt noting a choice you made or approved. Claude marks its questions with `ct here ask`;",
		"  your next prompt answers them.",
		"",
		cBold + "Keys" + cReset,
		"  ↑ ↓ / j k       move            pgup pgdn < >   jump",
		"  enter / → / ←   on a chapter: open or close it      c  open or close every chapter",
		"  ← →  / h l      on a prompt: fold a branch / unfold (← otherwise goes to its chapter)",
		"  enter           read everything about it: your prompt, Claude's whole answer, files, history",
		"  +               branch: a new idea from this point; your message goes to Claude and lands under it",
		"  g               go back to this point and continue from there",
		"  t               ask Claude about it, without moving",
		"  x               settle it (or open it again); also clears a question that is not really waiting",
		"  d               record your own decision on it",
		"  D               every decision in this session, in order, with the prompt it came from",
		"  f               show: everything / waiting for you / with decisions / that edited files",
		"  /               search the text of every prompt and answer",
		"  s               another session of this repo      F  follow this tab's Claude again",
		"  b               the same tree in your browser     q  close",
		"",
		"any key closes this",
	}
}

func (s *seer) ask(prompt string, then func(string)) {
	s.inputOn, s.prompt, s.input, s.submit = true, prompt, nil, then
}

// goBack makes the next prompt land under n, then sends the message to Claude.
func (s *seer) goBack(n *Node, text string) {
	if s.ended {
		s.msg = "the Claude in this tab has ended: start it again to continue from here"
		return
	}
	updateConvo(s.session, func(st convoState) {
		st["next-parent"] = n.ID + " " + strconv.FormatInt(time.Now().Unix(), 10)
	})
	s.send(fmt.Sprintf("[code-tree · %s · %s]\n%s", n.ID, n.Title, text))
}

// change edits one prompt's node on disk, under the tree's lock.
func (s *seer) change(id string, edit func(*Node)) {
	tree := s.tree
	if abs, err := filepath.Abs(tree); err == nil {
		tree = abs // the lock is keyed by the absolute path, as everything else takes it
	}
	release := lockTree(tree)
	g := load(tree)
	if n := g.Nodes[id]; n != nil {
		edit(n)
		g.mutate(n)
	}
	release()
	s.reload()
}

// toggleSettled: a question that is not really waiting, or a point that is
// done, is settled; pressing x again opens it again.
func (s *seer) toggleSettled() {
	s.change(s.sel, func(n *Node) {
		switch n.Status {
		case "needs-you":
			n.Status = "done"
			appendLog(n, "you settled it (it was waiting on: "+n.Extra["question"]+")", "human")
			s.msg = "settled"
		case "done":
			n.Status = "open"
			if q := n.Extra["question"]; q != "" && strings.Contains(n.Body, "you settled it (it was waiting on: ") {
				n.Status = "needs-you" // undo: the question comes back
			}
			appendLog(n, "you opened it again", "human")
			s.msg = "open again"
		default:
			n.Status = "done"
			appendLog(n, "you settled it", "human")
			s.msg = "settled"
		}
	})
}

// send hands a message to the followed Claude session through intercom.
func (s *seer) send(text string) {
	bin := icBin()
	if bin == "" {
		s.msg = "needs intercom: " + icInstall
		return
	}
	if s.ended {
		s.msg = "the Claude in this tab has ended: start it again to talk to it"
		return
	}
	s.msg = "sending…"
	session, results := s.session, s.results // read here: reload may change s.session meanwhile
	children.Add(1)
	go func() {
		defer children.Done()
		cmd := exec.Command(bin, "send", "--topic", "code-tree", "--", session, text)
		cmd.Env = append(os.Environ(), "IC_ID=", "CLAUDECODE=")
		out, _ := cmd.CombinedOutput()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		report(results, strings.TrimPrefix(lines[len(lines)-1], "ic: "))
	}()
}

// browser serves this session's tree with ct's web graph and opens it.
func (s *seer) browser() {
	if s.serve != nil {
		s.msg = "already open in the browser"
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	tree := s.tree
	if abs, err := filepath.Abs(tree); err == nil {
		tree = abs
	}
	cmd := exec.Command(exe, "serve", "--port", "0")
	cmd.Env = append(os.Environ(), "CT_TREE="+tree)
	if err := cmd.Start(); err != nil {
		s.msg = err.Error()
		return
	}
	s.serve = cmd
	s.msg = "opened in the browser"
}

// paste puts pasted text into the open prompt; with no prompt open it is
// ignored, so pasted text never runs as keys.
func (s *seer) paste(text string) {
	if !s.inputOn {
		s.msg = "paste ignored: press t, + or g first to type a message"
		return
	}
	s.input = append(s.input, []rune(pasteText(text))...)
}

// plural is "1 file", "3 files".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
