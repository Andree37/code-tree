package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The panel puts the waiting question first, shows the chapter Claude is in
// with its prompts, and always fits the height it is given.
func TestPanel(t *testing.T) {
	paneWithTree(t)
	g := load(sessionTree("s1"))
	release := lockTree(sessionTree("s1"))
	n := g.Nodes[readConvo("s1")["current"]]
	n.Decisions = append(n.Decisions, "use a PEG")
	g.mutate(n)
	release()

	out := stripSGR(strings.Join(panelLines("s1", 40, 40), "\n"))
	for _, want := range []string{"Waiting for you", "? PEG or recursive descent?", "● ", "Decisions", "• use a PEG"} {
		if !strings.Contains(out, want) {
			t.Fatalf("panel misses %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "Waiting for you") != 0 {
		t.Fatalf("the question should come first:\n%s", out)
	}
	for h := 1; h <= 20; h++ {
		lines := panelLines("s1", 30, h)
		if len(lines) > h {
			t.Fatalf("height %d: %d lines", h, len(lines))
		}
		for _, l := range lines {
			text, _, _ := strings.Cut(stripSGR(l), "\x1f") // the id is not drawn
			if visible(text) > 30 {
				t.Fatalf("width 30: %q", text)
			}
		}
	}
	if got := panelLines("", 40, 10); len(got) != 1 || !strings.Contains(got[0], "No Claude") {
		t.Fatalf("no session: %q", got)
	}
}

// Run by herdr, the panel picks the session from the focused pane's agent,
// falls back to the tab, prints everything (herdr scrolls it) and tags each
// line with an id for Enter; Claude's current prompt is the anchor.
func TestPanelFromHerdrEnv(t *testing.T) {
	paneWithTree(t)
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "HERDR_ACTIVE_AGENT_SESSION_ID=s1",
		"HERDR_RIGHT_PANEL_WIDTH=30", "HERDR_RIGHT_PANEL_HEIGHT=5"}
	out := mustCT(t, t.TempDir(), env, "panel")
	lines := strings.Split(out, "\n")
	if len(lines) <= 5 || !strings.Contains(out, "Waiting for you") {
		t.Fatalf("under herdr the panel is not cut to the height:\n%s", out)
	}
	cur := readConvo("s1")["current"]
	if !strings.Contains(out, "\x1f*p:s1:"+cur) || !strings.Contains(out, "\x1fch:s1:p001") {
		t.Fatalf("ids missing (current %s):\n%q", cur, out)
	}
	// an id that is not a session (or a path) is ignored, not followed
	env[1] = "HERDR_ACTIVE_AGENT_SESSION_ID=" + filepath.Join("..", "s1")
	env = append(env, "HERDR_ACTIVE_TAB_ID=nope", "IC_HOME="+t.TempDir())
	if out := mustCT(t, t.TempDir(), env, "panel"); !strings.Contains(out, "No Claude in this tab") {
		t.Fatalf("bad id should not resolve:\n%s", out)
	}
}

// Enter on a chapter opens or closes it; Enter on a prompt opens ct see there
// in a herdr popup.
func TestPanelActions(t *testing.T) {
	paneWithTree(t)
	_ = os.Remove(filepath.Join(sessionDir("s1"), "chapters"))
	writeChapters("s1", []chapter{{first: "p001", title: "Part one"}, {first: "p003", title: "Part two"}})
	open := panelOpenChapters("s1", nil)
	if open["p001"] || !open["p003"] {
		t.Fatalf("only the chapter Claude is in starts open: %v", open)
	}
	bin := filepath.Join(t.TempDir(), "herdr")
	argsFile := filepath.Join(t.TempDir(), "args")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argsFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "HERDR_ACTIVE_AGENT_SESSION_ID=s1",
		"HERDR_RIGHT_PANEL_WIDTH=40", "HERDR_BIN_PATH=" + bin}
	out := mustCT(t, t.TempDir(), append(env, "HERDR_RIGHT_PANEL_ACTION=ch:s1:p001"), "panel")
	if open := panelOpenChapters("s1", nil); !open["p001"] || !open["p003"] {
		t.Fatalf("ch:p001 should open Part one: %v", open)
	}
	if !strings.Contains(stripSGR(out), "▾ Part one") {
		t.Fatalf("the output already shows it open:\n%s", stripSGR(out))
	}
	mustCT(t, t.TempDir(), append(env, "HERDR_RIGHT_PANEL_ACTION=ch:s1:p003"), "panel")
	if open := panelOpenChapters("s1", nil); open["p003"] {
		t.Fatalf("ch:p003 should close the last chapter: %v", open)
	}
	mustCT(t, t.TempDir(), append(env, "HERDR_RIGHT_PANEL_ACTION=p:s1:p002"), "panel")
	got, _ := os.ReadFile(argsFile)
	for _, want := range []string{"plugin\npane\nopen", "--plugin\nandree37.ct", "--placement\npopup", "CT_SEE_SESSION=s1", "CT_SEE_AT=p002"} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("popup call misses %q:\n%s", want, got)
		}
	}
	// ids are never paths, and an id from another session does nothing
	for _, act := range []string{"p:s1:../x", "p:s1:..", "p:other:p002", "p:p002"} {
		_ = os.Remove(argsFile)
		mustCT(t, t.TempDir(), append(env, "HERDR_RIGHT_PANEL_ACTION="+act), "panel")
		if _, err := os.Stat(argsFile); err == nil {
			t.Fatalf("%s must not open anything", act)
		}
	}
	// a popup that fails says so on top of the panel
	fail := filepath.Join(t.TempDir(), "herdr")
	_ = os.WriteFile(fail, []byte("#!/bin/sh\necho 'plugin andree37.ct is not installed' >&2\nexit 1\n"), 0o755)
	env[len(env)-1] = "HERDR_BIN_PATH=" + fail
	out = mustCT(t, t.TempDir(), append(env, "HERDR_RIGHT_PANEL_ACTION=p:s1:p002"), "panel")
	if !strings.Contains(strings.Join(strings.Fields(stripSGR(out)), " "), "could not open ct see: plugin andree37.ct is not installed") {
		t.Fatalf("popup failure not shown:\n%s", out)
	}
}

