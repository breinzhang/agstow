package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// defaultAgentPreset is the preset selected when no target root is
	// configured anywhere in the resolution chain.
	defaultAgentPreset = "claude"
	// schemaVersion2 marks the native multi-target project state model
	// introduced in agstow v0.3.0.
	schemaVersion2 = 2
)

// agentPresetDirs maps built-in agent preset names to the target directories
// they represent inside a project. Lookup keys are lowercase; resolution is
// case-insensitive.
var agentPresetDirs = map[string]string{
	"claude":  ".claude",
	"agents":  ".agents",
	"codex":   ".agents",
	"cursor":  ".cursor",
	"gemini":  ".gemini",
	"copilot": ".github/copilot",
}

// agentPresetOrder keeps a stable listing order for errors and docs.
var agentPresetOrder = []string{"claude", "agents", "codex", "cursor", "gemini", "copilot"}

// agentPresetNames returns the canonical preset names in stable order.
func agentPresetNames() []string {
	names := make([]string, 0, len(agentPresetOrder))
	names = append(names, agentPresetOrder...)
	return names
}

// agentPresetDir resolves a preset name (case-insensitive) to its directory.
func agentPresetDir(name string) (string, bool) {
	dir, ok := agentPresetDirs[strings.ToLower(strings.TrimSpace(name))]
	return dir, ok
}

// expandAgentFlag parses repeated/comma-separated --agent values
// (case-insensitive), deduplicates them and preserves a stable order.
// Unknown preset names yield an error listing the supported presets.
func expandAgentFlag(values []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			dir, ok := agentPresetDir(name)
			if !ok {
				return nil, fmt.Errorf("unknown agent %q; supported agents: %s", name, strings.Join(agentPresetNames(), ", "))
			}
			key := strings.ToLower(dir)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, dir)
		}
	}
	return out, nil
}

// mergeTargetRoots merges explicit CLI targets (from --target and --agent)
// with configured targets, deduplicating case-insensitively (Windows-safe)
// while preserving the first-seen order. Values are expanded and cleaned;
// "." collapses to the default target root.
func mergeTargetRoots(targetRoots ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, group := range targetRoots {
		for _, raw := range group {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			cleaned := filepath.Clean(expandVars(trimmed))
			if cleaned == "." {
				cleaned = defaultTargetRoot
			}
			key := strings.ToLower(cleaned)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, cleaned)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// projectTargetConfig captures the per-target declarations of a v2 project
// state file.
type projectTargetConfig struct {
	SkillGroups []string            `json:"skillGroups,omitempty"`
	Links       map[string][]string `json:"links,omitempty"`
}

// targetState is the in-memory per-target declaration view used by all
// commands after transparent v1->v2 normalization.
type targetState struct {
	TargetRoot  string
	SkillGroups []string
	Links       map[string][]string
}

// projectViewState is the normalized in-memory view of project state,
// regardless of the on-disk schema version.
type projectViewState struct {
	ProjectRoot   string
	SourceRoot    string
	GitExclude    *bool
	SchemaVersion int
	Targets       []targetState
}

// validateTargetKey accepts clean relative target directory keys such as
// ".claude" or ".github/copilot", plus normalized absolute paths (stored
// verbatim so external targets keep working across machines). Relative keys
// reject '..', '.' segments, leading/trailing whitespace, empty paths and
// control characters after a uniform backslash-to-slash conversion, so a
// relative Windows-style escape like "..\escape" can never pass validation.
func validateTargetKey(key string) error {
	// H4: whitespace and control-character checks come first and cover BOTH
	// relative and absolute keys — they used to run only on the relative
	// branch, letting "/tmp/foo " or "/tmp/foo\nbar" through.
	if strings.TrimSpace(key) == "" || strings.TrimSpace(key) != key {
		return fmt.Errorf("invalid target key %q: must not be empty or have leading/trailing whitespace", key)
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid target key %q: must not contain control characters", key)
		}
	}
	if filepath.IsAbs(key) || filepath.IsAbs(filepath.ToSlash(key)) {
		// H4: compare the ORIGINAL key with filepath.Clean(key) directly —
		// canonicalizing first defeats the Clean check because symlink-aware
		// evaluation can normalize the very segments we must reject
		// (e.g. "/tmp/a/../b").
		if filepath.Clean(key) != key {
			return fmt.Errorf("invalid target key %q: must be a clean absolute path", key)
		}
		canonical, err := canonicalTargetRootPath(key)
		if err != nil {
			return fmt.Errorf("invalid target key %q: %w", key, err)
		}
		if strings.TrimSpace(canonical) == "" {
			return fmt.Errorf("invalid target key %q: empty canonical absolute path", key)
		}
		if filepath.ToSlash(filepath.Clean(canonical)) != filepath.ToSlash(canonical) {
			return fmt.Errorf("invalid target key %q: must be a clean absolute path", key)
		}
		return nil
	}
	// H4: normalize Windows-style separators ourselves; on Unix
	// filepath.ToSlash is a no-op and would leave "a\..\..\escape" intact.
	norm := strings.ReplaceAll(key, "\\", "/")
	// P2R3 High-1: clean with slash semantics (path.Clean), never with the
	// OS-dependent filepath.Clean — on Windows filepath.Clean would convert
	// "/" back to "\\" and make the equality checks below fail for every
	// nested relative key such as ".github/copilot".
	cleaned := path.Clean(norm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("invalid target key %q: must stay inside the project root", key)
	}
	// A key that changes under Clean carried interior '.'/'..' segments or
	// duplicate or trailing separators; reject it instead of silently
	// collapsing.
	if cleaned != norm {
		return fmt.Errorf("invalid target key %q: must be a clean relative path", key)
	}
	for _, segment := range strings.Split(norm, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("invalid target key %q: must not contain '.' or '..' segments", key)
		}
	}
	return nil
}

