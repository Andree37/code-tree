package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// transcript writes a Claude Code transcript from (type, uuid, parent, text) entries.
// A "u" entry is a prompt, an "a" entry Claude's text answer, an "e" entry an edit of text (a file).
func transcript(t *testing.T, entries ...[4]string) string {
	t.Helper()
	var lines []string
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, e := range entries {
		ts = ts.Add(time.Minute)
		at := ts.Format(time.RFC3339Nano)
		switch e[0] {
		case "u":
			lines = append(lines, `{"type":"user","uuid":"`+e[1]+`","parentUuid":"`+e[2]+`","timestamp":"`+at+`","message":{"content":"`+e[3]+`"}}`)
		case "a":
			lines = append(lines, `{"type":"assistant","uuid":"`+e[1]+`","parentUuid":"`+e[2]+`","timestamp":"`+at+`","message":{"content":[{"type":"text","text":"`+e[3]+`"}]}}`)
		case "e":
			lines = append(lines, `{"type":"assistant","uuid":"`+e[1]+`","parentUuid":"`+e[2]+`","timestamp":"`+at+`","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"`+e[3]+`"}}]}}`)
		case "r": // a tool result, which is a user entry but not the human
			lines = append(lines, `{"type":"user","uuid":"`+e[1]+`","parentUuid":"`+e[2]+`","timestamp":"`+at+`","message":{"content":[{"type":"tool_result","content":"ok"}]}}`)
		}
	}
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Only what the human typed becomes a prompt; intercom messages count as theirs.
func TestReadPromptsKeepsOnlyTheHuman(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	lines := []string{
		`{"type":"user","uuid":"u1","message":{"content":"add an LRU cache"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/r/store/lru.go"}},{"type":"tool_use","name":"Read","input":{"file_path":"/r/README.md"}}]}}`,
		`{"type":"user","uuid":"c1","parentUuid":"a1","isCompactSummary":true,"message":{"content":"This session is being continued from a previous conversation..."}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"c1","message":{"content":[{"type":"text","text":"Done: the LRU cache is in store/lru.go"}]}}`,
		`{"type":"user","uuid":"s1","parentUuid":"a2","message":{"content":"/code-review max"}}`,
		`{"type":"user","uuid":"n1","parentUuid":"s1","message":{"content":"<task-notification>done</task-notification>"}}`,
		`{"type":"user","uuid":"u2","parentUuid":"n1","message":{"content":"[intercom] New message from human."}}`,
		`{"type":"attachment","attachment":{"hookEvent":"UserPromptSubmit","content":"[intercom] 1 new message(s)\nwhy LRU?"}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u2","message":{"content":[{"type":"text","text":"Because..."}]}}`,
		`{"type":"user","uuid":"x1","parentUuid":"a3","isSidechain":true,"message":{"content":"a subagent's prompt"}}`,
	}
	_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	ps := readPrompts(path)
	if len(ps) != 2 {
		for _, x := range ps {
			t.Logf("prompt: %q -> %q", x.text, x.reply)
		}
		t.Fatalf("got %d prompts, want 2 (the LRU request and the intercom message)", len(ps))
	}
	if !strings.Contains(ps[0].reply, "LRU cache is in store/lru.go") {
		t.Errorf("the prompt lost its reply: %q", ps[0].reply)
	}
	if len(ps[0].edited) != 1 || ps[0].edited[0] != "/r/store/lru.go" {
		t.Errorf("edited = %v, want only the edited file (not the one read)", ps[0].edited)
	}
	if !strings.Contains(ps[1].text, "why LRU?") {
		t.Errorf("the intercom message is missing from the prompt: %q", ps[1].text)
	}
	if ps[1].parent != "u1" {
		t.Errorf("the second prompt follows %q, want u1", ps[1].parent)
	}
}

// A rewind makes a branch: the new prompt follows the earlier one it went back to.
func TestReadPromptsBranchOnRewind(t *testing.T) {
	path := transcript(t,
		[4]string{"u", "u1", "", "build a parser"},
		[4]string{"a", "a1", "u1", "parser done"},
		[4]string{"u", "u2", "a1", "use recursive descent"},
		[4]string{"a", "a2", "u2", "switched"},
		[4]string{"u", "u3", "a1", "no wait, try a PEG instead"}, // rewound to after a1
		[4]string{"a", "a3", "u3", "PEG it is"},
	)
	ps := readPrompts(path)
	if len(ps) != 3 || ps[1].parent != "u1" || ps[2].parent != "u1" {
		t.Fatalf("parents: %+v", ps)
	}
}

func runWorker(t *testing.T, id, path string) string {
	t.Helper()
	updateConvo(id, func(st convoState) { st["complete"] = "" })
	mustCT(t, t.TempDir(), []string{"CT_HOME=" + os.Getenv("CT_HOME")}, "turn", "--session", id, "--transcript", path, "--cwd", "/r")
	return sessionTree(id)
}

// The worker files every prompt where the transcript says it goes; the model only titles it.
func TestWorkerBuildsTreeFromFacts(t *testing.T) {
	t.Setenv("CT_HOME", t.TempDir())
	path := transcript(t,
		[4]string{"u", "u1", "", "build a parser"},
		[4]string{"e", "e1", "u1", "/r/parse.go"},
		[4]string{"r", "r1", "e1", ""},
		[4]string{"a", "a1", "r1", "parser done. It handles numbers."},
		[4]string{"u", "u2", "a1", "use recursive descent"},
		[4]string{"a", "a2", "u2", "switched"},
		[4]string{"u", "u3", "a1", "try a PEG instead"},
		[4]string{"a", "a3", "u3", "PEG it is"},
	)
	tree := runWorker(t, "s1", path)
	g := load(tree)
	if len(g.IDs) != 3 {
		t.Fatalf("want 3 prompts, got %v", g.IDs)
	}
	p1, p2, p3 := g.Nodes["p001"], g.Nodes["p002"], g.Nodes["p003"]
	if p1 == nil || p2 == nil || p3 == nil {
		t.Fatalf("ids: %v", g.IDs)
	}
	if len(p2.Blocks) != 1 || p2.Blocks[0] != "p001" || len(p3.Blocks) != 1 || p3.Blocks[0] != "p001" {
		t.Fatalf("p2 under %v, p3 under %v: both should follow p001", p2.Blocks, p3.Blocks)
	}
	if p1.Title != "Stub title" || p1.Outcome != "Stub answer." {
		t.Fatalf("label: %q / %q", p1.Title, p1.Outcome)
	}
	if len(p1.Touches) != 1 || p1.Touches[0] != "parse.go" {
		t.Fatalf("edited files: %v", p1.Touches)
	}
	if you, claude := sections(p1.Body); you != "build a parser" || !strings.Contains(claude, "parser done") {
		t.Fatalf("body: you=%q claude=%q", you, claude)
	}
	if readConvo("s1")["current"] != "p003" {
		t.Fatalf("current = %q", readConvo("s1")["current"])
	}
	// running again adds nothing
	runWorker(t, "s1", path)
	if n := len(load(tree).IDs); n != 3 {
		t.Fatalf("second run made %d nodes", n)
	}
}

// + in the pane: the next prompt lands under the card it was pressed on.
func TestBranchFromPaneLandsUnderCard(t *testing.T) {
	t.Setenv("CT_HOME", t.TempDir())
	first := transcript(t,
		[4]string{"u", "u1", "", "build a parser"},
		[4]string{"a", "a1", "u1", "done"},
		[4]string{"u", "u2", "a1", "add errors"},
		[4]string{"a", "a2", "u2", "done"},
	)
	runWorker(t, "s1", first)
	updateConvo("s1", func(st convoState) { st["next-parent"] = "p001 0" })
	data, _ := os.ReadFile(first)
	more := `{"type":"user","uuid":"u3","parentUuid":"a2","timestamp":"2026-12-01T11:00:00Z","message":{"content":"New idea, branching off this point: a lexer"}}` + "\n" +
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","message":{"content":[{"type":"text","text":"ok"}]}}` + "\n"
	_ = os.WriteFile(first, append(data, more...), 0o644)
	g := load(runWorker(t, "s1", first))
	if b := g.Nodes["p003"].Blocks; len(b) != 1 || b[0] != "p001" {
		t.Fatalf("branch landed under %v, want p001", b)
	}
	if readConvo("s1")["next-parent"] != "" {
		t.Fatal("the branch point was not used up")
	}
}

// Claude's `ct here ask` during a turn lands on that turn's card; the next prompt answers it.
func TestHereAskThenAnswer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CT_HOME", home)
	env := []string{"CT_HOME=" + home, "CLAUDE_CODE_SESSION_ID=s1"}
	updateConvo("s1", func(st convoState) { st["busy"] = "now" })
	mustCT(t, t.TempDir(), env, "here", "ask", "Postgres or SQLite?")
	mustCT(t, t.TempDir(), env, "here", "decide", "no ORMs")
	path := transcript(t,
		[4]string{"u", "u1", "", "pick a database"},
		[4]string{"a", "a1", "u1", "Postgres or SQLite?"},
	)
	tree := runWorker(t, "s1", path)
	n := load(tree).Nodes["p001"]
	if n.Status != "needs-you" || n.Extra["question"] != "Postgres or SQLite?" || len(n.Decisions) != 1 {
		t.Fatalf("p001: status %q question %q decisions %v", n.Status, n.Extra["question"], n.Decisions)
	}
	out := mustCT(t, t.TempDir(), env, "here", "tree")
	if !strings.Contains(out, "waiting for you: Postgres or SQLite?") || !strings.Contains(out, "decided: no ORMs") {
		t.Fatalf("ct here tree:\n%s", out)
	}
	data, _ := os.ReadFile(path)
	more := `{"type":"user","uuid":"u2","parentUuid":"a1","message":{"content":"SQLite"}}` + "\n" +
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"content":[{"type":"text","text":"ok"}]}}` + "\n"
	_ = os.WriteFile(path, append(data, more...), 0o644)
	updateConvo("s1", func(st convoState) { delete(st, "busy") })
	runWorker(t, "s1", path)
	if st := load(tree).Nodes["p001"].Status; st != "open" {
		t.Fatalf("after your answer p001 is %q, want open", st)
	}
}

// A run of prompts stays in one column; only a branch indents.
func TestTreeRowsIndentOnlyBranches(t *testing.T) {
	g := &Graph{Nodes: map[string]*Node{}, Info: map[string]*Info{}}
	add := func(id, parent string) {
		n := &Node{ID: id, Title: id, Status: "open", Created: id, Extra: map[string]string{}}
		if parent != "" {
			n.Blocks = []string{parent}
		}
		g.Nodes[id], g.IDs = n, append(g.IDs, id)
	}
	add("p1", "")
	add("p2", "p1")
	add("p3", "p2")
	add("p4", "p2")
	add("p5", "p4")
	var got []string
	for _, r := range treeRows(g, nil) {
		got = append(got, r.prefix+r.id)
	}
	want := []string{"p1", "p2", "├─ p3", "╰─ p4", "   p5"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if rows := treeRows(g, map[string]bool{"p2": true}); len(rows) != 2 {
		t.Fatalf("folding p2 should hide its branches: %d rows", len(rows))
	}
}

// Helper Claudes must not look like the pane's agent or build trees of their own.
func TestHelperEnvIsClean(t *testing.T) {
	os.Setenv("HERDR_PANE_ID", "w1:p1")
	os.Setenv("IC_ID", "abc")
	os.Setenv("CLAUDE_CODE_SESSION_ID", "abc")
	defer os.Unsetenv("HERDR_PANE_ID")
	defer os.Unsetenv("IC_ID")
	defer os.Unsetenv("CLAUDE_CODE_SESSION_ID")
	env := strings.Join(helperEnv("CT_AGENT=x"), "\n")
	for _, bad := range []string{"HERDR_PANE_ID=", "IC_ID=abc", "CLAUDE_CODE_SESSION_ID="} {
		if strings.Contains(env, bad) {
			t.Errorf("helper env keeps %s", bad)
		}
	}
	for _, want := range []string{"CT_SKIP=1", "IC_SKIP=1", "CT_AGENT=x"} {
		if !strings.Contains(env, want) {
			t.Errorf("helper env lacks %s", want)
		}
	}
}

// Titles without a model skip images, paste wrappers and intercom headers.
func TestPlainTitle(t *testing.T) {
	for in, want := range map[string]string{
		"[Image #8] why is this still waiting for me?":                                 "why is this still waiting for me?",
		"<pasted_content id=\"350d\">\nswift mic.swift\n</pasted_content id=\"350d\">": "swift mic.swift",
		"[intercom] New message from intercom. It is shown with this prompt; read it":  "message from intercom",
		"\n\n  fix it all": "fix it all",
		"":                 "(no text)",
	} {
		if got := plainTitle(in); got != want {
			t.Errorf("plainTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// Your answers to Claude's question tool become decisions on that prompt, word for word.
func TestQuestionAnswersAreDecisions(t *testing.T) {
	t.Setenv("CT_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "t.jsonl")
	lines := []string{
		`{"type":"user","uuid":"u1","message":{"content":"redo the tree"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{}}]}}`,
		`{"type":"user","uuid":"r1","parentUuid":"a1","toolUseResult":{"questions":[],"answers":{"How should we redo it?":"Full rebuild (Recommended)"}},"message":{"content":[{"type":"tool_result","tool_use_id":"q1","content":"answered"}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"r1","message":{"content":[{"type":"text","text":"Rebuilding."}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a2","message":{"content":"<bash-input>ct install claude</bash-input>"}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u2","message":{"content":[{"type":"text","text":"ok"}]}}`,
	}
	_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	ps := readPrompts(path)
	if len(ps) != 2 || len(ps[0].decisions) != 1 || ps[0].decisions[0] != "How should we redo it? → Full rebuild" {
		t.Fatalf("prompts: %+v", ps)
	}
	if ps[1].text != "ran: ct install claude" {
		t.Fatalf("a ! command: %q", ps[1].text)
	}
	g := load(runWorker(t, "s1", path))
	if d := g.Nodes["p001"].Decisions; len(d) != 1 || d[0] != "How should we redo it? → Full rebuild" {
		t.Fatalf("decisions on p001: %v", d)
	}
	s := &seer{session: "s1", results: make(chan string, 4), w: 100, h: 30}
	t.Setenv("HERDR_TAB_ID", "")
	s.reload()
	s.key("D")
	if all := strings.Join(s.overlay, "\n"); !strings.Contains(all, "Full rebuild") {
		t.Fatalf("D overlay:\n%s", all)
	}
}