// ct see --at opens on that prompt, inside its chapter.
func TestSeeAt(t *testing.T) {
	s := paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "Part one"}, {first: "p003", title: "Part two"}})
	s.open = nil
	s.layout()
	s.goTo("p002")
	if s.sel != "p002" || s.index("p002") < 0 {
		t.Fatalf("goTo: sel %s, rows %v", s.sel, s.rows)
	}
}

func TestPanelOddSizes(t *testing.T) {
	paneWithTree(t)
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "IC_HOME=" + t.TempDir()}
	for _, size := range [][2]string{{"-5", "-5"}, {"0", "0"}, {"abc", "x"}, {"500", "1"}} {
		mustCT(t, t.TempDir(), env, "panel", "--session", "s1", "--width", size[0], "--height", size[1])
	}
}

// "." and ".." are never sessions, and a Claude without a tree creates nothing.
func TestPanelSessionIDs(t *testing.T) {
	paneWithTree(t)
	for _, bad := range []string{".", "..", "", "../s1", "nope"} {
		if isSession(bad) {
			t.Fatalf("%q taken as a session", bad)
		}
	}
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "HERDR_ACTIVE_AGENT_SESSION_ID=..",
		"HERDR_RIGHT_PANEL_WIDTH=30", "HERDR_RIGHT_PANEL_ACTION=ch:..:zz", "IC_HOME=" + t.TempDir()}
	mustCT(t, t.TempDir(), env, "panel")
	if _, err := os.Stat(filepath.Join(os.Getenv("CT_HOME"), "panel")); err == nil {
		t.Fatal("wrote a panel file into CT_HOME")
	}
}

// At the narrowest width every line fits, the "others" line included, and the
// chapter holding Claude's current prompt is the open one even when it is not last.
func TestPanelNarrowAndRewoundChapter(t *testing.T) {
	paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "Part one"}, {first: "p002", title: "Part two"}, {first: "p003", title: "Part three"}})
	for h := 1; h <= 14; h++ {
		for _, l := range panelLines("s1", 16, h) {
			text, _, _ := strings.Cut(stripSGR(l), "\x1f")
			if visible(text) > 16 {
				t.Fatalf("w16 h%d: %q", h, text)
			}
		}
	}
	updateConvo("s1", func(st convoState) { st["current"] = "p002" })
	out := stripSGR(strings.Join(panelLines("s1", 40, 0), "\n"))
	if !strings.Contains(out, "▾ Part two") || strings.Contains(out, "▾ Part three") {
		t.Fatalf("the chapter with the current prompt should be the open one:\n%s", out)
	}
	if !strings.Contains(out, "● ") {
		t.Fatalf("the current prompt is shown:\n%s", out)
	}
}

func TestLine(t *testing.T) {
	paneWithTree(t)
	got := lineText("s1", 50)
	if got != "? PEG or recursive descent?" {
		t.Fatalf("waiting: %q", got)
	}
	if got := lineText("s1", 10); textWidth(got) > 10 || !strings.HasPrefix(got, "? PEG") {
		t.Fatalf("width 10: %q", got)
	}
	g := load(sessionTree("s1"))
	release := lockTree(sessionTree("s1"))
	for _, n := range g.Nodes {
		if n.Status == "needs-you" {
			n.Status = "done"
			g.mutate(n)
		}
	}
	release()
	if got := lineText("s1", 50); !strings.HasPrefix(got, "▸ ") {
		t.Fatalf("no question: want the chapter, got %q", got)
	}
	if lineText("", 50) != "" {
		t.Fatal("no session: empty")
	}
}

func TestLineNeedsAHerdrTabOrSession(t *testing.T) {
	paneWithTree(t)
	t.Setenv("HERDR_ACTIVE_AGENT_SESSION_ID", "")
	t.Setenv("HERDR_ACTIVE_TAB_ID", "")
	t.Setenv("HERDR_TAB_ID", "")
	if got := lineSession(&Args{}); got != "" {
		t.Fatalf("no tab, no session: no guess, got %q", got)
	}
	t.Setenv("HERDR_ACTIVE_AGENT_SESSION_ID", "s1")
	if got := lineSession(&Args{}); got != "s1" {
		t.Fatalf("session from herdr: got %q", got)
	}
}