// uniqueJSONObjectField decodes one object-valued field of a JSON document
// with duplicate-key detection. The field must be a JSON object whose keys
// are strings; the raw value of every entry is returned. It reports an error
// when the field is absent, when it is not an object, or when it contains
// duplicate keys.
func uniqueJSONObjectField(raw []byte, field string) (map[string]json.RawMessage, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("expected a JSON object: %w", err)
	}
	value, ok := probe[field]
	if !ok {
		return nil, fmt.Errorf("missing %q object", field)
	}
	return uniqueJSONObject(value)
}

// readProjectConfigView loads a project state file and returns the
// normalized multi-target view. v1 files (no schemaVersion or
// schemaVersion == 1) are transparently mapped to a single-target view; the
// file itself is never modified.
func readProjectConfigView(path string) (projectViewState, error) {
	var view projectViewState
	raw, err := os.ReadFile(path)
	if err != nil {
		return view, err
	}
	// L2: decode the top level through uniqueJSONObject so duplicate
	// "targets" (or "schemaVersion") keys are rejected instead of being
	// silently collapsed by Go's map decoding.
	if _, dupErr := uniqueJSONObject(raw); dupErr != nil {
		return view, fmt.Errorf("invalid project config %s: %w", path, dupErr)
	}
	var base struct {
		SchemaVersion *int   `json:"schemaVersion"`
		ProjectRoot   string `json:"projectRoot"`
		SourceRoot    string `json:"sourceRoot"`
		GitExclude    *bool  `json:"gitExclude"`
	}
	if err := json.Unmarshal(raw, &base); err != nil {
		return view, fmt.Errorf("invalid project config %s: %w", path, err)
	}
	view.ProjectRoot = base.ProjectRoot
	view.SourceRoot = base.SourceRoot
	view.GitExclude = base.GitExclude

	// A file that carries a `targets` object is a v2 file even when the
	// schemaVersion marker was stripped by an external editor: the key set
	// is unambiguous, so honor it over the version constant.
	version := 1
	if base.SchemaVersion != nil {
		version = *base.SchemaVersion
	} else {
		var probe struct {
			Targets map[string]json.RawMessage `json:"targets"`
		}
		if err := json.Unmarshal(raw, &probe); err == nil && len(probe.Targets) > 0 {
			version = schemaVersion2
		}
	}
	view.SchemaVersion = version

	switch version {
	case 1:
		var legacy Config
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return view, fmt.Errorf("invalid project config %s: %w", path, err)
		}
		target := legacy.TargetRoot
		if target == "" || filepath.Clean(target) == "." {
			target = defaultTargetRoot
		}
		view.Targets = []targetState{{
			TargetRoot:  target,
			SkillGroups: legacy.SkillGroups,
			Links:       legacy.Links,
		}}
	case schemaVersion2:
		// Decode `targets` through uniqueJSONObjectField so duplicate keys
		// and keys that collapse to the same normalized target (e.g.
		// ".claude" vs "./.claude") are rejected instead of silently
		// losing one of the entries to Go's map decoding.
		targetsObj, err := uniqueJSONObjectField(raw, "targets")
		if err != nil {
			return view, fmt.Errorf("invalid project config %s: %w", path, err)
		}
		seenNormalized := map[string]string{}
		for key, valueRaw := range targetsObj {
			var cfg projectTargetConfig
			if err := json.Unmarshal(valueRaw, &cfg); err != nil {
				return view, fmt.Errorf("invalid project config %s: target %q must be an object: %w", path, key, err)
			}
			if err := validateTargetKey(key); err != nil {
				return view, fmt.Errorf("invalid project config %s: %w", path, err)
			}
			normalized := filepath.Clean(key)
			if filepath.IsAbs(key) || filepath.IsAbs(filepath.ToSlash(key)) {
				canonical, err := canonicalTargetRootPath(key)
				if err != nil {
					return view, fmt.Errorf("invalid project config %s: %w", path, err)
				}
				normalized = canonical
			}
			if prev, dup := seenNormalized[strings.ToLower(normalized)]; dup {
				return view, fmt.Errorf("invalid project config %s: duplicate target key %q (already declared as %q)", path, key, prev)
			}
			seenNormalized[strings.ToLower(normalized)] = key
			view.Targets = append(view.Targets, targetState{
				TargetRoot:  normalized,
				SkillGroups: cfg.SkillGroups,
				Links:       cfg.Links,
			})
		}
	default:
		return view, fmt.Errorf("invalid project config %s: unsupported schemaVersion %d", path, version)
	}
	sortTargetsStable(view.Targets)
	return view, nil
}

