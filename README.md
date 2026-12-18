# code-tree

A dependency graph of the work in a repo, shared by you and your agents.

A goal becomes a **HEAD**. Anything that has to be settled first becomes a **thread** below it.
A node is **Waiting k/n** until its n children are resolved. The leaves are the frontier: they are
**Open** (an agent can take it), **Working**, **Needs you** (a question for a human) or **Ready**
(done, waiting for your review). `unblocks N` counts how many unresolved nodes above a leaf it
holds up, so the most useful work is easy to spot.

```
◆ [Waiting 0/1]  maps-and-sets-in-std  Maps and sets in Std
└─ [Waiting 0/3]  map-pattern-matching-in-match  Map pattern matching in match  · unblocks 1
   ├─ [Needs you]  recursive-case-vs-flat-binders-in-map  ...  · unblocks 2
   ├─ [Ready]      include-std-set-patterns-alongside  ...    · unblocks 2
   └─ [Open]       comptime-constant-vs-dynamic-pattern-keys  · unblocks 2
```

## Why plain files

Each node is `.tree/nodes/<id>.md` (frontmatter, `## Context`, `## Log`). A child stores the edge
(`blocks: [parent]`), so adding work never edits someone else's file and parallel agents rarely
conflict in git. Agents can read the graph in these ways:

| What | For |
|---|---|
| `.tree/GRAPH.md` | Regenerated on every change: a **Next** table, code-sync status, and a mermaid diagram and table per HEAD |
| `ct next --for agent` | The unblocked, unclaimed frontier, highest leverage first |
| `ct show <id>` | One node plus its chain up to the HEAD and the outcomes of its children |
| `ct ls --all` | Every tree, resolved nodes included |

Everything is plain text, including the node files, `.tree/sync` and the data the web page reads.

`.tree/PROTOCOL.md` (also `ct prompt`) tells agents how to behave: claim, split, ask, log and resolve.

## Install

```sh
go install github.com/Andree37/code-tree/cmd/ct@latest
# or from a checkout: go install ./cmd/ct
```

One static binary with no dependencies beyond the Go standard library. The web page and the agent
protocol are embedded (`cmd/ct/graph.html`, `cmd/ct/protocol.md`).

Optional: copy `skills/code-tree/` to `~/.claude/skills/` so Claude Code picks the protocol up
by itself, or add one line to a repo's `CLAUDE.md` / `AGENTS.md`:

> Work is tracked in `.tree/`. Read `.tree/PROTOCOL.md` and use the `ct` CLI.

## Use

```sh
ct init
ct add "Maps and sets in Std" -m discuss                   # HEAD
ct add "Map pattern matching" --blocks maps-and-sets       # thread under it (ids match by prefix)
ct add "Comptime vs dynamic keys" -b map-pattern -d "context for whoever picks it up"

ct ls                       # tree view (--all includes resolved)
ct next --for agent         # what an agent should take   (--for human: needs-you + ready)
ct show map-pattern         # why it matters, what is decided below, full log

ct claim comptime --by claude
ct note  comptime "tried X, Y breaks because ..."
ct ask   comptime "Allow runtime keys? I recommend no: ..."      # -> Needs you
ct ready comptime --outcome "keys must be comptime; runtime keys use Std.Map.get"
ct done  comptime           # you accept it; the parent moves to Waiting 1/n

ct link A B / ct unlink A B # A blocks B (cycles are refused)
ct drop ID / ct rm ID / ct edit ID / ct set ID <status>

ct view                     # static .tree/graph.html
ct serve                    # same page, live-reloads as agents change the tree
```

The page has three tabs: **Next** (needs you, ready for review, open for agents), **Graph** (one HEAD
at a time, like the tree above) and **Tracker** (a board with one column per state).

The author on log lines comes from `--by`, then `$CT_AGENT`, then `human`. Give each agent its own
`CT_AGENT` so the log shows who did what.

## Steering: agents propose, you decide

- **Proposals.** Nodes an agent adds (`--by` / `$CT_AGENT` is not `human`) start as **Proposed** and
  can't be claimed until you `ct accept` them. You can also `ct reject ID "why"` or
  `ct merge ID INTO`. Set `approve = none` in `.tree/config` to turn this off.
