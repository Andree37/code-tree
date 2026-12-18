package main

// The conversation tree: one per Claude session, built from facts, not guesses.
//
// Every prompt you send is a node. Its parent is the prompt it follows in the
// transcript: Claude Code links each message to the one before it, and a
// rewind or an edit links back to an earlier one, which makes a branch. When
// you branch off a card in the pane (+ or g), the next prompt goes under that
// card instead. A small model only writes each node's short title and a
// one-line answer; it never decides where anything goes.
//
// Claude marks what only it knows with `ct here`: a question it is waiting on
// you for, a decision later work must follow. Your next prompt answers a
// question.
//
// Nothing is written to the code repo. Plain text under ~/.local/state/code-tree:
//   sessions/<id>/convo         state: transcript, cwd, repo, agent, current, next-parent, busy, updated
//   sessions/<id>/pending       `ct here` calls made during a turn, applied when the turn's node exists
//   sessions/<id>/.tree/nodes   one node per prompt (ct's node format)

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const labelModel = "haiku"

func convoHome() string {
	if h := os.Getenv("CT_HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "code-tree")
}

func sessionDir(id string) string { return filepath.Join(convoHome(), "sessions", filepath.Base(id)) }

// sessionTree is a session's tree directory, created on demand.
func sessionTree(id string) string {
	t := filepath.Join(sessionDir(id), treeDir)
	_ = os.MkdirAll(filepath.Join(t, "nodes"), 0o755)
	return t
}

func repoRoot(cwd string) string {
	if out, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return cwd
}

// ---------------------------------------------------------------- session state

type convoState map[string]string

func readConvo(id string) convoState {
	st := convoState{}
	f, err := os.Open(filepath.Join(sessionDir(id), "convo"))
	if err != nil {
		return st
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " "); ok {
			st[k] = v
		}
	}
	return st
}

func (st convoState) save(id string) {
	keys := make([]string, 0, len(st))
	for k := range st {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s %s\n", k, oneLine(st[k]))
	}
	_ = os.MkdirAll(sessionDir(id), 0o755)
	p := filepath.Join(sessionDir(id), "convo")
	_ = os.WriteFile(p+".tmp", []byte(b.String()), 0o644)
	_ = os.Rename(p+".tmp", p)
}

// updateConvo changes a session's state from a fresh read, so the hooks, the
// worker and the pane never undo each other's writes.
func updateConvo(id string, change func(convoState)) {
	release := lockTree(sessionDir(id) + "/convo")
	defer release()
	st := readConvo(id)
	change(st)
	st.save(id)
}

// ---------------------------------------------------------------- transcript

// prompt is one thing the human said, and what came of it.
type prompt struct {
	uuid, parent string // parent: the uuid of the prompt this one follows ("" at the start)
	at           time.Time
	text, reply  string
	edited       []string      // files Claude wrote or edited in answer
	added, gone  int           // lines its edits added and removed
	busy         time.Duration // how long Claude worked on it (see readPrompts)
	last         time.Time     // the latest entry of its turn so far
	decisions    []string      // your answers to Claude's multiple-choice questions, as "question → answer"
}

// busyGap: the most one quiet stretch of Claude's counts toward a turn's busy
// time; toolGap: the most one tool run counts.
const (
	busyGap = 5 * time.Minute
	toolGap = 30 * time.Minute
)

