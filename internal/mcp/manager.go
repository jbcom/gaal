package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/getgaal/gaal/internal/config"
	"github.com/getgaal/gaal/internal/core/agent"
	"github.com/getgaal/gaal/internal/discover"
	"github.com/getgaal/gaal/internal/httpx"
	"github.com/getgaal/gaal/internal/prune"
	"github.com/getgaal/gaal/internal/urlx"
)

// serverEntry mirrors the MCP server JSON structure used by Claude Desktop,
// VS Code and other compatible clients.
type serverEntry struct {
	Type           string            `json:"type,omitempty"`
	Command        string            `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	HTTPHeaders    map[string]string `json:"http_headers,omitempty"`
	EnvHTTPHeaders map[string]string `json:"env_http_headers,omitempty"`
}

// mcpServersDoc is the top-level document shape most MCP clients expect.
type mcpServersDoc struct {
	MCPServers map[string]serverEntry `json:"mcpServers"`
	// Extra fields preserved during round-trip.
	Extra map[string]json.RawMessage `json:"-"`
}

// Status describes one MCP entry.
type Status struct {
	Name    string
	Target  string
	Present bool
	Dirty   bool // true when stored config differs from the configured inline entry
	Err     error
}

// Manager handles MCP server configuration files.
type Manager struct {
	mcps     []config.ConfigMcp
	home     string // user home directory for ~/ expansion and agent path resolution
	workDir  string // workspace root that project-scoped (relative) targets resolve against
	stateDir string // gaal state root for snapshot writing
	warnOnce sync.Once
}

// NewManager creates a new MCP Manager. workDir is the workspace root that
// project-scoped agent targets (e.g. codex's ".codex/config.toml",
// claude-code's ".mcp.json") resolve relative to — the same role workDir
// plays for skill.Manager and content.Manager. Before #278 this fell back
// to the OS process's actual working directory, an implicit assumption
// that happened to hold only because gaal is always invoked from the
// intended workspace root; it is now resolved explicitly like every other
// manager.
func NewManager(mcps []config.ConfigMcp, home, workDir, stateDir string) *Manager {
	slog.Debug("creating mcp manager", "entries", len(mcps), "home", home, "workDir", workDir)
	return &Manager{mcps: mcps, home: home, workDir: workDir, stateDir: stateDir}
}

// resolvedMCPs expands each ConfigMcp into one or more concrete entries with
// Target resolved from the agent registry. Entries with an explicit Target
// are kept as-is (backward compat, deprecated). Entries without Target use the
// Agents + Global fields to fan out one entry per agent.
func (m *Manager) resolvedMCPs() []config.ConfigMcp {
	slog.Debug("resolving mcp targets", "count", len(m.mcps))
	m.warnOnce.Do(m.emitConfigWarnings)
	var out []config.ConfigMcp
	for _, mc := range m.mcps {
		if mc.Target != "" {
			slog.Warn("mcp: 'target' field is deprecated; use 'agents' and 'global' instead",
				"name", mc.Name, "target", mc.Target)
			out = append(out, mc)
			continue
		}

		if len(mc.Agents) == 0 {
			slog.Warn("mcp: no target and no agents configured, entry skipped", "name", mc.Name)
			continue
		}

		agentNames := mc.Agents
		if len(agentNames) == 1 && agentNames[0] == "*" {
			agentNames = agent.Names()
		}

		for _, agentName := range agentNames {
			for _, root := range m.roots(mc) {
				var (
					target string
					ok     bool
				)
				if mc.Global {
					target, ok = agent.GlobalMCPConfigPath(agentName, m.home)
				} else {
					target, ok = agent.ProjectMCPConfigPath(agentName, m.home)
					if ok {
						target = joinWorkDirIfRelative(target, filepath.Join(m.workDir, root))
					}
				}
				if !ok || target == "" {
					slog.Debug("mcp: agent has no mcp config for this scope, skipping",
						"name", mc.Name, "agent", agentName, "root", root, "global", mc.Global)
					continue
				}
				resolved := mc
				resolved.Target = target
				slog.Debug("mcp: resolved target", "name", mc.Name, "agent", agentName, "root", root, "target", target, "global", mc.Global)
				out = append(out, resolved)
			}
		}
	}
	return out
}

// roots returns the effective root list to fan mc out across: mc.Roots
// resolved via discover.ResolveRoots (explicit list, "*" auto-discovery, or
// a mix), or [""] when mc declares no roots — the pre-roots: behaviour of
// resolving once against workDir. Global entries always resolve to [""];
// roots: only applies to project scope, since a global entry has exactly
// one target (the agent's user-global config file) regardless of how many
// sub-repos exist under workDir.
//
// Mirrors skill.Manager.roots and content.Manager.roots — all three
// delegate to discover.ResolveRoots so "roots:" behaves identically
// wherever it appears in a gaal.yaml.
func (m *Manager) roots(mc config.ConfigMcp) []string {
	if mc.Global || len(mc.Roots) == 0 {
		return []string{""}
	}
	return discover.ResolveRoots(mc.Roots, m.workDir)
}

// joinWorkDirIfRelative resolves a project-scope target against workDir,
// mirroring skill.Manager's and content.Manager's existing project-path
// resolution. target is left unchanged when it is already absolute —
// ProjectMCPConfigPath already expands a ~/-prefixed
// ProjectMCPConfigFile to an absolute path before this runs, so only the
// genuinely workspace-relative case (e.g. ".mcp.json", ".codex/config.toml")
// needs joining here; an empty target (unsupported scope) is returned as-is.
func joinWorkDirIfRelative(target, workDir string) string {
	if target == "" || filepath.IsAbs(target) {
		return target
	}
	return filepath.Join(workDir, target)
}

// emitConfigWarnings surfaces issues that depend on the user's MCP config
// but aren't tied to a single sync entry. Runs at most once per Manager
// (gated by warnOnce) so the messages don't repeat across resolvedMCPs
// calls from Sync, Status, and Prune.
//
// Per-agent behavioural constraints (unsupported platforms, project/global
// MCP scope missing) come from [agent.CollectWarnings] — no hard-coded
// agent names live here.
func (m *Manager) emitConfigWarnings() {
	m.emitBehaviorWarnings()
}

// emitBehaviorWarnings groups the configured MCP entries by scope and
// asks the agent registry for the behaviour mismatches that apply.
//
// Entries using the deprecated `target:` field are skipped here — they
// bypass agent resolution entirely (a separate deprecation warning fires
// inside resolvedMCPs). Entries with neither `target:` nor `agents:` are
// also skipped.
func (m *Manager) emitBehaviorWarnings() {
	var projectAgents, globalAgents []string
	for _, mc := range m.mcps {
		if mc.Target != "" || len(mc.Agents) == 0 {
			continue
		}
		if mc.Global {
			globalAgents = append(globalAgents, mc.Agents...)
		} else {
			projectAgents = append(projectAgents, mc.Agents...)
		}
	}
	warnings := agent.CollectWarnings(runtime.GOOS,
		agent.Group{Scope: agent.ScopeMCPProject, Agents: projectAgents},
		agent.Group{Scope: agent.ScopeMCPGlobal, Agents: globalAgents},
	)
	for _, w := range warnings {
		slog.Warn("mcp: "+w.Msg,
			"agent", w.Agent, "scope", w.Scope, "code", w.Code, "hint", w.Hint)
	}
}

// Sync applies every MCP configuration entry. A failure on one entry does not
// abort the rest — every entry is attempted, and the per-entry errors are
// joined via errors.Join so callers can inspect each underlying cause via
// errors.As / errors.Is.
func (m *Manager) Sync(ctx context.Context) error {
	var errs []error
	for _, mc := range m.resolvedMCPs() {
		if err := m.syncOne(ctx, mc); err != nil {
			errs = append(errs, fmt.Errorf("mcp %q: %w", mc.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) syncOne(ctx context.Context, mc config.ConfigMcp) error {
	slog.DebugContext(ctx, "syncing mcp entry", "name", mc.Name, "target", mc.Target)
	var entry serverEntry

	switch {
	case mc.Inline != nil:
		slog.DebugContext(ctx, "mcp inline definition", "name", mc.Name, "type", mc.Inline.Type, "command", mc.Inline.Command, "url", urlx.Redact(mc.Inline.URL))
		entry = inlineServerEntry(mc.Inline, strings.EqualFold(extOf(mc.Target), ".toml"))

	case mc.Source != "":
		slog.DebugContext(ctx, "mcp remote source", "name", mc.Name, "url", urlx.Redact(mc.Source))
		var err error
		entry, err = fetchRemoteEntry(ctx, mc.Source, mc.Name)
		if err != nil {
			return err
		}

	default:
		return fmt.Errorf("no source or inline config provided")
	}

	written, err := upsertIntoTarget(mc.Target, mc.Name, entry)
	if err != nil {
		return err
	}
	if !written {
		return nil // the target's agent is not installed: nothing was written, nothing is owned
	}
	m.writeMCPSnapshot(mc.Target)
	// Record ownership only after the write succeeded: prune removes only
	// what gaal wrote, and only while it is still what gaal wrote.
	m.recordWritten(mc.Target, mc.Name)
	return nil
}

// recordWritten notes in the target's ownership manifest that gaal wrote name,
// and forgets recorded names the file no longer holds, so a server its owner
// removed and someone else later re-adds under the same name is not mistaken
// for gaal's. A failure to save is logged, not returned: the worst outcome is
// that prune leaves a server alone.
func (m *Manager) recordWritten(target, name string) {
	slog.Debug("recording written mcp entry", "name", name, "target", target)
	written := prune.OpenManifest(m.stateDir, prune.KindMCP, target)
	servers, err := codecFor(target).ReadServers(target)
	if err != nil {
		slog.Warn("could not read back the mcp entries gaal wrote; prune will leave them alone", "target", target, "err", err)
		return
	}
	for _, recorded := range written.Names() {
		if _, present := servers[recorded]; !present {
			written.Remove(recorded)
		}
	}
	// Fingerprint the entry as the file holds it now, read back through the
	// codec, so planning later compares like with like.
	if entry, present := servers[name]; present {
		written.Add(name, entryFingerprint(entry))
	}
	if err := written.Save(); err != nil {
		slog.Warn("could not record the mcp entries gaal wrote; prune will leave them alone", "target", target, "err", err)
	}
}

// writeMCPSnapshot records the current state of the target config file so that
// discover.computeMCPDrift can apply the fast path on subsequent status checks.
func (m *Manager) writeMCPSnapshot(target string) {
	if m.stateDir == "" {
		return
	}
	slog.Debug("writing mcp snapshot", "target", target)
	rec, err := discover.Record(target)
	if err != nil {
		slog.Warn("mcp snapshot failed", "target", target, "err", err)
		return
	}
	snap := discover.Snapshot{filepath.Base(target): rec}
	key := "mcp-" + discover.WorkdirKey(target)
	if err := discover.Save(discover.SnapshotPath(m.stateDir, key), snap); err != nil {
		slog.Warn("mcp snapshot save failed", "target", target, "err", err)
	}
}

// fetchRemoteEntry downloads a JSON config file and extracts the entry for name.
// If the remote file is a full mcpServers document the matching key is extracted;
// otherwise the whole document is treated as a single server entry.
func fetchRemoteEntry(ctx context.Context, rawURL, name string) (serverEntry, error) {
	if err := urlx.ValidateRemoteFetchURL(rawURL); err != nil {
		return serverEntry{}, err
	}
	safeURL := urlx.Redact(rawURL)
	slog.DebugContext(ctx, "fetching remote mcp config", "url", safeURL, "name", name)
	req, err := httpx.NewRequest(ctx, http.MethodGet, rawURL)
	if err != nil {
		return serverEntry{}, fmt.Errorf("building request: %w", err)
	}

	resp, err := httpx.Client().Do(req)
	if err != nil {
		return serverEntry{}, fmt.Errorf("fetching %s: %w", safeURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return serverEntry{}, fmt.Errorf("fetching %s: HTTP %d", safeURL, resp.StatusCode)
	}

	// Cap the JSON body so a hostile or runaway server cannot OOM the
	// process. 16 MiB is well above any realistic mcpServers document.
	body := io.LimitReader(resp.Body, httpx.MaxBodyBytes+1)

	// Try to decode as a full mcpServers document first.
	var doc struct {
		MCPServers map[string]serverEntry `json:"mcpServers"`
	}
	if err := json.NewDecoder(body).Decode(&doc); err != nil {
		return serverEntry{}, fmt.Errorf("decoding JSON: %w", err)
	}

	if len(doc.MCPServers) > 0 {
		if e, ok := doc.MCPServers[name]; ok {
			return e, nil
		}
		// Return all entries merged? — just take the first entry with "name" key.
		for k, e := range doc.MCPServers {
			slog.Warn("mcp: server name not found in remote, using first entry", "wanted", name, "found", k)
			return e, nil
		}
	}

	return serverEntry{}, fmt.Errorf("no server entry found in %s", safeURL)
}

// entryFingerprint hashes a server entry as a codec returns it.
func entryFingerprint(entry serverEntry) string {
	slog.Debug("fingerprinting mcp entry", "type", entry.Type)
	data, err := json.Marshal(entry)
	if err != nil {
		return ""
	}
	return prune.FingerprintBytes(data)
}

// ownedServer reports whether the manifest owns the server name and the entry
// the file holds now is still what gaal wrote.
func ownedServer(written *prune.Manifest, servers map[string]serverEntry, name string) bool {
	slog.Debug("checking mcp ownership", "name", name)
	entry, present := servers[name]
	return present && written.Owns(name, entryFingerprint(entry))
}

// mergeIntoTarget reads the target config file (JSON or TOML, picked by
// extension), upserts the named entry, and writes it back. If the target's
// parent directory does not already exist the entry is silently skipped:
// sync never creates agent-owned directories as a side effect. A parent
// that exists but is not a directory is reported as an error (user
// misconfiguration).
func mergeIntoTarget(target, name string, entry serverEntry) error {
	_, err := upsertIntoTarget(target, name, entry)
	return err
}

// upsertIntoTarget is mergeIntoTarget that also reports whether it wrote: false
// with a nil error means the target's parent directory does not exist and the
// entry was skipped.
func upsertIntoTarget(target, name string, entry serverEntry) (bool, error) {
	slog.Debug("merging mcp entry into target", "name", name, "target", target)

	parent := filepath.Dir(target)
	info, err := os.Stat(parent)
	if err != nil {
		if os.IsNotExist(err) {
			slog.Warn("mcp: skipping entry — target parent directory does not exist",
				"name", name, "target", target, "parent", parent)
			return false, nil
		}
		return false, fmt.Errorf("stat %s: %w", parent, err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", parent)
	}

	codec := codecFor(target)
	servers, err := codec.ReadServers(target)
	if err != nil {
		return false, err
	}
	if servers == nil {
		servers = map[string]serverEntry{}
	}
	servers[name] = entry

	if err := codec.WriteServers(target, servers); err != nil {
		return false, fmt.Errorf("writing config %s: %w", target, err)
	}

	slog.Debug("mcp config updated", "name", name, "target", target)
	return true, nil
}

// Prune removes the MCP entries PrunePlan lists and nothing else.
func (m *Manager) Prune(ctx context.Context) error {
	slog.DebugContext(ctx, "pruning orphan mcp entries")
	_, err := m.ApplyPrune(ctx, m.PrunePlan(ctx).Items)
	return err
}

// PrunePlan lists the mcpServers entries a prune would delete: names present
// in a target file that a config entry writes to but that no entry declares for
// that file. It writes nothing. A target that cannot be read is skipped and
// reported. The dry-run and the real prune share this function, which is what
// keeps the preview exact.
func (m *Manager) PrunePlan(ctx context.Context) prune.Plan {
	slog.DebugContext(ctx, "planning mcp prune")

	// Keyed by the canonical path so two spellings of one file are judged
	// together; display keeps the first spelling seen, for the plan.
	keepPerTarget := make(map[string]map[string]struct{})
	display := make(map[string]string)
	for _, mc := range m.resolvedMCPs() {
		key := prune.Canonical(mc.Target)
		if keepPerTarget[key] == nil {
			keepPerTarget[key] = make(map[string]struct{})
			display[key] = mc.Target
		}
		keepPerTarget[key][mc.Name] = struct{}{}
	}

	var plan prune.Plan
	for key, keep := range keepPerTarget {
		target := display[key]
		servers, err := codecFor(target).ReadServers(target)
		if err != nil {
			slog.Warn("mcp prune: cannot read target", "target", target, "err", err)
			plan.Skips = append(plan.Skips, prune.Skip{Kind: prune.KindMCP, Target: target, Reason: fmt.Sprintf("cannot read: %v", err)})
			continue
		}
		// Only servers gaal itself wrote (the ownership manifest) are
		// candidates: one an app or the user added to the same file is never
		// pruned however it is named.
		written := prune.OpenManifest(m.stateDir, prune.KindMCP, target)
		for name := range servers {
			if _, ok := keep[name]; ok || !ownedServer(written, servers, name) {
				continue
			}
			plan.Items = append(plan.Items, prune.Item{Kind: prune.KindMCP, Target: target, Name: name})
		}
	}
	plan.Sort()
	return plan
}

// ApplyPrune removes the given MCP entries from their target files and returns
// the ones it removed. Items of other kinds are ignored. A failure on one
// target does not stop the rest; the failures are joined into the returned
// error so a prune that could not write what it planned does not report
// success.
func (m *Manager) ApplyPrune(ctx context.Context, items []prune.Item) ([]prune.Item, error) {
	slog.DebugContext(ctx, "applying mcp prune", "items", len(items))

	byTarget := make(map[string][]prune.Item)
	var order []string
	for _, it := range items {
		if it.Kind != prune.KindMCP {
			continue
		}
		if _, seen := byTarget[it.Target]; !seen {
			order = append(order, it.Target)
		}
		byTarget[it.Target] = append(byTarget[it.Target], it)
	}

	var deleted []prune.Item
	var errs []error
	for _, target := range order {
		codec := codecFor(target)
		servers, err := codec.ReadServers(target)
		if err != nil {
			slog.Warn("mcp prune: cannot read target", "target", target, "err", err)
			errs = append(errs, fmt.Errorf("pruning mcp entries in %s: %w", target, err))
			continue
		}
		written := prune.OpenManifest(m.stateDir, prune.KindMCP, target)
		var removed []prune.Item
		for _, it := range byTarget[target] {
			if _, ok := servers[it.Name]; !ok {
				continue
			}
			// The planner only lists what the manifest owns; check again,
			// against the file as it is now, so an item that did not come from
			// it, or one replaced since planning, can never delete anything.
			if !ownedServer(written, servers, it.Name) {
				slog.Warn("refusing to prune an mcp entry gaal did not write", "name", it.Name, "target", target)
				continue
			}
			slog.Info("pruning orphan mcp entry", "name", it.Name, "target", target)
			delete(servers, it.Name)
			removed = append(removed, it)
		}
		if len(removed) == 0 {
			continue
		}
		if err := codec.WriteServers(target, servers); err != nil {
			slog.Warn("mcp prune: write error", "target", target, "err", err)
			errs = append(errs, fmt.Errorf("pruning mcp entries in %s: %w", target, err))
			continue
		}
		// Refresh snapshot so next status check reflects the pruned state.
		m.writeMCPSnapshot(target)
		for _, it := range removed {
			written.Remove(it.Name)
		}
		if err := written.Save(); err != nil {
			slog.Warn("could not update the mcp ownership manifest", "target", target, "err", err)
		}
		deleted = append(deleted, removed...)
	}
	return deleted, errors.Join(errs...)
}

// Status returns the presence state of every MCP entry.
func (m *Manager) Status(_ context.Context) []Status {
	resolved := m.resolvedMCPs()
	slog.Debug("checking mcp status", "count", len(resolved))
	statuses := make([]Status, 0, len(resolved))

	for _, mc := range resolved {
		st := Status{Name: mc.Name, Target: mc.Target}

		servers, err := codecFor(mc.Target).ReadServers(mc.Target)
		if err != nil {
			st.Err = err
			statuses = append(statuses, st)
			continue
		}
		if stored, found := servers[mc.Name]; found {
			st.Present = true
			// For inline configs we can detect divergence without I/O.
			if mc.Inline != nil {
				want := inlineServerEntry(mc.Inline, strings.EqualFold(extOf(mc.Target), ".toml"))
				st.Dirty = !serverEntryEqual(stored, want)
			}
		}

		statuses = append(statuses, st)
	}

	return statuses
}

// serverEntryEqual reports whether two serverEntry values are semantically equal.
// Nil and empty slices/maps are treated as equivalent.
func serverEntryEqual(a, b serverEntry) bool {
	slog.Debug("comparing mcp server entries")
	if a.Type != b.Type {
		return false
	}
	if a.Command != b.Command {
		return false
	}
	if a.URL != b.URL {
		return false
	}
	if len(a.Args) != len(b.Args) {
		return false
	}
	for i := range a.Args {
		if a.Args[i] != b.Args[i] {
			return false
		}
	}
	if len(a.Env) != len(b.Env) {
		return false
	}
	for k, v := range a.Env {
		if b.Env[k] != v {
			return false
		}
	}
	return stringMapEqual(a.Headers, b.Headers) &&
		stringMapEqual(a.HTTPHeaders, b.HTTPHeaders) &&
		stringMapEqual(a.EnvHTTPHeaders, b.EnvHTTPHeaders)
}

func inlineServerEntry(item *config.ConfigMcpItem, tomlTarget bool) serverEntry {
	slog.Debug("building inline mcp server entry", "type", item.Type, "toml", tomlTarget, "url", urlx.Redact(item.URL))
	entry := serverEntry{
		Command: item.Command,
		Args:    item.Args,
		Env:     item.Env,
		URL:     item.URL,
	}
	typ := item.Type
	if typ == "" {
		if item.URL != "" {
			typ = "http"
		} else {
			typ = "stdio"
		}
	}
	if !tomlTarget && typ != "stdio" {
		entry.Type = typ
	}
	if len(item.Headers) == 0 {
		return entry
	}
	if tomlTarget {
		entry.HTTPHeaders = map[string]string{}
		entry.EnvHTTPHeaders = map[string]string{}
		for name, header := range item.Headers {
			if header.Env != "" {
				entry.EnvHTTPHeaders[name] = header.Env
				continue
			}
			entry.HTTPHeaders[name] = header.Value
		}
		if len(entry.HTTPHeaders) == 0 {
			entry.HTTPHeaders = nil
		}
		if len(entry.EnvHTTPHeaders) == 0 {
			entry.EnvHTTPHeaders = nil
		}
		return entry
	}
	entry.Headers = map[string]string{}
	for name, header := range item.Headers {
		if header.Env != "" {
			entry.Headers[name] = "${" + header.Env + "}"
			continue
		}
		entry.Headers[name] = header.Value
	}
	return entry
}

func stringMapEqual(a, b map[string]string) bool {
	slog.Debug("comparing string maps", "left", len(a), "right", len(b))
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// LoadServers reads the given MCP config file and returns the full inline
// definition of every server, keyed by name. JSON and TOML config files are
// both supported (extension-based dispatch). Returns nil, nil when the file
// does not exist or has no servers entry.
func LoadServers(configFile string) (map[string]config.ConfigMcpItem, error) {
	slog.Debug("loading mcp servers", "file", configFile)
	servers, err := codecFor(configFile).ReadServers(configFile)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, nil
	}
	out := make(map[string]config.ConfigMcpItem, len(servers))
	for name, s := range servers {
		headers := make(map[string]config.ConfigMcpHeader, len(s.Headers)+len(s.HTTPHeaders)+len(s.EnvHTTPHeaders))
		for k, v := range s.Headers {
			headers[k] = config.ConfigMcpHeader{Value: v}
		}
		for k, v := range s.HTTPHeaders {
			headers[k] = config.ConfigMcpHeader{Value: v}
		}
		for k, v := range s.EnvHTTPHeaders {
			headers[k] = config.ConfigMcpHeader{Env: v}
		}
		if len(headers) == 0 {
			headers = nil
		}
		out[name] = config.ConfigMcpItem{
			Type:    s.Type,
			Command: s.Command,
			Args:    s.Args,
			Env:     s.Env,
			URL:     s.URL,
			Headers: headers,
		}
	}
	return out, nil
}

// ListServers reads the given MCP config file and returns a sorted list of
// server names. Returns nil, nil when the file does not exist (the agent is
// simply not installed on this machine).
func ListServers(configFile string) ([]string, error) {
	slog.Debug("listing mcp servers", "file", configFile)
	servers, err := codecFor(configFile).ReadServers(configFile)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
