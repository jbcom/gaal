package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/prune"
)

// scratchUmbrella is a workspace of repositories under a redirected HOME, the
// shape of ~/src/arcade-cabinet, so prune is exercised without touching the
// real machine.
type scratchUmbrella struct {
	home, work, source string
	cfg                *config.Config
}

func newScratchUmbrella(t *testing.T) scratchUmbrella {
	t.Helper()
	root := t.TempDir()
	u := scratchUmbrella{home: filepath.Join(root, "home"), work: filepath.Join(root, "umbrella"), source: filepath.Join(root, "source")}
	t.Setenv("HOME", u.home)
	t.Setenv("USERPROFILE", u.home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))

	for _, dir := range []string{u.home, u.work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"kept", "orphan"} {
		write(t, filepath.Join(u.source, name, "SKILL.md"), "---\nname: "+name+"\n---\n")
	}
	// The first config declares kept and orphan; sync installs both, which is
	// what makes gaal the owner of them. narrow() then drops orphan.
	u.cfg = &config.Config{
		Skills: []config.ConfigSkill{{Source: u.source, Select: []string{"kept", "orphan"}, Agents: []string{"claude-code"}, Roots: []string{"repo-a", "repo-b"}}},
	}
	for _, repo := range []string{"repo-a", "repo-b"} {
		if err := os.MkdirAll(filepath.Join(u.work, repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(u.work, repo, ".mcp.json")
		write(t, target, `{"mcpServers":{"hand-added":{"command":"node"}}}`)
		for _, name := range []string{"kept", "orphan"} {
			u.cfg.MCPs = append(u.cfg.MCPs, config.ConfigMcp{Name: name, Target: target, Inline: &config.ConfigMcpItem{Command: "node"}})
		}
		// Owned by the repository (tracked in git), never written by gaal.
		write(t, filepath.Join(u.work, repo, ".claude", "skills", "tracked-by-the-repo", "SKILL.md"), "---\nname: tracked-by-the-repo\n---\n")
	}
	if err := u.engine().RunOnce(context.Background()); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	u.narrow()
	return u
}

// narrow drops orphan from the config: the skill and each MCP entry gaal
// wrote are now undeclared.
func (u scratchUmbrella) narrow() {
	u.cfg.Skills[0].Select = []string{"kept"}
	var mcps []config.ConfigMcp
	for _, m := range u.cfg.MCPs {
		if m.Name == "kept" {
			mcps = append(mcps, m)
		}
	}
	u.cfg.MCPs = mcps
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (u scratchUmbrella) engine() *Engine {
	return NewWithOptions(u.cfg, Options{WorkDir: u.work})
}

// snapshotTree returns every file under root with its content.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		out[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func itemKeys(items []prune.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, string(it.Kind)+" "+it.Target+" "+it.Name)
	}
	sort.Strings(out)
	return out
}

func planKeys(entries []PlanPruneEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Kind+" "+e.Target+" "+e.Name)
	}
	sort.Strings(out)
	return out
}

// TestDryRunPrune_ListsExactlyWhatPruneDeletes is the #32 contract at the
// engine level, against a scratch umbrella: `sync --prune --dry-run` writes
// nothing and lists the entries a real `sync --prune` then removes.
func TestDryRunPrune_ListsExactlyWhatPruneDeletes(t *testing.T) {
	u := newScratchUmbrella(t)
	before := snapshotTree(t, u.work)

	var plan *PlanReport
	var err error
	out := captureStdout(t, func() { plan, err = u.engine().DryRun(context.Background(), FormatJSON, true) })
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if after := snapshotTree(t, u.work); len(after) != len(before) {
		t.Fatalf("dry-run changed the umbrella: %d files before, %d after", len(before), len(after))
	}
	for path, content := range snapshotTree(t, u.work) {
		if before[path] != content {
			t.Errorf("dry-run rewrote %s", path)
		}
	}
	if !plan.HasChanges {
		t.Error("a plan with prune candidates must report changes so --dry-run exits 1")
	}
	if len(plan.Prune) == 0 {
		t.Fatal("dry-run --prune listed nothing")
	}
	var decoded struct {
		Prune []PlanPruneEntry `json:"prune"`
	}
	if jerr := json.Unmarshal([]byte(out), &decoded); jerr != nil || len(decoded.Prune) != len(plan.Prune) {
		t.Errorf("the JSON plan must carry the prune section: err=%v got %d entries want %d", jerr, len(decoded.Prune), len(plan.Prune))
	}

	// The real command is RunOnce then Prune; sync reinstalls what is declared
	// and must not change what prune finds.
	eng := u.engine()
	if err := eng.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	deleted, err := eng.Prune(context.Background())
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if got, want := itemKeys(deleted), planKeys(plan.Prune); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("real prune deleted\n%s\nbut the dry-run promised\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(deleted) != 4 {
		t.Errorf("want the orphan skill and the orphan MCP entry in both repos (4 items), got %v", itemKeys(deleted))
	}
	for _, repo := range []string{"repo-a", "repo-b"} {
		tracked := filepath.Join(u.work, repo, ".claude", "skills", "tracked-by-the-repo", "SKILL.md")
		if _, statErr := os.Stat(tracked); statErr != nil {
			t.Errorf("a skill the repository owns must survive prune: %v", statErr)
		}
		data, rerr := os.ReadFile(filepath.Join(u.work, repo, ".mcp.json"))
		if rerr != nil || !strings.Contains(string(data), "hand-added") || strings.Contains(string(data), "orphan") {
			t.Errorf("%s: want hand-added kept and orphan removed, got %s (%v)", repo, data, rerr)
		}
	}
	promisedDirs := map[string]bool{}
	for _, e := range plan.Prune {
		if e.Kind == string(prune.KindSkill) {
			promisedDirs[filepath.Join(e.Target, e.Name)] = true
		}
	}
	for path := range before {
		if filepath.Base(path) != "SKILL.md" {
			continue
		}
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) && !promisedDirs[filepath.Dir(path)] {
			t.Errorf("%s was deleted but the dry-run never listed it", filepath.Dir(path))
		}
	}
}

func TestDryRunWithoutPrune_ListsNoPruneSection(t *testing.T) {
	u := newScratchUmbrella(t)
	var plan *PlanReport
	var err error
	captureStdout(t, func() { plan, err = u.engine().DryRun(context.Background(), FormatJSON, false) })
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Prune) != 0 || len(plan.PruneSkipped) != 0 {
		t.Errorf("without --prune the plan must not mention prune, got %v %v", plan.Prune, plan.PruneSkipped)
	}
}

func TestDryRunPrune_ReportsSkippedTargets(t *testing.T) {
	u := newScratchUmbrella(t)
	u.cfg.Skills = append(u.cfg.Skills, config.ConfigSkill{Source: "owner/not-cloned-yet", Agents: []string{"claude-code"}, Roots: []string{"repo-a"}})
	var plan *PlanReport
	var err error
	captureStdout(t, func() { plan, err = u.engine().DryRun(context.Background(), FormatJSON, true) })
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.PruneSkipped) != 1 || !strings.Contains(plan.PruneSkipped[0].Reason, "owner/not-cloned-yet") {
		t.Fatalf("want the repo-a skills dir reported as skipped, got %+v", plan.PruneSkipped)
	}
	for _, e := range plan.Prune {
		if e.Target == plan.PruneSkipped[0].Target {
			t.Errorf("a skipped target must have no candidates, got %v", e)
		}
	}
}
