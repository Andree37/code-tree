package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPatchLines(t *testing.T) {
	edit := `{"filePath":"/r/x.go","structuredPatch":[{"lines":[" a","-b","+c","+d"]},{"lines":["-e"]}]}`
	if a, g := patchLines([]byte(edit)); a != 2 || g != 2 {
		t.Fatalf("edit: +%d -%d", a, g)
	}
	if a, g := patchLines([]byte(`{"type":"create","content":"one\ntwo\n"}`)); a != 2 || g != 0 {
		t.Fatalf("create: +%d -%d", a, g)
	}
	if a, g := patchLines([]byte(`{"answers":{"q":"a"}}`)); a != 0 || g != 0 {
		t.Fatal("not an edit")
	}
	if lineCount("") != 0 || lineCount("x\n") != 1 || lineCount("x\ny") != 2 {
		t.Fatal("lineCount")
	}
}

// A turn's busy time: Claude's steps (at most busyGap each), tool runs (at
// most toolGap), never the time you took to answer its question. Lines come
// from the edits' results.
func TestBusyTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	at := func(m int) string {
		return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Add(time.Duration(m) * time.Minute).Format(time.RFC3339Nano)
	}
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"` + at(0) + `","message":{"content":"go"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + at(2) + `","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/r/x.go"}}]}}`,
		`{"type":"user","uuid":"t1","parentUuid":"a1","timestamp":"` + at(3) + `","toolUseResult":{"filePath":"/r/x.go","structuredPatch":[{"lines":["-a","+b","+c"]}]},"message":{"content":[{"type":"tool_result","content":"ok"}]}}`,
		// a 20 minute test run counts in full
		`{"type":"assistant","uuid":"a2","parentUuid":"t1","timestamp":"` + at(4) + `","message":{"content":[{"type":"tool_use","name":"Bash","input":{}}]}}`,
		`{"type":"user","uuid":"t2","parentUuid":"a2","timestamp":"` + at(24) + `","toolUseResult":{"stdout":"ok"},"message":{"content":[{"type":"tool_result","content":"ok"}]}}`,
		// you took 40 minutes to answer its question: not busy
		`{"type":"assistant","uuid":"a3","parentUuid":"t2","timestamp":"` + at(25) + `","message":{"content":[{"type":"tool_use","name":"AskUserQuestion","input":{}}]}}`,
		`{"type":"user","uuid":"r1","parentUuid":"a3","timestamp":"` + at(65) + `","toolUseResult":{"answers":{}},"message":{"content":[{"type":"tool_result","content":"ok"}]}}`,
		// a long quiet stretch of Claude's counts busyGap at most
		`{"type":"assistant","uuid":"a4","parentUuid":"r1","timestamp":"` + at(80) + `","message":{"content":[{"type":"text","text":"done"}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a4","timestamp":"` + at(90) + `","message":{"content":"next"}}`,
	}
	_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	ps := readPrompts(path)
	if len(ps) != 2 {
		t.Fatalf("%d prompts", len(ps))
	}
	if want := 2*time.Minute + time.Minute + time.Minute + 20*time.Minute + time.Minute + busyGap; ps[0].busy != want {
		t.Fatalf("busy %v, want %v", ps[0].busy, want)
	}
	if ps[0].added != 2 || ps[0].gone != 1 {
		t.Fatalf("lines +%d -%d", ps[0].added, ps[0].gone)
	}
	if ps[1].busy != 0 {
		t.Fatalf("a prompt with no answer yet: busy %v", ps[1].busy)
	}
}

