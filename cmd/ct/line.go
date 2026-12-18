package main

// `ct line`: one short line about the Claude in the focused pane, for a status
// bar (herdr's tab bar: a [[ui.tab_bar_right]] command entry). Its latest open
// question when it waits for you, else the chapter it is in. Nothing when the
// pane runs no Claude with a conversation tree, so the entry disappears.

import (
	"fmt"
	"os"
	"strings"
)

func cmdLine(a *Args) {
	if l := lineText(lineSession(a), max(a.Int("width", 50), 8)); l != "" {
		fmt.Println(l)
	}
}

// lineSession: the session given, else the focused pane's (herdr passes it),
// else the live Claude of the herdr tab. Never a guess: with none of these,
// or when the tab's Claude has ended, there is no line.
func lineSession(a *Args) string {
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
	if tab == "" {
		return ""
	}
	id, ended := tabSession(tab)
	if ended || !isSession(id) {
		return ""
	}
	return id
}

func lineText(id string, w int) string {
	if id == "" {
		return ""
	}
	g := load(sessionTree(id))
	cleanGraph(g)
	chaps := panelChapters(id, g)
	if len(chaps) == 0 {
		return ""
	}
	var waiting *Node
	for _, c := range chaps {
		for _, pid := range c.ids {
			if n := g.Nodes[pid]; n.Status == "needs-you" {
				waiting = n
			}
		}
	}
	if waiting != nil {
		q := clean(waiting.Extra["question"])
		if q == "" {
			q = waiting.Title
		}
		if q = strings.Join(strings.Fields(q), " "); q != "" {
			return cut("? "+q, w)
		}
	}
	current := readConvo(id)["current"]
	for _, c := range chaps {
		for _, pid := range c.ids {
			if pid == current {
				if t := strings.Join(strings.Fields(c.title), " "); t != "" {
					return cut("▸ "+t, w)
				}
				return ""
			}
		}
	}
	return ""
}
