package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubHerdrPanes fakes herdr's pane, tab and workspace lists.
func stubHerdrPanes(t *testing.T, panes string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
"pane list") echo '{"result":{"panes":[` + panes + `]}}' ;;
"tab list") echo '{"result":{"tabs":[{"tab_id":"w1:t1","label":"parser"},{"tab_id":"w1:t2","label":"2"}]}}' ;;
"workspace list") echo '{"result":{"workspaces":[{"workspace_id":"w1","label":"acme"}]}}' ;;
"agent focus") echo "$3" > ` + filepath.Join(dir, "focused") + ` ;;
esac
`
	_ = os.WriteFile(filepath.Join(dir, "herdr"), []byte(script), 0o755)
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "herdr"))
	t.Setenv("HERDR_ENV", "1")
}

// Every Claude herdr runs, waiting ones first with their question, each with
// what it did since you last looked; quiet ones are only counted.
func TestAway(t *testing.T) {
	paneWithTree(t)
	stubHerdrPanes(t, `{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent":"claude","agent_status":"idle","agent_session":{"value":"gone"}},`+
		`{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent":"claude","agent_status":"blocked","agent_session":{"value":"s1"}},`+
		`{"pane_id":"w1:p3","tab_id":"w1:t2","workspace_id":"w1","agent":"","agent_status":"idle"}`)
	agents, ok := herdrClaudes()
	if !ok || len(agents) != 2 {
		t.Fatalf("claudes: %+v", agents)
	}
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local) // before the fixture's prompts
	for i := range agents {
		awayStats(&agents[i], since)
	}
	out := stripSGR(strings.Join(awayLines(agents, since, 60), "\n"))
	for _, want := range []string{"While you were away", "! acme / parser · waits on you", "? PEG or recursive descent?",
		"3 prompts", "✎ 1 file", "1 more agent with nothing new"} {
		if !strings.Contains(out, want) {
			t.Fatalf("away misses %q:\n%s", want, out)
		}
	}
	// nothing since now
	for i := range agents {
		agents[i].prompts, agents[i].files, agents[i].chapters = 0, nil, nil
		awayStats(&agents[i], time.Now().Add(time.Hour))
	}
	if out := stripSGR(strings.Join(awayLines(agents, time.Now(), 60), "\n")); !strings.Contains(out, "nothing new") || strings.Contains(out, "prompts") {
		t.Fatalf("nothing since:\n%s", out)
	}
	// closing marks it read
	if time.Since(awaySince()) < 11*time.Hour {
		t.Fatal("first time: the last 12 hours")
	}
	markAwaySeen()
	if time.Since(awaySince()) > time.Minute {
		t.Fatal("since should move to now")
	}
}

// In the pane, Enter goes to that agent and closes.
func TestAwayLiveGoesToTheAgent(t *testing.T) {
	paneWithTree(t)
	stubHerdrPanes(t, `{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent":"claude","agent_status":"done","agent_session":{"value":"s1"}}`)
	focused := filepath.Join(filepath.Dir(os.Getenv("HERDR_BIN_PATH")), "focused")
	p := &livePanel{focused: true, anchor: -1, clicked: -1, w: 60, h: 20}
	p.source = func(w int) ([]string, string) {
		agents, _ := herdrClaudes()
		l := awayLines(agents, time.Now(), w)
		return l, strings.Join(l, "\n")
	}
	p.onAct = func(id string) bool {
		pane, _ := strings.CutPrefix(id, "a:")
		_ = exec.Command(os.Getenv("HERDR_BIN_PATH"), "agent", "focus", pane).Run()
		return true
	}
	p.reload()
	if p.ids[p.sel] != "a:w1:p1" {
		t.Fatalf("cursor on %q", p.ids)
	}
	if p.key("\r") {
		t.Fatal("Enter should close the pane")
	}
	if got, _ := os.ReadFile(focused); strings.TrimSpace(string(got)) != "w1:p1" {
		t.Fatalf("focused %q", got)
	}
	q := &livePanel{source: p.source, w: 60, h: 20}
	if q.key("\x1b") {
		t.Fatal("Esc closes a popup view")
	}
}

// Without herdr there is nothing to read, and nothing is marked seen.
func TestAwayWithoutHerdr(t *testing.T) {
	t.Setenv("CT_HOME", t.TempDir())
	t.Setenv("HERDR_ENV", "")
	t.Setenv("HERDR_SOCKET_PATH", "")
	if _, ok := herdrClaudes(); ok {
		t.Fatal("no herdr: not ok")
	}
	stubHerdrPanes(t, "")
	_ = os.WriteFile(os.Getenv("HERDR_BIN_PATH"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if _, ok := herdrClaudes(); ok {
		t.Fatal("herdr failing: not ok")
	}
}
