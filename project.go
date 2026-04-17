package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultProjectsRoot is the conventional location Claude Code stores its
// per-project session histories.
func DefaultProjectsRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

// Project groups all sessions found under one Claude projects subdirectory.
type Project struct {
	Dir      string                   // full filesystem path to the project directory
	Name     string                   // short display name (derived from a session's cwd)
	Sessions map[string]*SessionState // keyed by JSONL path
	Forest   *ForkForest
}

// Rebuild recomputes the Project's fork forest from the current session set.
// Call after any mutation of Sessions.
func (p *Project) Rebuild() {
	ss := make([]*SessionState, 0, len(p.Sessions))
	for _, s := range p.Sessions {
		ss = append(ss, s)
	}
	p.Forest = BuildForest(ss)
	p.Name = deriveProjectName(p)
}

// LastActivity returns the newest LastActivity across this project's sessions.
func (p *Project) LastActivity() time.Time {
	var latest time.Time
	for _, s := range p.Sessions {
		if s.LastActivity.After(latest) {
			latest = s.LastActivity
		}
	}
	return latest
}

// Counts returns totals: n total sessions, running count.
func (p *Project) Counts() (n, running int) {
	for _, s := range p.Sessions {
		n++
		if s.Status == StatusRunning {
			running++
		}
	}
	return
}

// DiscoverProjects returns the subdirectories of root that look like Claude
// project directories (contain at least one *.jsonl file). Empty root or
// missing directory returns an empty slice and a nil error.
func DiscoverProjects(root string) []string {
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		matches, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		if len(matches) == 0 {
			continue
		}
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

// LoadProject parses every *.jsonl session in dir and returns a populated Project.
func LoadProject(dir string) *Project {
	matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil
	}
	p := &Project{
		Dir:      dir,
		Sessions: make(map[string]*SessionState, len(matches)),
	}
	for _, path := range matches {
		recs, err := ParseFile(path)
		if err != nil {
			continue
		}
		s := Aggregate(path, recs)
		if fi, err := os.Stat(path); err == nil {
			s.Offset = fi.Size()
		}
		p.Sessions[path] = s
	}
	p.Rebuild()
	return p
}

// LoadAllProjects discovers and loads every project under root.
func LoadAllProjects(root string) []*Project {
	dirs := DiscoverProjects(root)
	out := make([]*Project, 0, len(dirs))
	for _, d := range dirs {
		if p := LoadProject(d); p != nil && len(p.Sessions) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// deriveProjectName picks a short human-readable name for a project.
//
// Two signals are available: the Claude-encoded directory name (ambiguous
// because "/"→"-" loses information) and each session's Cwd (unambiguous).
// We take the **longest common path prefix** across all session cwds — that
// prefix is the project root, even if individual sessions descend into
// subdirectories.
func deriveProjectName(p *Project) string {
	prefix := commonCwdPrefix(p)
	if prefix != "" && prefix != "/" {
		return filepath.Base(prefix)
	}
	// Fallback: decode the directory name by stripping the user-home prefix.
	name := filepath.Base(p.Dir)
	name = strings.TrimPrefix(name, "-")
	if home, err := os.UserHomeDir(); err == nil {
		encoded := strings.ReplaceAll(strings.TrimPrefix(home, "/"), "/", "-")
		name = strings.TrimPrefix(name, encoded+"-")
	}
	return name
}

// commonCwdPrefix returns the longest path prefix shared by every session's
// Cwd. Returns empty string if no sessions carry a Cwd.
func commonCwdPrefix(p *Project) string {
	var prefix string
	first := true
	for _, s := range p.Sessions {
		if s.Cwd == "" {
			continue
		}
		if first {
			prefix = s.Cwd
			first = false
			continue
		}
		prefix = sharedDirPrefix(prefix, s.Cwd)
		if prefix == "" {
			break
		}
	}
	return prefix
}

// sharedDirPrefix returns the longest directory-boundary prefix of a and b.
// "/a/b/c" and "/a/b/d" share "/a/b"; "/a/b" and "/a/b/c" share "/a/b".
func sharedDirPrefix(a, b string) string {
	// Equal or ancestor: short-circuit.
	if a == b {
		return a
	}
	if strings.HasPrefix(b, a+"/") {
		return a
	}
	if strings.HasPrefix(a, b+"/") {
		return b
	}
	// Walk segments, collect the common head.
	aParts := strings.Split(a, "/")
	bParts := strings.Split(b, "/")
	limit := len(aParts)
	if len(bParts) < limit {
		limit = len(bParts)
	}
	common := 0
	for i := 0; i < limit; i++ {
		if aParts[i] != bParts[i] {
			break
		}
		common++
	}
	if common == 0 {
		return ""
	}
	return strings.Join(aParts[:common], "/")
}

// ProjectQualifier returns a secondary label to distinguish two projects
// with the same derived Name. The tail of the decoded directory is usually
// enough to tell them apart.
func ProjectQualifier(p *Project) string {
	name := filepath.Base(p.Dir)
	name = strings.TrimPrefix(name, "-")
	if home, err := os.UserHomeDir(); err == nil {
		encoded := strings.ReplaceAll(strings.TrimPrefix(home, "/"), "/", "-")
		name = strings.TrimPrefix(name, encoded+"-")
	}
	return name
}
