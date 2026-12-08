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

// A target whose agent is not installed (its parent directory is missing) is
// skipped without error and nothing is recorded: gaal wrote nothing.
func TestSync_DoesNotRecordAServerItDidNotWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent-dir")
	target := filepath.Join(dir, ".mcp.json")
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", state).Sync(context.Background()); err != nil {
		t.Fatalf("a missing parent is a skip, not an error: %v", err)
	}
	if got := prune.OpenManifest(state, prune.KindMCP, target).Names(); len(got) != 0 {
		t.Errorf("gaal wrote nothing, so it owns nothing, manifest holds %v", got)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("sync must not create the agent's directory")
	}
}

// The review hole: gaal upserts a server, its owner removes it and adds their
// own under the same name before the next sync.
func TestPrune_LeavesAServerReplacedBetweenSyncs(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".mcp.json")
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target), inline("dropped", target)}, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Replaced by a different server of the same name.
	servers, err := codecFor(target).ReadServers(target)
	if err != nil {
		t.Fatal(err)
	}
	servers["dropped"] = serverEntry{Command: "python"}
	if err := codecFor(target).WriteServers(target, servers); err != nil {
		t.Fatal(err)
	}
	m := NewManager([]config.ConfigMcp{inline("kept", target)}, "", "", state)
	if plan := m.PrunePlan(context.Background()); len(plan.Items) != 0 {
		t.Errorf("an entry that is not what gaal wrote is not gaal's, got %v", plan.Items)
	}
	if got, err := m.ApplyPrune(context.Background(), []prune.Item{{Kind: prune.KindMCP, Target: target, Name: "dropped"}}); err != nil || len(got) != 0 {
		t.Errorf("ApplyPrune must re-check ownership, deleted %v err %v", got, err)
	}
	if got := serverNames(t, target); !reflect.DeepEqual(got, []string{"dropped", "kept"}) {
		t.Errorf("file holds %v", got)
	}
}

func TestPrune_ASymlinkedTargetSharesTheManifest(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".mcp.json")
	state := t.TempDir()
	if err := NewManager([]config.ConfigMcp{inline("kept", target), inline("dropped", target)}, "", "", state).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	m := NewManager([]config.ConfigMcp{inline("kept", filepath.Join(linkDir, ".mcp.json"))}, "", "", state)
	if plan := m.PrunePlan(context.Background()); len(plan.Items) != 1 || plan.Items[0].Name != "dropped" {
		t.Errorf("want dropped found through the symlinked spelling, got %v", plan.Items)
	}
}

// recordWritten marks names in target as written by gaal with their current
// content, for tests that build the file by hand instead of running Sync.
func recordWritten(t *testing.T, state, target string, names ...string) {
	t.Helper()
	servers, err := codecFor(target).ReadServers(target)
	if err != nil {
		t.Fatal(err)
	}
	m := prune.OpenManifest(state, prune.KindMCP, target)
	for _, name := range names {
		m.Add(name, entryFingerprint(servers[name]))
	}
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
}

// A server synced through each codec is owned on the very next plan: the
// fingerprint is taken from what the codec reads back, and the planner reads
// it the same way. A codec that normalised entries differently on read and on
// write would silently stop prune from removing anything.
func TestPrune_FreshlySyncedServersAreOwnedThroughEveryCodec(t *testing.T) {
	for _, file := range []string{".mcp.json", "config.toml", "opencode.json"} {
		t.Run(file, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), file)
			state := t.TempDir()
			both := []config.ConfigMcp{inline("kept", target), inline("dropped", target)}
			if err := NewManager(both, "", "", state).Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			plan := NewManager(both[:1], "", "", state).PrunePlan(context.Background())
			if len(plan.Items) != 1 || plan.Items[0].Name != "dropped" {
				t.Fatalf("want exactly dropped owned and listed, got items %v skips %v", plan.Items, plan.Skips)
			}
			if got := NewManager(both, "", "", state).PrunePlan(context.Background()); len(got.Items) != 0 {
				t.Errorf("declared servers are never candidates, got %v", got.Items)
			}
		})
	}
}
