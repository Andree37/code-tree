package main

// More of the conversation in the panel, all of it to read, nothing that talks
// to Claude: what each chapter changed (files, lines) and linked to, how long
// each turn took, how full Claude's context is, and what other sessions in this
// repo already decided.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------- files and links

// chapterFiles: the files a chapter's prompts edited (first seen first), and the
// lines they added and removed.
func chapterFiles(g *Graph, c panelChapter) (files []string, added, gone int) {
	seen := map[string]bool{}
	for _, pid := range c.ids {
		n := g.Nodes[pid]
		for _, f := range n.Touches {
			if !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
		}
		var a, b int
		if _, err := fmt.Sscanf(n.Extra["lines"], "+%d -%d", &a, &b); err == nil {
			added, gone = added+a, gone+b
		}
	}
	return files, added, gone
}

var urlRe = regexp.MustCompile(`(?:https?://|\bgithub\.com/)[^\s<>"'` + "`" + `)\]]+`)

// chapterLinks: the URLs said in a chapter, by you or Claude, first seen first.
func chapterLinks(g *Graph, c panelChapter) []string {
	seen := map[string]bool{}
	var out []string
	for _, pid := range c.ids {
		for _, u := range urlRe.FindAllString(g.Nodes[pid].Body, -1) {
			u = strings.TrimRight(u, ".,;:!?*_")
			if !strings.HasPrefix(u, "http") {
				u = "https://" + u
			}
			if !seen[u] && len(u) > len("https://x") {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

// chapterExtras: the lines under an open chapter's header: "✎ files" and
// "↗ links", each a toggle for its list.
func chapterExtras(id string, g *Graph, c panelChapter, open map[string]bool, w int) []string {
	var out []string
	files, added, gone := chapterFiles(g, c)
	if len(files) > 0 {
		arrow := "▸"
		if open["f."+c.first] {
			arrow = "▾"
		}
		line := fmt.Sprintf("  %s ✎ %s", arrow, plural(len(files), "file"))
		if added > 0 || gone > 0 {
			line += fmt.Sprintf(" +%d −%d", added, gone)
		}
		out = append(out, tag(pDim+cut(line, w-1)+pReset, "f:"+id+":"+c.first))
		if open["f."+c.first] {
			for i, f := range files {
				out = append(out, tag("      "+cutLeft(tildePath(f), w-7), "o:"+id+":"+c.first+"."+strconv.Itoa(i)))
			}
		}
	}
	if links := chapterLinks(g, c); len(links) > 0 {
		arrow := "▸"
		if open["l."+c.first] {
			arrow = "▾"
		}
		out = append(out, tag(pDim+cut(fmt.Sprintf("  %s ↗ %s", arrow, plural(len(links), "link")), w-1)+pReset, "l:"+id+":"+c.first))
		if open["l."+c.first] {
			for i, u := range links {
				out = append(out, tag("      "+cut(strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"), w-7),
					"u:"+id+":"+c.first+"."+strconv.Itoa(i)))
			}
		}
	}
	return out
}

// tildePath writes a path under your home as ~/…
func tildePath(f string) string {
	if h, err := os.UserHomeDir(); err == nil && h != "" && strings.HasPrefix(f, h+"/") {
		return "~" + f[len(h):]
	}
	return f
}

// cutLeft keeps the end of a path, where its name is.
func cutLeft(s string, n int) string {
	if visible(s) <= n || n < 2 {
		return cut(s, n)
	}
	r := []rune(s)
	for len(r) > 0 && textWidth(string(r)) > n-1 {
		r = r[1:]
	}
	return "…" + string(r)
}

// chapterByFirst finds a chapter by its first prompt.
func chapterByFirst(id, first string) (*Graph, panelChapter, bool) {
	g := load(sessionTree(id))
	cleanGraph(g)
	for _, c := range panelChapters(id, g) {
		if c.first == first {
			return g, c, true
		}
	}
	return g, panelChapter{}, false
}

// listItem resolves "first.i" to item i of a chapter's files or links (the
// index after the last dot: a node id may hold dots).
func listItem(id, ref string, files bool) string {
	cut := strings.LastIndex(ref, ".")
	if cut < 0 {
		return ""
	}
	first := ref[:cut]
	i, err := strconv.Atoi(ref[cut+1:])
	if err != nil || i < 0 {
		return ""
	}
	g, c, ok := chapterByFirst(id, first)
	if !ok {
		return ""
	}
	var items []string
	if files {
		items, _, _ = chapterFiles(g, c)
	} else {
		items = chapterLinks(g, c)
	}
	if i >= len(items) {
		return ""
	}
	return items[i]
}

// openFilePopup shows a file's history (lazygit filtered to it, else git log)
// in a herdr popup, in the session's repo.
func openFilePopup(id, file string) error {
	repo := readConvo(id)["repo"]
	if repo == "" {
		return fmt.Errorf("no repo for this session")
	}
	return herdrPopup("files", repo, "CT_FILE="+file)
}

func openURL(u string) error {
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return fmt.Errorf("not a web link")
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, u).Start()
}

// herdrPopup opens one of the herdr-ct plugin's panes as a popup.
func herdrPopup(entry, cwd string, env ...string) error {
	bin := os.Getenv("HERDR_BIN_PATH")
	if bin == "" {
		bin = "herdr"
	}
	args := []string{"plugin", "pane", "open", "--plugin", "andree37.ct", "--entrypoint", entry,
		"--placement", "popup", "--width", "90%", "--height", "90%", "--focus"}
	if cwd != "" {
		args = append(args, "--cwd", cwd)
	}
	for _, e := range env {
		args = append(args, "--env", e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(clean(string(out))); msg != "" {
			return fmt.Errorf("%s", firstLine(msg))
		}
		return err
	}
	return nil
}

// ---------------------------------------------------------------- time

// fmtTook: a turn's length, short ("40s", "4m", "1h20"); "" when unknown.
func fmtTook(secs string) string {
	s, err := strconv.Atoi(secs)
	if err != nil || s <= 0 {
		return ""
	}
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", (s+30)/60)
	default:
		return fmt.Sprintf("%dh%02d", s/3600, (s%3600)/60)
	}
}

// ---------------------------------------------------------------- context

// contextUse: how many tokens Claude's context holds after its last message,
// and the model, from the end of the session's transcript.
// It reads the last 256KB, and further back only when that holds no usage.
func contextUse(transcript string) (used int, model string) {
	for _, tail := range []int64{256 << 10, 4 << 20} {
		if used, model = contextUseTail(transcript, tail); used > 0 {
			return used, model
		}
	}
	return 0, ""
}

func contextUseTail(transcript string, tail int64) (used int, model string) {
	f, err := os.Open(transcript)
	if err != nil {
		return 0, ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > tail {
		_, _ = f.Seek(info.Size()-tail, io.SeekStart)
	}
	rd := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 && strings.Contains(string(line), `"usage"`) {
			var l struct {
				Type      string `json:"type"`
				Sidechain bool   `json:"isSidechain"`
				Message   struct {
					Model string `json:"model"`
					Usage struct {
						Input       int `json:"input_tokens"`
						CacheCreate int `json:"cache_creation_input_tokens"`
						CacheRead   int `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &l) == nil && l.Type == "assistant" && !l.Sidechain && l.Message.Model != "<synthetic>" {
				u := l.Message.Usage
				used, model = u.Input+u.CacheCreate+u.CacheRead, l.Message.Model
			}
		}
		if err != nil {
			return used, model
		}
	}
}

// contextWindow: CT_CONTEXT_WINDOW, else 200k for Haiku and 1M for the others.
func contextWindow(model string, used int) int {
	if n, err := strconv.Atoi(os.Getenv("CT_CONTEXT_WINDOW")); err == nil && n > 0 {
		return n
	}
	w := 1_000_000
	if strings.Contains(model, "haiku") {
		w = 200_000
	}
	return max(w, used)
}

// contextLine: "context ▰▰▰▱▱▱▱▱ 38% 380k/1M", or "" with no transcript yet.
func contextLine(id string, w int) string {
	used, model := contextUse(readConvo(id)["transcript"])
	if used <= 0 {
		return ""
	}
	win := contextWindow(model, used)
	pct := used * 100 / win
	bars := 8
	on := min(bars, (used*bars+win/2)/win)
	col := pDim
	switch {
	case pct >= 80:
		col = "\x1b[38;5;203m"
	case pct >= 60:
		col = pWait
	}
	line := fmt.Sprintf("context %s%s %d%% %s/%s", strings.Repeat("▰", on), strings.Repeat("▱", bars-on), pct, kTokens(used), kTokens(win))
	return col + cut(line, w-1) + pReset
}

func kTokens(n int) string {
	switch {
	case n >= 1_000_000 && n%1_000_000 == 0:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	default:
		return strconv.Itoa(n)
	}
}

// ---------------------------------------------------------------- earlier decisions

type pastDecision struct {
	text, session, prompt, when string
}

// earlierCache keeps the decisions read per session, by its tree's stamp, so
// a panel rebuild only reads the trees that changed.
var earlierCache = map[string]struct {
	stamp string
	decs  []pastDecision
}{}

// earlierDecisions: decisions from the other sessions in this session's repo,
// newest first, at most max.
func earlierDecisions(id string, max int) []pastDecision {
	repo := readConvo(id)["repo"]
	if repo == "" {
		return nil
	}
	var out []pastDecision
	entries, _ := os.ReadDir(filepath.Join(convoHome(), "sessions"))
	for _, e := range entries {
		sid := e.Name()
		if sid == id {
			continue
		}
		st := readConvo(sid)
		if st["current"] == "" || st["repo"] != repo {
			continue
		}
		stamp := panelSignature(sid)
		if c, ok := earlierCache[sid]; ok && c.stamp == stamp {
			out = append(out, c.decs...)
			continue
		}
		var decs []pastDecision
		g := load(filepath.Join(sessionDir(sid), treeDir))
		cleanGraph(g)
		for _, nid := range g.IDs {
			n := g.Nodes[nid]
			for _, d := range n.Decisions {
				decs = append(decs, pastDecision{text: d, session: sid, prompt: nid, when: n.Created})
			}
		}
		earlierCache[sid] = struct {
			stamp string
			decs  []pastDecision
		}{stamp, decs}
		out = append(out, decs...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].when > out[j].when })
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// earlierLines: the "Decided before in this repo" section, folded to its
// header until opened.
func earlierLines(id string, open map[string]bool, w int) []string {
	past := earlierDecisions(id, 15)
	if len(past) == 0 {
		return nil
	}
	arrow, col := "▸ ", pDim
	if open["d.earlier"] {
		arrow, col = "▾ ", pBold+pDec
	}
	out := []string{"", tag(col+cut(arrow+"Decided before in this repo", w-5)+" "+strconv.Itoa(len(past))+pReset, "d:"+id+":earlier")}
	if !open["d.earlier"] {
		return out
	}
	for _, d := range past {
		for i, l := range wrapText(d.text, w-4, 2) {
			lead := "  "
			if i == 0 {
				lead = "• "
			}
			out = append(out, tag(lead+l, "x:"+id+":"+d.session+"."+d.prompt))
		}
	}
	return out
}

// ---------------------------------------------------------------- search

// searchLines: the prompts whose title, words or decisions hold every word of
// q (any case), newest first, each with the line that matched.
func searchLines(id, q string, w int) []string {
	words := strings.Fields(strings.ToLower(q))
	if id == "" {
		return []string{pDim + "No Claude in this tab." + pReset}
	}
	if len(words) == 0 {
		return []string{pDim + "Type to search this conversation." + pReset}
	}
	g := load(sessionTree(id))
	cleanGraph(g)
	var out []string
	found := 0
	rows := treeRows(g, nil)
	for i := len(rows) - 1; i >= 0; i-- {
		n := g.Nodes[rows[i].id]
		if n == nil {
			continue
		}
		hay := strings.ToLower(n.Title + "\n" + n.Body + "\n" + strings.Join(n.Decisions, "\n"))
		all := true
		for _, wd := range words {
			if !strings.Contains(hay, wd) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		found++
		ref := "p:" + id + ":" + n.ID
		out = append(out, tag(pBold+"  "+cut(n.Title, w-3)+pReset, ref))
		if hit := matchLine(n, words); hit != "" && !strings.Contains(strings.ToLower(n.Title), words[0]) {
			out = append(out, tag(pDim+"    "+cut(hit, w-5)+pReset, ref))
		}
	}
	if len(out) == 0 {
		return []string{pDim + "Nothing matches." + pReset}
	}
	return append([]string{pDim + plural(found, "prompt") + " match" + pReset}, out...)
}

// matchLine: the line of a prompt's words or decisions holding the most of
// the words searched, trimmed to start a little before the first of them.
func matchLine(n *Node, words []string) string {
	best, bestN, at := "", 0, 0
	for _, l := range append(n.Decisions, strings.Split(n.Body, "\n")...) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "## ") {
			continue
		}
		low, hits, first := strings.ToLower(l), 0, -1
		for _, wd := range words {
			if i := strings.Index(low, wd); i >= 0 {
				hits++
				if first < 0 || i < first {
					first = i
				}
			}
		}
		if hits > bestN {
			best, bestN, at = l, hits, first
		}
	}
	// at indexes the lower-cased line, which some letters make longer or shorter
	for at > len(best) || (at > 0 && at < len(best) && !utf8.RuneStart(best[at])) {
		at--
	}
	if r := []rune(best[:at]); len(r) > 12 {
		best = "…" + string(r[len(r)-12:]) + best[at:]
	}
	return best
}
