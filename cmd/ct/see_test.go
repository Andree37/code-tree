package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// paneWithTree is a ct see pane on a session tree with a question, an edit and a branch.
func paneWithTree(t *testing.T) *seer {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CT_HOME", home)
	t.Setenv("HERDR_TAB_ID", "")
	path := transcript(t,
		[4]string{"u", "u1", "", "build a parser"},
		[4]string{"e", "e1", "u1", "/r/parse.go"},
		[4]string{"a", "a1", "e1", "parser done"},
		[4]string{"u", "u2", "a1", "recursive descent?"},
		[4]string{"a", "a2", "u2", "switched"},
		[4]string{"u", "u3", "a1", "or a PEG?"},
		[4]string{"a", "a3", "u3", "Which one do you want?"},
	)
	updateConvo("s1", func(st convoState) { st["busy"] = "now" })
	env := []string{"CT_HOME=" + home, "CLAUDE_CODE_SESSION_ID=s1"}
	mustCT(t, t.TempDir(), env, "here", "ask", "PEG or recursive descent?")
	runWorker(t, "s1", path)
	s := &seer{session: "s1", results: make(chan string, 4), w: 120, h: 30, folded: map[string]bool{}}
	s.reload()
	return s
}

// The pane shows the rows, the branch, the question and the selected prompt's words.
func TestPaneShowsTheTree(t *testing.T) {
	s := paneWithTree(t)
	out := stripSGR(captureStdout(t, func() { s.render() }))
	for _, want := range []string{"3 prompts", "1 waiting for you", "├─", "╰─", "?", "1 file",
		"asks", "PEG or recursive descent?", "you", "or a PEG?"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pane is missing %q:\n%s", want, out)
		}
	}
	if s.sel != "p003" {
		t.Fatalf("the newest prompt should be selected, got %q", s.sel)
	}
}

// f filters, / searches, enter shows everything, x settles a question and x again brings it back.
func TestPaneKeys(t *testing.T) {
	s := paneWithTree(t)
	s.key("f") // waiting for you: the chapter row, then p003 with the prompt it follows
	if len(s.rows) != 3 || s.rows[0].id != "#p001" || s.rows[2].id != "p003" {
		t.Fatalf("waiting filter rows: %+v", s.rows)
	}
	s.key("\x1b") // clears the filter
	if len(s.rows) != 4 {
		t.Fatalf("esc should clear the filter: %d rows", len(s.rows))
	}
	s.search = "switched"
	s.layout()
	if len(s.rows) != 3 {
		t.Fatalf("search rows: %d", len(s.rows))
	}
	s.search = ""
	s.layout()
	s.sel = "p003"
	s.key("\r")
	if s.overlay == nil || !strings.Contains(strings.Join(s.overlay, "\n"), "Which one do you want?") {
		t.Fatalf("enter should show Claude's whole answer: %v", s.overlay)
	}
	s.key("q") // closes the overlay, not the pane
	if s.overlay != nil {
		t.Fatal("overlay still open")
	}
	s.key("x")
	if n := load(s.tree).Nodes["p003"]; n.Status != "done" {
		t.Fatalf("x: %q", n.Status)
	}
	s.key("x")
	if n := load(s.tree).Nodes["p003"]; n.Status != "needs-you" {
		t.Fatalf("x again should bring the question back: %q", n.Status)
	}
}

// + sets where the next prompt goes and sends the idea to Claude.
func TestPanePlusBranches(t *testing.T) {
	s := paneWithTree(t)
	s.sel = "p001"
	s.key("+")
	if !s.inputOn {
		t.Fatal("+ should ask for the idea")
	}
	for _, r := range "a lexer first" {
		s.key(string(r))
	}
	s.key("\r")
	waitChildren(5 * time.Second)
	if np := readConvo("s1")["next-parent"]; !strings.HasPrefix(np, "p001 ") {
		t.Fatalf("next-parent = %q", np)
	}
}

// Tiny panes and the sessions list never panic.
func TestPaneTinyAndPicker(t *testing.T) {
	s := paneWithTree(t)
	for h := 1; h <= 9; h++ {
		s.h, s.w = h, 30
		captureStdout(t, func() { s.render() })
		s.key("s")
		captureStdout(t, func() { s.render() })
		s.key("\x1b[B")
		s.key("\x1b")
	}
}

// Colours fall back to the 256-colour palette sensibly.
func TestCube256(t *testing.T) {
	for _, c := range []struct {
		in   rgb
		want int
	}{{rgb{0, 0, 0}, 16}, {rgb{255, 255, 255}, 231}, {rgb{255, 0, 0}, 196}} {
		if got := cube256(c.in); got != c.want && !(c.want == 16 && got == 232) && !(c.want == 231 && got == 255) {
			t.Errorf("cube256(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

// Chapters: an old tree is cut once; chapters fold to one row; enter opens one.
func TestChapters(t *testing.T) {
	s := paneWithTree(t)
	// the worker built this tree with chapters as it went: one chapter so far
	if chs, _ := readChapters("s1"); len(chs) != 1 || chs[0].first != "p001" {
		t.Fatalf("chapters while building: %+v", chs)
	}
	// a tree from before chapters is cut into chapters with one call
	_ = os.Remove(filepath.Join(sessionDir("s1"), "chapters"))
	segment("s1", s.tree, t.TempDir())
	chs, _ := readChapters("s1")
	if len(chs) != 2 || chs[0].title != "Part one" || chs[1].first != "p003" {
		t.Fatalf("segmented: %+v", chs)
	}
	s.open = nil
	s.layout()
	// the last chapter (where Claude is) starts open, the other is one row
	var ids []string
	for _, r := range s.rows {
		ids = append(ids, r.id)
	}
	if strings.Join(ids, " ") != "#p001 #p003 p003" {
		t.Fatalf("rows: %v", ids)
	}
	s.sel = "#p001"
	s.key("\r")
	if len(s.rows) != 5 {
		t.Fatalf("enter should open the chapter: %d rows", len(s.rows))
	}
	out := stripSGR(captureStdout(t, func() { s.render() }))
	if !strings.Contains(out, "Part one") || !strings.Contains(out, "2 prompts") {
		t.Fatalf("chapter row:\n%s", out)
	}
	s.key("c") // c with all open closes all
	if len(s.rows) != 2 {
		t.Fatalf("c should close every chapter: %d rows", len(s.rows))
	}
}
