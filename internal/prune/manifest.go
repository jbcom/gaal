package prune

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
)

// manifestVersion is bumped when the record layout changes; a file with any
// other version is read as empty.
const manifestVersion = 1

// Manifest records the entries gaal itself wrote into one target: the skill
// directories it installed into a skills dir, or the servers it upserted into
// one MCP config file. Prune removes only entries the manifest lists, so a
// skill another tool installed, a skill a repository tracks, or an MCP server
// an app wrote into the same file is never touched however it is named.
//
// A manifest lives in the gaal state directory, never inside the target, so
// gaal drops no files into skills dirs or repositories. One file per target;
// the file name is a hash of the target path and the record repeats the full
// path and kind, which is checked on load so a hash collision cannot hand one
// target's ownership to another. Anything that cannot be verified is read as
// an empty manifest, and an empty manifest owns nothing: prune deletes nothing.
type Manifest struct {
	Kind   Kind
	Target string
	path   string
	names  map[string]struct{}
}

type manifestRecord struct {
	Version int      `json:"version"`
	Kind    Kind     `json:"kind"`
	Target  string   `json:"target"`
	Names   []string `json:"names"`
}

// OpenManifest loads the manifest for target under stateDir. A missing,
// unreadable, unverifiable or foreign file yields an empty manifest. With an
// empty stateDir nothing is persisted and nothing is owned.
func OpenManifest(stateDir string, kind Kind, target string) *Manifest {
	slog.Debug("opening prune manifest", "kind", kind, "target", target, "stateDir", stateDir)
	m := &Manifest{Kind: kind, Target: target, names: map[string]struct{}{}}
	if stateDir == "" {
		return m
	}
	sum := sha256.Sum256([]byte(target))
	m.path = filepath.Join(stateDir, fmt.Sprintf("written-%s-%x.json", kind, sum[:8]))

	data, err := os.ReadFile(m.path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("prune manifest unreadable; treating it as empty", "path", m.path, "err", err)
		}
		return m
	}
	var rec manifestRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		slog.Warn("prune manifest corrupt; treating it as empty", "path", m.path, "err", err)
		return m
	}
	if rec.Version != manifestVersion || rec.Kind != kind || rec.Target != target {
		slog.Warn("prune manifest does not belong to this target; treating it as empty", "path", m.path, "kind", rec.Kind, "target", rec.Target)
		return m
	}
	for _, name := range rec.Names {
		m.names[name] = struct{}{}
	}
	return m
}

// Has reports whether gaal wrote name into the target.
func (m *Manifest) Has(name string) bool {
	slog.Debug("checking prune manifest", "kind", m.Kind, "target", m.Target, "name", name)
	_, ok := m.names[name]
	return ok
}

// Add records that gaal wrote name into the target. Call it only after the
// write succeeded.
func (m *Manifest) Add(name string) {
	slog.Debug("recording written entry", "kind", m.Kind, "target", m.Target, "name", name)
	m.names[name] = struct{}{}
}

// Remove forgets name. Call it only after the entry was deleted.
func (m *Manifest) Remove(name string) {
	slog.Debug("forgetting written entry", "kind", m.Kind, "target", m.Target, "name", name)
	delete(m.names, name)
}

// Names returns the recorded names in sorted order.
func (m *Manifest) Names() []string {
	slog.Debug("listing written entries", "kind", m.Kind, "target", m.Target, "count", len(m.names))
	out := make([]string, 0, len(m.names))
	for name := range m.names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Save writes the manifest atomically (temporary file, then rename) with
// private permissions, or removes the file when nothing is recorded. It does
// nothing when the manifest has no state directory.
func (m *Manifest) Save() error {
	slog.Debug("saving prune manifest", "kind", m.Kind, "target", m.Target, "entries", len(m.names), "path", m.path)
	if m.path == "" {
		return nil
	}
	if len(m.names) == 0 {
		if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(manifestRecord{Version: manifestVersion, Kind: m.Kind, Target: m.Target, Names: m.Names()})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.path), filepath.Base(m.path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, m.path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