// An open chapter shows what it changed and linked; each list opens with
// Enter; prompt lines carry their busy time.
func TestPanelFilesLinksAndTimes(t *testing.T) {
	paneWithTree(t)
	g := load(sessionTree("s1"))
	release := lockTree(sessionTree("s1"))
	n := g.Nodes["p001"]
	n.Body += "\nsee https://example.com/spec and github.com/acme/repo."
	g.mutate(n)
	release()
	if n.Extra["busy"] == "" || len(n.Touches) == 0 {
		t.Fatalf("p001 should know its busy time and files: %v %v", n.Extra, n.Touches)
	}
	out := stripSGR(strings.Join(panelLines("s1", 38, 0), "\n"))
	for _, want := range []string{"▸ ✎ 1 file", "▸ ↗ 2 links", "2m"} {
		if !strings.Contains(out, want) {
			t.Fatalf("panel misses %q:\n%s", want, out)
		}
	}
	panelAction("s1", "f:s1:p001")
	panelAction("s1", "l:s1:p001")
	out = stripSGR(strings.Join(panelLines("s1", 38, 0), "\n"))
	for _, want := range []string{"▾ ✎ 1 file", "parse.go", "▾ ↗ 2 links", "example.com/spec", "github.com/acme/repo"} {
		if !strings.Contains(out, want) {
			t.Fatalf("open lists miss %q:\n%s", want, out)
		}
	}
	if listItem("s1", "p001.1", false) != "https://github.com/acme/repo" || listItem("s1", "p001.9", false) != "" || listItem("s1", "zz.0", true) != "" {
		t.Fatal("listItem")
	}
	// the chapter fold and the list folds live side by side in the panel file
	panelAction("s1", "f:s1:p001")
	if open := panelOpenChapters("s1", nil); open["f.p001"] || !open["l.p001"] {
		t.Fatalf("folds: %v", open)
	}
}

// Enter on a file opens its history in a popup; on a link, the browser.
func TestPanelOpensFilesAndLinks(t *testing.T) {
	paneWithTree(t)
	g := load(sessionTree("s1"))
	release := lockTree(sessionTree("s1"))
	g.Nodes["p001"].Body += "\nhttps://example.com/x"
	g.mutate(g.Nodes["p001"])
	release()
	updateConvo("s1", func(st convoState) { st["repo"] = "/r" })
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + args + "\n"
	_ = os.WriteFile(filepath.Join(dir, "herdr"), []byte(stub), 0o755)
	for _, opener := range []string{"open", "xdg-open"} {
		_ = os.WriteFile(filepath.Join(dir, opener), []byte(stub), 0o755)
	}
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "herdr"))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if note := panelAction("s1", "o:s1:p001.0"); note != "" {
		t.Fatal(note)
	}
	got, _ := os.ReadFile(args)
	for _, want := range []string{"--entrypoint\nfiles", "--placement\npopup", "--cwd\n/r", "CT_FILE=parse.go"} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("file popup misses %q:\n%s", want, got)
		}
	}
	panelAction("s1", "u:s1:p001.0")
	for i := 0; i < 50 && !strings.Contains(readFile(args), "https://example.com/x"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(readFile(args), "https://example.com/x") {
		t.Fatalf("link not opened:\n%s", readFile(args))
	}
	if openURL("file:///etc/passwd") == nil || openURL("javascript:x") == nil {
		t.Fatal("only web links open")
	}
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }

// The context line reads the last main-chain usage from the transcript.
func TestContextLine(t *testing.T) {
	t.Setenv("CT_HOME", t.TempDir())
	t.Setenv("CT_CONTEXT_WINDOW", "")
	path := filepath.Join(t.TempDir(), "t.jsonl")
	usage := func(model string, n int, side bool) string {
		sc := "false"
		if side {
			sc = "true"
		}
		return `{"type":"assistant","isSidechain":` + sc + `,"message":{"model":"` + model + `","usage":{"input_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":` + itoa(n-1) + `}}}`
	}
	_ = os.WriteFile(path, []byte(usage("claude-opus-5-5", 100000, false)+"\n"+usage("claude-opus-5-5", 250000, false)+"\n"+usage("claude-haiku-5-5", 9, true)+"\n"), 0o644)
	updateConvo("s9", func(st convoState) { st["transcript"] = path })
	if got := stripSGR(contextLine("s9", 38)); !strings.Contains(got, "25% 250k/1M") || !strings.HasPrefix(got, "context ▰▰▱▱") {
		t.Fatalf("opus: %q", got)
	}
	_ = os.WriteFile(path, []byte(usage("claude-haiku-5-5", 170000, false)+"\n"), 0o644)
	if got := stripSGR(contextLine("s9", 38)); !strings.Contains(got, "85% 170k/200k") {
		t.Fatalf("haiku: %q", got)
	}
	t.Setenv("CT_CONTEXT_WINDOW", "340000")
	if got := stripSGR(contextLine("s9", 38)); !strings.Contains(got, "50%") {
		t.Fatalf("override: %q", got)
	}
	updateConvo("s9", func(st convoState) { st["transcript"] = "/nope" })
	if contextLine("s9", 38) != "" {
		t.Fatal("no transcript: no line")
	}
}