// writeProjectConfigView writes a schemaVersion 2 project state file
// atomically. Targets that carry no declarations are dropped; a config with
// no targets serializes with "targets": {} so the multi-target model stays
// explicit. Unknown top-level fields (including "proxy" and future
// extensions) are preserved verbatim.
func writeProjectConfigView(path string, view projectViewState) error {
	record := map[string]json.RawMessage{}
	if existing, err := os.ReadFile(path); err == nil {
		var old map[string]json.RawMessage
		if err := json.Unmarshal(existing, &old); err == nil {
			record = old
		}
	}
	// Retire legacy top-level keys that moved under "targets".
	delete(record, "targetRoot")
	delete(record, "skillGroups")
	delete(record, "links")
	record["schemaVersion"] = marshalRaw(schemaVersion2)
	if view.ProjectRoot != "" {
		record["projectRoot"] = marshalRaw(view.ProjectRoot)
	}
	if view.SourceRoot != "" {
		record["sourceRoot"] = marshalRaw(view.SourceRoot)
	}
	if view.GitExclude != nil {
		record["gitExclude"] = marshalRaw(*view.GitExclude)
	}
	targets := map[string]projectTargetConfig{}
	for _, target := range view.Targets {
		if len(target.SkillGroups) == 0 && isEmptyLinks(target.Links) {
			continue
		}
		key := filepath.Clean(target.TargetRoot)
		targets[key] = projectTargetConfig{
			SkillGroups: orNilStrings(target.SkillGroups),
			Links:       orNilLinks(target.Links),
		}
	}
	record["targets"] = marshalRaw(targets)
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o600)
}

