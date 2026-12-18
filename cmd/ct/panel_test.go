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
			if visible(stripSGR(l)) > 30 {
				t.Fatalf("width 30: %q", stripSGR(l))
			}
		}
	}
	if got := panelLines("", 40, 10); len(got) != 1 || !strings.Contains(got[0], "No Claude") {
		t.Fatalf("no session: %q", got)
	}
}

// Run by herdr, the panel picks the session from the focused pane's agent,
// falls back to the tab, and takes its size from the environment.
func TestPanelFromHerdrEnv(t *testing.T) {
	paneWithTree(t)
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "HERDR_ACTIVE_AGENT_SESSION_ID=s1",
		"HERDR_RIGHT_PANEL_WIDTH=30", "HERDR_RIGHT_PANEL_HEIGHT=5"}
	out := mustCT(t, t.TempDir(), env, "panel")
	if lines := strings.Split(strings.TrimRight(out, "\n"), "\n"); len(lines) != 5 || !strings.Contains(out, "Waiting for you") {
		t.Fatalf("panel from env:\n%s", out)
	}
	// an id that is not a session (or a path) is ignored, not followed
	env[1] = "HERDR_ACTIVE_AGENT_SESSION_ID=" + filepath.Join("..", "s1")
	env = append(env, "HERDR_ACTIVE_TAB_ID=nope", "IC_HOME="+t.TempDir())
	if out := mustCT(t, t.TempDir(), env, "panel"); !strings.Contains(out, "No Claude in this tab") {
		t.Fatalf("bad id should not resolve:\n%s", out)
	}
}

func TestPanelOddSizes(t *testing.T) {
	paneWithTree(t)
	env := []string{"CT_HOME=" + os.Getenv("CT_HOME"), "IC_HOME=" + t.TempDir()}
	for _, size := range [][2]string{{"-5", "-5"}, {"0", "0"}, {"abc", "x"}, {"500", "1"}} {
		mustCT(t, t.TempDir(), env, "panel", "--session", "s1", "--width", size[0], "--height", size[1])
	}
}
