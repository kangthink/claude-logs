package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
)

// Status is the activity state of a session, used for the leading status glyph
// in the TUI. Ordering matters: Running > Idle > Dormant.
type Status int

const (
	StatusDormant Status = iota // no recent activity
	StatusIdle                  // last turn completed, within IdleWindow
	StatusRunning               // tool executing or user waiting for reply
)

// IdleWindow is how recently activity must have occurred to count as Idle
// rather than Dormant. Tuned for a screen-on-the-side monitor.
const IdleWindow = 10 * time.Minute

// RunningFreshness caps how stale LastActivity can be for the session to
// still count as Running. An unmatched tool_use older than this is treated
// as a crash leftover (CLI killed mid-tool), not live work.
const RunningFreshness = 5 * time.Minute

// recentToolCapacity caps the rolling tool-event ring. 20 covers ~the last
// few user-assistant exchanges, which is the window users look at.
const recentToolCapacity = 20

func (s Status) String() string {
	switch s {
	case StatusRunning:
		return "running"
	case StatusIdle:
		return "idle"
	default:
		return "dormant"
	}
}

// PendingTool is an in-flight tool_use awaiting its tool_result.
type PendingTool struct {
	ID           string
	Name         string
	InputSummary string // short human hint like "npm test" or "parser.go"
	StartedAt    time.Time
}

// ToolEvent is a completed tool_use/tool_result pair, kept in a ring buffer
// for computing "what's been heavy lately" activity tags.
type ToolEvent struct {
	Name       string
	Summary    string
	DurationMs int64
	EndedAt    time.Time
}

// SessionState is the aggregated view of one JSONL session file.
// Built by Aggregate(records) and mutated incrementally via Apply(rec).
type SessionState struct {
	ID        string
	Path      string // JSONL file path
	Cwd       string
	GitBranch string

	Title         string
	TitleIsBranch bool // title ends with "(Branch)" — free fork hint from Claude Code

	FirstSeen    time.Time
	LastActivity time.Time

	Status       Status
	CurrentTool  *PendingTool // non-nil ⇒ a tool is executing
	AwaitingUser bool         // user turn submitted, no assistant response yet

	UserMsgs      int
	AssistantMsgs int
	Tokens        Usage

	LastErrorAt time.Time // most recent api_error timestamp

	QueueDepth int // enqueued user messages pending

	// FamilyUUID is the uuid of this session's very first user message.
	// Because forking copies history verbatim, sibling forks share the same
	// FamilyUUID — this is how we group related sessions into one tree.
	FamilyUUID string

	// ForkParentUUID is the parentUuid on the first user message. Usually
	// null for the very first turn; useful only when the fork happened
	// mid-conversation (rare). Kept for future use.
	ForkParentUUID string

	// Rolling window of completed tool events.
	Recent []ToolEvent

	// Offset into the file, in bytes, for incremental parsing later.
	Offset int64

	// UUIDs is the set of message uuids owned by this session (user+assistant
	// turns only). Used by BuildForest to resolve a child session's
	// ForkParentUUID back to its parent session.
	UUIDs map[string]struct{}

	// Private: pending tool_use records awaiting their tool_result.
	pending map[string]*PendingTool
}

// Aggregate builds a fresh SessionState from a full record slice.
func Aggregate(path string, recs []Record) *SessionState {
	s := &SessionState{
		Path:    path,
		pending: map[string]*PendingTool{},
		UUIDs:   map[string]struct{}{},
	}
	for _, r := range recs {
		s.Apply(r)
	}
	s.finalizeStatus(time.Now())
	return s
}

// Apply folds a single record into the state. Safe to call repeatedly as
// new lines arrive from the file watcher.
func (s *SessionState) Apply(r Record) {
	if s.ID == "" && r.SessionID != "" {
		s.ID = r.SessionID
	}
	if r.Cwd != "" {
		s.Cwd = r.Cwd
	}
	if r.GitBranch != "" {
		s.GitBranch = r.GitBranch
	}

	t := r.Time()
	if !t.IsZero() {
		if s.FirstSeen.IsZero() {
			s.FirstSeen = t
		}
		s.LastActivity = t
	}

	switch r.Type {
	case "custom-title":
		if r.CustomTitle != "" {
			s.Title = r.CustomTitle
			s.TitleIsBranch = strings.HasSuffix(strings.TrimSpace(r.CustomTitle), "(Branch)")
		}

	case "user":
		s.UserMsgs++
		if r.UUID != "" {
			s.UUIDs[r.UUID] = struct{}{}
		}
		um, ok := r.User()
		if !ok {
			return
		}
		// First user turn: this uuid is the "family" identifier — sibling
		// forks share it because forking copies the whole history verbatim.
		// Also capture the (usually null) parentUuid for external-parent cases.
		if s.FamilyUUID == "" && r.UUID != "" {
			s.FamilyUUID = r.UUID
		}
		if s.ForkParentUUID == "" && r.ParentUUID != "" && s.UserMsgs == 1 {
			s.ForkParentUUID = r.ParentUUID
		}
		if txt, ok := um.AsText(); ok {
			if s.Title == "" && txt != "" {
				s.Title = shortLine(txt, 80)
			}
			s.AwaitingUser = true
			return
		}
		// tool_result turns: close matching pending tools.
		if blocks, ok := um.AsBlocks(); ok {
			for _, b := range blocks {
				if b.Type == "tool_result" && b.ToolUseID != "" {
					s.resolveTool(b.ToolUseID, t)
				}
			}
		}

	case "assistant":
		s.AssistantMsgs++
		s.AwaitingUser = false
		if r.UUID != "" {
			s.UUIDs[r.UUID] = struct{}{}
		}
		am, ok := r.Assistant()
		if !ok {
			return
		}
		if am.Usage != nil {
			s.Tokens.InputTokens += am.Usage.InputTokens
			s.Tokens.OutputTokens += am.Usage.OutputTokens
			s.Tokens.CacheCreationInputTokens += am.Usage.CacheCreationInputTokens
			s.Tokens.CacheReadInputTokens += am.Usage.CacheReadInputTokens
		}
		for _, b := range am.Content {
			if b.Type == "tool_use" && b.ID != "" {
				s.pending[b.ID] = &PendingTool{
					ID:           b.ID,
					Name:         b.Name,
					InputSummary: inputSummary(b.Name, b.Input),
					StartedAt:    t,
				}
			}
		}

	case "queue-operation":
		switch r.Operation {
		case "enqueue":
			s.QueueDepth++
		case "dequeue":
			if s.QueueDepth > 0 {
				s.QueueDepth--
			}
		}

	case "system":
		if r.Subtype == "api_error" && !t.IsZero() {
			s.LastErrorAt = t
		}
	}
}

