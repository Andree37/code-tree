package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubTab fakes herdr for nameTab: the tab is called label; renames are logged.
func stubTab(t *testing.T, label string) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "renames")
	script := `#!/bin/sh
case "$1 $2" in
"pane get") echo '{"result":{"pane":{"tab_id":"w1:t2"}}}' ;;
"tab get") echo '{"result":{"tab":{"label":"` + label + `","number":2}}}' ;;
"tab rename") shift 2; echo "$*" >> ` + log + ` ;;
esac
`
	_ = os.WriteFile(filepath.Join(dir, "herdr"), []byte(script), 0o755)
	t.Setenv("HERDR_BIN_PATH", filepath.Join(dir, "herdr"))
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w1:p3")
	t.Setenv("CT_TAB_NAMES", "")
	return log
}

func TestNameTab(t *testing.T) {
	paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "Parser   design"}})
	updateConvo("s1", func(st convoState) { st["repo"] = "/src/acme"; st["cwd"] = "/src/acme/sub" })
	for _, c := range []struct {
		label  string
		rename bool
	}{{"2", true}, {"", true}, {"acme", true}, {"sub", true}, {"my tab", false}, {"Parser design", false}} {
		log := stubTab(t, c.label)
		updateConvo("s1", func(st convoState) { delete(st, "tab-name") })
		nameTab("s1")
		got, _ := os.ReadFile(log)
		if c.rename != (strings.TrimSpace(string(got)) == "w1:t2 Parser design") {
			t.Fatalf("label %q: renames %q", c.label, got)
		}
	}
	// what ct named it before is renamed as the chapter moves on
	log := stubTab(t, "Parser design")
	updateConvo("s1", func(st convoState) { st["tab-name"] = "Parser design" })
	writeChapters("s1", []chapter{{first: "p001", title: "Parser design"}, {first: "p003", title: "PEG grammar"}})
	nameTab("s1")
	if got, _ := os.ReadFile(log); strings.TrimSpace(string(got)) != "w1:t2 PEG grammar" {
		t.Fatalf("next chapter: %q", got)
	}
	if readConvo("s1")["tab-name"] != "PEG grammar" {
		t.Fatal("ct remembers the name it gave")
	}
	// off, or outside herdr: nothing
	log = stubTab(t, "2")
	t.Setenv("CT_TAB_NAMES", "0")
	nameTab("s1")
	t.Setenv("CT_TAB_NAMES", "")
	t.Setenv("HERDR_PANE_ID", "")
	nameTab("s1")
	if _, err := os.Stat(log); err == nil {
		t.Fatal("renamed while off or outside a pane")
	}
}