// readPrompts pulls each human prompt out of a Claude Code transcript (JSONL),
// with the prompt it follows, Claude's text reply and the files it edited.
func readPrompts(path string) []prompt {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ps []prompt
	up := map[string]string{} // every entry's uuid -> the entry before it
	rd := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var l struct {
				Type          string `json:"type"`
				UUID          string `json:"uuid"`
				Parent        string `json:"parentUuid"`
				LogicalParent string `json:"logicalParentUuid"` // across a compaction
				Timestamp     string `json:"timestamp"`
				Sidechain     bool   `json:"isSidechain"`
				IsMeta        bool   `json:"isMeta"`
				Compact       bool   `json:"isCompactSummary"`          // a compaction summary, not the human
				Transcript    bool   `json:"isVisibleInTranscriptOnly"` // shown in the transcript, never typed
				Message       struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
				Attachment struct {
					HookEvent string `json:"hookEvent"`
					Content   string `json:"content"`
				} `json:"attachment"`
				ToolUseResult json.RawMessage `json:"toolUseResult"`
			}
			if json.Unmarshal(line, &l) == nil && !l.Sidechain {
				// a turn's busy time: the gaps between its entries. A tool's run
				// counts up to toolGap (tests, subagents), Claude's own steps up to
				// busyGap, and the time you took to answer its question not at all.
				result := l.Type == "user" && len(l.ToolUseResult) > 0
				if at, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil && (l.Type == "assistant" || result) && len(ps) > 0 {
					p := &ps[len(ps)-1]
					if !p.last.IsZero() && at.After(p.last) {
						switch gap := at.Sub(p.last); {
						case result && bytes.Contains(l.ToolUseResult, []byte(`"answers"`)): // you answering
						case result:
							p.busy += min(gap, toolGap)
						default:
							p.busy += min(gap, busyGap)
						}
					}
					if at.After(p.last) {
						p.last = at
					}
				}
				if l.UUID != "" {
					p := l.Parent
					if p == "" {
						p = l.LogicalParent
					}
					up[l.UUID] = p
				}
				switch {
				case l.IsMeta || l.Compact || l.Transcript:
				// an intercom message delivered with a prompt is part of what the human said
				case l.Attachment.HookEvent == "UserPromptSubmit" && strings.HasPrefix(l.Attachment.Content, "[intercom]") && len(ps) > 0:
					ps[len(ps)-1].text += "\n" + l.Attachment.Content
				case l.Type == "user" && len(l.ToolUseResult) > 0 && len(ps) > 0:
					// an edit's result: the lines it really changed (a rejected edit has none)
					a, g := patchLines(l.ToolUseResult)
					ps[len(ps)-1].added, ps[len(ps)-1].gone = ps[len(ps)-1].added+a, ps[len(ps)-1].gone+g
					// your answers to Claude's question tool are decisions, word for word
					var r struct {
						Answers map[string]string `json:"answers"`
					}
					if json.Unmarshal(l.ToolUseResult, &r) == nil {
						qs := make([]string, 0, len(r.Answers))
						for q := range r.Answers {
							qs = append(qs, q)
						}
						sort.Strings(qs)
						for _, q := range qs {
							a := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(r.Answers[q]), "(Recommended)"))
							if a != "" {
								ps[len(ps)-1].decisions = append(ps[len(ps)-1].decisions, clip(oneLine(q), 90, false)+" → "+oneLine(a))
							}
						}
					}
				case l.Type == "user":
					if t := userText(l.Message.Content); t != "" {
						at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
						ps = append(ps, prompt{uuid: l.UUID, parent: l.Parent, at: at, last: at, text: t})
					}
				case l.Type == "assistant" && len(ps) > 0:
					text, edited := assistantParts(l.Message.Content)
					last := &ps[len(ps)-1]
					if text != "" {
						last.reply = strings.TrimSpace(last.reply + "\n" + text)
					}
					for _, e := range edited {
						if !contains(last.edited, e) {
							last.edited = append(last.edited, e)
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	// each prompt's parent: the nearest earlier prompt up its chain of messages
	isPrompt := map[string]bool{}
	for _, p := range ps {
		isPrompt[p.uuid] = true
	}
	for i := range ps {
		at, found := ps[i].parent, false
		for steps := 0; at != "" && steps < 100000; steps++ {
			if isPrompt[at] {
				found = true
				break
			}
			at = up[at]
		}
		switch {
		case found:
			ps[i].parent = at
		case i > 0: // the chain is cut (an old compaction): it follows the prompt before it
			ps[i].parent = ps[i-1].uuid
		default:
			ps[i].parent = ""
		}
	}
	return ps
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func userText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return cleanPrompt(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, p.Text)
		case "tool_result":
			return "" // tool output, not the human
		}
	}
	return cleanPrompt(strings.Join(out, "\n"))
}

// cleanPrompt drops harness wrappers so only what the human typed remains.
func cleanPrompt(s string) string {
	if a, b := strings.Index(s, "<bash-input>"), strings.Index(s, "</bash-input>"); a >= 0 && b > a {
		return "ran: " + strings.TrimSpace(s[a+len("<bash-input>"):b]) // a ! command you ran in Claude
	}
	for _, tag := range []string{"system-reminder", "local-command-stdout", "local-command-caveat", "bash-stdout", "bash-stderr"} {
		for {
			a := strings.Index(s, "<"+tag)
			if a < 0 {
				break
			}
			b := strings.Index(s[a:], "</"+tag+">")
			if b < 0 {
				s = s[:a]
				break
			}
			s = s[:a] + s[a+b+len(tag)+3:]
		}
	}
	s = strings.TrimSpace(s)
	for _, notHuman := range []string{"<command-", "[Request interrupted", "Caveat:", "<task-notification>",
		"[SYSTEM NOTIFICATION", "This session is being continued from a previous conversation"} {
		if strings.HasPrefix(s, notHuman) {
			return ""
		}
	}
	// a slash command ("/code-review max") runs a tool; it is not something said
	if strings.HasPrefix(s, "/") && !strings.Contains(s, "\n") && len(strings.Fields(s)) <= 4 {
		return ""
	}
	return s
}

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// assistantParts: an assistant message's text and the files its edits touch.
func assistantParts(raw json.RawMessage) (string, []string) {
	var parts []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Text  string          `json:"text"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return "", nil
	}
	var text, files []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			text = append(text, p.Text)
		case "tool_use":
			if !editTools[p.Name] {
				continue
			}
			var in struct {
				FilePath     string `json:"file_path"`
				NotebookPath string `json:"notebook_path"`
			}
			if json.Unmarshal(p.Input, &in) == nil {
				for _, f := range []string{in.FilePath, in.NotebookPath} {
					if f != "" {
						files = append(files, f)
					}
				}
			}
		}
	}
	return strings.Join(text, "\n"), files
}

// patchLines: the lines an edit's tool result says it added and removed: its
// patch when it changed a file, all of its content when it created one.
func patchLines(raw json.RawMessage) (added, gone int) {
	var r struct {
		Type    string `json:"type"`
		Content string `json:"content"`
		Patch   []struct {
			Lines []string `json:"lines"`
		} `json:"structuredPatch"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return 0, 0
	}
	for _, h := range r.Patch {
		for _, l := range h.Lines {
			switch {
			case strings.HasPrefix(l, "+"):
				added++
			case strings.HasPrefix(l, "-"):
				gone++
			}
		}
	}
	if len(r.Patch) == 0 && r.Type == "create" {
		added = lineCount(r.Content)
	}
	return added, gone
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func clip(s string, n int, keepEnd bool) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if keepEnd {
		return "…" + string(r[len(r)-n:])
	}
	return string(r[:n]) + "…"
}

