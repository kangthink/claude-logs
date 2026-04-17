package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// version is injected at release time via
//   go build -ldflags="-X main.version=v0.1.0"
var version = "dev"

// main dispatches between three modes:
//   - no args           → discover ~/.claude/projects/* and launch multi-project TUI
//   - file.jsonl ...    → single-session verbose dump (text)
//   - project-dir ...   → single-project TUI (or -text for plain text)
func main() {
	textMode := flag.Bool("text", false, "render as plain text instead of TUI (for directory args)")
	previewW := flag.Int("preview", 0, "render one TUI frame at the given width and exit (for testing without a TTY)")
	rootFlag := flag.String("root", "", "override the projects root (default: ~/.claude/projects)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr,
			"usage: claude-logs [options] [file.jsonl | project-dir]...\n"+
				"       claude-logs                  # watch all Claude projects\n"+
				"       claude-logs <project-dir>    # watch one project\n"+
				"       claude-logs <file.jsonl>     # dump one session\n\n",
		)
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("claude-logs", version)
		return
	}
	args := flag.Args()

	// No positional args → default to all projects under ~/.claude/projects.
	if len(args) == 0 {
		root := *rootFlag
		if root == "" {
			root = DefaultProjectsRoot()
		}
		if root == "" {
			fmt.Fprintln(os.Stderr, "could not locate projects root (HOME not set)")
			os.Exit(1)
		}
		projects := LoadAllProjects(root)
		if len(projects) == 0 {
			fmt.Printf("(no sessions under %s)\n", root)
			return
		}
		title := "claude-logs · all projects"
		switch {
		case *textMode:
			printAllText(title, projects)
		case *previewW > 0:
			fmt.Print(RenderPreview(title, projects, *previewW, 30))
		default:
			if err := RunTUI(title, projects); err != nil {
				fmt.Fprintln(os.Stderr, "tui:", err)
				os.Exit(1)
			}
		}
		return
	}

	// Positional args: dispatch per-arg.
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "stat %s: %v\n", arg, err)
			continue
		}
		if info.IsDir() {
			p := LoadProject(arg)
			if p == nil || len(p.Sessions) == 0 {
				fmt.Printf("(no sessions in %s)\n", arg)
				continue
			}
			projects := []*Project{p}
			title := "claude-logs · " + p.Name
			switch {
			case *textMode:
				printAllText(title, projects)
			case *previewW > 0:
				fmt.Print(RenderPreview(title, projects, *previewW, 24))
			default:
				if err := RunTUI(title, projects); err != nil {
					fmt.Fprintln(os.Stderr, "tui:", err)
					os.Exit(1)
				}
			}
		} else {
			recs, err := ParseFile(arg)
			if err != nil {
				fmt.Fprintf(os.Stderr, "parse %s: %v\n", arg, err)
				continue
			}
			printState(Aggregate(arg, recs))
			fmt.Println()
		}
	}
}

// printAllText renders the project forest as plain text (no ANSI styling).
func printAllText(title string, projects []*Project) {
	fmt.Println(title)
	for _, p := range projects {
		n, running := p.Counts()
		runTag := ""
		if running > 0 {
			runTag = fmt.Sprintf(" (%d●)", running)
		}
		fmt.Printf("\n▣ %s  %d sessions%s\n", p.Name, n, runTag)
		for _, node := range p.Forest.Flat() {
			printNodeText(node)
		}
	}
}

func printNodeText(n *ForkNode) {
	s := n.Session
	indent := strings.Repeat("  ", n.Depth+1)
	glyph := statusGlyph(s.Status)
	short := shortID(s.ID)
	title := s.Title
	if title == "" {
		title = "(untitled)"
	}
	fmt.Printf("%s%s %s  %s  %s\n", indent, glyph, short, sinceString(s.LastActivity), title)
	if d := detailLineText(s); d != "" {
		fmt.Printf("%s   %s\n", indent, d)
	}
}

