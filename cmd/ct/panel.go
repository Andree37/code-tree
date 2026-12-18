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
	if act := os.Getenv("HERDR_RIGHT_PANEL_ACTION"); act != "" && id != "" {
		panelAction(id, act)
	}
	for _, l := range panelLines(id, w, h) {
		fmt.Println(l)
	}
}

func panelSession(a *Args) string {
	if s := a.Get("session", ""); s != "" {
		return pickSession(s)
	}
	if s := os.Getenv("HERDR_ACTIVE_AGENT_SESSION_ID"); s != "" && filepath.Base(s) == s {
		if _, err := os.Stat(sessionDir(s)); err == nil {
			return s
		}
	}
	tab := a.Get("tab", os.Getenv("HERDR_ACTIVE_TAB_ID"))
	if tab == "" {
		tab = os.Getenv("HERDR_TAB_ID")
	}
	if tab != "" {
		id, _ := tabSession(tab)
		return id
	}
	return pickSession("")
}

// panelAction acts on the id of the line Enter was pressed on.
func panelAction(id, act string) {
	kind, arg, _ := strings.Cut(act, ":")
	if arg == "" || filepath.Base(arg) != arg {
		return
	}
	switch kind {
	case "ch":
		open := panelOpenChapters(id, nil)
		setPanelChapter(id, arg, !open[arg])
	case "p":
		openSeePopup(id, arg)
	}
}

// panelOpenChapters: which chapters are open. The chapter Claude is in is open
// unless you closed it; the others are closed unless you opened them.
func panelOpenChapters(id string, chaps []panelChapter) map[string]bool {
	open := map[string]bool{}
	if len(chaps) == 0 {
		chaps = panelChapters(id, load(sessionTree(id)))
	}
	if len(chaps) > 0 {
		open[chaps[len(chaps)-1].first] = true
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
	data, _ := os.ReadFile(p)
	var keep []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" && l[1:] != first {
			keep = append(keep, l)
		}
	}
	mark := "-"
	if open {
		mark = "+"
	}
	keep = append(keep, mark+first)
	_ = os.WriteFile(p, []byte(strings.Join(keep, "\n")+"\n"), 0o644)
}

// openSeePopup opens `ct see` at a prompt in a herdr popup, through the
// herdr-ct plugin's tree pane.
func openSeePopup(id, prompt string) {
	bin := os.Getenv("HERDR_BIN_PATH")
	if bin == "" {
		bin = "herdr"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "plugin", "pane", "open", "--plugin", "andree37.ct",
		"--entrypoint", "tree", "--placement", "popup", "--width", "90%", "--height", "90%",
		"--env", "CT_SEE_SESSION="+id, "--env", "CT_SEE_AT="+prompt, "--focus")
	_ = cmd.Run()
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
		q := n.Extra["question"]
		if q == "" {
			q = n.Title
		}
		for i, l := range wrapText(q, w-4, 3) {
			lead := "  "
			if i == 0 {
				lead = "? "
			}
			wait = append(wait, tag(pWait+lead+l+pReset, "p:"+n.ID))
		}
	}

	// a prompt: its line, and for Claude's current one, the answer under it
	prompt := func(pid string) []string {
		n := g.Nodes[pid]
		mark, col, ref := "· ", "", "p:"+pid
		switch {
		case pid == current:
			mark, col, ref = "● ", pHere+pBold, "*p:"+pid
		case n.Status == "needs-you":
			mark, col = "? ", pWait
		case n.Status == "done":
			mark, col = "✓ ", pDim
		}
		out := []string{tag(col+"  "+mark+cut(n.Title, w-5)+pReset, ref)}
		if pid == current && n.Outcome != "" {
			for _, l := range wrapText(n.Outcome, w-6, 4) {
				out = append(out, tag(pDim+"    "+l+pReset, "p:"+pid))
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
		return tag(col+line+pReset, "ch:"+c.first)
	}

	// olderN: how many chapters before the last are shown; others: whether
	// those may stay open; nowN: prompts of the last chapter; decN: decisions
	build := func(olderN int, others bool, nowN, decN int) []string {
		var out []string
		if len(wait) > 0 {
			out = append(out, pBold+pWait+"Waiting for you"+pReset, "")
			out = append(out, wait...)
			out = append(out, "")
		}
		older := chaps[:len(chaps)-1]
		if olderN < len(older) {
			out = append(out, pDim+"  … "+plural(len(older)-olderN, "earlier chapter")+pReset)
		}
		for _, c := range older[len(older)-olderN:] {
			isOpen := others && open[c.first]
			out = append(out, header(c, isOpen))
			if isOpen {
				for _, pid := range c.ids {
					out = append(out, prompt(pid)...)
				}
			}
		}
		last := chaps[len(chaps)-1]
		out = append(out, header(last, open[last.first]))
		if open[last.first] {
			if nowN < len(last.ids) {
				out = append(out, pDim+"  …"+pReset)
			}
			for _, pid := range last.ids[len(last.ids)-nowN:] {
				out = append(out, prompt(pid)...)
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
					out = append(out, tag(lead+l, "p:"+d[1]))
				}
			}
		}
		return out
	}
	olderN, others := len(chaps)-1, true
	nowN, decN := len(chaps[len(chaps)-1].ids), min(len(decs), 8)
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
		case nowN > 6:
			nowN--
		case decN > 2:
			decN--
		case olderN > 0:
			olderN--
		case nowN > 1:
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
