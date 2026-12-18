package main

// herdr: start a new agent on a node in its own tab. Optional; outside herdr
// `ct run` explains itself and everything else works the same.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func herdrBin() string {
	if os.Getenv("HERDR_ENV") == "" && os.Getenv("HERDR_SOCKET_PATH") == "" {
		return ""
	}
	if b := os.Getenv("HERDR_BIN_PATH"); b != "" {
		return b
	}
	b, _ := exec.LookPath("herdr")
	return b
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func cmdRun(a *Args) {
	need(a, 1, "run")
	humanOnly(a, "start a new agent (it runs a command)")
	bin := herdrBin()
	if bin == "" {
		die("ct run opens a herdr tab, so it only works inside herdr")
	}
	g := load(requireTree())
	i := g.resolve(a.Pos[0])
	n := g.Nodes[i]
	if st := g.Info[i].State; st != "open" && !a.Bool("force") {
		die("%s is %s; only open nodes get a new agent (or --force)", i, g.Info[i].Label)
	}
	agent := a.Get("agent", "claude")
	code := loadConfig(g.Dir).Code
	args := []string{"tab", "create", "--cwd", code, "--label", i, "--focus"}
	if ws := os.Getenv("HERDR_WORKSPACE_ID"); ws != "" {
		args = append(args, "--workspace", ws)
	}
	out, err := exec.Command(bin, args...).Output()
	if err != nil {
		die("herdr tab create failed: %v", err)
	}
	var res struct {
		Result struct {
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &res) != nil || res.Result.RootPane.PaneID == "" {
		die("could not read the new herdr pane: %s", strings.TrimSpace(string(out)))
	}
	pane := res.Result.RootPane.PaneID
	prompt := fmt.Sprintf("You own code-tree node `%s` (%s). Run `ct show %s`, then `ct claim %s`, and work on it "+
		"following .tree/PROTOCOL.md. Ask the human with `ct ask` when you need a decision, and finish with "+
		"`ct ready %s --outcome \"...\"`.", i, n.Title, i, i, i)
	line := agent + " " + shellQuote(prompt)
	// the new agent works in the code repo; a tree kept elsewhere must be named for it
	if rel, err := filepath.Rel(code, g.Dir); err != nil || rel != treeDir {
		line = "CT_TREE=" + shellQuote(g.Dir) + " " + line
	}
	if err := exec.Command(bin, "pane", "run", pane, line).Run(); err != nil {
		die("could not start %s in %s: %v", agent, pane, err)
	}
	appendLog(n, fmt.Sprintf("new %s agent started in herdr pane %s", agent, pane), who(a))
	g.mutate(n)
	fmt.Printf("%s: new %s agent in herdr pane %s\n", i, agent, pane)
}

// nameTab names the herdr tab this Claude runs in after the chapter it is in
// now, so the tab bar reads as what each Claude works on. A name you gave the
// tab stays: only a tab called by its number, by its folder or repo, or by what
// ct called it before is renamed. CT_TAB_NAMES=0 turns it off.
func nameTab(id string) {
	bin, pane := herdrBin(), os.Getenv("HERDR_PANE_ID")
	if bin == "" || pane == "" || os.Getenv("CT_TAB_NAMES") == "0" {
		return
	}
	want := tabTitle(id)
	if want == "" {
		return
	}
	run := func(args ...string) ([]byte, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, args...).Output()
		return out, err == nil
	}
	get := func(args ...string) []byte { out, _ := run(args...); return out }
	var p struct {
		Result struct {
			Pane struct {
				TabID string `json:"tab_id"`
			} `json:"pane"`
		} `json:"result"`
	}
	if json.Unmarshal(get("pane", "get", pane), &p) != nil || p.Result.Pane.TabID == "" {
		return
	}
	tab := p.Result.Pane.TabID
	var t struct {
		Result struct {
			Tab struct {
				Label  string `json:"label"`
				Number int    `json:"number"`
			} `json:"tab"`
		} `json:"result"`
	}
	if json.Unmarshal(get("tab", "get", tab), &t) != nil {
		return
	}
	label, st := t.Result.Tab.Label, readConvo(id)
	if label == want || !autoTabName(label, t.Result.Tab.Number, st) {
		return
	}
	if _, ok := run("tab", "rename", tab, want); ok {
		updateConvo(id, func(st convoState) { st["tab-name"] = want })
	}
}

// autoTabName: a tab name nobody chose: its number, its folder's or repo's
// name, or what ct named it before.
func autoTabName(label string, number int, st convoState) bool {
	switch {
	case label == "", label == strconv.Itoa(number), label == st["tab-name"]:
		return true
	case st["repo"] != "" && label == filepath.Base(st["repo"]):
		return true
	case st["cwd"] != "" && label == filepath.Base(st["cwd"]):
		return true
	}
	return false
}

// tabTitle: the title of the chapter Claude's current prompt is in, short.
func tabTitle(id string) string {
	g := load(sessionTree(id))
	cleanGraph(g)
	cur := readConvo(id)["current"]
	for _, c := range panelChapters(id, g) {
		for _, pid := range c.ids {
			if pid == cur {
				return cut(strings.Join(strings.Fields(c.title), " "), 24)
			}
		}
	}
	return ""
}
