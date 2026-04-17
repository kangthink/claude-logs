package main

import (
	"sort"
	"time"
)

// ForkNode is one session in the fork forest.
type ForkNode struct {
	Session  *SessionState
	Parent   *ForkNode
	Children []*ForkNode
	Depth    int

	// FamilyID is the shared FamilyUUID for this subtree — all nodes in one
	// tree share the same FamilyID.
	FamilyID string
}

// ForkForest groups sessions into parent/child trees by fork family.
//
// Because Claude Code's fork implementation copies the parent's full history
// into the forked file, the most reliable signal that two sessions are
// related is that they share the same "family uuid" — the uuid of their
// first user message. Within a family, the session with the earliest
// FirstSeen is presented as the root; other family members hang under it.
type ForkForest struct {
	Roots []*ForkNode
	byID  map[string]*ForkNode
}

// Get returns the node for a given session id, or nil if not present.
func (f *ForkForest) Get(sessionID string) *ForkNode {
	if f == nil {
		return nil
	}
	return f.byID[sessionID]
}

// BuildForest links sessions by fork family.
//
// Sessions sharing a FamilyUUID are collected; the earliest member becomes
// the root, the rest become children ordered by FirstSeen. Sessions with
// no FamilyUUID (parser never saw a first user message) become their own
// roots.
func BuildForest(sessions []*SessionState) *ForkForest {
	forest := &ForkForest{
		byID: make(map[string]*ForkNode, len(sessions)),
	}

	families := make(map[string][]*SessionState)
	var orphans []*SessionState
	for _, s := range sessions {
		if s == nil || s.ID == "" {
			continue
		}
		forest.byID[s.ID] = &ForkNode{Session: s, FamilyID: s.FamilyUUID}
		if s.FamilyUUID == "" {
			orphans = append(orphans, s)
			continue
		}
		families[s.FamilyUUID] = append(families[s.FamilyUUID], s)
	}

	// Inside each family: earliest FirstSeen is the root, rest hang under it
	// ordered by FirstSeen. If FirstSeen is tied we fall back to ID for stability.
	for _, members := range families {
		sort.Slice(members, func(i, j int) bool {
			a, b := members[i], members[j]
			if !a.FirstSeen.Equal(b.FirstSeen) {
				return a.FirstSeen.Before(b.FirstSeen)
			}
			return a.ID < b.ID
		})
		root := forest.byID[members[0].ID]
		forest.Roots = append(forest.Roots, root)
		for _, child := range members[1:] {
			cNode := forest.byID[child.ID]
			cNode.Parent = root
			root.Children = append(root.Children, cNode)
		}
	}
	for _, s := range orphans {
		forest.Roots = append(forest.Roots, forest.byID[s.ID])
	}

	// Roots: most recently active across the whole family floats to the top —
	// a dormant root with a running child should still be near the top.
	sort.Slice(forest.Roots, func(i, j int) bool {
		return mostRecentInSubtree(forest.Roots[i]).After(mostRecentInSubtree(forest.Roots[j]))
	})

	var setDepth func(n *ForkNode, d int)
	setDepth = func(n *ForkNode, d int) {
		n.Depth = d
		for _, c := range n.Children {
			setDepth(c, d+1)
		}
	}
	for _, r := range forest.Roots {
		setDepth(r, 0)
	}

	return forest
}

// mostRecentInSubtree returns the latest LastActivity across n and its descendants.
func mostRecentInSubtree(n *ForkNode) time.Time {
	if n == nil {
		return time.Time{}
	}
	latest := n.Session.LastActivity
	for _, c := range n.Children {
		if t := mostRecentInSubtree(c); t.After(latest) {
			latest = t
		}
	}
	return latest
}

// Flat returns all nodes in pre-order (root, then each child subtree).
func (f *ForkForest) Flat() []*ForkNode {
	if f == nil {
		return nil
	}
	out := make([]*ForkNode, 0, len(f.byID))
	var walk func(n *ForkNode)
	walk = func(n *ForkNode) {
		out = append(out, n)
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range f.Roots {
		walk(r)
	}
	return out
}
