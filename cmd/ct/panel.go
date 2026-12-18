package main

// `ct panel`: a short read of the conversation for a narrow side panel (the
// right panel of herdr): what waits for you, the chapters, where Claude is
// now with its last answer, and the latest decisions, in plain text with a
// few SGR colors.
//
// Each line may end with "\x1f" and an id that herdr sends back when you press
// Enter on the line (HERDR_RIGHT_PANEL_ACTION): "ch:<first prompt>" opens or
// closes a chapter, "p:<prompt>" opens `ct see` at that prompt in a popup. The
// id of Claude's current prompt starts with "*", which tells herdr to keep that
// line in view.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Run by herdr's right panel, it reads HERDR_RIGHT_PANEL_WIDTH, the focused
// pane's Claude session (HERDR_ACTIVE_AGENT_SESSION_ID) and, when that pane
// runs no Claude, the Claude of the focused tab (HERDR_ACTIVE_TAB_ID). There it
// prints everything (the panel scrolls); --height fits it to that many lines.
func cmdPanel(a *Args) {
	env := func(k string, def int) int {
		n, err := strconv.Atoi(os.Getenv(k))
		if err != nil {
			return def
		}
		return n
	}
	w := max(a.Int("width", env("HERDR_RIGHT_PANEL_WIDTH", 40)), 16)
	h := 0 // everything
	if a.Has("height") || os.Getenv("HERDR_RIGHT_PANEL_WIDTH") == "" {
		h = max(a.Int("height", 40), 1)
	}
	id := panelSession(a)
	var note string
	if act := os.Getenv("HERDR_RIGHT_PANEL_ACTION"); act != "" && id != "" {
		note = panelAction(id, act)
	}
	for _, l := range wrapText(note, w-1, 3) {
		if l != "" {
			fmt.Println(pWait + l + pReset)
		}
	}
	for _, l := range panelLines(id, w, h) {
		fmt.Println(l)
	}
}

// isSession: a plain id (never ".", ".." or a path) with a conversation tree.
func isSession(id string) bool {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return false
	}
	_, err := os.Stat(filepath.Join(sessionDir(id), "convo"))
	return err == nil
}

func panelSession(a *Args) string {
	if s := a.Get("session", ""); s != "" {
		return pickSession(s)
	}
	if s := os.Getenv("HERDR_ACTIVE_AGENT_SESSION_ID"); isSession(s) {
		return s
	}
	tab := a.Get("tab", os.Getenv("HERDR_ACTIVE_TAB_ID"))
	if tab == "" {
		tab = os.Getenv("HERDR_TAB_ID")
	}
	id := ""
	if tab != "" {
		id, _ = tabSession(tab)
	} else {
		id = pickSession("")
	}
	if !isSession(id) { // a Claude without a conversation tree yet: nothing to show
		return ""
	}
	return id
}

// panelAction acts on the id of the line Enter was pressed on: kind:session:node.
// An id from another session (focus moved before the panel refreshed) does
// nothing. It returns a note to show on top of the panel, if any.
func panelAction(id, act string) string {
	parts := strings.Split(act, ":")
	if len(parts) != 3 || parts[1] != id || !isNodeID(parts[2]) {
		return ""
	}
	switch parts[0] {
	case "ch":
		open := panelOpenChapters(id, nil)
		setPanelChapter(id, parts[2], !open[parts[2]])
	case "p":
		if err := openSeePopup(id, parts[2]); err != nil {
			return "could not open ct see: " + err.Error()
		}
	}
	return ""
}

func isNodeID(s string) bool {
	return s != "" && s != "." && s != ".." && filepath.Base(s) == s && !strings.ContainsAny(s, ":\x1f")
}

// panelOpenChapters: which chapters are open. The chapter holding Claude's
// current prompt is open unless you closed it; the others are closed unless
// you opened them.
func panelOpenChapters(id string, chaps []panelChapter) map[string]bool {
	open := map[string]bool{}
	if len(chaps) == 0 {
		chaps = panelChapters(id, load(sessionTree(id)))
	}
	if len(chaps) > 0 { // the chapter holding Claude's current prompt (else the last)
		now := chaps[len(chaps)-1].first
		cur := readConvo(id)["current"]
		for _, c := range chaps {
			for _, pid := range c.ids {
				if pid == cur {
					now = c.first
				}
			}
		}
		open[now] = true
	}
	data, _ := os.ReadFile(filepath.Join(sessionDir(id), "panel"))
	for _, l := range strings.Split(string(data), "\n") {
		if len(l) > 1 && (l[0] == '+' || l[0] == '-') {
			open[l[1:]] = l[0] == '+'
		}
	}
	return open
}

