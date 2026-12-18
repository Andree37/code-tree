package main

// `ct away`: what every Claude in herdr did while you were away. For each one,
// where it is, whether it waits on you (and its question), and since you last
// looked: how many prompts it finished, how long they kept it busy, the files
// and lines it changed, the chapters it worked in. "Since you last looked" is
// when you last closed this view (else the last 12 hours).
//
//	ct away           print it
//	ct away --live    as a pane (the herdr-ct plugin's popup): Enter goes to
//	                  that agent, q or Esc closes, and closing marks it read

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type awayAgent struct {
	pane, session, where, status string
	question                     string
	prompts, busy                int // finished since; seconds busy
	files                        []string
	added, gone                  int
	chapters                     []string
}

func awayFile() string { return filepath.Join(convoHome(), "away-seen") }

// awaySince: when you last closed ct away, else 12 hours ago.
func awaySince() time.Time {
	data, _ := os.ReadFile(awayFile())
	if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0)
	}
	return time.Now().Add(-12 * time.Hour)
}

func markAwaySeen() {
	_ = os.MkdirAll(convoHome(), 0o755)
	_ = writeAtomic(awayFile(), []byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"))
}

// herdrClaudes: every pane herdr runs a Claude in, with its session and where
// it is ("space / tab"); false when herdr could not be asked.
func herdrClaudes() ([]awayAgent, bool) {
	bin := herdrBin()
	if bin == "" {
		return nil, false
	}
	get := func(v any, args ...string) bool {
		out, err := exec.Command(bin, args...).Output()
		return err == nil && json.Unmarshal(out, v) == nil
	}
	var panes struct {
		Result struct {
			Panes []struct {
				PaneID      string                 `json:"pane_id"`
				TabID       string                 `json:"tab_id"`
				WorkspaceID string                 `json:"workspace_id"`
				Agent       string                 `json:"agent"`
				AgentStatus string                 `json:"agent_status"`
				Session     struct{ Value string } `json:"agent_session"`
			} `json:"panes"`
		} `json:"result"`
	}
	var tabs struct {
		Result struct {
			Tabs []struct {
				TabID string `json:"tab_id"`
				Label string `json:"label"`
			} `json:"tabs"`
		} `json:"result"`
	}
	var spaces struct {
		Result struct {
			Workspaces []struct {
				WorkspaceID string `json:"workspace_id"`
				Label       string `json:"label"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	if !get(&panes, "pane", "list") {
		return nil, false
	}
	get(&tabs, "tab", "list")
	get(&spaces, "workspace", "list")
	tabName, spaceName := map[string]string{}, map[string]string{}
	for _, t := range tabs.Result.Tabs {
		tabName[t.TabID] = t.Label
	}
	for _, w := range spaces.Result.Workspaces {
		spaceName[w.WorkspaceID] = w.Label
	}
	var out []awayAgent
	for _, p := range panes.Result.Panes {
		if p.Agent != "claude" {
			continue
		}
		out = append(out, awayAgent{pane: p.PaneID, session: p.Session.Value, status: p.AgentStatus,
			where: clean(spaceName[p.WorkspaceID]) + " / " + clean(tabName[p.TabID])})
	}
	return out, true
}

// awayStats fills in what an agent's session did since then.
func awayStats(a *awayAgent, since time.Time) {
	if !isSession(a.session) {
		return
	}
	g := load(sessionTree(a.session))
	cleanGraph(g)
	chapterOf := map[string]string{}
	for _, c := range panelChapters(a.session, g) {
		for _, pid := range c.ids {
			chapterOf[pid] = c.title
		}
	}
	seenFile, seenChapter := map[string]bool{}, map[string]bool{}
	for _, r := range treeRows(g, nil) {
		n := g.Nodes[r.id]
		if n == nil {
			continue
		}
		if n.Status == "needs-you" {
			a.question = firstNonEmpty(clean(n.Extra["question"]), n.Title)
		}
		at, err := time.ParseInLocation("2006-01-02 15:04:05", n.Created, time.Local)
		if err != nil || at.Before(since) {
			continue
		}
		a.prompts++
		b, _ := strconv.Atoi(n.Extra["busy"])
		a.busy += b
		var x, y int
		if _, err := fmt.Sscanf(n.Extra["lines"], "+%d -%d", &x, &y); err == nil {
			a.added, a.gone = a.added+x, a.gone+y
		}
		for _, f := range n.Touches {
			if !seenFile[f] {
				seenFile[f] = true
				a.files = append(a.files, f)
			}
		}
		if t := chapterOf[r.id]; t != "" && !seenChapter[t] {
			seenChapter[t] = true
			a.chapters = append(a.chapters, t)
		}
	}
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

var awayOrder = map[string]int{"blocked": 0, "done": 1, "working": 2, "idle": 3}

// awayLines builds the view, w columns wide; each agent's lines carry
// "a:<pane>" for Enter.
func awayLines(agents []awayAgent, since time.Time, w int) []string {
	ago := time.Since(since).Round(time.Minute)
	out := []string{pBold + cut("While you were away", w) + pReset,
		pDim + cut(fmt.Sprintf("since %s (%s ago)", since.Format("Mon 15:04"), shortDur(ago)), w) + pReset, ""}
	sort.SliceStable(agents, func(i, j int) bool {
		oi, ok := awayOrder[agents[i].status]
		if !ok {
			oi = 4
		}
		oj, ok := awayOrder[agents[j].status]
		if !ok {
			oj = 4
		}
		return oi < oj
	})
	quiet := 0
	for _, a := range agents {
		if a.prompts == 0 && a.status != "blocked" && a.status != "done" {
			quiet++
			continue
		}
		ref := "a:" + a.pane
		glyph, col, state := "○", pDim, a.status
		switch a.status {
		case "blocked":
			glyph, col, state = "!", "\x1b[38;5;203m", "waits on you"
		case "done":
			glyph, col, state = "✓", pDec, "done"
		case "working":
			glyph, col = "◐", pWait
		}
		out = append(out, tag(col+pBold+glyph+" "+pReset+pBold+cut(a.where, w-4-len(state))+pReset+pDim+" · "+state+pReset, ref))
		if a.status == "blocked" && a.question != "" {
			for i, l := range wrapText(a.question, w-4, 2) {
				lead := "    "
				if i == 0 {
					lead = "  ? "
				}
				out = append(out, tag(pWait+lead+l+pReset, ref))
			}
		}
		if a.prompts > 0 {
			parts := []string{plural(a.prompts, "prompt")}
			if a.busy > 0 {
				parts = append(parts, fmtTook(strconv.Itoa(a.busy))+" busy")
			}
			if len(a.files) > 0 {
				f := "✎ " + plural(len(a.files), "file")
				if a.added > 0 || a.gone > 0 {
					f += fmt.Sprintf(" +%d −%d", a.added, a.gone)
				}
				parts = append(parts, f)
			}
			out = append(out, tag("  "+cut(strings.Join(parts, " · "), w-3), ref))
			for _, c := range a.chapters {
				out = append(out, tag(pDim+"  ▸ "+cut(c, w-5)+pReset, ref))
			}
		} else {
			out = append(out, tag(pDim+"  nothing new"+pReset, ref))
		}
		out = append(out, "")
	}
	if len(agents) == 0 {
		out = append(out, pDim+"No Claude is running in herdr."+pReset)
	} else if quiet > 0 {
		out = append(out, pDim+cut(plural(quiet, "more agent")+" with nothing new", w)+pReset)
	}
	return out
}

func shortDur(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02d", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd", int(d.Hours())/24)
	}
}

func cmdAway(a *Args) {
	since := awaySince()
	asked := false // herdr answered at least once: only then is closing "seen"
	build := func(w int) []string {
		agents, ok := herdrClaudes()
		if !ok {
			return []string{pBold + "While you were away" + pReset, "", pWait + "Could not ask herdr for its agents." + pReset}
		}
		asked = true
		for i := range agents {
			awayStats(&agents[i], since)
		}
		return awayLines(agents, since, w)
	}
	if !a.Has("live") {
		for _, l := range build(max(a.Int("width", 80), 30)) {
			text, _, _ := strings.Cut(l, "\x1f")
			fmt.Println(text)
		}
		return
	}
	sc := exec.Command("stty", "-g")
	sc.Stdin = os.Stdin
	saved, err := sc.Output()
	if err != nil {
		die("ct away --live needs a terminal")
	}
	var cached []string
	var at time.Time
	p := &livePanel{focused: true, anchor: -1, clicked: -1}
	p.source = func(w int) ([]string, string) {
		if cached == nil || time.Since(at) > 3*time.Second { // herdr and the trees, every few seconds
			cached, at = build(w), time.Now()
		}
		return cached, strings.Join(cached, "\n")
	}
	p.onAct = func(id string) bool {
		pane, ok := strings.CutPrefix(id, "a:")
		if !ok || pane == "" {
			return false
		}
		if bin := herdrBin(); bin != "" {
			_ = exec.Command(bin, "agent", "focus", pane).Run()
		}
		return true
	}
	runLivePanel(p, "While you were away", saved)
	if asked {
		markAwaySeen()
	}
}
