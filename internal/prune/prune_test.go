package prune

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestItemPath(t *testing.T) {
	tests := []struct {
		name string
		item Item
		want string
	}{
		{"skill is target/name", Item{Kind: KindSkill, Target: "/w/.claude/skills", Name: "a"}, filepath.Join("/w/.claude/skills", "a")},
		{"mcp is the config file", Item{Kind: KindMCP, Target: "/w/.mcp.json", Name: "srv"}, "/w/.mcp.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.item.Path(); got != tt.want {
				t.Errorf("Path() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPlanMergeSortsAndFilters(t *testing.T) {
	a := Plan{
		Items: []Item{{KindSkill, "/b", "z"}, {KindMCP, "/m.json", "y"}},
		Skips: []Skip{{KindSkill, "/s", "source not cached"}},
	}
	b := Plan{Items: []Item{{KindSkill, "/a", "q"}, {KindSkill, "/b", "c"}}}
	got := a.Merge(b)

	wantItems := []Item{{KindMCP, "/m.json", "y"}, {KindSkill, "/a", "q"}, {KindSkill, "/b", "c"}, {KindSkill, "/b", "z"}}
	if !reflect.DeepEqual(got.Items, wantItems) {
		t.Errorf("Items = %v, want %v", got.Items, wantItems)
	}
	if !reflect.DeepEqual(got.Skips, a.Skips) {
		t.Errorf("Skips = %v, want %v", got.Skips, a.Skips)
	}
	if skills := got.OfKind(KindSkill); len(skills) != 3 {
		t.Errorf("OfKind(skill) = %v, want 3 items", skills)
	}
	if len(a.Items) != 2 {
		t.Errorf("Merge must not modify its receiver, got %v", a.Items)
	}
}