// marshalRaw serializes v as compact JSON so it can live inside a
// map[string]json.RawMessage payload without extra indentation drift.
func marshalRaw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("agstow: marshal config fragment: %v", err))
	}
	return data
}

func orNilStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return values
}

func orNilLinks(links map[string][]string) map[string][]string {
	if len(links) == 0 {
		return nil
	}
	return links
}

// viewTarget returns the target state for a canonical target root, or nil.
func viewTarget(view projectViewState, targetRoot string) *targetState {
	for i := range view.Targets {
		if sameTargetPath(view.Targets[i].TargetRoot, targetRoot) {
			return &view.Targets[i]
		}
	}
	return nil
}

// viewTargetForProject is the process-CWD-independent twin of viewTarget:
// relative target roots are resolved against projectRoot rather than os.Getwd.
func viewTargetForProject(view projectViewState, projectRoot, targetRoot string) *targetState {
	for i := range view.Targets {
		if sameTargetPathForProject(projectRoot, view.Targets[i].TargetRoot, targetRoot) {
			return &view.Targets[i]
		}
	}
	return nil
}

// viewTargetsSorted returns the target roots in stable sorted order without
// mutating the view.
func viewTargetsSorted(view projectViewState) []string {
	targets := make([]targetState, len(view.Targets))
	copy(targets, view.Targets)
	sortTargetsStable(targets)
	out := make([]string, 0, len(targets))
	for _, target := range targets {
		out = append(out, target.TargetRoot)
	}
	return out
}

// viewIsEmptyTargets reports whether no target carries declarations. Links
// holding only empty selector lists count as empty.
func viewIsEmptyTargets(view projectViewState) bool {
	for _, target := range view.Targets {
		if len(target.SkillGroups) > 0 || !isEmptyLinks(target.Links) {
			return false
		}
	}
	return true
}

func sortTargetsStable(targets []targetState) {
	sort.SliceStable(targets, func(i, j int) bool {
		return portableNameKey(targets[i].TargetRoot) < portableNameKey(targets[j].TargetRoot)
	})
}

// sortedConfiguredTargets returns the configured target roots of a v2
// project config, sorted. It returns nil when the file is missing, corrupt
// (callers decide how to handle that) or contains no targets.
func sortedConfiguredTargets(statePath string) []string {
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return nil
	}
	targets := make([]string, 0, len(view.Targets))
	for _, target := range view.Targets {
		targets = append(targets, target.TargetRoot)
	}
	if len(targets) == 0 {
		return nil
	}
	sort.Slice(targets, func(i, j int) bool {
		return portableNameKey(targets[i]) < portableNameKey(targets[j])
	})
	return targets
}

// readGlobalDefaultTargets extracts defaultTargets/targetRoot from the
// global config file without touching project state. A missing file yields
// empty results. defaultTargets entries are AGENT PRESET NAMES (claude,
// agents, ...) that expand to target directories; entries that are already
// target-style paths (leading dot or slash) pass through verbatim.
func readGlobalDefaultTargets() (defaultTargets []string, targetRoot string, err error) {
	globalPath, err := globalConfigPath()
	if err != nil {
		return nil, "", err
	}
	return readGlobalDefaultTargetsAt(globalPath)
}

func readGlobalDefaultTargetsAt(globalPath string) (defaultTargets []string, targetRoot string, err error) {
	cfg, ok, err := readConfigIfExists(globalPath)
	if err != nil || !ok {
		return nil, "", err
	}
	return expandAgentDefaultTargets(cfg.DefaultTargets), cfg.TargetRoot, nil
}