func setPanelChapter(id, first string, open bool) {
	p := filepath.Join(sessionDir(id), "panel")
	exists := map[string]bool{}
	for _, c := range panelChapters(id, load(sessionTree(id))) {
		exists[c.first] = true
	}
	data, _ := os.ReadFile(p)
	var keep []string
	for _, l := range strings.Split(string(data), "\n") {
		if len(l) > 1 && l[1:] != first && exists[l[1:]] { // chapters that are gone are dropped
			keep = append(keep, l)
		}
	}
	mark := "-"
	if open {
		mark = "+"
	}
	keep = append(keep, mark+first)
	_ = writeAtomic(p, []byte(strings.Join(keep, "\n")+"\n"))
}

// openSeePopup opens `ct see` at a prompt in a herdr popup, through the
// herdr-ct plugin's tree pane.
func openSeePopup(id, prompt string) error {
	bin := os.Getenv("HERDR_BIN_PATH")
	if bin == "" {
		bin = "herdr"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "plugin", "pane", "open", "--plugin", "andree37.ct",
		"--entrypoint", "tree", "--placement", "popup", "--width", "90%", "--height", "90%",
		"--env", "CT_SEE_SESSION="+id, "--env", "CT_SEE_AT="+prompt, "--focus")
	if out, err := cmd.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(clean(string(out))); msg != "" {
			return fmt.Errorf("%s", firstLine(msg))
		}
		return err
	}
	return nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

const (
	pReset = "\x1b[0m"
	pBold  = "\x1b[1m"
	pDim   = "\x1b[2m"
	pWait  = "\x1b[38;5;214m"
	pDec   = "\x1b[38;5;114m"
	pHere  = "\x1b[38;5;75m"
)

type panelChapter struct {
	first, title string
	ids          []string
}

func panelChapters(id string, g *Graph) []panelChapter {
	chs, _ := readChapters(id)
	titles := map[string]string{}
	for _, c := range chs {
		titles[c.first] = c.title
	}
	var chaps []panelChapter
	for _, r := range treeRows(g, nil) {
		if t, ok := titles[r.id]; ok || len(chaps) == 0 {
			if t == "" {
				t = "Start"
			}
			chaps = append(chaps, panelChapter{first: r.id, title: t})
		}
		chaps[len(chaps)-1].ids = append(chaps[len(chaps)-1].ids, r.id)
	}
	return chaps
}

// tag puts a line's id after it, for herdr's Enter.
func tag(line, id string) string { return line + "\x1f" + id }

