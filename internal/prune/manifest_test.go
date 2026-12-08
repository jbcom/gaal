package prune

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestManifest_RoundTripsAndOnlyKnowsWhatWasAdded(t *testing.T) {
	state := t.TempDir()
	target := filepath.Join(t.TempDir(), ".claude", "skills")

	m := OpenManifest(state, KindSkill, target)
	if m.Owns("anything", "fp") {
		t.Fatal("a fresh manifest owns nothing")
	}
	m.Add("b", "fp-b")
	m.Add("a", "fp-a")
	if err := m.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reopened := OpenManifest(state, KindSkill, target)
	if got := reopened.Names(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("Names() = %v, want [a b]", got)
	}
	if reopened.Owns("synced", "fp-a") {
		t.Error("an entry gaal never wrote must not be owned")
	}
	if !reopened.Owns("a", "fp-a") || reopened.Owns("a", "something-else") {
		t.Error("ownership is the name and the fingerprint gaal recorded: a changed entry is not gaal's")
	}
}

func TestManifest_IsPerTargetAndPerKind(t *testing.T) {
	state := t.TempDir()
	a := OpenManifest(state, KindSkill, "/w/a/.claude/skills")
	a.Add("x", "fp")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	for _, other := range []*Manifest{
		OpenManifest(state, KindSkill, "/w/b/.claude/skills"),
		OpenManifest(state, KindMCP, "/w/a/.claude/skills"),
	} {
		if other.Owns("x", "fp") {
			t.Errorf("manifest for %s/%s leaked another target's ownership", other.Kind, other.Target)
		}
	}
}

func TestManifest_RemoveAndEmptySaveDeleteTheFile(t *testing.T) {
	state := t.TempDir()
	m := OpenManifest(state, KindMCP, "/w/.mcp.json")
	m.Add("srv", "fp")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m.Remove("srv")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("an empty manifest leaves no file behind, got %d", len(entries))
	}
}

func TestManifest_SaveIsAtomicAndPrivate(t *testing.T) {
	state := t.TempDir()
	m := OpenManifest(state, KindSkill, "/w/skills")
	m.Add("x", "fp")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(state)
	if len(entries) != 1 || strings.HasSuffix(entries[0].Name(), ".tmp") {
		t.Fatalf("want exactly the manifest, got %v", entries)
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("manifest mode %v exposes ownership records to other users", info.Mode().Perm())
	}
}

// A manifest that cannot be trusted owns nothing: prune then deletes nothing,
// which is the safe failure.
func TestManifest_UntrustworthyFilesOwnNothing(t *testing.T) {
	tests := []struct {
		name    string
		corrupt func(t *testing.T, path string)
	}{
		{"corrupt JSON", func(t *testing.T, path string) { writeFile(t, path, "{not json") }},
		{"another target's record under this file name", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":2,"kind":"skill","target":"/somewhere/else","entries":{"x":"fp"}}`)
		}},
		{"another kind", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":2,"kind":"mcp","target":"/w/skills","entries":{"x":"fp"}}`)
		}},
		{"an unknown version", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":99,"kind":"skill","target":"/w/skills","entries":{"x":"fp"}}`)
		}},
		{"a record with no version", func(t *testing.T, path string) {
			writeFile(t, path, `{"kind":"skill","target":"/w/skills","entries":{"x":"fp"}}`)
		}},
		{"the version before fingerprints", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":1,"kind":"skill","target":"/w/skills","names":["x"]}`)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			seed := OpenManifest(state, KindSkill, "/w/skills")
			seed.Add("x", "fp")
			if err := seed.Save(); err != nil {
				t.Fatal(err)
			}
			tt.corrupt(t, seed.path)
			if OpenManifest(state, KindSkill, "/w/skills").Owns("x", "fp") {
				t.Error("a manifest that cannot be verified must own nothing")
			}
		})
	}
}

func TestManifest_WithoutAStateDirOwnsNothingAndSavesNothing(t *testing.T) {
	m := OpenManifest("", KindSkill, "/w/skills")
	m.Add("x", "fp")
	if err := m.Save(); err != nil {
		t.Fatalf("Save without a state dir must be a no-op, got %v", err)
	}
	if OpenManifest("", KindSkill, "/w/skills").Owns("x", "fp") {
		t.Error("nothing persists without a state dir")
	}
}

func TestManifest_NamesAreSorted(t *testing.T) {
	m := OpenManifest(t.TempDir(), KindSkill, "/w/skills")
	for _, n := range []string{"c", "a", "b"} {
		m.Add(n, "fp")
	}
	got := m.Names()
	if !sort.StringsAreSorted(got) || len(got) != 3 {
		t.Errorf("Names() = %v", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManifest_IgnoresNamesThatAreNotSingleEntries(t *testing.T) {
	m := OpenManifest(t.TempDir(), KindSkill, "/w/skills")
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`} {
		m.Add(bad, "fp")
		if m.Owns(bad, "fp") {
			t.Errorf("%q is not an entry name and must never be owned", bad)
		}
	}
}

func TestManifest_TheSameDirectoryUnderTwoSpellingsIsOneTarget(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "skills-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	state := t.TempDir()
	a := OpenManifest(state, KindSkill, real)
	a.Add("x", "fp")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if !OpenManifest(state, KindSkill, link).Owns("x", "fp") {
		t.Error("a symlinked spelling of the same directory must find the same record")
	}
}

func TestCanonical(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	want, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, in, want string }{
		{"existing dir through a link", link, want},
		{"trailing separator", real + string(filepath.Separator), want},
		{"missing leaf under a linked parent", filepath.Join(link, "not", "yet"), filepath.Join(want, "not", "yet")},
		{"relative path is made absolute", "rel/dir", filepath.Join(mustGetwd(t), "rel", "dir")},
		{"nothing exists", filepath.Join(string(filepath.Separator), "no-such-root-dir", "x"), filepath.Join(string(filepath.Separator), "no-such-root-dir", "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Canonical(tt.in); got != tt.want {
				t.Errorf("Canonical(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFingerprintPath(t *testing.T) {
	dir := t.TempDir()
	mk := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(path, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(path, "SKILL.md"), content)
		writeFile(t, filepath.Join(path, "sub", "helper.sh"), "echo")
		return path
	}
	a, b := mk("a", "one"), mk("b", "one")
	fa, err := FingerprintPath(a)
	if err != nil {
		t.Fatal(err)
	}
	if fb, _ := FingerprintPath(b); fa != fb {
		t.Error("identical trees must share a fingerprint, whatever their path")
	}
	writeFile(t, filepath.Join(b, "SKILL.md"), "two")
	if fb, _ := FingerprintPath(b); fa == fb {
		t.Error("an edited file must change the fingerprint")
	}
	writeFile(t, filepath.Join(a, "extra"), "x")
	if fa2, _ := FingerprintPath(a); fa == fa2 {
		t.Error("an added file must change the fingerprint")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(a, link); err == nil {
		fl, err := FingerprintPath(link)
		if err != nil {
			t.Fatal(err)
		}
		if fa2, _ := FingerprintPath(a); fl == fa2 {
			t.Error("a symlink to a tree is not the tree")
		}
	}
	if _, err := FingerprintPath(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing path has no fingerprint")
	}
}

func TestFingerprintBytes(t *testing.T) {
	first, again, other := FingerprintBytes([]byte("a")), FingerprintBytes([]byte("a")), FingerprintBytes([]byte("b"))
	if first != again || first == other {
		t.Error("FingerprintBytes must be a stable content hash")
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	return wd
}