func detailLineText(s *SessionState) string {
	if s.CurrentTool != nil {
		ct := s.CurrentTool
		line := "▶ " + ct.Name
		if ct.InputSummary != "" {
			line += ": " + ct.InputSummary
		}
		if !ct.StartedAt.IsZero() {
			line += "  (" + sinceString(ct.StartedAt) + ")"
		}
		return line
	}
	top := s.TopRecent(2)
	if len(top) == 0 {
		return ""
	}
	parts := make([]string, 0, len(top))
	for _, e := range top {
		tag := e.Name
		if e.Summary != "" {
			tag += ":" + e.Summary
		}
		if e.DurationMs > 0 {
			tag += "·" + durationString(e.DurationMs)
		}
		parts = append(parts, tag)
	}
	return "· " + strings.Join(parts, "  ")
}

func statusGlyph(st Status) string {
	switch st {
	case StatusRunning:
		return "●"
	case StatusIdle:
		return "○"
	default:
		return "·"
	}
}

func shortID(id string) string {
	if len(id) >= 6 {
		return id[:6]
	}
	return id
}

// ---- single-file dump (unchanged) ----

func printState(s *SessionState) {
	fmt.Printf("── %s  [%s]\n", filepath.Base(s.Path), s.Status)
	fmt.Printf("id      : %s\n", s.ID)
	fmt.Printf("cwd     : %s\n", s.Cwd)
	fmt.Printf("branch  : %s\n", s.GitBranch)
	fmt.Printf("title   : %s", s.Title)
	if s.TitleIsBranch {
		fmt.Printf("  ⤴fork")
	}
	fmt.Println()
	fmt.Printf("msgs    : user=%d  assistant=%d  queue=%d\n", s.UserMsgs, s.AssistantMsgs, s.QueueDepth)
	fmt.Printf("tokens  : in=%d out=%d cacheCreate=%d cacheRead=%d\n",
		s.Tokens.InputTokens, s.Tokens.OutputTokens,
		s.Tokens.CacheCreationInputTokens, s.Tokens.CacheReadInputTokens)
	fmt.Printf("span    : %s ⇢ %s (%s ago)\n",
		shortTime(s.FirstSeen), shortTime(s.LastActivity), sinceString(s.LastActivity))
	if s.FamilyUUID != "" {
		fmt.Printf("family  : %s\n", s.FamilyUUID)
	}
	if s.ForkParentUUID != "" {
		fmt.Printf("forkHint: parentUuid = %s\n", s.ForkParentUUID)
	}
	if !s.LastErrorAt.IsZero() {
		fmt.Printf("error   : last api_error %s ago\n", sinceString(s.LastErrorAt))
	}
	if s.CurrentTool != nil {
		ct := s.CurrentTool
		fmt.Printf("running : %s", ct.Name)
		if ct.InputSummary != "" {
			fmt.Printf(" — %s", ct.InputSummary)
		}
		if !ct.StartedAt.IsZero() {
			fmt.Printf("  (%s)", sinceString(ct.StartedAt))
		}
		fmt.Println()
	} else if s.AwaitingUser {
		fmt.Println("running : (awaiting assistant response)")
	}
	if top := s.TopRecent(3); len(top) > 0 {
		fmt.Printf("hot     :")
		for _, e := range top {
			fmt.Printf("  %s", formatToolEvent(e))
		}
		fmt.Println()
	}
}

func formatToolEvent(e ToolEvent) string {
	var name string
	if e.Summary != "" {
		name = e.Name + ":" + e.Summary
	} else {
		name = e.Name
	}
	if e.DurationMs > 0 {
		return fmt.Sprintf("%s(%s)", name, durationString(e.DurationMs))
	}
	return name
}

func durationString(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm%ds", ms/60_000, (ms%60_000)/1000)
}

func sinceString(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	if d < 0 {
		return "future"
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours())/24)
	}
}

func shortTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("01-02 15:04")
}