// ---------------------------------------------------------------- labels

// labelPrompt asks the small model for a node's title and one-line answer. This is
// the only thing a model decides, and a wrong label is visible and harmless.
func labelPrompt(p prompt, chapter, cwd string) (title, answer, decision, newChapter string) {
	ctx := "This is the first prompt of the conversation."
	if chapter != "" {
		ctx = "The conversation so far is in a chapter about: " + chapter
	}
	in := fmt.Sprintf(`%s
A developer said this to a coding agent:
<said>
%s
</said>
The agent answered (possibly cut short):
<answer>
%s
</answer>
Reply with exactly four lines and nothing else:
title: what the developer asked or wanted, at most 6 words, no quotes
answer: one plain sentence saying what the agent answered or did
decision: a choice the developer made or approved here that later work must follow, in one short sentence, or none
chapter: same (it continues that chapter) or new: <the new topic, at most 5 words>
`, ctx, clip(p.text, 3000, false), clip(p.reply, 3000, true))
	out, err := askModel(labelModel, in, cwd)
	if err == nil {
		for _, l := range strings.Split(out, "\n") {
			k, v, ok := strings.Cut(l, ":")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), "\"'`*")
			switch strings.ToLower(strings.Trim(strings.TrimSpace(k), "*-_ ")) {
			case "title":
				title = v
			case "answer":
				answer = v
			case "decision":
				if d := strings.ToLower(strings.Trim(v, ". ")); d != "none" && d != "" && d != "n/a" {
					decision = v
				}
			case "chapter":
				if rest, ok := strings.CutPrefix(strings.ToLower(v), "new"); ok {
					newChapter = strings.TrimSpace(strings.TrimLeft(v[len(v)-len(rest):], ":- "))
					if newChapter == "" {
						newChapter = "(new topic)"
					}
				}
			}
		}
	}
	if title == "" {
		title = plainTitle(p.text)
	}
	if answer == "" {
		answer = firstSentence(p.reply)
	}
	if chapter == "" && newChapter == "" {
		newChapter = title // the first prompt opens the first chapter
	}
	return clip(oneLine(title), 70, false), clip(oneLine(answer), 240, false), clip(oneLine(decision), 200, false), clip(oneLine(newChapter), 50, false)
}

// plainTitle is a title without a model: the start of the first line that
// says something, without image markers, paste wrappers or intercom headers.
func plainTitle(text string) string {
	text = imageRef.ReplaceAllString(text, "")
	text = pasteTag.ReplaceAllString(text, "")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if m := icHeader.FindStringSubmatch(line); m != nil {
			return "message from " + strings.TrimSpace(m[1])
		}
		if line != "" && !strings.HasPrefix(line, "— from ") && !strings.HasPrefix(line, "→ ") {
			return clip(line, 60, false)
		}
	}
	return "(no text)"
}

var (
	imageRef = regexp.MustCompile(`\[Image #\d+\]\s*`)
	pasteTag = regexp.MustCompile(`</?pasted_content[^>]*>`)
	icHeader = regexp.MustCompile(`^\[intercom\] (?:New message from|\d+ new message\(s\) for you \()([^.)]+)`)
)

func firstSentence(s string) string {
	var keep []string // prose only: no tables, headings, rules or code fences
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "|") || strings.HasPrefix(t, "```") || strings.Trim(t, "-*_ ") == "" {
			continue
		}
		keep = append(keep, strings.TrimLeft(t, "#>-* "))
	}
	s = strings.NewReplacer("**", "", "__", "").Replace(oneLine(strings.Join(keep, " ")))
	for _, end := range []string{". ", "? ", "! "} {
		if k := strings.Index(s, end); k > 0 && k < 240 {
			return s[:k+1]
		}
	}
	return clip(s, 200, false)
}

// askModel runs a one-shot claude -p with the given model.
func askModel(model, prompt, cwd string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "-p", "--model", model)
	cmd.Stdin = strings.NewReader(prompt)
	if info, err := os.Stat(cwd); err == nil && info.IsDir() { // a folder since removed must not stop the label
		cmd.Dir = cwd
	}
	cmd.Env = helperEnv()
	var out []byte
	err := runGroup(cmd, func() error { var e error; out, e = cmd.Output(); return e })
	return string(out), err
}