- **Checks.** `ct add ... --check "zig build test -Dfilter=maps"` or `ct check ID --set "..."`.
  `ct ready` / `ct done` run the check in the code repo and refuse if it fails (`--skip-check` is logged).
  Discuss nodes can only close with the decision as `--outcome`.
- **Decisions flow down.** `ct answer ID "..."` answers a Needs you node; `ct decide ID "..."` sets a
  rule anywhere. Both hold for that node and everything below it: `ct show` lists them as
  *Decisions in force* and agents are told to follow them.

```sh
ct next --for human               # needs you, proposed, stale, ready
ct accept pick-flat-output        # or: ct reject ID "too big" / ct merge ID OTHER
ct answer recursive-case "flat binders; recursion later"
ct decide maps "no allocations in the match path"
ct check map-impl --set "zig build test -Dfilter=map"
```

## From the browser: actions and chats

`ct serve` turns the page into a control panel. The side panel of a node offers the actions that fit
its state (answer, accept / reject, accept as done / send back, still holds / reopen, add decision,
add sub-task, note, drop) and a **chat** with an agent about that node.

- The agent is `chat =` in `.tree/config`, run in the code repo with the prompt on stdin. The default is
  `claude -p --allowedTools "Read,Grep,Glob,Bash(ct:*)"`, so it can read code and update the tree, and
  anything it adds arrives as Proposed. Any agent CLI that reads stdin works.
- Chats are plain text in `.tree/chats/<id>.md`. From the terminal: `ct chat ID "message"`, or `ct chat ID` to read.
- The server only listens on 127.0.0.1, and writes need a random per-run token that only the served page
  has. Actions run fixed `ct` commands, never a shell.
- Open a node directly with `http://127.0.0.1:7337/#<id>`.

## Talking: intercom

