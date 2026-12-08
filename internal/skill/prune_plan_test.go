package skill

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/prune"
)

// umbrella builds a scratch umbrella like ~/src/arcade-cabinet: a workspace
// holding several repositories, a user home, and a source tree of skills.
type umbrella struct {
	home, work, cache, state, source string
	repos                            []string
}

func newUmbrella(t *testing.T, skills ...string) umbrella {
	t.Helper()
	u := umbrella{home: t.TempDir(), work: t.TempDir(), cache: t.TempDir(), state: t.TempDir(), source: t.TempDir()}
	for _, name := range []string{"repo-a", "repo-b"} {
		dir := filepath.Join(u.work, name)
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		u.repos = append(u.repos, name)
	}
	for _, name := range skills {
		dir := filepath.Join(u.source, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return u
}

func (u umbrella) manager(skills []config.ConfigSkill) *Manager {
	return NewManager(skills, u.cache, u.home, u.work, u.state, false)
}

func (u umbrella) projectEntry(selected ...string) config.ConfigSkill {
	return config.ConfigSkill{Source: u.source, Select: selected, Agents: []string{"claude-code"}, Roots: []string{"repo-a", "repo-b"}}
}

func (u umbrella) skillsDir(repo string) string {
	return filepath.Join(u.work, repo, ".claude", "skills")
}

// plant creates an entry with a SKILL.md so it looks like an installed skill.
func plant(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(items []prune.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Path())
	}
	sort.Strings(out)
	return out
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestPrunePlan_PreviewsExactlyWhatPruneDeletes is the #32 contract: the plan
// a dry-run prints is the set of paths a real prune removes, and planning
// deletes nothing.
func TestPrunePlan_PreviewsExactlyWhatPruneDeletes(t *testing.T) {
	u := newUmbrella(t, "kept", "orphan")
	for _, repo := range u.repos {
		plant(t, u.skillsDir(repo), "kept")
		plant(t, u.skillsDir(repo), "orphan")
		plant(t, u.skillsDir(repo), "someone-elses")
	}
	m := u.manager([]config.ConfigSkill{u.projectEntry("kept")})

	plan := m.PrunePlan(context.Background())

	for _, repo := range u.repos {
		if got := listDir(t, u.skillsDir(repo)); len(got) != 3 {
			t.Fatalf("planning must not delete anything, %s now holds %v", repo, got)
		}
	}
	if len(plan.Skips) != 0 {
		t.Fatalf("unexpected skips: %v", plan.Skips)
	}
	planned := names(plan.Items)
	if len(planned) != 4 {
		t.Fatalf("expected orphan and someone-elses in both repos, got %v", planned)
	}

	deleted, err := m.ApplyPrune(context.Background(), plan.Items)
	if err != nil {
		t.Fatalf("ApplyPrune: %v", err)
	}
	if !reflect.DeepEqual(names(deleted), planned) {
		t.Errorf("deleted %v, plan promised %v", names(deleted), planned)
	}
	for _, repo := range u.repos {
		if got := listDir(t, u.skillsDir(repo)); !reflect.DeepEqual(got, []string{"kept"}) {
			t.Errorf("%s holds %v after prune, want only kept", repo, got)
		}
	}
}

// TestPrune_DeletesNothingBeyondItsPlan: Prune is plan + apply, so a path
// created after planning cannot be deleted by applying the earlier plan.
func TestPrune_DeletesNothingBeyondItsPlan(t *testing.T) {
	u := newUmbrella(t, "kept")
	dir := u.skillsDir("repo-a")
	plant(t, dir, "kept")
	plant(t, dir, "orphan")
	m := u.manager([]config.ConfigSkill{u.projectEntry("kept")})

	plan := m.PrunePlan(context.Background())
	plant(t, dir, "created-after-planning")
	if _, err := m.ApplyPrune(context.Background(), plan.Items); err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, dir); !reflect.DeepEqual(got, []string{"created-after-planning", "kept"}) {
		t.Errorf("got %v", got)
	}
}

// TestPrunePlan_SkipsADirectoryWhenASourceIsNotCached covers the cold-cache
// case: dry-run runs before sync has fetched remote sources, so a directory
// that one cached and one uncached entry share cannot be judged. Reading the
// uncached entry as "declares nothing" would list its skills as orphans in the
// dry-run, which a real sync (it fetches first) would then not delete. The
// directory is reported as skipped instead.
func TestPrunePlan_SkipsADirectoryWhenASourceIsNotCached(t *testing.T) {
	u := newUmbrella(t, "kept")
	dir := u.skillsDir("repo-a")
	plant(t, dir, "kept")
	plant(t, dir, "from-remote")
	cached := u.projectEntry("kept")
	cached.Roots = []string{"repo-a"}
	uncached := config.ConfigSkill{Source: "owner/not-cloned-yet", Agents: []string{"claude-code"}, Roots: []string{"repo-a"}}
	m := u.manager([]config.ConfigSkill{cached, uncached})

	plan := m.PrunePlan(context.Background())

	if len(plan.Items) != 0 {
		t.Errorf("a directory with an unresolvable source must not be pruned, got %v", names(plan.Items))
	}
	if len(plan.Skips) != 1 || plan.Skips[0].Target != dir || plan.Skips[0].Kind != prune.KindSkill {
		t.Fatalf("want one skip for %s, got %v", dir, plan.Skips)
	}
	if got := plan.Skips[0].Reason; got == "" || !strings.Contains(got, "owner/not-cloned-yet") {
		t.Errorf("the skip must name the source, got %q", got)
	}
}

func TestPrunePlan_KeepsHiddenEntriesAndFiles(t *testing.T) {
	u := newUmbrella(t, "kept")
	dir := u.skillsDir("repo-a")
	plant(t, dir, "kept")
	if err := os.MkdirAll(filepath.Join(dir, ".system", "bundled"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := u.projectEntry("kept")
	entry.Roots = []string{"repo-a"}
	plan := u.manager([]config.ConfigSkill{entry}).PrunePlan(context.Background())
	if len(plan.Items) != 0 {
		t.Errorf("hidden entries and plain files are never candidates, got %v", names(plan.Items))
	}
}

// TestApplyPrune_ReportsAFailedDeletion: a prune that could not delete what it
// planned must say so, not log a warning and exit 0.
func TestApplyPrune_ReportsAFailedDeletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not block deletes the same way on Windows")
	}
	u := newUmbrella(t, "kept")
	dir := u.skillsDir("repo-a")
	plant(t, dir, "kept")
	plant(t, dir, "stuck")
	plant(t, dir, "removable")
	if err := os.Chmod(filepath.Join(dir, "stuck"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "stuck"), 0o755) })
	entry := u.projectEntry("kept")
	entry.Roots = []string{"repo-a"}
	m := u.manager([]config.ConfigSkill{entry})

	deleted, err := m.ApplyPrune(context.Background(), m.PrunePlan(context.Background()).Items)

	if err == nil || !strings.Contains(err.Error(), "stuck") {
		t.Fatalf("want an error naming the entry that could not be removed, got %v", err)
	}
	if got := names(deleted); len(got) != 1 || filepath.Base(got[0]) != "removable" {
		t.Errorf("only the removable entry was deleted, got %v", got)
	}
}
