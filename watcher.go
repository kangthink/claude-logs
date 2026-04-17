package main

import (
	"path/filepath"

	"github.com/fsnotify/fsnotify"
)

// WatchOp is the kind of filesystem event relevant to claude-logs.
type WatchOp int

const (
	WatchCreate WatchOp = iota // new *.jsonl session appeared
	WatchWrite                 // existing *.jsonl got bytes appended
	WatchRemove                // *.jsonl deleted or renamed away
)

func (o WatchOp) String() string {
	switch o {
	case WatchCreate:
		return "create"
	case WatchWrite:
		return "write"
	case WatchRemove:
		return "remove"
	}
	return "?"
}

// WatchEvent is emitted on the Watcher's channel.
type WatchEvent struct {
	Path string
	Op   WatchOp
}

// Watcher tails one or more Claude project directories for *.jsonl changes
// and emits domain-specific events. Only session JSONL files directly inside
// a watched directory are surfaced — nested artefacts like memory/ are
// filtered out.
type Watcher struct {
	dirs map[string]struct{}
	fs   *fsnotify.Watcher
	out  chan WatchEvent
	done chan struct{}
}

// NewWatcher starts watching each given directory. Call Close to release
// resources.
func NewWatcher(dirs ...string) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		clean := filepath.Clean(d)
		if _, seen := set[clean]; seen {
			continue
		}
		if err := fsw.Add(clean); err != nil {
			_ = fsw.Close()
			return nil, err
		}
		set[clean] = struct{}{}
	}
	w := &Watcher{
		dirs: set,
		fs:   fsw,
		out:  make(chan WatchEvent, 64),
		done: make(chan struct{}),
	}
	go w.loop()
	return w, nil
}

// Events returns the receive-only channel of filtered events.
func (w *Watcher) Events() <-chan WatchEvent { return w.out }

// Close stops the watcher goroutine and closes the underlying notifier.
func (w *Watcher) Close() error {
	select {
	case <-w.done: // already closed
	default:
		close(w.done)
	}
	return w.fs.Close()
}

// loop translates fsnotify events into WatchEvents. Non-*.jsonl files and
// files inside subdirectories (e.g. the auto-memory directory) are ignored.
func (w *Watcher) loop() {
	defer close(w.out)
	for {
		select {
		case ev, ok := <-w.fs.Events:
			if !ok {
				return
			}
			if !w.isWatchedSession(ev.Name) {
				continue
			}
			op, ok := mapOp(ev.Op)
			if !ok {
				continue
			}
			select {
			case w.out <- WatchEvent{Path: ev.Name, Op: op}:
			case <-w.done:
				return
			}
		case _, ok := <-w.fs.Errors:
			if !ok {
				return
			}
			// Errors are informational; keep running.
		case <-w.done:
			return
		}
	}
}

// isWatchedSession reports whether path is a *.jsonl file whose parent is
// one of the directories this watcher was configured with.
func (w *Watcher) isWatchedSession(path string) bool {
	if filepath.Ext(path) != ".jsonl" {
		return false
	}
	parent := filepath.Clean(filepath.Dir(path))
	_, ok := w.dirs[parent]
	return ok
}

func mapOp(op fsnotify.Op) (WatchOp, bool) {
	// Order matters: Create implies a new Write too; pick the most specific.
	switch {
	case op&fsnotify.Create != 0:
		return WatchCreate, true
	case op&fsnotify.Write != 0:
		return WatchWrite, true
	case op&fsnotify.Remove != 0, op&fsnotify.Rename != 0:
		return WatchRemove, true
	}
	return 0, false
}