// expandAgentDefaultTargets expands agent preset names into target
// directories; unknown entries pass through as literal target paths so the
// global config may also list custom directories (e.g. ".trae").
func expandAgentDefaultTargets(values []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			dir, isPreset := agentPresetDir(name)
			if !isPreset {
				dir = name
			}
			key := strings.ToLower(dir)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, dir)
		}
	}
	return out
}

// globalGitExcludeEnabled reads the global gitExclude default (false when
// unset or unreadable).
func globalGitExcludeEnabled() bool {
	globalPath, err := globalConfigPath()
	if err != nil {
		return false
	}
	return globalGitExcludeEnabledAt(globalPath)
}

func globalGitExcludeEnabledAt(globalPath string) bool {
	cfg, ok, err := readConfigIfExists(globalPath)
	if err != nil || !ok || cfg.GitExclude == nil {
		return false
	}
	return *cfg.GitExclude
}

// resolveCommandTargetRoots determines the target roots a command should
// operate on. Precedence:
//  1. explicit CLI targets (--agent / --target)
//  2. targets configured in project state (v1 targetRoot or v2 targets)
//  3. global defaultTargets
//  4. global targetRoot
//  5. the ".claude" default
func resolveCommandTargetRoots(opts Options, statePath string) ([]string, error) {
	cliTargets, err := expandAgentFlag(opts.Agents)
	if err != nil {
		return nil, err
	}
	if len(opts.TargetRoots) > 0 {
		cliTargets = mergeTargetRoots(cliTargets, opts.TargetRoots)
	}
	if opts.TargetRoot != "" {
		cleaned := filepath.Clean(expandVars(opts.TargetRoot))
		if cleaned == "." {
			cleaned = defaultTargetRoot
		}
		cliTargets = mergeTargetRoots(cliTargets, []string{cleaned})
	}
	if len(cliTargets) > 0 {
		return cliTargets, nil
	}
	if statePath != "" {
		if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
			return configured, nil
		}
	}
	defaults, globalTarget, err := readGlobalDefaultTargets()
	if err != nil {
		return nil, err
	}
	if len(defaults) > 0 {
		return defaults, nil
	}
	if globalTarget != "" {
		cleaned := filepath.Clean(expandVars(globalTarget))
		if cleaned == "." {
			cleaned = defaultTargetRoot
		}
		return []string{cleaned}, nil
	}
	return []string{defaultTargetRoot}, nil
}

// configTargetRootsForTarget describes the resolved target roots for legacy
// code paths that still expect a single target root (external --config
// overlay flows).
func configTargetRootsForTarget(targets []string) []string {
	if len(targets) == 0 {
		return []string{defaultTargetRoot}
	}
	return targets
}

// readProjectConfigViewOrNew reads the project config at path, returning a
// fresh v2 view when the file does not exist yet (first write in a project).
func readProjectConfigViewOrNew(path string) (projectViewState, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return projectViewState{SchemaVersion: schemaVersion2}, nil
		}
		return projectViewState{}, err
	}
	return readProjectConfigView(path)
}

// configForViewTarget projects the target-scoped slice of a project view into
// a Config (Links/SkillGroups/TargetRoot), so P1-era helpers
// (planManagedLinksAfterUnlink, checkUnlinkGroupConflicts, resolveGroupItems)
// keep working against exactly one target's declarations.
func configForViewTarget(view projectViewState, targetRoot string) (Config, bool) {
	cfg := Config{TargetRoot: filepath.Clean(targetRoot)}
	if tr := filepath.Clean(targetRoot); tr == "." || tr == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	found := false
	for i := range view.Targets {
		t := &view.Targets[i]
		if sameTargetPath(t.TargetRoot, cfg.TargetRoot) {
			if t.SkillGroups != nil {
				cfg.SkillGroups = append([]string{}, t.SkillGroups...)
			}
			cfg.Links = make(map[string][]string, len(t.Links))
			for kind, sels := range t.Links {
				cfg.Links[kind] = append([]string(nil), sels...)
			}
			found = true
			break
		}
	}
	return cfg, found
}

