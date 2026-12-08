package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/prune"
)

func writeServers(t *testing.T, path string, servers ...string) {
	t.Helper()
	doc := map[string]map[string]map[string]string{"mcpServers": {}}
	for _, s := range servers {
		doc["mcpServers"][s] = map[string]string{"command": "node"}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// addServer adds a server entry to an existing .mcp.json the way an app would.
func addServer(t *testing.T, path, name string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["mcpServers"][name] = map[string]string{"command": "node"}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func serverNames(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for name := range doc.MCPServers {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func keyOf(items []prune.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Target+"#"+it.Name)
	}
	sort.Strings(out)
	return out
}

// TestPrunePlan_PreviewsExactlyWhatPruneDeletes: the plan lists the entries a
// real prune removes, across several targets of a scratch umbrella, and
// planning writes nothing.
func TestPrunePlan_PreviewsExactlyWhatPruneDeletes(t *testing.T) {
	work := t.TempDir()
	var targets []string
	var cfg, wrote []config.ConfigMcp
	for _, repo := range []string{"repo-a", "repo-b"} {
		if err := os.MkdirAll(filepath.Join(work, repo), 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(work, repo, ".mcp.json")
		targets = append(targets, target)
		cfg = append(cfg, config.ConfigMcp{Name: "kept", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}})
		wrote = append(wrote,
			config.ConfigMcp{Name: "kept", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}},
			config.ConfigMcp{Name: "orphan", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}})
	}
	state := t.TempDir()
	// gaal wrote kept and orphan; hand-added was put there by someone else.
	if err := NewManager(wrote, "", work, state).Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	for _, target := range targets {
		addServer(t, target, "hand-added")
	}
	m := NewManager(cfg, "", work, state)

	plan := m.PrunePlan(context.Background())

	for _, target := range targets {
		if got := serverNames(t, target); len(got) != 3 {
			t.Fatalf("planning must not write, %s now holds %v", target, got)
		}
	}
	planned := keyOf(plan.Items)
	if len(planned) != 2 || !strings.HasSuffix(planned[0], "#orphan") || !strings.HasSuffix(planned[1], "#orphan") {
		t.Fatalf("want only the orphan gaal wrote, in both targets, got %v", planned)
	}

	deleted, err := m.ApplyPrune(context.Background(), plan.Items)
	if err != nil {
		t.Fatalf("ApplyPrune: %v", err)
	}
	if !reflect.DeepEqual(keyOf(deleted), planned) {
		t.Errorf("deleted %v, plan promised %v", keyOf(deleted), planned)
	}
	for _, target := range targets {
		if got := serverNames(t, target); !reflect.DeepEqual(got, []string{"hand-added", "kept"}) {
			t.Errorf("%s holds %v after prune, want kept and hand-added", target, got)
		}
	}
}

func TestPrunePlan_SkipsAnUnreadableTarget(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	if err := os.WriteFile(target, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := []config.ConfigMcp{{Name: "kept", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}}}
	plan := NewManager(cfg, "", "", "").PrunePlan(context.Background())
	if len(plan.Items) != 0 {
		t.Errorf("an unreadable file has no candidates, got %v", plan.Items)
	}
	if len(plan.Skips) != 1 || plan.Skips[0].Target != target || plan.Skips[0].Kind != prune.KindMCP {
		t.Errorf("want one skip naming %s, got %v", target, plan.Skips)
	}
}

func TestPrunePlan_MissingTargetHasNothingToPrune(t *testing.T) {
	target := filepath.Join(t.TempDir(), "absent.json")
	cfg := []config.ConfigMcp{{Name: "x", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}}}
	plan := NewManager(cfg, "", "", "").PrunePlan(context.Background())
	if len(plan.Items) != 0 || len(plan.Skips) != 0 {
		t.Errorf("a missing file is simply empty, got %+v", plan)
	}
}

// TestApplyPrune_ReportsAFailedWrite: an entry that could not be removed from
// its file is an error, not a log line.
func TestApplyPrune_ReportsAFailedWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".mcp.json")
	state := t.TempDir()
	both := []config.ConfigMcp{
		{Name: "kept", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}},
		{Name: "orphan", Target: target, Inline: &config.ConfigMcpItem{Command: "node"}},
	}
	if err := NewManager(both, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	m := NewManager(both[:1], "", "", state)
	plan := m.PrunePlan(context.Background())
	if len(plan.Items) != 1 {
		t.Fatalf("setup: want one candidate, got %v", plan.Items)
	}
	if err := os.Chmod(target, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(target, 0o644) })
	if f, err := os.OpenFile(target, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Skip("file permissions are not enforced here (running as root?)")
	}

	deleted, err := m.ApplyPrune(context.Background(), plan.Items)

	if err == nil || !strings.Contains(err.Error(), target) {
		t.Fatalf("want an error naming %s, got %v", target, err)
	}
	if len(deleted) != 0 {
		t.Errorf("nothing was removed, got %v", deleted)
	}
	if !slices.Contains(prune.OpenManifest(state, prune.KindMCP, target).Names(), "orphan") {
		t.Error("an entry that could not be removed stays owned")
	}
}
