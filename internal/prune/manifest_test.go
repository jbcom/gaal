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
	if m.Has("anything") {
		t.Fatal("a fresh manifest owns nothing")
	}
	m.Add("b")
	m.Add("a")
	if err := m.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reopened := OpenManifest(state, KindSkill, target)
	if got := reopened.Names(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("Names() = %v, want [a b]", got)
	}
	if reopened.Has("synced") {
		t.Error("an entry gaal never wrote must not be owned")
	}
}

func TestManifest_IsPerTargetAndPerKind(t *testing.T) {
	state := t.TempDir()
	a := OpenManifest(state, KindSkill, "/w/a/.claude/skills")
	a.Add("x")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	for _, other := range []*Manifest{
		OpenManifest(state, KindSkill, "/w/b/.claude/skills"),
		OpenManifest(state, KindMCP, "/w/a/.claude/skills"),
	} {
		if other.Has("x") {
			t.Errorf("manifest for %s/%s leaked another target's ownership", other.Kind, other.Target)
		}
	}
}

func TestManifest_RemoveAndEmptySaveDeleteTheFile(t *testing.T) {
	state := t.TempDir()
	m := OpenManifest(state, KindMCP, "/w/.mcp.json")
	m.Add("srv")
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
	m.Add("x")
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
			writeFile(t, path, `{"version":1,"kind":"skill","target":"/somewhere/else","names":["x"]}`)
		}},
		{"another kind", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":1,"kind":"mcp","target":"/w/skills","names":["x"]}`)
		}},
		{"an unknown version", func(t *testing.T, path string) {
			writeFile(t, path, `{"version":99,"kind":"skill","target":"/w/skills","names":["x"]}`)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			seed := OpenManifest(state, KindSkill, "/w/skills")
			seed.Add("x")
			if err := seed.Save(); err != nil {
				t.Fatal(err)
			}
			tt.corrupt(t, seed.path)
			if OpenManifest(state, KindSkill, "/w/skills").Has("x") {
				t.Error("a manifest that cannot be verified must own nothing")
			}
		})
	}
}

func TestManifest_WithoutAStateDirOwnsNothingAndSavesNothing(t *testing.T) {
	m := OpenManifest("", KindSkill, "/w/skills")
	m.Add("x")
	if err := m.Save(); err != nil {
		t.Fatalf("Save without a state dir must be a no-op, got %v", err)
	}
	if OpenManifest("", KindSkill, "/w/skills").Has("x") {
		t.Error("nothing persists without a state dir")
	}
}

func TestManifest_NamesAreSorted(t *testing.T) {
	m := OpenManifest(t.TempDir(), KindSkill, "/w/skills")
	for _, n := range []string{"c", "a", "b"} {
		m.Add(n)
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
