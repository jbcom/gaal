package prune

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// manifestVersion is bumped when the record layout changes; a file with any
// other version (including none) is read as empty, which is the safe direction:
// an empty manifest owns nothing, so prune deletes nothing.
//
// Version 2 records a fingerprint per entry. Version 1 listed names only, which
// could not tell an entry gaal wrote from one the user deleted and recreated
// under the same name between two syncs.
const manifestVersion = 2

// Manifest records the entries gaal itself wrote into one target: the skill
// directories it installed into a skills dir, or the servers it upserted into
// one MCP config file. Prune removes only entries the manifest owns, so a skill
// another tool installed, a skill a repository tracks, or an MCP server an app
// wrote into the same file is never touched however it is named.
//
// Ownership is a name plus a fingerprint of what gaal wrote (a content hash of
// the installed tree, or of the server entry). An entry whose current content no
// longer matches was replaced or edited by someone else and is not gaal's.
//
// A manifest lives in the gaal state directory, never inside the target, so
// gaal drops no files into skills dirs or repositories. One file per target,
// keyed by the target's canonical path (symlinks resolved), so two spellings of
// one directory share a record. The file name is a hash of that path and the
// record repeats the full path and kind, which is checked on load so a hash
// collision cannot hand one target's ownership to another. Anything that cannot
// be verified is read as an empty manifest.
type Manifest struct {
	Kind   Kind
	Target string
	path   string
	owned  map[string]string // entry name -> fingerprint of what gaal wrote
}

type manifestRecord struct {
	Version int               `json:"version"`
	Kind    Kind              `json:"kind"`
	Target  string            `json:"target"`
	Entries map[string]string `json:"entries"`
}

// Canonical returns path made absolute and clean, with symlinks resolved on its
// longest existing prefix, so a path that does not exist yet still maps to the
// same key as the directory it will be created in. Two spellings of one
// directory (a symlinked home, /tmp versus /private/tmp, a trailing separator)
// canonicalise to the same string.
func Canonical(path string) string {
	slog.Debug("canonicalising path", "path", path)
	clean := filepath.Clean(path)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	var tail []string
	for current := clean; ; {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(current)
		if parent == current {
			return clean
		}
		tail = append(tail, filepath.Base(current))
		current = parent
	}
}

// validName reports whether name is a single directory entry: never empty, a
// dot entry or something containing a separator, which could make a delete
// reach the skills directory itself or leave it.
func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// OpenManifest loads the manifest for target under stateDir. A missing,
// unreadable, unverifiable or foreign file yields an empty manifest. With an
// empty stateDir nothing is persisted and nothing is owned.
func OpenManifest(stateDir string, kind Kind, target string) *Manifest {
	slog.Debug("opening prune manifest", "kind", kind, "target", target, "stateDir", stateDir)
	target = Canonical(target)
	m := &Manifest{Kind: kind, Target: target, owned: map[string]string{}}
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
		slog.Warn("prune manifest does not belong to this target or is from another version; treating it as empty", "path", m.path, "version", rec.Version, "kind", rec.Kind, "target", rec.Target)
		return m
	}
	for name, fingerprint := range rec.Entries {
		if validName(name) {
			m.owned[name] = fingerprint
		}
	}
	return m
}

// Owns reports whether gaal wrote name into the target and what is there now is
// still what it wrote.
func (m *Manifest) Owns(name, fingerprint string) bool {
	slog.Debug("checking prune manifest", "kind", m.Kind, "target", m.Target, "name", name)
	recorded, ok := m.owned[name]
	return ok && recorded == fingerprint
}

// Add records that gaal wrote name into the target, with the fingerprint of
// what it wrote. Call it only after the write succeeded. A name that is not a
// single entry is ignored.
func (m *Manifest) Add(name, fingerprint string) {
	slog.Debug("recording written entry", "kind", m.Kind, "target", m.Target, "name", name)
	if !validName(name) {
		slog.Warn("not recording an entry name that is not a single directory entry", "name", name, "target", m.Target)
		return
	}
	m.owned[name] = fingerprint
}

// Remove forgets name. Call it only after the entry was deleted.
func (m *Manifest) Remove(name string) {
	slog.Debug("forgetting written entry", "kind", m.Kind, "target", m.Target, "name", name)
	delete(m.owned, name)
}

// Names returns the recorded names in sorted order.
func (m *Manifest) Names() []string {
	slog.Debug("listing written entries", "kind", m.Kind, "target", m.Target, "count", len(m.owned))
	out := make([]string, 0, len(m.owned))
	for name := range m.owned {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Save writes the manifest atomically (temporary file, then rename) with
// private permissions, or removes the file when nothing is recorded. It does
// nothing when the manifest has no state directory.
func (m *Manifest) Save() error {
	slog.Debug("saving prune manifest", "kind", m.Kind, "target", m.Target, "entries", len(m.owned), "path", m.path)
	if m.path == "" {
		return nil
	}
	if len(m.owned) == 0 {
		if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(manifestRecord{Version: manifestVersion, Kind: m.Kind, Target: m.Target, Entries: m.owned})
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

// FingerprintBytes returns a stable content hash of data.
func FingerprintBytes(data []byte) string {
	slog.Debug("fingerprinting bytes", "len", len(data))
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FingerprintPath returns a stable hash of what is at path: a symlink hashes
// its target string (so a link to a tree is not the tree), a directory hashes
// every file's relative path and content in sorted order, and a file hashes its
// content. A missing path has no fingerprint.
func FingerprintPath(path string) (string, error) {
	slog.Debug("fingerprinting path", "path", path)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "link\x00%s", target)
	case info.IsDir():
		err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(path, p)
			if d.IsDir() {
				_, _ = fmt.Fprintf(h, "dir\x00%s\x00", filepath.ToSlash(rel))
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			_, _ = fmt.Fprintf(h, "file\x00%s\x00%x\x00", filepath.ToSlash(rel), sum)
			return nil
		})
		if err != nil {
			return "", err
		}
	default:
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		_, _ = fmt.Fprintf(h, "file\x00%x", sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
