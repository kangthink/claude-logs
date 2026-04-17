# claude-logs

Terminal dashboard for your local Claude Code sessions.

See every session across every project at a glance — what's running right
now, what's idle, what forks came from what, which git branch, which file
is being edited, how long it's been. Built for keeping one narrow pane open
on the side while you work in tmux.

## Features

- **Auto-discovers all projects** in `~/.claude/projects/` — no config.
- **Live status** — `●` running / `○` idle / `·` dormant, with freshness-
  checked detection of phantom "running" states from killed sessions.
- **Fork tree** — sibling forks (via `claude --continue --fork-session`)
  are grouped under their shared root, indented under `└`.
- **Current tool** — when a session is live, the tool name and argument
  hint (`Edit: View.svelte`, `Bash: npm test`) is shown with elapsed time.
- **Activity tags** — top two tools by recent time spent, for dormant
  sessions, so you can tell what the session was doing before it paused.
- **Git branch** — detached `HEAD` (worktree) is visible as signal.
- **Queue depth** — `+N` shows how many user messages were typed but
  unprocessed when the session ended.
- **Real-time** — fsnotify watches every project directory, incrementally
  parses only the new JSONL bytes, updates in place.
- **Narrow-width friendly** — designed for 40–70 column side panes.

## Install

### One-liner (macOS / Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/kangthink/claude-logs/main/install.sh | bash
```

Detects your OS and architecture, downloads the matching binary from the
latest release, and installs it to `/usr/local/bin/claude-logs` (prompting
for `sudo` if needed) or `~/.local/bin/claude-logs` as a fallback.

### Download binary manually

From [GitHub Releases](https://github.com/kangthink/claude-logs/releases):

```bash
# macOS (Apple Silicon)
curl -Lo claude-logs https://github.com/kangthink/claude-logs/releases/latest/download/claude-logs-darwin-arm64
chmod +x claude-logs
sudo mv claude-logs /usr/local/bin/

# macOS (Intel)
curl -Lo claude-logs https://github.com/kangthink/claude-logs/releases/latest/download/claude-logs-darwin-amd64
chmod +x claude-logs
sudo mv claude-logs /usr/local/bin/

# Linux (amd64)
curl -Lo claude-logs https://github.com/kangthink/claude-logs/releases/latest/download/claude-logs-linux-amd64
chmod +x claude-logs
sudo mv claude-logs /usr/local/bin/

# Linux (arm64)
curl -Lo claude-logs https://github.com/kangthink/claude-logs/releases/latest/download/claude-logs-linux-arm64
chmod +x claude-logs
sudo mv claude-logs /usr/local/bin/
```

### With Go

```bash
go install github.com/kangthink/claude-logs@latest
```

### From source

```bash
git clone https://github.com/kangthink/claude-logs.git
cd claude-logs
go build -o claude-logs .
```

## Usage

```bash
claude-logs                       # watch every project under ~/.claude/projects
claude-logs <project-dir>         # watch a single project directory
claude-logs <file.jsonl>          # dump one session as text
claude-logs -text                 # plain text instead of TUI
claude-logs -preview 60           # render one TUI frame at width 60 (no TTY needed)
claude-logs -root <path>          # override the projects root
claude-logs -version
```

### Key bindings

| Key       | Action           |
|-----------|------------------|
| `j` / `↓` | Move down        |
| `k` / `↑` | Move up          |
| `g`       | Jump to top      |
| `G`       | Jump to bottom   |
| `r`       | Force reload     |
| `q` / `esc` / `ctrl-c` | Quit |

### What you see

```
claude-logs · all projects  12 sessions · 2● running

▣ literacy-pleasure  2/1●
  ● 1a5465 3s    main     클로드 코드에서 현재 동작중인 세션
    ▶ Bash: go build -o claude-logs
  ○ 6c0991 7m    main     dksusd?

▣ literacy-pleasure (workspace-service-literacy)  2/1●
  · 1240b3 2h    HEAD     about-page-portfolio +85
    · Bash:cd .../literacy-pleasure·4m41s  Bash:npx svelte-check·43.2s
  └ ● cd3b6f 1m    HEAD     이 프로젝트 내용 파악해봐. (Branch) +4
      ▶ Edit: ManuscriptGrid.svelte  25s
```

### Reading the columns

Each session row is two lines:

```
[tree] [status] [id] [age] [git] [title] [queue]
       [detail line: current tool, or top-2 recent tools]
```

| Glyph       | Meaning |
|-------------|---------|
| `●` green   | Running — tool executing or assistant about to respond |
| `○` yellow  | Idle — last turn ended within 10 minutes |
| `·` dim     | Dormant — no activity for >10 minutes |
| `└`         | Fork child (sibling in the same fork family) |
| `(Branch)`  | Claude Code's auto-suffix for forked sessions |
| `HEAD`      | Git detached HEAD (typical in worktrees) — not an error |
| `+N`        | N user messages queued but unprocessed when session ended |

The project header is `▣ <name>  <total>/<running>●`. When two Claude
project directories decode to the same root name, a dim qualifier is added
in parentheses.

## How it works

Claude Code writes every session as a plain JSONL file under
`~/.claude/projects/<encoded-path>/<session-uuid>.jsonl`. claude-logs:

1. Scans that directory tree once on startup and parses every file.
2. Aggregates each file into a `SessionState` (status, current tool, title,
   token totals, queue depth, git branch, fork parentage, …).
3. Groups sessions by **family uuid** (the uuid of the first user message),
   which survives `--fork-session` because forking copies history verbatim —
   this is the only reliable way to detect sibling forks.
4. Watches each project directory with fsnotify. On `Write`, seeks to the
   last known offset and parses only the new complete lines, applying them
   to the existing state in place. Partial trailing lines are deliberately
   left for the next event.
5. Rebuilds the fork forest and re-sorts projects by recency on any change.

Session data never leaves your machine. The tool is read-only — it only
opens files for reading and never writes to `~/.claude/`.

## Privacy

The JSONL files are plain text and can contain anything you typed into a
Claude Code session (file contents, API keys, commands). claude-logs reads
them locally; it does not send data anywhere. If you want to avoid having
prompt history on disk at all, see Claude Code's
[`CLAUDE_CODE_SKIP_PROMPT_HISTORY`](https://docs.claude.com/en/docs/claude-code/settings)
or `cleanupPeriodDays` settings.

## License

MIT — see [LICENSE](LICENSE).