// ---------------------------------------------------------------- worker

// labelRecent: only this many of the newest prompts get a model label in one
// run; older ones (a first backfill of a long session) get plain titles.
const labelRecent = 200

// cmdTurn adds every finished prompt of a session that is not in its tree yet.
// One worker per session at a time; a second one just leaves.
func cmdTurn(a *Args) {
	id, path, cwd := a.Get("session", ""), a.Get("transcript", ""), a.Get("cwd", "")
	if id == "" || path == "" {
		die("usage: ct turn --session ID --transcript PATH [--cwd DIR]")
	}
	_ = os.MkdirAll(sessionDir(id), 0o755)
	lock := filepath.Join(sessionDir(id), "lock")
	if f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprint(f, os.Getpid())
		f.Close()
	} else if data, _ := os.ReadFile(lock); pidAlive(string(data)) {
		return
	} else {
		_ = os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	defer os.Remove(lock)

	st := readConvo(id)
	if cwd == "" {
		cwd = st["cwd"]
	}
	root := repoRoot(cwd)
	agent := st["agent"]
	if agent == "" {
		agent = icNameFor(id)
	}
	updateConvo(id, func(st convoState) {
		st["transcript"], st["cwd"], st["repo"], st["agent"] = path, cwd, root, agent
	})
	tree := sessionTree(id)
	if _, ok := readChapters(id); !ok && len(load(tree).IDs) > 1 {
		segment(id, tree, cwd) // a tree from before chapters: cut it into chapters once
	}
	for {
		ps := readPrompts(path)
		complete, err := strconv.Atoi(readConvo(id)["complete"])
		if err != nil || complete > len(ps) {
			complete = len(ps)
		}
		g := load(tree)
		have := map[string]string{} // transcript uuid -> node id
		for _, nid := range g.IDs {
			if u := g.Nodes[nid].Extra["uuid"]; u != "" {
				have[u] = nid
			}
		}
		var todo []int
		for i := 0; i < complete; i++ {
			if have[ps[i].uuid] == "" && ps[i].uuid != "" {
				todo = append(todo, i)
			}
		}
		if len(todo) == 0 {
			break
		}
		i := todo[0]
		p := ps[i]
		chs, _ := readChapters(id)
		current := ""
		if len(chs) > 0 {
			current = chs[len(chs)-1].title
		}
		var title, answer, decision, newChapter string
		if len(todo) <= labelRecent && strings.TrimSpace(p.reply) != "" {
			title, answer, decision, newChapter = labelPrompt(p, current, cwd)
			if decision != "" {
				p.decisions = append(p.decisions, decision)
			}
		} else {
			title, answer = plainTitle(p.text), firstSentence(p.reply)
			if current == "" {
				newChapter = title
			}
		}
		last := i == complete-1
		nid := addPromptNode(id, tree, p, have[p.parent], title, answer, agent, root, last)
		if newChapter != "" && nid != "" {
			addChapter(id, nid, newChapter)
		}
	}
	backfillTurns(tree, readPrompts(path))
	nameTab(id)
}

// turnStats versions how busy and lines are counted: a node with another (or
// none) is counted again from the transcript.
const turnStats = "2"

// setTurnStats keeps a prompt's busy time and line counts on its node.
func setTurnStats(n *Node, p prompt) {
	n.Extra["turn"] = turnStats
	n.Extra["busy"] = strconv.Itoa(int(p.busy.Seconds()))
	delete(n.Extra, "lines")
	if p.added > 0 || p.gone > 0 {
		n.Extra["lines"] = fmt.Sprintf("+%d -%d", p.added, p.gone)
	}
}

// backfillTurns counts busy time and lines for prompt nodes that have none, or
// were counted the old way, from the transcript.
func backfillTurns(tree string, ps []prompt) {
	release := lockTree(tree)
	defer release()
	g := load(tree)
	byUUID := map[string]prompt{}
	for _, p := range ps {
		byUUID[p.uuid] = p
	}
	var changed []*Node
	for _, nid := range g.IDs {
		n := g.Nodes[nid]
		p, ok := byUUID[n.Extra["uuid"]]
		if !ok || n.Extra["turn"] == turnStats {
			continue
		}
		setTurnStats(n, p)
		changed = append(changed, n)
	}
	if len(changed) > 0 {
		g.mutate(changed...)
	}
}