func configForViewTargetForProject(view projectViewState, projectRoot, targetRoot string) (Config, bool) {
	cfg := Config{TargetRoot: filepath.Clean(targetRoot)}
	if tr := filepath.Clean(targetRoot); tr == "." || tr == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	t := viewTargetForProject(view, projectRoot, cfg.TargetRoot)
	if t == nil {
		return cfg, false
	}
	if t.SkillGroups != nil {
		cfg.SkillGroups = append([]string{}, t.SkillGroups...)
	}
	cfg.Links = make(map[string][]string, len(t.Links))
	for kind, sels := range t.Links {
		cfg.Links[kind] = append([]string(nil), sels...)
	}
	return cfg, true
}

// writeManagedTargetState writes a target-scoped managed Config back into the
// v2 project record, preserving every other target and unknown field. This is
// the v1->v2 migration write path for unlink/unimport.
func mergeTargetConfig(dst *Config, t Config) {
	if len(t.SkillGroups) > 0 {
		dst.SkillGroups = appendUnique(dst.SkillGroups, t.SkillGroups...)
	}
	if len(t.Links) > 0 {
		if dst.Links == nil {
			dst.Links = make(map[string][]string, len(t.Links))
		}
		for kind, sels := range t.Links {
			dst.Links[kind] = appendUnique(dst.Links[kind], sels...)
		}
	}
}

func writeManagedTargetState(statePath string, managed Config) error {
	view, err := readProjectConfigViewOrNew(statePath)
	if err != nil {
		return err
	}
	if managed.ProjectRoot != "" {
		view.ProjectRoot = managed.ProjectRoot
	}
	if managed.SourceRoot != "" {
		view.SourceRoot = managed.SourceRoot
	}
	targetRoot := managed.TargetRoot
	if tr := filepath.Clean(targetRoot); tr == "." || tr == "" {
		targetRoot = defaultTargetRoot
	}
	target := viewTarget(view, targetRoot)
	if target == nil {
		view.Targets = append(view.Targets, targetState{TargetRoot: filepath.Clean(targetRoot)})
		sortTargetsStable(view.Targets)
		target = viewTarget(view, targetRoot)
	}
	target.SkillGroups = appendUnique(nil, managed.SkillGroups...)
	if len(managed.Links) == 0 {
		target.Links = nil
	} else {
		links := make(map[string][]string, len(managed.Links))
		for kind, sels := range managed.Links {
			links[kind] = appendUnique(nil, sels...)
		}
		target.Links = links
	}
	view.SchemaVersion = schemaVersion2
	return writeProjectConfigView(statePath, view)
}

// configFromStateFile reads the project state file through the v1/v2-aware
// view and projects it into a Config. For v2 records the top-level
// declarations of the FIRST (lowest) target are surfaced for test/inspection
// convenience; single-target projects observe identical values to v1. It
// returns ok=false when the file is missing or unreadable.
func configFromStateFile(path string) (Config, bool) {
	view, err := readProjectConfigView(path)
	if err != nil {
		return Config{}, false
	}
	cfg := Config{
		ProjectRoot: view.ProjectRoot,
		SourceRoot:  view.SourceRoot,
		GitExclude:  view.GitExclude,
	}
	if len(view.Targets) > 0 {
		first := view.Targets[0]
		cfg.TargetRoot = first.TargetRoot
		cfg.SkillGroups = append([]string(nil), first.SkillGroups...)
		if len(first.Links) > 0 {
			cfg.Links = make(map[string][]string, len(first.Links))
			for kind, sels := range first.Links {
				cfg.Links[kind] = append([]string(nil), sels...)
			}
		}
	}
	return cfg, true
}