// panelLines builds the panel, w columns wide. With h > 0 it fits h lines,
// cut from the least useful end: other open chapters close, old chapters
// fold into "… earlier", old prompts and old decisions go.
func panelLines(id string, w, h int) []string {
	if id == "" {
		return []string{pDim + "No Claude in this tab." + pReset}
	}
	g := load(sessionTree(id))
	cleanGraph(g) // what agents wrote never reaches a terminal raw (nor a \x1f into an id)
	chaps := panelChapters(id, g)
	if len(chaps) == 0 {
		return []string{pDim + "No prompts yet." + pReset}
	}
	current := readConvo(id)["current"]
	open := panelOpenChapters(id, chaps)

	// waiting for you: the latest three questions
	var waiting []*Node
	var decs [][2]string // decision, prompt
	for _, c := range chaps {
		for _, pid := range c.ids {
			n := g.Nodes[pid]
			if n.Status == "needs-you" {
				waiting = append(waiting, n)
			}
			for _, d := range n.Decisions {
				decs = append(decs, [2]string{d, pid})
			}
		}
	}
	if len(waiting) > 3 {
		waiting = waiting[len(waiting)-3:]
	}
	var wait []string
	for _, n := range waiting {
		q := clean(n.Extra["question"])
		if q == "" {
			q = n.Title
		}
		for i, l := range wrapText(q, w-4, 3) {
			lead := "  "
			if i == 0 {
				lead = "? "
			}
			wait = append(wait, tag(pWait+lead+l+pReset, "p:"+id+":"+n.ID))
		}
	}

	// a prompt: its line, and for Claude's current one, the answer under it
	prompt := func(pid string) []string {
		n := g.Nodes[pid]
		mark, col, ref := "· ", "", "p:"+id+":"+pid
		switch {
		case pid == current:
			mark, col, ref = "● ", pHere+pBold, "*"+ref
		case n.Status == "needs-you":
			mark, col = "? ", pWait
		case n.Status == "done":
			mark, col = "✓ ", pDim
		}
		out := []string{tag(col+"  "+mark+cut(n.Title, w-5)+pReset, ref)}
		if pid == current && n.Outcome != "" {
			for _, l := range wrapText(n.Outcome, w-6, 4) {
				out = append(out, tag(pDim+"    "+l+pReset, "p:"+id+":"+pid))
			}
		}
		return out
	}
	header := func(c panelChapter, isOpen bool) string {
		decided := 0
		for _, pid := range c.ids {
			decided += len(g.Nodes[pid].Decisions)
		}
		arrow, col := "▸ ", pDim
		if isOpen {
			arrow, col = "▾ ", pBold
		} else if decided > 0 {
			col = ""
		}
		right := fmt.Sprint(len(c.ids))
		line := arrow + cut(c.title, w-4-len(right)-1)
		line += strings.Repeat(" ", max(1, w-1-visible(line)-len(right))) + right
		return tag(col+line+pReset, "ch:"+id+":"+c.first)
	}

	// The "now" chapter holds Claude's current prompt (the last one unless a
	// rewind went back into an older branch). olderN: how many of the other
	// chapters are shown, nearest to it first; others: whether those may stay
	// open; nowN: prompts of the now chapter; decN: decisions.
	nowAt := len(chaps) - 1
	for i, c := range chaps {
		for _, pid := range c.ids {
			if pid == current {
				nowAt = i
			}
		}
	}
	now := chaps[nowAt]
	nowOpen := open[now.first]
	build := func(olderN int, others bool, nowN, decN int) []string {
		var out []string
		if len(wait) > 0 {
			out = append(out, pBold+pWait+"Waiting for you"+pReset, "")
			out = append(out, wait...)
			out = append(out, "")
		}
		// the chapters kept are the olderN closest to the now chapter
		keep := map[int]bool{nowAt: true}
		for d := 1; len(keep) <= olderN && d < len(chaps); d++ {
			for _, i := range []int{nowAt - d, nowAt + d} {
				if i >= 0 && i < len(chaps) && len(keep) <= olderN {
					keep[i] = true
				}
			}
		}
		if hidden := len(chaps) - len(keep); hidden > 0 {
			out = append(out, pDim+cut("  … "+plural(hidden, "other chapter"), w-1)+pReset)
		}
		for i, c := range chaps {
			if !keep[i] {
				continue
			}
			if i == nowAt {
				out = append(out, header(c, nowOpen))
				if nowOpen {
					if nowN < len(c.ids) {
						out = append(out, pDim+"  …"+pReset)
					}
					for _, pid := range c.ids[len(c.ids)-nowN:] {
						out = append(out, prompt(pid)...)
					}
				}
				continue
			}
			isOpen := others && open[c.first]
			out = append(out, header(c, isOpen))
			if isOpen {
				for _, pid := range c.ids {
					out = append(out, prompt(pid)...)
				}
			}
		}
		if decN > 0 {
			out = append(out, "", pBold+pDec+"Decisions"+pReset)
			for _, d := range decs[len(decs)-decN:] {
				for i, l := range wrapText(d[0], w-4, 2) {
					lead := "  "
					if i == 0 {
						lead = "• "
					}
					out = append(out, tag(lead+l, "p:"+id+":"+d[1]))
				}
			}
		}
		return out
	}
	olderN, others := len(chaps)-1, true
	nowN, decN := len(now.ids), min(len(decs), 8)
	out := build(olderN, others, nowN, decN)
	if h <= 0 {
		return out
	}
	for len(out) > h {
		switch {
		case others:
			others = false
		case olderN > 2:
			olderN--
		case nowOpen && nowN > 6:
			nowN--
		case decN > 2:
			decN--
		case olderN > 0:
			olderN--
		case nowOpen && nowN > 1:
			nowN--
		case decN > 0:
			decN--
		default:
			return out[:h]
		}
		out = build(olderN, others, nowN, decN)
	}
	return out
}