// / searches every prompt's title, words and decisions.
func TestSearchLines(t *testing.T) {
	paneWithTree(t)
	out := stripSGR(strings.Join(searchLines("s1", "PEG", 38), "\n"))
	if !strings.Contains(out, "or a PEG?") || !strings.HasPrefix(out, "1 prompt match") {
		t.Fatalf("search PEG:\n%s", out)
	}
	if out := stripSGR(strings.Join(searchLines("s1", "zebra", 38), "\n")); out != "Nothing matches." {
		t.Fatalf("no match: %q", out)
	}
	if out := stripSGR(strings.Join(searchLines("s1", "parser done", 38), "\n")); !strings.Contains(out, "parser done") {
		t.Fatalf("words from Claude's answer:\n%s", out)
	}
}

// In the live panel, / types a search (q is text there), Enter opens the
// result, Esc goes back.
func TestLivePanelSearch(t *testing.T) {
	paneWithTree(t)
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	_ = os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+args+"\n"), 0o755)
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "herdr"))
	p := newLive(t, 20)
	p.key("/")
	for _, k := range []string{"q", "P", "E", "G"} {
		if !p.key(k) {
			t.Fatal("q closed the panel while searching")
		}
	}
	p.key("\x7f")
	p.key("G")
	p.reload()
	if !p.search || string(p.query) != "qPEG" {
		t.Fatalf("query %q", string(p.query))
	}
	p.query = []rune("peg")
	p.sig = ""
	p.reload()
	if p.ids[p.sel] != "p:s1:p003" || !strings.Contains(stripSGR(strings.Join(p.lines, "\n")), "or a PEG?") {
		t.Fatalf("sel %d on %q", p.sel, p.lines)
	}
	p.key("\r")
	if !strings.Contains(readFile(args), "CT_SEE_AT=p003") {
		t.Fatalf("Enter on a result: %q", readFile(args))
	}
	p.key("\x1b")
	p.reload()
	if p.search || len(p.query) != 0 {
		t.Fatal("Esc should leave the search")
	}
}

// Decisions from other sessions of the same repo show under their own fold,
// and Enter opens ct see in that session.
func TestEarlierDecisions(t *testing.T) {
	paneWithTree(t)
	updateConvo("s1", func(st convoState) { st["repo"] = "/r" })
	if err := os.CopyFS(sessionDir("s2"), os.DirFS(sessionDir("s1"))); err != nil {
		t.Fatal(err)
	}
	g := load(sessionTree("s2"))
	release := lockTree(sessionTree("s2"))
	g.Nodes["p002"].Decisions = []string{"use a PEG, not regexes"}
	g.mutate(g.Nodes["p002"])
	release()
	updateConvo("s3", func(st convoState) { st["repo"] = "/other"; st["current"] = "p001" })
	out := stripSGR(strings.Join(panelLines("s1", 38, 0), "\n"))
	if !strings.Contains(out, "▸ Decided before in this repo") || strings.Contains(out, "not regexes") {
		t.Fatalf("folded section:\n%s", out)
	}
	panelAction("s1", "d:s1:earlier")
	out = stripSGR(strings.Join(panelLines("s1", 38, 0), "\n"))
	if !strings.Contains(out, "• use a PEG, not regexes") {
		t.Fatalf("open section:\n%s", out)
	}
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	_ = os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+args+"\n"), 0o755)
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "herdr"))
	panelAction("s1", "x:s1:s2.p002")
	if got := readFile(args); !strings.Contains(got, "CT_SEE_SESSION=s2") || !strings.Contains(got, "CT_SEE_AT=p002") {
		t.Fatalf("x action: %q", got)
	}
	// never a session of another repo, nor a path
	for _, bad := range []string{"x:s1:s3.p001", "x:s1:...p001", "x:s1:s2"} {
		_ = os.Remove(args)
		panelAction("s1", bad)
		if _, err := os.Stat(args); err == nil {
			t.Fatalf("%s opened something", bad)
		}
	}
}

// Letters whose lower case has another length never cut a line apart.
func TestMatchLineUnicode(t *testing.T) {
	n := &Node{Body: strings.Repeat("İ", 30) + " ẞtraße peg"}
	if got := matchLine(n, []string{"peg"}); !strings.HasSuffix(got, "peg") || !utf8.ValidString(got) {
		t.Fatalf("%q", got)
	}
}
