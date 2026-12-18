package main

// `ct panel`: a short read of the conversation for a narrow side panel (the
// right panel of herdr): what waits for you, the chapters, where Claude is
// now with its last answer, and the latest decisions. Plain text with a few
// SGR colors, fitted to --width and --height, so any panel can show it.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Run by herdr's right panel, it reads HERDR_RIGHT_PANEL_WIDTH/HEIGHT, the
// focused pane's Claude session (HERDR_ACTIVE_AGENT_SESSION_ID) and, when that
// pane runs no Claude, the Claude of the focused tab (HERDR_ACTIVE_TAB_ID).
func cmdPanel(a *Args) {
	env := func(k string, def int) int {
		n, err := strconv.Atoi(os.Getenv(k))
		if err != nil {
			return def
		}
		return n
	}
	w := a.Int("width", env("HERDR_RIGHT_PANEL_WIDTH", 40))
	h := a.Int("height", env("HERDR_RIGHT_PANEL_HEIGHT", 40))
	w, h = max(w, 16), max(h, 1)
	id := ""
	if s := a.Get("session", ""); s != "" {
		id = pickSession(s)
	} else if s := os.Getenv("HERDR_ACTIVE_AGENT_SESSION_ID"); s != "" && filepath.Base(s) == s {
		if _, err := os.Stat(sessionDir(s)); err == nil {
			id = s
		}
	}
	if id == "" {
		tab := a.Get("tab", os.Getenv("HERDR_ACTIVE_TAB_ID"))
		if tab == "" {
			tab = os.Getenv("HERDR_TAB_ID")
		}
		if tab != "" {
			id, _ = tabSession(tab)
		} else {
			id = pickSession("")
		}
	}
	for _, l := range panelLines(id, w, h) {
		fmt.Println(l)
	}
}

const (
	pReset = "\x1b[0m"
	pBold  = "\x1b[1m"
	pDim   = "\x1b[2m"
	pWait  = "\x1b[38;5;214m"
	pDec   = "\x1b[38;5;114m"
	pHere  = "\x1b[38;5;75m"
)

// panelLines builds the panel. Sections are cut from the least useful end so
// it always fits h lines: old chapters first, then old prompts, then old decisions.
func panelLines(id string, w, h int) []string {
	if id == "" {
		return []string{pDim + "No Claude in this tab." + pReset}
	}
	g := load(sessionTree(id))
	rows := treeRows(g, nil)
	if len(rows) == 0 {
		return []string{pDim + "No prompts yet." + pReset}
	}
	current := readConvo(id)["current"]
	chs, _ := readChapters(id)
	titles := map[string]string{}
	for _, c := range chs {
		titles[c.first] = c.title
	}

	// chapters, in order, with their prompts
	type chap struct {
		title string
		ids   []string
	}
	var chaps []chap
	for _, r := range rows {
		if t, ok := titles[r.id]; ok || len(chaps) == 0 {
			if t == "" {
				t = "Start"
			}
			chaps = append(chaps, chap{title: t})
		}
		chaps[len(chaps)-1].ids = append(chaps[len(chaps)-1].ids, r.id)
	}

	// waiting for you: the latest three questions
	var waiting []*Node
	for _, r := range rows {
		if n := g.Nodes[r.id]; n.Status == "needs-you" {
			waiting = append(waiting, n)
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
			wait = append(wait, pWait+lead+l+pReset)
		}
	}

	// decisions, newest last
	var decs []string
	for _, r := range rows {
		decs = append(decs, g.Nodes[r.id].Decisions...)
	}

	last := chaps[len(chaps)-1]
	var older []string
	for _, c := range chaps[:len(chaps)-1] {
		n := 0
		for _, pid := range c.ids {
			n += len(g.Nodes[pid].Decisions)
		}
		right := fmt.Sprint(len(c.ids))
		line := "▸ " + cut(c.title, w-4-len(right)-1)
		line += strings.Repeat(" ", max(1, w-1-visible(line)-len(right))) + right
		col := pDim
		if n > 0 {
			col = ""
		}
		older = append(older, col+line+pReset)
	}

	// the open chapter: its prompts, the current one with its answer
	var now [][]string // one group per prompt, so trimming never splits a prompt from its answer
	for _, pid := range last.ids {
		n := g.Nodes[pid]
		mark, col := "· ", ""
		switch {
		case pid == current:
			mark, col = "● ", pHere+pBold
		case n.Status == "needs-you":
			mark, col = "? ", pWait
		case n.Status == "done":
			mark, col = "✓ ", pDim
		}
		group := []string{col + "  " + mark + cut(n.Title, w-5) + pReset}
		if pid == current && n.Outcome != "" {
			for _, l := range wrapText(n.Outcome, w-6, 4) {
				group = append(group, pDim+"    "+l+pReset)
			}
		}
		now = append(now, group)
	}

	head := func(t string) string { return pBold + t + pReset }
	build := func(olderN, nowN, decN int) []string {
		var out []string
		if len(wait) > 0 {
			out = append(out, head(pWait+"Waiting for you"), "")
			out = append(out, wait...)
			out = append(out, "")
		}
		if olderN > 0 {
			if olderN < len(older) {
				out = append(out, pDim+fmt.Sprintf("  … %s", plural(len(older)-olderN, "earlier chapter"))+pReset)
			}
			out = append(out, older[len(older)-olderN:]...)
		}
		out = append(out, head("▾ "+cut(last.title, w-3)))
		if nowN < len(now) {
			out = append(out, pDim+"  …"+pReset)
		}
		for _, group := range now[len(now)-nowN:] {
			out = append(out, group...)
		}
		if decN > 0 {
			out = append(out, "", head(pDec+"Decisions"))
			for _, d := range decs[len(decs)-decN:] {
				for i, l := range wrapText(d, w-4, 2) {
					lead := "  "
					if i == 0 {
						lead = "• "
					}
					out = append(out, lead+l)
				}
			}
		}
		return out
	}
	olderN, nowN, decN := len(older), len(now), min(len(decs), 6)
	out := build(olderN, nowN, decN)
	for len(out) > h {
		switch {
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
		out = build(olderN, nowN, decN)
	}
	return out
}
