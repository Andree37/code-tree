package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newLive(t *testing.T, h int) *livePanel {
	t.Helper()
	p := &livePanel{fixed: "s1", follow: true, focused: true, anchor: -1, w: 40, h: h}
	p.reload()
	return p
}

// The live panel starts on Claude's current prompt and keeps it in view; moving
// stops that, and a wheel scroll is not undone by the next refresh.
func TestLivePanelFollowsAndScrolls(t *testing.T) {
	paneWithTree(t)
	p := newLive(t, 4)
	if p.anchor < 0 || p.sel != p.anchor || p.sel < p.top || p.sel >= p.top+p.h {
		t.Fatalf("anchor %d sel %d top %d", p.anchor, p.sel, p.top)
	}
	for _, l := range p.lines {
		if strings.Contains(l, "\x1f") {
			t.Fatalf("an id is drawn: %q", l)
		}
	}
	p.key("g")
	p.reload()
	for i := 0; i < p.sel; i++ {
		if p.ids[i] != "" {
			t.Fatalf("g: line %d before sel %d acts", i, p.sel)
		}
	}
	if p.ids[p.sel] == "" || p.top != 0 || p.follow {
		t.Fatalf("g: sel %d top %d follow %v", p.sel, p.top, p.follow)
	}
	p.key("\x1b[<65;3;2M") // wheel down
	top := p.top
	p.reload()
	if top == 0 || p.top != top {
		t.Fatalf("wheel scroll: %d, after refresh %d", top, p.top)
	}
	p.key("G")
	if p.sel != len(p.lines)-1 || p.sel >= p.top+p.h {
		t.Fatalf("G: sel %d top %d of %d", p.sel, p.top, len(p.lines))
	}
	if p.key("q") {
		t.Fatal("q should close")
	}
}

// Enter and a second click on the same line act on it: a chapter header opens
// or closes, a prompt opens ct see in a popup.
func TestLivePanelActs(t *testing.T) {
	paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "Part one"}, {first: "p003", title: "Part two"}})
	bin := filepath.Join(t.TempDir(), "herdr")
	argsFile := filepath.Join(t.TempDir(), "args")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argsFile+"\n"), 0o755)
	t.Setenv("HERDR_BIN_PATH", bin)
	p := newLive(t, 30)
	at := func(id string) int {
		for i, x := range p.ids {
			if x == id {
				return i
			}
		}
		t.Fatalf("no line %s in %q", id, p.ids)
		return -1
	}
	p.key("g")
	for p.sel < at("ch:s1:p001") {
		p.key("j")
	}
	p.key("\r")
	p.reload()
	if !panelOpenChapters("s1", nil)["p001"] {
		t.Fatal("Enter on Part one should open it")
	}
	row := at("p:s1:p001") - p.top + 1
	click := "\x1b[<0;4;" + itoa(row) + "M"
	p.key(click)
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("one click only selects")
	}
	p.key(click)
	if got, _ := os.ReadFile(argsFile); !strings.Contains(string(got), "CT_SEE_AT=p001") {
		t.Fatalf("second click should open ct see at p001: %q", got)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// Wheel up from the current prompt stays up (the refresh does not snap back),
// and a selection scrolled out of view never acts on Enter.
func TestLivePanelWheelUpStays(t *testing.T) {
	paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "Part one"}, {first: "p002", title: "Part two"}, {first: "p003", title: "Part three"}})
	for _, c := range []string{"p001", "p002"} {
		setPanelChapter("s1", c, true)
	}
	p := newLive(t, 3)
	p.key("G")
	if p.top == 0 {
		t.Skipf("panel too short to scroll: %d lines", len(p.lines))
	}
	for p.top > 0 {
		p.key("\x1b[<64;3;2M")
		p.reload()
	}
	if p.top != 0 || p.sel < p.top || p.sel >= p.top+p.h {
		t.Fatalf("wheel up: top %d sel %d", p.top, p.sel)
	}
}

// One click selects, even on the line already selected; two quick clicks act.
func TestLivePanelSingleClickOnCurrentDoesNotAct(t *testing.T) {
	paneWithTree(t)
	bin := filepath.Join(t.TempDir(), "herdr")
	argsFile := filepath.Join(t.TempDir(), "args")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argsFile+"\n"), 0o755)
	t.Setenv("HERDR_BIN_PATH", bin)
	p := newLive(t, 30)
	click := "\x1b[<0;4;" + itoa(p.anchor-p.top+1) + "M"
	p.key(click)
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("a single click on the current prompt acted")
	}
}

// Chapter titles come from a model: control characters never reach a line or its id.
func TestPanelCleansChapterTitles(t *testing.T) {
	paneWithTree(t)
	writeChapters("s1", []chapter{{first: "p001", title: "evil\x1f*p:s1:p001\x1b[2J"}})
	for _, l := range panelLines("s1", 40, 0) {
		if strings.Count(l, "\x1f") > 1 || strings.Contains(l, "\x1b[2J") {
			t.Fatalf("unclean line %q", l)
		}
	}
}

// Inside herdr without a tab, the live panel shows nothing rather than guess.
func TestLivePanelNoTabNoGuess(t *testing.T) {
	paneWithTree(t)
	t.Setenv("HERDR_TAB_ID", "")
	t.Setenv("HERDR_ENV", "1")
	if got := (&livePanel{}).current(); got != "" {
		t.Fatalf("got %q", got)
	}
}
