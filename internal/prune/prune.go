// Package prune holds the types shared by the skill and MCP managers when they
// decide what `gaal sync --prune` removes, so that `sync --dry-run --prune`
// can list exactly the entries a real prune deletes: both call the same
// planner and the real prune applies only the plan's items.
package prune

import (
	"log/slog"
	"path/filepath"
	"sort"
)

// Kind names the resource a prune item belongs to.
type Kind string

const (
	// KindSkill is an installed skill directory (or symlink) inside a skills dir.
	KindSkill Kind = "skill"
	// KindMCP is one server entry inside an MCP config file.
	KindMCP Kind = "mcp"
)

// Item is one entry prune would delete. Target is the skills directory (for a
// skill) or the MCP config file (for an MCP server); Name is the entry inside it.
type Item struct {
	Kind   Kind   `json:"kind"`
	Target string `json:"target"`
	Name   string `json:"name"`
}

// Path is the filesystem path prune removes for a skill. For an MCP entry it is
// the config file the entry is removed from.
func (i Item) Path() string {
	slog.Debug("resolving prune item path", "kind", i.Kind, "target", i.Target, "name", i.Name)
	if i.Kind == KindSkill {
		return filepath.Join(i.Target, i.Name)
	}
	return i.Target
}

// Skip records a target prune left alone because it could not prove what the
// config declares for it.
type Skip struct {
	Kind   Kind   `json:"kind"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// Plan is the outcome of the prune planner: what would be deleted, and which
// targets were left alone and why.
type Plan struct {
	Items []Item `json:"items"`
	Skips []Skip `json:"skips,omitempty"`
}

// Merge returns a plan holding the items and skips of p and other.
func (p Plan) Merge(other Plan) Plan {
	slog.Debug("merging prune plans", "items", len(p.Items)+len(other.Items), "skips", len(p.Skips)+len(other.Skips))
	merged := Plan{
		Items: append(append([]Item(nil), p.Items...), other.Items...),
		Skips: append(append([]Skip(nil), p.Skips...), other.Skips...),
	}
	merged.Sort()
	return merged
}

// Sort orders items and skips by kind, target and name so that a plan renders
// and compares the same way on every run.
func (p *Plan) Sort() {
	slog.Debug("sorting prune plan", "items", len(p.Items), "skips", len(p.Skips))
	sort.Slice(p.Items, func(i, j int) bool {
		a, b := p.Items[i], p.Items[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		return a.Name < b.Name
	})
	sort.Slice(p.Skips, func(i, j int) bool {
		a, b := p.Skips[i], p.Skips[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Target < b.Target
	})
}

// OfKind returns the items of kind k in plan order.
func (p Plan) OfKind(k Kind) []Item {
	slog.Debug("filtering prune items", "kind", k)
	var out []Item
	for _, it := range p.Items {
		if it.Kind == k {
			out = append(out, it)
		}
	}
	return out
}