// resolveTool closes a pending tool_use and records it in the recent ring.
func (s *SessionState) resolveTool(id string, endedAt time.Time) {
	p, ok := s.pending[id]
	if !ok {
		return
	}
	delete(s.pending, id)
	var dur int64
	if !endedAt.IsZero() && !p.StartedAt.IsZero() {
		dur = endedAt.Sub(p.StartedAt).Milliseconds()
	}
	s.appendRecent(ToolEvent{
		Name:       p.Name,
		Summary:    p.InputSummary,
		DurationMs: dur,
		EndedAt:    endedAt,
	})
}

func (s *SessionState) appendRecent(e ToolEvent) {
	if len(s.Recent) >= recentToolCapacity {
		s.Recent = s.Recent[1:]
	}
	s.Recent = append(s.Recent, e)
}

// finalizeStatus picks the Running/Idle/Dormant status. Must be called after
// all records are applied (or periodically as wall-clock moves).
func (s *SessionState) finalizeStatus(now time.Time) {
	// Running: an unmatched tool_use is pending, or a user turn is awaiting reply.
	if s.CurrentTool == nil {
		// newest pending tool wins
		var newest *PendingTool
		for _, p := range s.pending {
			if newest == nil || p.StartedAt.After(newest.StartedAt) {
				newest = p
			}
		}
		s.CurrentTool = newest
	}
	live := s.CurrentTool != nil || s.AwaitingUser
	fresh := !s.LastActivity.IsZero() && now.Sub(s.LastActivity) <= RunningFreshness
	if live && fresh {
		s.Status = StatusRunning
		return
	}
	// Unresolved pending tool but activity is stale: the CLI was killed
	// mid-tool. Don't advertise a phantom running state.
	if live && !fresh {
		s.CurrentTool = nil
		s.AwaitingUser = false
	}
	if !s.LastActivity.IsZero() && now.Sub(s.LastActivity) <= IdleWindow {
		s.Status = StatusIdle
		return
	}
	s.Status = StatusDormant
}

// FinalizeStatus is the public variant used after an incremental Apply batch.
func (s *SessionState) FinalizeStatus(now time.Time) {
	s.CurrentTool = nil // recompute from pending map
	s.finalizeStatus(now)
}

// TopRecent returns the k tool events with greatest duration from the rolling
// window. Caller gets a fresh slice.
func (s *SessionState) TopRecent(k int) []ToolEvent {
	if len(s.Recent) == 0 || k <= 0 {
		return nil
	}
	cp := make([]ToolEvent, len(s.Recent))
	copy(cp, s.Recent)
	// simple selection sort — n≤20
	for i := 0; i < len(cp) && i < k; i++ {
		best := i
		for j := i + 1; j < len(cp); j++ {
			if cp[j].DurationMs > cp[best].DurationMs {
				best = j
			}
		}
		cp[i], cp[best] = cp[best], cp[i]
	}
	if len(cp) > k {
		cp = cp[:k]
	}
	return cp
}

// inputSummary extracts a short human-readable hint from a tool_use's input,
// tailored per tool. Empty string if we don't have a good hint.
func inputSummary(toolName string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	str := func(k string) string {
		v, _ := m[k].(string)
		return v
	}
	switch toolName {
	case "Bash":
		return shortLine(str("command"), 60)
	case "Read", "Edit", "Write", "MultiEdit", "NotebookEdit":
		if p := str("file_path"); p != "" {
			return filepath.Base(p)
		}
	case "Grep":
		return shortLine(str("pattern"), 40)
	case "Glob":
		return shortLine(str("pattern"), 40)
	case "Agent", "Task", "TaskCreate", "TaskUpdate":
		if v := str("description"); v != "" {
			return shortLine(v, 40)
		}
		if v := str("subject"); v != "" {
			return shortLine(v, 40)
		}
	case "WebFetch":
		return shortLine(str("url"), 50)
	case "WebSearch":
		return shortLine(str("query"), 40)
	case "AskUserQuestion":
		return shortLine(str("question"), 50)
	}
	return ""
}

// shortLine returns s with newlines collapsed and length bounded by n runes.
func shortLine(s string, n int) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