// addPromptNode writes one prompt's node. last: it is the newest finished
// prompt, so `ct here` calls made during its turn belong to it.
func addPromptNode(id, tree string, p prompt, parent, title, answer, agent, root string, last bool) string {
	release := lockTree(tree)
	defer release()
	g := load(tree)
	st := readConvo(id)
	// a branch from the pane: the first prompt sent after it goes under that card
	if np, when, ok := strings.Cut(st["next-parent"], " "); ok && g.Nodes[np] != nil {
		if t, err := strconv.ParseInt(when, 10, 64); err == nil && !p.at.IsZero() && p.at.Unix() >= t-2 {
			parent = np
			updateConvo(id, func(st convoState) { delete(st, "next-parent") })
		}
	}
	nid := fmt.Sprintf("p%03d", len(g.IDs)+1)
	for k := len(g.IDs) + 2; g.Nodes[nid] != nil || nodeFileExists(g.Dir, nid); k++ {
		nid = fmt.Sprintf("p%03d", k)
	}
	n := &Node{ID: nid, Title: title, Mode: "discuss", Agent: agent, Status: "open", Outcome: answer,
		Created: now(), Extra: map[string]string{"uuid": p.uuid}}
	if !p.at.IsZero() {
		n.Created = p.at.Local().Format("2006-01-02 15:04:05")
	}
	if parent != "" && g.Nodes[parent] != nil {
		n.Blocks = []string{parent}
	}
	for _, f := range p.edited {
		if rel, err := filepath.Rel(root, f); err == nil && !strings.HasPrefix(rel, "..") {
			f = filepath.ToSlash(rel)
		}
		if strings.IndexFunc(f, isControl) < 0 && !strings.Contains(f, ",") { // a list value is comma-separated
			n.Touches = append(n.Touches, f)
		}
	}
	setTurnStats(n, p)
	for _, d := range p.decisions {
		if !contains(n.Decisions, d) {
			n.Decisions = append(n.Decisions, d)
		}
	}
	n.Body = "\n## You\n\n" + strings.TrimSpace(p.text) + "\n\n## Claude\n\n" + clip(strings.TrimSpace(p.reply), 6000, false) + "\n\n## Log\n"
	changed := []*Node{n}
	if pn := g.Nodes[parent]; pn != nil && pn.Status == "needs-you" {
		pn.Status = "open" // your next prompt under it answers it
		appendLog(pn, "you answered: "+clip(oneLine(p.text), 200, false), "human")
		changed = append(changed, pn)
	}
	g.Nodes[nid], g.IDs = n, append(g.IDs, nid)
	if last {
		applyPending(id, n)
	}
	g.mutate(changed...)
	updateConvo(id, func(st convoState) {
		st["current"], st["updated"] = nid, now()
	})
	return nid
}

// ---------------------------------------------------------------- chapters

// A chapter is a run of prompts about one topic, in reading order. The file
// sessions/<id>/chapters has one line per chapter: the id of its first prompt
// and its title. A model only says where a chapter starts; nothing moves.
type chapter struct{ first, title string }

func readChapters(id string) ([]chapter, bool) {
	data, err := os.ReadFile(filepath.Join(sessionDir(id), "chapters"))
	if err != nil {
		return nil, false
	}
	var out []chapter
	for _, l := range strings.Split(string(data), "\n") {
		if first, title, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			out = append(out, chapter{first, strings.TrimSpace(title)})
		}
	}
	return out, true
}

func writeChapters(id string, chs []chapter) {
	var b strings.Builder
	for _, c := range chs {
		fmt.Fprintf(&b, "%s %s\n", c.first, oneLine(c.title))
	}
	_ = writeAtomic(filepath.Join(sessionDir(id), "chapters"), []byte(b.String()))
}

func addChapter(id, first, title string) {
	chs, _ := readChapters(id)
	for _, c := range chs {
		if c.first == first {
			return
		}
	}
	writeChapters(id, append(chs, chapter{first, title}))
}

// segment cuts a whole tree into chapters with one model call, for sessions
// that were built before chapters existed (or `ct chapters --redo`).
func segment(id, tree, cwd string) {
	g := load(tree)
	rows := treeRows(g, nil)
	if len(rows) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString(`Below are the prompts of one conversation between a developer and a coding agent, in order
(id | what the developer asked | what the agent did). Group consecutive prompts into chapters by topic,
so the developer can follow the conversation at a glance: a chapter changes when the subject changes,
not for every prompt. A long conversation usually has between 4 and 15 chapters.
Reply with one line per chapter and nothing else: <id of its first prompt> | <chapter title, at most 5 words>

`)
	for _, r := range rows {
		n := g.Nodes[r.id]
		fmt.Fprintf(&b, "%s | %s | %s\n", n.ID, n.Title, clip(n.Outcome, 100, false))
	}
	out, err := askModel("sonnet", b.String(), cwd)
	var chs []chapter
	if err == nil {
		order := map[string]int{}
		for i, r := range rows {
			order[r.id] = i
		}
		last := -1
		for _, l := range strings.Split(out, "\n") {
			first, title, ok := strings.Cut(l, "|")
			first = strings.Trim(strings.TrimSpace(first), "`*-. ")
			k, known := order[first]
			if !ok || !known || k <= last {
				continue // only cuts that move forward through prompts that exist
			}
			chs, last = append(chs, chapter{first, clip(oneLine(strings.Trim(strings.TrimSpace(title), "\"'`*")), 50, false)}), k
		}
	}
	if len(chs) == 0 || chs[0].first != rows[0].id {
		chs = append([]chapter{{rows[0].id, g.Nodes[rows[0].id].Title}}, chs...)
	}
	writeChapters(id, chs)
}

