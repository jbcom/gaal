package mcp

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/prune"
)

// #31: prune removes only the servers gaal wrote into a file. These use a
// scratch target shared with servers some other writer put there, the way the
// Codex desktop app shares ~/.codex/config.toml.

func inline(name, target string) config.ConfigMcp {
	return config.ConfigMcp{Name: name, Target: target, Inline: &config.ConfigMcpItem{Command: "node"}}
}

func TestSync_RecordsExactlyTheServersItUpserted(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	writeServers(t, target, "repo-owned")
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := prune.OpenManifest(state, prune.KindMCP, target).Names(); !reflect.DeepEqual(got, []string{"kept"}) {
		t.Errorf("manifest = %v, want only the server gaal upserted", got)
	}
}

// The upgrade case, and the state after a wiped cache: no manifest means no
// ownership, so prune deletes nothing.
func TestPrunePlan_WithoutAManifestDeletesNothing(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	writeServers(t, target, "kept", "computer-use", "node_repl")
	m := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", t.TempDir())
	if plan := m.PrunePlan(context.Background()); len(plan.Items) != 0 {
		t.Errorf("servers gaal cannot prove it wrote may not be pruned, got %v", plan.Items)
	}
}

// The 2026-12-07 incident: servers an app wrote into the same file survive,
// and one that shares a name with a server gaal wrote earlier but no longer
// owns survives too.
func TestPrune_LeavesServersGaalDidNotWrite(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target), inline("dropped", target)}, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	addServer(t, target, "computer-use")
	addServer(t, target, "node_repl")

	m := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", state)
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := serverNames(t, target); !reflect.DeepEqual(got, []string{"computer-use", "kept", "node_repl"}) {
		t.Fatalf("after the first prune: %v", got)
	}

	addServer(t, target, "dropped") // the user's own, same name
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := serverNames(t, target); !reflect.DeepEqual(got, []string{"computer-use", "dropped", "kept", "node_repl"}) {
		t.Errorf("after the second prune: %v", got)
	}
}

// A server removed from the file by its owner is forgotten at the next sync,
// so the same name added later by someone else is not gaal's.
func TestSync_ForgetsServersRemovedFromTheFile(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	state := t.TempDir()
	cfg := []config.ConfigMcp{inline("kept", target), inline("gone", target)}
	if err := NewManager(cfg, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeServers(t, target, "kept") // the file is rewritten without "gone"
	if err := NewManager(cfg[:1], "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := prune.OpenManifest(state, prune.KindMCP, target).Names(); !reflect.DeepEqual(got, []string{"kept"}) {
		t.Errorf("manifest = %v, want gone forgotten", got)
	}
}

func TestSync_DoesNotRecordAServerItFailedToWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent-dir")
	target := filepath.Join(dir, ".mcp.json") // parent does not exist: the upsert refuses
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", state).Sync(context.Background()); err == nil {
		t.Skip("the upsert created the parent directory on this platform")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Skip("parent exists")
	}
	if prune.OpenManifest(state, prune.KindMCP, target).Has("kept") {
		t.Error("gaal wrote nothing, so it owns nothing")
	}
}
