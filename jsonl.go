package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"time"
)

// Record is one line of a Claude Code session JSONL file.
// Fields are optional because the file mixes several record shapes
// (user, assistant, system, custom-title, queue-operation, ...).
type Record struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid,omitempty"`
	ParentUUID  string `json:"parentUuid,omitempty"`
	Timestamp   string `json:"timestamp,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	GitBranch   string `json:"gitBranch,omitempty"`
	Version     string `json:"version,omitempty"`
	IsSidechain bool   `json:"isSidechain,omitempty"`

	// Present on type=user and type=assistant.
	Message json.RawMessage `json:"message,omitempty"`

	// type=custom-title
	CustomTitle string `json:"customTitle,omitempty"`

	// type=agent-name
	AgentName string `json:"agentName,omitempty"`

	// type=system
	Subtype    string `json:"subtype,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`

	// type=queue-operation
	Operation string `json:"operation,omitempty"`
	Content   string `json:"content,omitempty"`

	// type=last-prompt
	LastPrompt string `json:"lastPrompt,omitempty"`
}

// Parsed returns timestamp as time.Time (zero value if empty/invalid).
func (r Record) Time() time.Time {
	if r.Timestamp == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	return t
}

// AssistantMessage is the shape of Record.Message for type=assistant.
type AssistantMessage struct {
	Model      string         `json:"model"`
	ID         string         `json:"id"`
	Role       string         `json:"role"`
	Content    []ContentBlock `json:"content"`
	StopReason string         `json:"stop_reason,omitempty"`
	Usage      *Usage         `json:"usage,omitempty"`
}

// UserMessage is the shape of Record.Message for type=user.
// Content is either a plain string (first turn) or an array of blocks (tool_result turns).
type UserMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// AsText returns the user content when it is a plain string.
func (u UserMessage) AsText() (string, bool) {
	var s string
	if err := json.Unmarshal(u.Content, &s); err == nil {
		return s, true
	}
	return "", false
}

// AsBlocks returns the user content when it is an array (typically tool_result blocks).
func (u UserMessage) AsBlocks() ([]ContentBlock, bool) {
	var blocks []ContentBlock
	if err := json.Unmarshal(u.Content, &blocks); err == nil {
		return blocks, true
	}
	return nil, false
}

// ContentBlock covers the shapes we care about across assistant and user content arrays:
// text, thinking, tool_use, tool_result.
type ContentBlock struct {
	Type string `json:"type"`

	// text
	Text string `json:"text,omitempty"`

	// thinking
	Thinking string `json:"thinking,omitempty"`

	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// tool_result (inside a user message)
	ToolUseID     string          `json:"tool_use_id,omitempty"`
	ToolResult    json.RawMessage `json:"content,omitempty"`
	ToolIsError   bool            `json:"is_error,omitempty"`
}

type Usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// Assistant decodes Record.Message as an AssistantMessage. Returns false if
// the record is not an assistant record or the message is missing.
func (r Record) Assistant() (AssistantMessage, bool) {
	if r.Type != "assistant" || len(r.Message) == 0 {
		return AssistantMessage{}, false
	}
	var m AssistantMessage
	if err := json.Unmarshal(r.Message, &m); err != nil {
		return AssistantMessage{}, false
	}
	return m, true
}

// User decodes Record.Message as a UserMessage.
func (r Record) User() (UserMessage, bool) {
	if r.Type != "user" || len(r.Message) == 0 {
		return UserMessage{}, false
	}
	var m UserMessage
	if err := json.Unmarshal(r.Message, &m); err != nil {
		return UserMessage{}, false
	}
	return m, true
}

// ParseFile reads every line of the JSONL file at path and returns the records.
// Malformed lines are skipped; the first scan error (other than EOF) is returned.
func ParseFile(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseReader(f)
}

// ParseFileFrom reads JSONL records starting at the given byte offset and
// returns the records plus the new offset (the byte position just past the
// last complete line consumed). An incomplete trailing line (no newline
// terminator yet) is left unread so that the next watcher event can deliver
// it in full. Caller keeps the returned offset for subsequent calls.
func ParseFileFrom(path string, offset int64) ([]Record, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, offset, err
	}
	// File was truncated or rotated beneath us: restart from zero.
	if offset > fi.Size() {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	br := bufio.NewReaderSize(f, 1<<20)
	var out []Record
	pos := offset
	for {
		line, err := br.ReadBytes('\n')
		// Complete line: consume and advance offset.
		if len(line) > 0 && line[len(line)-1] == '\n' {
			pos += int64(len(line))
			trim := line[:len(line)-1]
			if len(trim) > 0 {
				var rec Record
				if json.Unmarshal(trim, &rec) == nil {
					out = append(out, rec)
				}
			}
			if err != nil {
				break
			}
			continue
		}
		// Incomplete trailing line — stop and leave it for next time.
		break
	}
	return out, pos, nil
}

// ParseReader reads JSONL from r. Lines can be very large (attachments may
// exceed a megabyte) so the scanner buffer is sized generously.
func ParseReader(r io.Reader) ([]Record, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 1<<26) // 64MB max line
	var out []Record
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			continue // skip malformed lines, don't abort whole file
		}
		out = append(out, rec)
	}
	return out, scanner.Err()
}