// ---------------------------------------------------------------- ct here

// hereSession is the Claude session a `ct here` call comes from.
func hereSession(a *Args) string {
	for _, v := range []string{a.Get("session", ""), os.Getenv("CLAUDE_CODE_SESSION_ID"), os.Getenv("IC_ID")} {
		if v != "" && filepath.Base(v) == v {
			return v
		}
	}
	return ""
}

// cmdHere lets Claude mark what only it knows on the card for this turn:
//
//	ct here ask "QUESTION"   it stopped and is waiting for your answer
//	ct here decide "TEXT"     a decision later work must follow
//	ct here done              this point is settled
//	ct here tree              print the whole tree (to read it)
func cmdHere(a *Args) {
	id := hereSession(a)
	if id == "" {
		die("no Claude session here (run it from Claude, or pass --session ID)")
	}
	if len(a.Pos) == 0 {
		die("usage: ct here ask QUESTION | decide TEXT | done | tree")
	}
	text := strings.TrimSpace(strings.Join(a.Pos[1:], " "))
	switch op := a.Pos[0]; op {
	case "tree":
		printTree(load(sessionTree(id)), readConvo(id)["current"])
		return
	case "ask", "decide":
		if text == "" {
			die("ct here %s needs the text", op)
		}
		fallthrough
	case "done":
		// during a turn the card does not exist yet: keep the call until it does
		f, err := os.OpenFile(filepath.Join(sessionDir(id), "pending"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			die("%v", err)
		}
		fmt.Fprintf(f, "%s %s\n", op, oneLine(text))
		f.Close()
		if readConvo(id)["busy"] == "" { // between turns: it is about the newest card
			tree := sessionTree(id)
			release := lockTree(tree)
			g := load(tree)
			if n := g.Nodes[readConvo(id)["current"]]; n != nil {
				applyPending(id, n)
				g.mutate(n)
			}
			release()
		}
		fmt.Println("noted")
	default:
		die("unknown: ct here %s (ask, decide, done, tree)", op)
	}
}

// applyPending puts the session's queued `ct here` calls on n and clears them.
func applyPending(id string, n *Node) {
	p := filepath.Join(sessionDir(id), "pending")
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	_ = os.Remove(p)
	for _, l := range strings.Split(string(data), "\n") {
		op, text, _ := strings.Cut(l, " ")
		switch op {
		case "ask":
			n.Status = "needs-you"
			n.Extra["question"] = text
			appendLog(n, "QUESTION: "+text, "claude")
		case "decide":
			if !contains(n.Decisions, text) {
				n.Decisions = append(n.Decisions, text)
			}
			appendLog(n, "decided: "+text, "claude")
		case "done":
			n.Status = "done"
			appendLog(n, "settled", "claude")
		}
	}
}

// printTree writes the tree as an indented list, for Claude or a shell.
func printTree(g *Graph, current string) {
	rows := treeRows(g, nil)
	if len(rows) == 0 {
		fmt.Println("(no prompts yet)")
		return
	}
	chs, _ := readChapters(filepath.Base(filepath.Dir(g.Dir)))
	titles := map[string]string{}
	for _, c := range chs {
		titles[c.first] = c.title
	}
	for _, r := range rows {
		if t, ok := titles[r.id]; ok {
			fmt.Printf("\n## %s\n", t)
		}
		n := g.Nodes[r.id]
		mark := " "
		switch {
		case r.id == current:
			mark = "●"
		case n.Status == "needs-you":
			mark = "?"
		case n.Status == "done":
			mark = "✓"
		}
		fmt.Printf("%s %s %s  %s\n", r.prefix, mark, n.ID, n.Title)
		if n.Status == "needs-you" && n.Extra["question"] != "" {
			fmt.Printf("%s     waiting for you: %s\n", r.cont, n.Extra["question"])
		}
		for _, d := range n.Decisions {
			fmt.Printf("%s     decided: %s\n", r.cont, d)
		}
	}
}

// treeRow is one line of a tree drawn as an indented list. A run of prompts
// that just follow each other stays at one depth; only a real branch indents.
type treeRow struct {
	id           string
	prefix, cont string // the tree drawing before the node, and below it for detail lines
	depth        int
	kids         int // children, for the fold marker
}

// treeRows lists the nodes in reading order. folded nodes hide what is below them.
func treeRows(g *Graph, folded map[string]bool) []treeRow {
	g.compute()
	var roots []string
	for _, id := range g.IDs {
		if len(g.Info[id].Parents) == 0 {
			roots = append(roots, id)
		}
	}
	sortByCreated(g, roots)
	var rows []treeRow
	seen := map[string]bool{}
	var walk func(id, lead string, depth int, branch string)
	walk = func(id, lead string, depth int, branch string) {
		for id != "" && !seen[id] {
			seen[id] = true
			kids := append([]string{}, g.Info[id].Children...)
			sortByCreated(g, kids)
			prefix, cont := lead+branch, lead
			if branch == "├─ " {
				cont = lead + "│  "
			} else if branch == "╰─ " {
				cont = lead + "   "
			}
			rows = append(rows, treeRow{id: id, prefix: prefix, cont: cont, depth: depth, kids: len(kids)})
			if folded[id] || len(kids) == 0 {
				return
			}
			if len(kids) == 1 { // the conversation just goes on
				id, lead, branch = kids[0], cont, ""
				continue
			}
			for k, c := range kids {
				b := "├─ "
				if k == len(kids)-1 {
					b = "╰─ "
				}
				walk(c, cont, depth+1, b)
			}
			return
		}
	}
	for _, r := range roots {
		walk(r, "", 0, "")
	}
	return rows
}

func sortByCreated(g *Graph, ids []string) {
	sort.SliceStable(ids, func(i, j int) bool {
		a, b := g.Nodes[ids[i]], g.Nodes[ids[j]]
		if a.Created != b.Created {
			return a.Created < b.Created
		}
		return a.ID < b.ID
	})
}

func pidAlive(s string) bool {
	pid, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// icNameFor is the session's intercom name, read from intercom's plain state.
func icNameFor(id string) string {
	if s := icSession(id); s["name"] != "" {
		return s["name"]
	}
	return "claude"
}

func icHome() string {
	if h := os.Getenv("IC_HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "intercom")
}

func icSession(id string) map[string]string {
	kv := map[string]string{}
	data, err := os.ReadFile(filepath.Join(icHome(), "sessions", filepath.Base(id)))
	if err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(l, " "); ok {
				kv[k] = v
			}
		}
	}
	return kv
}

// ---------------------------------------------------------------- hooks

// hereHelp is told to Claude once per session, with its first prompt.
const hereHelp = `[code-tree] The developer watches this conversation as a tree: each prompt is a card.
Mark what only you know on the card for this turn:
- when you stop because you need the developer's answer or choice, run ` + "`ct here ask \"<the question>\"`" + ` first
- when a decision is made that later work must follow, run ` + "`ct here decide \"<the decision>\"`" + `
` + "`ct here tree`" + ` prints the whole tree if you need to see where you are.`

// cmdHook is Claude Code's entry: "prompt" marks the session busy, "stop"
// starts a worker for the finished turn, "end" clears the busy mark. All
// return at once.
func cmdHook(a *Args) {
	if os.Getenv("CT_SKIP") == "1" || len(a.Pos) == 0 {
		return
	}
	var in struct {
		SessionID      string `json:"session_id"`
		TranscriptPath string `json:"transcript_path"`
		Cwd            string `json:"cwd"`
		Reason         string `json:"reason"`
	}
	data, _ := io.ReadAll(os.Stdin)
	if json.Unmarshal(data, &in) != nil || in.SessionID == "" || filepath.Base(in.SessionID) != in.SessionID {
		return
	}
	switch a.Pos[0] {
	case "prompt":
		told := false
		updateConvo(in.SessionID, func(st convoState) {
			st["busy"], st["cwd"] = now(), in.Cwd
			if in.TranscriptPath != "" {
				st["transcript"] = in.TranscriptPath
			}
			told = st["told"] != ""
			st["told"] = "1"
		})
		if !told {
			fmt.Println(hereHelp) // a UserPromptSubmit hook's output reaches Claude with the prompt
		}
	case "end":
		updateConvo(in.SessionID, func(st convoState) { delete(st, "busy") })
		closeTab(in.SessionID, in.Reason)
	case "stop":
		// the turn just ended: every prompt in the transcript so far is finished
		complete := strconv.Itoa(len(readPrompts(in.TranscriptPath)))
		updateConvo(in.SessionID, func(st convoState) {
			delete(st, "busy")
			st["complete"] = complete
		})
		exe, err := os.Executable()
		if err != nil {
			return
		}
		logf, _ := os.OpenFile(filepath.Join(sessionDir(in.SessionID), "worker.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		cmd := exec.Command(exe, "turn", "--session", in.SessionID, "--transcript", in.TranscriptPath, "--cwd", in.Cwd)
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		_ = cmd.Start()
	}
}

// ---------------------------------------------------------------- install

const installFilter = `
def ct_entry($cmd): {hooks: [{type: "command", command: $cmd, timeout: 10}]};
.hooks //= {}
| reduce $evs[] as $e (.;
    .hooks[$e.event] = (
      (.hooks[$e.event] // [])
      | map(.hooks |= map(select((.command // "") | test("(^|/)ct'? hook ") | not)))
      | map(select((.hooks | length) > 0))
    ) + [ct_entry($e.cmd)]
  )`

func cmdInstall(a *Args) {
	if len(a.Pos) == 0 || a.Pos[0] != "claude" {
		die("usage: ct install claude")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		die("needs jq (brew install jq)")
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil || strings.Contains(exe, "go-build") {
		die("run an installed ct (go install ./cmd/ct), not `go run`")
	}
	if strings.ContainsFunc(exe, func(r rune) bool { // the hook command runs in a shell
		return !(r == '/' || r == '.' || r == '_' || r == '-' || r == '+' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		exe = shellQuote(exe)
	}
	h, _ := os.UserHomeDir()
	path := filepath.Join(h, ".claude", "settings.json")
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // a settings.json linked from dotfiles stays a link; its target is updated
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		data = []byte("{}")
	} else if err != nil {
		die("%v", err)
	}
	backup := fmt.Sprintf("%s.bak-ct-%s", path, time.Now().Format("20060102-150405"))
	if err := os.WriteFile(backup, data, 0o644); err != nil {
		die("%v", err)
	}
	evs := fmt.Sprintf(`[{"event":"UserPromptSubmit","cmd":%q},{"event":"Stop","cmd":%q},{"event":"SessionEnd","cmd":%q}]`, exe+" hook prompt", exe+" hook stop", exe+" hook end")
	cmd := exec.Command("jq", "--argjson", "evs", evs, installFilter)
	cmd.Stdin = strings.NewReader(string(data))
	out, err := cmd.Output()
	if err != nil {
		die("jq failed: %v", err)
	}
	if err := os.WriteFile(path+".tmp", out, 0o644); err != nil {
		die("%v", err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		die("%v", err)
	}
	fmt.Printf("added ct hooks to %s (backup: %s)\nEvery Claude session now keeps its conversation tree.\n", path, backup)
}

// cmdSessions lists sessions with a tree, newest first.
func cmdSessions(a *Args) {
	for _, s := range listSessions("") {
		fmt.Printf("%s  %-16s %s  %3d prompts  %s\n", short(s.id), s.agent, s.updated, s.prompts, filepath.Base(s.repo))
	}
}

type sessionInfo struct {
	id, agent, updated, repo string
	prompts, waiting         int
}

// listSessions lists sessions with a tree, newest first; only this repo's when repo is set.
func listSessions(repo string) []sessionInfo {
	entries, _ := os.ReadDir(filepath.Join(convoHome(), "sessions"))
	var out []sessionInfo
	for _, e := range entries {
		st := readConvo(e.Name())
		if st["current"] == "" || (repo != "" && st["repo"] != repo) {
			continue
		}
		s := sessionInfo{id: e.Name(), agent: st["agent"], updated: st["updated"], repo: st["repo"]}
		g := load(filepath.Join(sessionDir(e.Name()), treeDir))
		s.prompts = len(g.IDs)
		for _, n := range g.Nodes {
			if n.Status == "needs-you" {
				s.waiting++
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].updated > out[j].updated })
	return out
}

// closeTab closes the herdr tab of a Claude session that just exited, so its
// tree pane goes with it. Off by default: quitting Claude leaves the tab and its
// shell. CT_CLOSE_TAB=1 turns it on. /clear and /resume end a session inside
// the same Claude, so those always keep the tab.
//
// It only ever closes a tab whose pane herdr reports as running this very
// session, so a stray "session ended" from any other process (a helper, a
// child that inherited the pane's environment) can never close a tab.
// Every decision is logged to tabclose.log.
func closeTab(session, reason string) {
	logf := func(format string, a ...any) {
		f, err := os.OpenFile(filepath.Join(convoHome(), "tabclose.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%s session=%s reason=%s pane=%s ppid=%d: %s\n", now(), short(session), reason,
				os.Getenv("HERDR_PANE_ID"), os.Getppid(), fmt.Sprintf(format, a...))
			f.Close()
		}
	}
	if os.Getenv("CT_CLOSE_TAB") != "1" {
		return
	}
	if reason == "clear" || reason == "resume" {
		logf("kept: %s", reason)
		return
	}
	bin, pane := herdrBin(), os.Getenv("HERDR_PANE_ID")
	if bin == "" || pane == "" {
		logf("kept: not in herdr")
		return
	}
	out, err := exec.Command(bin, "pane", "get", pane).Output()
	if err != nil {
		logf("kept: pane lookup failed")
		return
	}
	var res struct {
		Result struct {
			Pane struct {
				TabID        string `json:"tab_id"`
				AgentSession struct {
					Value string `json:"value"`
				} `json:"agent_session"`
			} `json:"pane"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &res) != nil || res.Result.Pane.TabID == "" {
		logf("kept: no tab for pane")
		return
	}
	if res.Result.Pane.AgentSession.Value != session {
		logf("kept: pane runs session %q, not this one", short(res.Result.Pane.AgentSession.Value))
		return
	}
	logf("closing tab %s", res.Result.Pane.TabID)
	// after Claude has finished exiting
	cmd := exec.Command("sh", "-c", `sleep 1; exec "$0" tab close "$1"`, bin, res.Result.Pane.TabID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = cmd.Start()
}

// helperEnv is the environment for a helper `claude -p` (labels, node chats):
// it must not build a conversation tree of its own, join intercom, or look
// like the agent of the herdr pane it was started from.
func helperEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "HERDR_") || k == "IC_ID" || k == "CLAUDECODE" || k == "CLAUDE_CODE_SESSION_ID" {
			continue
		}
		env = append(env, kv)
	}
	return append(append(env, "CT_SKIP=1", "IC_SKIP=1"), extra...)
}
