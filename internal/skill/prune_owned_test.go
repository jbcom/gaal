package skill

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/prune"
)

// #31: prune removes only what gaal wrote. These run against a scratch
// umbrella whose skills dirs hold a mix of gaal-installed skills and skills
// that belong to someone else.

func TestSync_RecordsExactlyTheSkillsItInstalled(t *testing.T) {
	u := newUmbrella(t, "kept", "other")
	for _, repo := range u.repos {
		plant(t, u.skillsDir(repo), "tracked-by-the-repo")
	}
	u.install(t, u.projectEntry("kept"))

	for _, repo := range u.repos {
		m := prune.OpenManifest(u.state, prune.KindSkill, u.skillsDir(repo))
		if got := m.Names(); !reflect.DeepEqual(got, []string{"kept"}) {
			t.Errorf("%s manifest = %v, want only the skill gaal installed", repo, got)
		}
	}
}

// The upgrade case, and the state after a wiped cache: no manifest means no
// ownership, so prune deletes nothing however undeclared the entries are.
func TestPrunePlan_WithoutAManifestDeletesNothing(t *testing.T) {
	u := newUmbrella(t, "kept")
	for _, repo := range u.repos {
		plant(t, u.skillsDir(repo), "kept")
		plant(t, u.skillsDir(repo), "synced")
		plant(t, u.skillsDir(repo), "tracked-by-the-repo")
	}
	plan := u.manager([]config.ConfigSkill{u.projectEntry("kept")}).PrunePlan(context.Background())
	if len(plan.Items) != 0 {
		t.Errorf("nothing gaal can prove it wrote may be pruned, got %v", names(plan.Items))
	}
}

// The `synced` incident: an app-owned skill sitting beside gaal's skills
// survives every prune, and so does a user skill that shares a name with a
// skill gaal wrote earlier but no longer owns.
func TestPrune_LeavesAppAndUserSkillsAlone(t *testing.T) {
	u := newUmbrella(t, "kept", "dropped")
	entry := u.projectEntry("kept", "dropped")
	entry.Roots = []string{"repo-a"}
	u.install(t, entry)
	dir := u.skillsDir("repo-a")
	plant(t, dir, "synced")
	plant(t, dir, "user-skill")

	narrowed := u.projectEntry("kept")
	narrowed.Roots = []string{"repo-a"}
	m := u.manager([]config.ConfigSkill{narrowed})
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, dir); !reflect.DeepEqual(got, []string{"kept", "synced", "user-skill"}) {
		t.Fatalf("after the first prune: %v", got)
	}

	// The user now creates their own skill under the name gaal once used.
	// gaal forgot it when it deleted its own copy, so it is the user's.
	plant(t, dir, "dropped")
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, dir); !reflect.DeepEqual(got, []string{"dropped", "kept", "synced", "user-skill"}) {
		t.Errorf("after the second prune: %v", got)
	}
}

func TestPrune_DoesNotFollowASymlinkOutOfTheSkillsDir(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlinks need privileges on Windows")
	}
	u := newUmbrella(t, "kept", "linked")
	entry := u.projectEntry("kept", "linked")
	entry.Roots = []string{"repo-a"}
	u.install(t, entry)
	dir := u.skillsDir("repo-a")
	// Replace gaal's copy with a symlink to a tree someone else owns.
	elsewhere := t.TempDir()
	plant(t, elsewhere, "linked")
	if err := os.RemoveAll(filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "linked"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	narrowed := u.projectEntry("kept")
	narrowed.Roots = []string{"repo-a"}
	if err := u.manager([]config.ConfigSkill{narrowed}).Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "linked", "SKILL.md")); err != nil {
		t.Errorf("prune removed the symlink's target: %v", err)
	}
}

func TestSync_DoesNotRecordASkillItFailedToInstall(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("directory permissions differ on Windows")
	}
	u := newUmbrella(t, "kept")
	dir := u.skillsDir("repo-a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if f, err := os.Create(filepath.Join(dir, "probe")); err == nil {
		_ = f.Close()
		t.Skip("directory permissions are not enforced here (running as root?)")
	}
	entry := u.projectEntry("kept")
	entry.Roots = []string{"repo-a"}
	if err := u.manager([]config.ConfigSkill{entry}).Sync(context.Background()); err == nil {
		t.Fatal("expected the install to fail")
	}
	if prune.OpenManifest(u.state, prune.KindSkill, dir).Has("kept") {
		t.Error("gaal wrote nothing, so it owns nothing")
	}
}

// recordWritten marks names in dir as written by gaal, for tests that build
// the on-disk state by hand instead of running Sync.
func recordWritten(t *testing.T, state, dir string, names ...string) {
	t.Helper()
	m := prune.OpenManifest(state, prune.KindSkill, dir)
	for _, name := range names {
		m.Add(name)
	}
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
}