ct speaks through [intercom](https://github.com/Andree37/intercom) (`ic`), a separate tool that lets
agent sessions and you message each other, delivered only at safe moments (between tool calls, at the
end of a turn, or by waking an idle agent in herdr).

- When you answer, accept, reject, decide, note or send back a node, the agents involved (its owner,
  whoever asked its question, whoever proposed it) hear about it. A decision also reaches the agents
  working below it.
- `ct talk <id> "..."` messages the agent working on a node, or the agent in your herdr tab.
  `ct work <id>` asks it to start on that node now.
- `ct claim` warns when another agent is working on files this node touches, and tells that agent too.
- Inside a Claude session, ct knows who is acting from intercom, so log lines and claims carry the
  session's name.

Without `ic` installed, ct works as before and only talking is off.

```sh
go install github.com/Andree37/intercom/cmd/ic@latest && ic install claude
```

## Your conversation as a tree: `ct see`

`ct install claude` adds three Claude Code hooks. From then on every Claude session keeps a tree of
the conversation, built from facts rather than guesses:

- **Every prompt you send is a node.** Its parent is the prompt it follows in Claude's transcript, so a
  conversation that just goes on stays one column, and a rewind or an edited message makes a branch.
- **You branch on purpose** from the pane: `+` on any prompt sends a new idea that lands under it, and
  `g` goes back to a prompt and continues from there.
- **Claude marks what only it knows.** It is told once per session to run `ct here ask "..."` when it
  stops for your answer and `ct here decide "..."` for a decision later work must follow. Your next
  prompt answers a question. `ct here tree` prints the tree, so Claude can read it too.
- **A small model only writes labels**: a short title and a one-line answer per prompt. It never
  decides where anything goes, so a bad label is visible and harmless.

`ct see` (or `prefix+t` with the herdr-ct plugin) shows the tree of the Claude in your herdr tab as an
indented list. Each row shows what you asked and what Claude answered; the selected prompt's words,
question, decisions and edited files are shown below. Enter reads all of it; `f` shows only what waits
for you, has decisions or edited files; `/` searches. It is plain text under
`~/.local/state/code-tree/sessions/<id>/`, never in your repo.

### Always beside your panes: `ct panel`

`ct panel` is a short read of the conversation for a narrow side panel: what waits for you, the earlier
chapters folded to one line each, the chapter Claude is in with its last answer, and the latest
decisions. `ct panel --width 40 --height 30` prints it once; `ct panel --live` runs it as a pane that
redraws as the conversation moves, for the Claude in its herdr tab.

The [herdr-ct](https://github.com/Andree37/herdr-ct) plugin puts that pane on the right of every tab
with a Claude (its `andree37.ct.panel` action, `prefix+shift+b` in
[herdr-setup](https://github.com/Andree37/herdr-setup)), and remembers whether it is shown.

It is there to read, never to talk to Claude. Besides the chapters it shows:

- **how full the context is**, on top: `context ▰▰▱▱▱▱▱▱ 26% 268k/1M` (yellow from 60%, red from 80%;
  1M for Opus and Sonnet, 200k for Haiku, or `CT_CONTEXT_WINDOW`)
- **how long each prompt kept Claude busy**, right of the prompt (`4m`): the time between its turn's
  steps, with any quiet stretch (Claude waiting for you) counted as five minutes at most
- **what each open chapter changed**: `✎ 11 files +2147 −19`; Enter lists the files, Enter on one
  opens its history (lazygit filtered to it) in a popup
- **what it linked to**: `↗ 3 links`; Enter lists them, Enter on one opens it in the browser
- **what other sessions in this repo decided**, folded under "Decided before in this repo"; Enter on
  one opens `ct see` in that session at that prompt

In the pane: `j`/`k` (or arrows, the wheel) move, `g`/`G` top and bottom, `Enter` (or a second click)
on a chapter opens or closes it, on a prompt or decision opens `ct see` at that prompt in a popup;
`/` searches every prompt of the conversation (Claude's words and the decisions too; Esc leaves the
search); `q` closes it. Until you move, it keeps Claude's current prompt in view. What you open is
remembered in `~/.local/state/code-tree/sessions/<id>/panel`.

### One line in the tab bar: `ct line`

`ct line` prints one line about the Claude in the focused tab: `? <question>` when it waits for you,
else `▸ <chapter>`, and nothing when there is no Claude, so the entry disappears. In herdr's tab bar,
next to intercom's unread count:

```toml
[[ui.tab_bar_right]]
type = "command"
command = "ct line --width 60"
interval_seconds = 2

[[ui.tab_bar_right]]
type = "command"
command = "ic unread"
interval_seconds = 5
```

## Keeping up with the code

The tree never touches your code repo: no hooks, no commit trailers, no files in it. It only reads git
(`rev-parse`, `diff`, `merge-base`), and only when you run `ct sync`.

```sh
ct init --code ../my-zig-project     # keep the tree in its own folder/repo, pointing at the code
CT_TREE=~/plans/my-zig-project ct next   # or point at a tree from anywhere

ct add "Map impl" -b maps -t src/std/map.zig     # nodes say which code they own: paths, dir/, globs
ct done map-impl --touches auto                  # or: everything changed since the node was claimed
ct touch map-impl src/std/map/                   # add ownership later (--rm to remove)

ct sync            # diff code since the last sync; rewrites only the nodes whose files changed
ct sync --check    # same, but exit 1 if anything is stale or unmapped (for CI)
ct ack map-impl --note "append-only change, outcome holds"
```

Each sync makes one `git diff --name-status` from the last synced commit (kept in `.tree/sync`)
to HEAD and looks only at the files that changed, so it stays fast on a big codebase and is instant when nothing changed.

- A **resolved node whose files changed** becomes **Stale** (red, dashed) and shows up in Next.
  Recheck it: `ct ack` if the outcome still holds, `ct open` if it doesn't.
- **Renamed files** update the node's `touches` automatically.
- **Changes no node owns** are listed as **unmapped** in `.tree/GRAPH.md` until a node claims them.
  Noise like lockfiles is filtered by `ignore =` in `.tree/config`.

Ownership works on paths, so any language works the same way.

## Rules the CLI enforces

- A node with unresolved children can't be marked `ready` or `done` without `--force`.
- `claim` refuses a node someone else is working on, or one that is still waiting.
- Adding a child to a `ready` or `done` node reopens it.
