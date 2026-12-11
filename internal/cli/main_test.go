package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMergeConfigMergesLinkMapByKind(t *testing.T) {
	base := Config{
		SourceRoot: "/base/src",
		TargetRoot: ".claude",
		Proxy:      "http://global-proxy:8080",
		Links: map[string][]string{
			"skills": {"cat"},
			"agents": {"reviewer.md"},
		},
	}
	override := Config{
		Links: map[string][]string{
			"skills": {"cat/one"},
			"rules":  {"memory.md"},
		},
	}

	got := mergeConfig(base, override)

	if strings.Join(got.Links["skills"], ",") != "cat/one" {
		t.Fatalf("skills links = %v, want override value", got.Links["skills"])
	}
	if strings.Join(got.Links["agents"], ",") != "reviewer.md" {
		t.Fatalf("agents links = %v, want base value preserved", got.Links["agents"])
	}
	if strings.Join(got.Links["rules"], ",") != "memory.md" {
		t.Fatalf("rules links = %v, want new generic kind", got.Links["rules"])
	}
	if got.Proxy != "http://global-proxy:8080" {
		t.Fatalf("proxy = %q, want base value preserved", got.Proxy)
	}

	got = mergeConfig(base, Config{Proxy: "http://project-proxy:8081"})
	if got.Proxy != "http://project-proxy:8081" {
		t.Fatalf("proxy = %q, want override value", got.Proxy)
	}

	on := true
	off := false
	baseWithGit := base
	baseWithGit.GitExclude = &on
	got = mergeConfig(baseWithGit, Config{})
	if got.GitExclude == nil || !*got.GitExclude {
		t.Fatalf("nil override GitExclude must preserve base value, got %v", got.GitExclude)
	}
	got = mergeConfig(baseWithGit, Config{GitExclude: &off})
	if got.GitExclude == nil || *got.GitExclude {
		t.Fatalf("non-nil override GitExclude must override base value, got %v", got.GitExclude)
	}
	if !*baseWithGit.GitExclude {
		t.Fatal("mergeConfig must not mutate base GitExclude pointer")
	}
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestProxyCommandEnvReadsOnlyGlobalConfigWithoutMutatingProcess(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "project")
	setTestHome(t, home)
	t.Setenv("AGSTOW_KEEP_ME", "unchanged")
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{Proxy: "socks5://127.0.0.1:1080"})
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{Proxy: "http://project-proxy:8081"})

	// Use one value per logical proxy variable (HTTP_PROXY, HTTPS_PROXY, ALL_PROXY)
	// so the process-env assertion behaves deterministically on Windows where env
	// variable names are case-insensitive.
	oldByUpper := map[string]string{
		"HTTP_PROXY":  "http://old-http-proxy:7000",
		"HTTPS_PROXY": "http://old-https-proxy:7001",
		"ALL_PROXY":   "http://old-all-proxy:7002",
	}
	for _, name := range proxyEnvironmentVariables {
		t.Setenv(name, oldByUpper[strings.ToUpper(name)])
	}

	var env []string
	withWorkingDir(t, projectRoot, func() {
		var err error
		env, err = proxyCommandEnv()
		if err != nil {
			t.Fatal(err)
		}
	})

	envMap := envSliceToMap(env)
	for _, name := range proxyEnvironmentVariables {
		if got := envMap[name]; got != "socks5://127.0.0.1:1080" {
			t.Fatalf("command env %s = %q, want global socks5 proxy (ignoring project proxy)", name, got)
		}
		// Process-wide env must NOT be mutated!
		wantOld := oldByUpper[strings.ToUpper(name)]
		if got := os.Getenv(name); got != wantOld {
			t.Fatalf("process env %s mutated to %q, want unchanged %q", name, got, wantOld)
		}
	}
	if got := envMap["AGSTOW_KEEP_ME"]; got != "unchanged" {
		t.Fatalf("unrelated environment = %q, want unchanged", got)
	}
}

func TestProxyCommandEnvUsesGlobalProxy(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "project")
	setTestHome(t, home)
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{Proxy: "http://global-proxy:8080"})
	for _, name := range proxyEnvironmentVariables {
		t.Setenv(name, "http://old-proxy:7000")
	}

	var env []string
	withWorkingDir(t, projectRoot, func() {
		var err error
		env, err = proxyCommandEnv()
		if err != nil {
			t.Fatal(err)
		}
	})

	envMap := envSliceToMap(env)
	for _, name := range proxyEnvironmentVariables {
		if got := envMap[name]; got != "http://global-proxy:8080" {
			t.Fatalf("%s = %q, want global proxy", name, got)
		}
	}
}

func TestProxyCommandEnvWithoutConfigPreservesProxyEnvironment(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	projectRoot := filepath.Join(tmp, "project")
	mkdirTestDir(t, projectRoot)
	wantByUpper := map[string]string{
		"HTTP_PROXY":  "http://user-http-proxy:7000",
		"HTTPS_PROXY": "http://user-https-proxy:7001",
		"ALL_PROXY":   "http://user-all-proxy:7002",
	}
	for _, name := range proxyEnvironmentVariables {
		t.Setenv(name, wantByUpper[strings.ToUpper(name)])
	}

	var env []string
	withWorkingDir(t, projectRoot, func() {
		var err error
		env, err = proxyCommandEnv()
		if err != nil {
			t.Fatal(err)
		}
	})

	envMap := envSliceToMap(env)
	for _, name := range proxyEnvironmentVariables {
		want := wantByUpper[strings.ToUpper(name)]
		got, ok := envMap[name]
		if !ok {
			// On Windows os.Environ() only retains one case variant per key.
			got = envMap[strings.ToUpper(name)]
			if got == "" {
				got = envMap[strings.ToLower(name)]
			}
		}
		if got != want {
			t.Fatalf("%s = %q, want existing value %q", name, got, want)
		}
	}
}

func TestApplyProxyEnvPureMixedCaseFixture(t *testing.T) {
	base := []string{
		"AGSTOW_KEEP=1",
		"HTTP_PROXY=http://upper-http:7000",
		"http_proxy=http://lower-http:7001",
		"HTTPS_PROXY=http://upper-https:7002",
		"https_proxy=http://lower-https:7003",
		"ALL_PROXY=http://upper-all:7004",
		"all_proxy=http://lower-all:7005",
	}

	// Empty proxy preserves every mixed-case entry verbatim without mutating base.
	preserved := applyProxyEnv(base, "")
	envMap := envSliceToMap(preserved)
	if envMap["HTTP_PROXY"] != "http://upper-http:7000" || envMap["http_proxy"] != "http://lower-http:7001" ||
		envMap["HTTPS_PROXY"] != "http://upper-https:7002" || envMap["https_proxy"] != "http://lower-https:7003" ||
		envMap["ALL_PROXY"] != "http://upper-all:7004" || envMap["all_proxy"] != "http://lower-all:7005" ||
		envMap["AGSTOW_KEEP"] != "1" {
		t.Fatalf("empty proxy did not preserve mixed-case entries: %#v", envMap)
	}

	// Non-empty proxy replaces all 6 proxy variables (both cases) cleanly with no duplicates.
	overridden := applyProxyEnv(base, "socks5://127.0.0.1:1080")
	overMap := envSliceToMap(overridden)
	for _, key := range proxyEnvironmentVariables {
		if overMap[key] != "socks5://127.0.0.1:1080" {
			t.Fatalf("overridden %s = %q, want socks5://127.0.0.1:1080", key, overMap[key])
		}
	}
	if overMap["AGSTOW_KEEP"] != "1" {
		t.Fatalf("overridden lost unrelated env var: %#v", overMap)
	}
	if len(overridden) != 1+len(proxyEnvironmentVariables) {
		t.Fatalf("expected %d env entries without duplicates, got %d: %#v", 1+len(proxyEnvironmentVariables), len(overridden), overridden)
	}
}

func TestNormalizeProxy(t *testing.T) {
	got, err := normalizeProxy("127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if got != "http://127.0.0.1:8080" {
		t.Fatalf("normalized proxy = %q, want http://127.0.0.1:8080", got)
	}
	for _, valid := range []string{
		"https://proxy.example:8443",
		"socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:1080",
	} {
		if got, err := normalizeProxy(valid); err != nil || got != valid {
			t.Fatalf("normalizeProxy(%q) = %q, %v, want unchanged", valid, got, err)
		}
	}

	for _, value := range []string{
		"",
		"   ",
		"http://",
		"http://proxy:",
		"http://proxy host:8080",
		"ftp://proxy:21",
		"file://proxy",
		"socks4://127.0.0.1:1080",
		"socks5://127.0.0.1:1080/path",
		"http://127.0.0.1:8080?q=1",
	} {
		if _, err := normalizeProxy(value); err == nil {
			t.Fatalf("normalizeProxy(%q) succeeded, want error", value)
		}
	}
	if _, err := normalizeProxy("http://alice:secret@proxy:8080"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("credential-bearing invalid proxy error = %q, want redacted validation error", err)
	}
}

func TestReadConfigIgnoresUnknownFields(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, configFileName)
	raw := `{
  "sourceRoot": "/example/src",
  "targetRoot": ".claude",
  "statusline": {"lines": 2},
  "futureFlag": true
}
`
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, ok, err := readConfigIfExists(path)
	if err != nil || !ok {
		t.Fatalf("readConfigIfExists = %v, %v, want ok with no error", ok, err)
	}
	if cfg.SourceRoot != "/example/src" || cfg.TargetRoot != ".claude" {
		t.Fatalf("unexpected config = %#v", cfg)
	}
}

func TestResolveLinkSpecSupportsGenericKinds(t *testing.T) {
	tmp := t.TempDir()
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "memory.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))

	items, err := resolveLinkSpec(Config{
		SourceRoot: sourceRoot,
		TargetRoot: targetRoot,
		Links: map[string][]string{
			"rules":  {"memory.md"},
			"agents": {"reviewer.md"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got := itemSet(items)
	wantRules := filepath.Join(targetRoot, "rules", "memory.md")
	wantAgent := filepath.Join(targetRoot, "agents", "reviewer.md")
	if got[wantRules] != filepath.Join(sourceRoot, "rules", "memory.md") {
		t.Fatalf("rules item not resolved correctly: %#v", got)
	}
	if got[wantAgent] != filepath.Join(sourceRoot, "agents", "reviewer.md") {
		t.Fatalf("agents item not resolved correctly: %#v", got)
	}
}

func TestResolveSkillsCategoryAndSingleSkillByPathSegments(t *testing.T) {
	tmp := t.TempDir()
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "two", "README.md"))

	categoryItems, err := resolveSkills(sourceRoot, targetRoot, "cat")
	if err != nil {
		t.Fatal(err)
	}
	if len(categoryItems) != 2 {
		t.Fatalf("category resolved %d items, want 2: %#v", len(categoryItems), categoryItems)
	}

	singleItems, err := resolveSkills(sourceRoot, targetRoot, "cat/one")
	if err != nil {
		t.Fatal(err)
	}
	if len(singleItems) != 1 {
		t.Fatalf("single skill resolved %d items, want 1: %#v", len(singleItems), singleItems)
	}
	got := singleItems[0]
	if got.Name != "one" || got.Group != "cat" {
		t.Fatalf("single skill item = %#v, want name one group cat", got)
	}
	if got.Source != filepath.Join(sourceRoot, "skills", "cat", "one") {
		t.Fatalf("single skill source = %s, want skill directory", got.Source)
	}
}

func TestResolveSkillsSubcategoryExpandsChildSkills(t *testing.T) {
	tmp := t.TempDir()
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "category", "sub-category", "skill-A", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "category", "sub-category", "skill-B", "README.md"))

	items, err := resolveSkills(sourceRoot, targetRoot, "category/sub-category")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("subcategory resolved %d items, want 2: %#v", len(items), items)
	}

	got := itemSet(items)
	wantA := filepath.Join(targetRoot, "skills", "skill-A")
	wantB := filepath.Join(targetRoot, "skills", "skill-B")
	if got[wantA] != filepath.Join(sourceRoot, "skills", "category", "sub-category", "skill-A") {
		t.Fatalf("skill-A item not resolved correctly: %#v", got)
	}
	if got[wantB] != filepath.Join(sourceRoot, "skills", "category", "sub-category", "skill-B") {
		t.Fatalf("skill-B item not resolved correctly: %#v", got)
	}
	for _, it := range items {
		if it.Group != "category/sub-category" {
			t.Fatalf("group = %q, want category/sub-category in %#v", it.Group, items)
		}
	}
}

func TestResolveLinkSpecSupportsRemoteSkillScopes(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	mkdirTestDir(t, filepath.Join(sourceRoot, "skills"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "two", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "other", "three", "SKILL.md"))
	repositories := []ForeignSkillRepository{
		{Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "one", Path: "one"}, {Name: "two", Path: "two"}}},
		{Repo: "other", Repository: "unused", Skills: []ForeignSkill{{Name: "three", Path: "three"}}},
	}
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	tests := []struct {
		arg       string
		wantNames string
	}{
		{arg: "*", wantNames: "one,three,two"},
		{arg: "third-party", wantNames: "one,three,two"},
		{arg: "third-party/catalog", wantNames: "one,two"},
		{arg: "third-party/catalog/one", wantNames: "one"},
	}
	for _, tt := range tests {
		t.Run(tt.arg, func(t *testing.T) {
			items, err := resolveLinkSpec(Config{
				SourceRoot: sourceRoot, TargetRoot: targetRoot,
				Links: map[string][]string{"skills": {tt.arg}}, ForeignSkills: repositories,
			})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, item := range items {
				names = append(names, item.Name)
				if !strings.HasPrefix(item.Group, "third-party/") {
					t.Fatalf("remote item group = %q, want preserved third-party/repo classification", item.Group)
				}
			}
			if got := strings.Join(names, ","); got != tt.wantNames {
				t.Fatalf("resolved names = %q, want %q", got, tt.wantNames)
			}
		})
	}
}

func TestResolveRemoteWildcardCatalogSupportsScopesAndBareNames(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	targetRoot := filepath.Join(tmp, ".claude")
	for _, name := range []string{"alpha", "fixed", "zeta"} {
		writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", name, "SKILL.md"))
	}
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Name: "fixed", Path: "exact/fixed"}, {Path: "packs/*"}},
	}
	writeResolverRemoteSkillsLock(t, home, []RemoteSkillLockEntry{
		{Repo: "catalog", Name: "fixed", Repository: repository.Repository, Ref: "v1", Path: "exact/fixed", ConfiguredPath: "exact/fixed"},
		{Repo: "catalog", Name: "zeta", Repository: repository.Repository, Ref: "v1", Path: "packs/zeta", ConfiguredPath: "packs/*", Target: "/untrusted/zeta"},
		{Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "v1", Path: "packs/alpha", ConfiguredPath: "packs/*", Target: "/untrusted/alpha"},
	})

	tests := []struct {
		arg       string
		wantNames string
	}{
		{arg: "third-party/catalog/alpha", wantNames: "alpha"},
		{arg: "third-party/catalog", wantNames: "alpha,fixed,zeta"},
		{arg: "third-party", wantNames: "alpha,fixed,zeta"},
		{arg: "alpha", wantNames: "alpha"},
	}
	for _, tt := range tests {
		t.Run(tt.arg, func(t *testing.T) {
			items, err := resolveLinkSpec(Config{
				TargetRoot: targetRoot, Links: map[string][]string{"skills": {tt.arg}},
				ForeignSkills: []ForeignSkillRepository{repository},
			})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, item := range items {
				names = append(names, item.Name)
				wantSource := filepath.Join(home, configDirName, "skills", "third-party", "catalog", item.Name)
				if item.Source != wantSource {
					t.Fatalf("item source = %q, want catalog path independent of lock target %q", item.Source, wantSource)
				}
			}
			if got := strings.Join(names, ","); got != tt.wantNames {
				t.Fatalf("resolved names = %q, want %q", got, tt.wantNames)
			}
		})
	}
}

func TestRemoteWildcardCatalogFiltersStaleAndInvalidEntries(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "alpha", "SKILL.md"))
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Path: "packs/*"}},
	}
	writeResolverRemoteSkillsLock(t, home, []RemoteSkillLockEntry{
		{Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "v1", Path: "packs/alpha", ConfiguredPath: "packs/*", Target: "/outside"},
		{Repo: "catalog", Name: "wrong-url", Repository: "https://stale.invalid/catalog.git", Ref: "v1", Path: "packs/wrong-url", ConfiguredPath: "packs/*"},
		{Repo: "catalog", Name: "wrong-ref", Repository: repository.Repository, Ref: "old", Path: "packs/wrong-ref", ConfiguredPath: "packs/*"},
		{Repo: "catalog", Name: "wrong-selector", Repository: repository.Repository, Ref: "v1", Path: "other/wrong-selector", ConfiguredPath: "other/*"},
		{Repo: "catalog", Name: "nested", Repository: repository.Repository, Ref: "v1", Path: "packs/deeper/nested", ConfiguredPath: "packs/*"},
		{Repo: "catalog", Name: "mismatch", Repository: repository.Repository, Ref: "v1", Path: "packs/not-mismatch", ConfiguredPath: "packs/*"},
		{Repo: "stale-repo", Name: "other", Repository: repository.Repository, Ref: "v1", Path: "packs/other", ConfiguredPath: "packs/*"},
	})

	items, err := resolveLinkSpec(Config{
		TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"third-party/catalog"}},
		ForeignSkills: []ForeignSkillRepository{repository},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "alpha" {
		t.Fatalf("filtered wildcard items = %#v, want only current direct child", items)
	}
}

func TestRemoteWildcardCatalogRequiresCurrentLockEntries(t *testing.T) {
	tests := []struct {
		name    string
		entries []RemoteSkillLockEntry
	}{
		{name: "missing-lock"},
		{name: "legacy-entry", entries: []RemoteSkillLockEntry{{
			Repo: "catalog", Name: "alpha", Repository: "https://example.invalid/catalog.git", Ref: "v1", Path: "packs/alpha",
		}}},
		{name: "no-current-entry", entries: []RemoteSkillLockEntry{{
			Repo: "catalog", Name: "alpha", Repository: "https://stale.invalid/catalog.git", Ref: "v1", Path: "packs/alpha", ConfiguredPath: "packs/*",
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			setTestHome(t, home)
			writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "alpha", "SKILL.md"))
			if tt.entries != nil {
				writeResolverRemoteSkillsLock(t, home, tt.entries)
			}
			_, err := resolveLinkSpec(Config{
				TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"alpha"}},
				ForeignSkills: []ForeignSkillRepository{{
					Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1", Skills: []ForeignSkill{{Path: "packs/*"}},
				}},
			})
			if err == nil || !strings.Contains(err.Error(), "agstow update remote-skills") {
				t.Fatalf("wildcard catalog error = %v, want update hint", err)
			}
		})
	}
}

func TestRemoteWildcardCatalogAcceptsSynchronizedEmptySelector(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Path: "packs/*"}},
	}
	writeResolverRemoteSkillsLockState(t, home, nil, []RemoteWildcardSelectorLock{{
		Repo: repository.Repo, Repository: repository.Repository, Ref: repository.Ref, Path: "packs/*",
	}})

	for _, arg := range []string{"third-party", "third-party/catalog"} {
		items, err := resolveLinkSpec(Config{
			TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {arg}},
			ForeignSkills: []ForeignSkillRepository{repository},
		})
		if err != nil {
			t.Fatalf("resolve %s: %v", arg, err)
		}
		if len(items) != 0 {
			t.Fatalf("resolve %s = %#v, want empty catalog", arg, items)
		}
	}

	_, err := resolveLinkSpec(Config{
		TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"third-party/catalog/missing"}},
		ForeignSkills: []ForeignSkillRepository{repository},
	})
	if err == nil || !strings.Contains(err.Error(), "remote skill or category not found") {
		t.Fatalf("specific missing wildcard skill error = %v", err)
	}
	_, err = resolveLinkSpec(Config{
		TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"third-party/unknown"}},
		ForeignSkills: []ForeignSkillRepository{repository},
	})
	if err == nil || !strings.Contains(err.Error(), "remote skill or category not found") {
		t.Fatalf("unknown empty repo error = %v", err)
	}
}

func TestRemoteWildcardCatalogStablePortableOrdering(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	for _, name := range []string{"alpha", "fixed", "zeta"} {
		writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", name, "SKILL.md"))
	}
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "unused",
		Skills: []ForeignSkill{{Name: "fixed", Path: "exact/fixed"}, {Path: "packs/*"}},
	}
	writeResolverRemoteSkillsLock(t, home, []RemoteSkillLockEntry{
		{Repo: "catalog", Name: "fixed", Repository: "unused", Path: "exact/fixed", ConfiguredPath: "exact/fixed"},
		{Repo: "catalog", Name: "zeta", Repository: "unused", Path: "packs/zeta", ConfiguredPath: "packs/*"},
		{Repo: "catalog", Name: "alpha", Repository: "unused", Path: "packs/alpha", ConfiguredPath: "packs/*"},
	})

	items, err := resolveLinkSpec(Config{
		TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"third-party/catalog"}},
		ForeignSkills: []ForeignSkillRepository{repository},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].Name != "alpha" || items[1].Name != "fixed" || items[2].Name != "zeta" {
		t.Fatalf("stable ordered items = %#v", items)
	}
}

func TestResolveLinkSpecBareSkillNameSearchesLocalAndRemote(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "nested", "shared", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "direct", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "remote-only", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "shared", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "direct", "SKILL.md"))
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused",
		Skills: []ForeignSkill{{Name: "remote-only", Path: "remote-only"}, {Name: "shared", Path: "shared"}, {Name: "direct", Path: "direct"}},
	}}
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	items, err := resolveLinkSpec(Config{
		SourceRoot: sourceRoot, TargetRoot: targetRoot,
		Links: map[string][]string{"skills": {"remote-only"}}, ForeignSkills: repositories,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Source != filepath.Join(home, configDirName, "skills", "third-party", "catalog", "remote-only") {
		t.Fatalf("bare remote skill resolved to %#v", items)
	}

	_, err = resolveLinkSpec(Config{
		SourceRoot: sourceRoot, TargetRoot: targetRoot,
		Links: map[string][]string{"skills": {"shared"}}, ForeignSkills: repositories,
	})
	if err == nil || !strings.Contains(err.Error(), "local/nested/shared") || !strings.Contains(err.Error(), "third-party/catalog/shared") {
		t.Fatalf("ambiguity error = %v, want both qualified names", err)
	}

	_, err = resolveLinkSpec(Config{
		SourceRoot: sourceRoot, TargetRoot: targetRoot,
		Links: map[string][]string{"skills": {"direct"}}, ForeignSkills: repositories,
	})
	if err == nil || !strings.Contains(err.Error(), "matches: direct, third-party/catalog/direct") {
		t.Fatalf("direct skill ambiguity error = %v", err)
	}
}

func TestResolveBareNamePrefersLocalCategoryOverRemoteSkill(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, ".claude")
	localSkill := filepath.Join(sourceRoot, "skills", "custom", "one")
	writeTestFile(t, filepath.Join(localSkill, "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "custom", "SKILL.md"))

	items, err := resolveLinkSpec(Config{
		SourceRoot: sourceRoot, TargetRoot: targetRoot,
		Links: map[string][]string{"skills": {"custom"}},
		ForeignSkills: []ForeignSkillRepository{{
			Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "custom", Path: "custom"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Source != localSkill || items[0].Group != "custom" {
		t.Fatalf("bare category resolved to %#v, want local category child", items)
	}
}

func TestResolveLinkSpecConfiguredRemoteSkillRequiresSynchronizedCache(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	mkdirTestDir(t, filepath.Join(sourceRoot, "skills"))
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "missing", Path: "missing"}},
	}}
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	_, err := resolveLinkSpec(Config{
		SourceRoot: sourceRoot, TargetRoot: filepath.Join(tmp, ".claude"),
		Links:         map[string][]string{"skills": {"third-party/catalog/missing"}},
		ForeignSkills: repositories,
	})
	if err == nil || !strings.Contains(err.Error(), "agstow update remote-skills") {
		t.Fatalf("unsynchronized remote error = %v, want update hint", err)
	}
}

func TestExactRemoteCatalogRequiresCurrentLockEntry(t *testing.T) {
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Name: "alpha", Path: "packs/alpha"}},
	}
	tests := []struct {
		name    string
		entries []RemoteSkillLockEntry
	}{
		{name: "missing-lock"},
		{name: "missing-entry", entries: []RemoteSkillLockEntry{}},
		{name: "stale-url", entries: []RemoteSkillLockEntry{{
			Repo: "catalog", Name: "alpha", Repository: "https://stale.invalid/catalog.git", Ref: "v1",
			Path: "packs/alpha", ConfiguredPath: "packs/alpha",
		}}},
		{name: "stale-ref", entries: []RemoteSkillLockEntry{{
			Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "old",
			Path: "packs/alpha", ConfiguredPath: "packs/alpha",
		}}},
		{name: "stale-path", entries: []RemoteSkillLockEntry{{
			Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "v1",
			Path: "old/alpha", ConfiguredPath: "old/alpha",
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			setTestHome(t, home)
			writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "alpha", "SKILL.md"))
			if tt.entries != nil {
				writeResolverRemoteSkillsLock(t, home, tt.entries)
			}
			_, err := resolveLinkSpec(Config{
				TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"alpha"}},
				ForeignSkills: []ForeignSkillRepository{repository},
			})
			if err == nil || !strings.Contains(err.Error(), "agstow update remote-skills") {
				t.Fatalf("exact catalog error = %v, want update hint", err)
			}
		})
	}
}

func TestExactRemoteCatalogAcceptsLegacyEntryWithoutConfiguredPath(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	remoteSkill := filepath.Join(home, configDirName, "skills", "third-party", "catalog", "alpha")
	writeTestFile(t, filepath.Join(remoteSkill, "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "beta", "SKILL.md"))
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Name: "alpha", Path: "exact/alpha"}, {Path: "packs/*"}},
	}
	writeResolverRemoteSkillsLock(t, home, []RemoteSkillLockEntry{
		{Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "v1", Path: "exact/alpha"},
		{Repo: "catalog", Name: "beta", Repository: repository.Repository, Ref: "v1", Path: "packs/beta", ConfiguredPath: "packs/*"},
	})

	items, err := resolveLinkSpec(Config{
		TargetRoot: filepath.Join(tmp, ".claude"), Links: map[string][]string{"skills": {"alpha"}},
		ForeignSkills: []ForeignSkillRepository{repository},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Source != remoteSkill {
		t.Fatalf("legacy exact item = %#v", items)
	}
}

func TestResolveBareLocalSkillThroughGroupsWithMetadataFiles(t *testing.T) {
	tmp := t.TempDir()
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, ".claude")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "category", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "category", "nested", "notes.txt"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "category", "nested", "foo", "SKILL.md"))

	items, err := resolveSkills(sourceRoot, targetRoot, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Source != filepath.Join(sourceRoot, "skills", "category", "nested", "foo") {
		t.Fatalf("bare nested skill resolved to %#v", items)
	}
}

func TestResolveSkillsReservesThirdPartyForConfiguredRemoteSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	targetRoot := filepath.Join(tmp, ".claude")
	remoteSkill := filepath.Join(home, configDirName, "skills", "third-party", "catalog", "one")
	writeTestFile(t, filepath.Join(remoteSkill, "SKILL.md"))
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "one", Path: "one"}},
	}}
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	items, err := resolveLinkSpec(Config{
		SourceRoot: filepath.Join(home, configDirName), TargetRoot: targetRoot,
		Links: map[string][]string{"skills": {"*"}}, ForeignSkills: repositories,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Source != remoteSkill || items[0].Group != "third-party/catalog" {
		t.Fatalf("third-party cache resolved to %#v, want one configured remote item", items)
	}

	empty, err := resolveSkills(filepath.Join(home, configDirName), targetRoot, "third-party")
	if err != nil || len(empty) != 0 {
		t.Fatalf("reserved empty third-party scope = %#v, %v", empty, err)
	}
	_, err = resolveSkills(filepath.Join(home, configDirName), targetRoot, "one")
	if err == nil || !strings.Contains(err.Error(), "skill category or skill not found") {
		t.Fatalf("cached remote skill was treated as local: %v", err)
	}
}

func TestDedupeItemsRejectsPortableCaseFoldedTargetConflict(t *testing.T) {
	targetRoot := filepath.Join("project", ".claude", "skills")
	_, err := dedupeItems([]LinkItem{
		{Kind: "skills", Name: "Foo", Source: filepath.Join("src", "one"), Target: filepath.Join(targetRoot, "Foo")},
		{Kind: "skills", Name: "foo", Source: filepath.Join("src", "two"), Target: filepath.Join(targetRoot, "foo")},
	})
	if err == nil || !strings.Contains(err.Error(), "target conflict") {
		t.Fatalf("case-folded target conflict error = %v", err)
	}
}

func TestCmdInitWritesGlobalConfigWithEmptyForeignSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
	})

	globalPath := filepath.Join(home, configDirName, configFileName)
	var cfg Config
	data, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.SourceRoot != sourceRoot {
		t.Fatalf("sourceRoot = %q, want %q", cfg.SourceRoot, sourceRoot)
	}
	if cfg.TargetRoot != defaultTargetRoot {
		t.Fatalf("targetRoot = %q, want %q", cfg.TargetRoot, defaultTargetRoot)
	}
	raw := readRawJSONMap(t, globalPath)
	if got := strings.TrimSpace(string(raw["foreignSkills"])); got != "[]" {
		t.Fatalf("global foreignSkills raw JSON = %q, want []", got)
	}
	if _, hasStatusline := raw["statusline"]; hasStatusline {
		t.Fatalf("unexpected statusline key in global config: %s", data)
	}
}

func TestCmdInitWritesNormalizedProxyToGlobalConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{Proxy: "ftp://invalid-proxy:21"})

	if err := cmdInit([]string{"--src", sourceRoot, "--proxy", "127.0.0.1:8080"}); err != nil {
		t.Fatal(err)
	}

	var cfg Config
	data, err := os.ReadFile(filepath.Join(home, configDirName, configFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy != "http://127.0.0.1:8080" {
		t.Fatalf("proxy = %q, want normalized proxy", cfg.Proxy)
	}
}

func TestCmdInitPreservesExistingProxyAndForeignSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: "/old/src",
		TargetRoot: ".old",
		Proxy:      "socks5://127.0.0.1:1080",
		ForeignSkills: []ForeignSkillRepository{{
			Repo:       "acme",
			Repository: "https://github.com/example/skills.git",
			Skills:     []ForeignSkill{{Name: "one", Path: "skills/one"}},
		}},
	})

	if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
		t.Fatal(err)
	}

	var cfg Config
	data, err := os.ReadFile(filepath.Join(home, configDirName, configFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("proxy = %q, want existing value preserved", cfg.Proxy)
	}
	if len(cfg.ForeignSkills) != 1 || cfg.ForeignSkills[0].Repo != "acme" {
		t.Fatalf("foreignSkills = %#v, want preserved acme repo", cfg.ForeignSkills)
	}
}

func TestLoadEffectiveConfigMergesGlobalThenProjectConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	globalSourceRoot := filepath.Join(tmp, "global-src")
	projectSourceRoot := filepath.Join(tmp, "project-src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(globalSourceRoot, "skills", "cat", "one", "README.md"))
	writeTestFile(t, filepath.Join(projectSourceRoot, "skills", "custom", "two", "README.md"))
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: globalSourceRoot,
		TargetRoot: ".claude-global",
		Proxy:      "http://global-proxy:8080",
		Links:      map[string][]string{"skills": {"cat"}},
		ForeignSkills: []ForeignSkillRepository{{
			Repo: "global", Repository: "global-repository", Skills: []ForeignSkill{{Name: "one", Path: "one"}},
		}},
	})
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{
		SourceRoot: projectSourceRoot,
		TargetRoot: ".claude-project",
		Proxy:      "http://project-proxy:8081",
		Links:      map[string][]string{"skills": {"custom"}},
		ForeignSkills: []ForeignSkillRepository{{
			Repo: "project", Repository: "project-repository", Skills: []ForeignSkill{{Name: "two", Path: "two"}},
		}},
	})

	withWorkingDir(t, projectRoot, func() {
		cfg, err := loadEffectiveConfig(Options{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.SourceRoot != projectSourceRoot {
			t.Fatalf("sourceRoot = %q, want project override %q", cfg.SourceRoot, projectSourceRoot)
		}
		if cfg.TargetRoot != ".claude-project" {
			t.Fatalf("targetRoot = %q, want project override", cfg.TargetRoot)
		}
		if cfg.Proxy != "http://project-proxy:8081" {
			t.Fatalf("proxy = %q, want project override", cfg.Proxy)
		}
		if strings.Join(cfg.Links["skills"], ",") != "custom" {
			t.Fatalf("links = %v, want project links", cfg.Links)
		}
		if len(cfg.ForeignSkills) != 1 || cfg.ForeignSkills[0].Repo != "global" {
			t.Fatalf("foreignSkills = %#v, want global configuration only", cfg.ForeignSkills)
		}
	})
}

func TestCmdApplyBareWithoutConfigErrorsWithoutSideEffects(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		err := cmdApply(nil)
		if err == nil || !strings.Contains(err.Error(), "apply --all") {
			t.Fatalf("bare apply error = %v, want guidance mentioning apply --all", err)
		}
	})

	if _, err := os.Lstat(filepath.Join(projectRoot, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("bare apply created .claude dir, lstat err = %v", err)
	}
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, configFileName)); !os.IsNotExist(err) {
		t.Fatalf("bare apply created project config, lstat err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, projectLocksDir)); !os.IsNotExist(err) {
		t.Fatalf("bare apply created project locks dir, lstat err = %v", err)
	}
}

func TestCmdApplyAllRejectsExistingProjectConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdLink([]string{"--src", sourceRoot, "skills", "cat/one"}); err != nil {
			t.Fatal(err)
		}
		err := cmdApply([]string{"--all"})
		if err == nil || !strings.Contains(err.Error(), "cannot use --all") {
			t.Fatalf("apply --all with existing config error = %v", err)
		}
	})
}

func TestCmdApplyAllLinksAllKindsWritesLockAndRecordsProjectRoot(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "memory.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdApply([]string{"--src", sourceRoot, "--all"}); err != nil {
			t.Fatal(err)
		}
		lock := readTestLock(t, filepath.Join(projectRoot, ".claude"))
		if len(lock.Entries) != 3 {
			t.Fatalf("lock entries = %d, want 3: %#v", len(lock.Entries), lock.Entries)
		}
	})

	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "reviewer.md"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "memory.md"))
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(stateDir, configFileName)
	managed, ok, err := readConfigIfExists(statePath)
	if err != nil || !ok {
		t.Fatalf("expected project config with projectRoot: ok=%v err=%v", ok, err)
	}
	canonical, err := canonicalAbsolutePath(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if managed.ProjectRoot != canonical {
		t.Fatalf("projectRoot = %q, want %q", managed.ProjectRoot, canonical)
	}
	if len(managed.Links) != 0 {
		t.Fatalf("apply --all should not write explicit Links, got %#v", managed.Links)
	}
	raw := readRawJSONMap(t, statePath)
	if _, hasForeign := raw["foreignSkills"]; hasForeign {
		t.Fatalf("project config should not contain foreignSkills: %s", raw)
	}
}

func TestCmdApplyAllWithGlobalConfigLinksAllKinds(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "memory.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdApply([]string{"--all"}); err != nil {
			t.Fatal(err)
		}
		lock := readTestLock(t, filepath.Join(projectRoot, ".claude"))
		if len(lock.Entries) != 3 {
			t.Fatalf("lock entries = %d, want 3: %#v", len(lock.Entries), lock.Entries)
		}
	})

	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "reviewer.md"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "memory.md"))
}

func TestCmdApplyAllIncludesConfiguredRemoteSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "two", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "two", Path: "two"}},
	}}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: sourceRoot, ForeignSkills: repositories,
	})
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	withWorkingDir(t, projectRoot, func() {
		if err := cmdApply([]string{"--all"}); err != nil {
			t.Fatal(err)
		}
	})

	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "two"))
}

func TestRemoteOnlyConfigSupportsApplyAllAndLinkCommands(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	remoteSkill := filepath.Join(home, configDirName, "skills", "third-party", "catalog", "one")
	writeTestFile(t, filepath.Join(remoteSkill, "SKILL.md"))
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "one", Path: "one"}},
	}}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		ForeignSkills: repositories,
	})
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	tests := []struct {
		name string
		run  func() error
	}{
		{name: "apply-all", run: func() error { return cmdApply([]string{"--all"}) }},
		{name: "qualified", run: func() error { return cmdLink([]string{"skills", "third-party/catalog/one"}) }},
		{name: "bare", run: func() error { return cmdLink([]string{"skills", "one"}) }},
		{name: "all", run: func() error { return cmdLink([]string{"all"}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectRoot := filepath.Join(tmp, "project-"+tt.name)
			mkdirTestDir(t, projectRoot)
			withWorkingDir(t, projectRoot, func() {
				if err := tt.run(); err != nil {
					t.Fatal(err)
				}
			})
			assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
		})
	}
}

func TestCmdApplyAllRemoteWildcardUsesLockedExpansion(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "project")
	setTestHome(t, home)
	mkdirTestDir(t, projectRoot)
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "alpha", "SKILL.md"))
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git", Ref: "v1",
		Skills: []ForeignSkill{{Path: "packs/*"}},
	}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: []ForeignSkillRepository{repository}})
	writeResolverRemoteSkillsLock(t, home, []RemoteSkillLockEntry{{
		Repo: "catalog", Name: "alpha", Repository: repository.Repository, Ref: "v1",
		Path: "packs/alpha", ConfiguredPath: "packs/*", Target: "/must/not/be/used",
	}})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdApply([]string{"--all"}); err != nil {
			t.Fatal(err)
		}
	})
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "alpha"))
}

func TestCommandsAcceptSynchronizedEmptyRemoteWildcard(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := ForeignSkillRepository{
		Repo: "catalog", Repository: "https://example.invalid/catalog.git",
		Skills: []ForeignSkill{{Path: "packs/*"}},
	}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: []ForeignSkillRepository{repository}})
	writeResolverRemoteSkillsLockState(t, home, nil, []RemoteWildcardSelectorLock{{
		Repo: repository.Repo, Repository: repository.Repository, Path: "packs/*",
	}})

	tests := []struct {
		name string
		run  func() error
	}{
		{name: "apply-all", run: func() error { return cmdApply([]string{"--all"}) }},
		{name: "repo", run: func() error { return cmdLink([]string{"skills", "third-party/catalog"}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectRoot := filepath.Join(tmp, "project-"+tt.name)
			mkdirTestDir(t, projectRoot)
			withWorkingDir(t, projectRoot, func() {
				if err := tt.run(); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := os.Lstat(filepath.Join(projectRoot, ".claude")); !os.IsNotExist(err) {
				t.Fatalf("empty wildcard created target root, lstat err = %v", err)
			}
		})
	}
}

func TestCmdApplyExplicitLinksDoNotInjectRemoteSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "two", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: sourceRoot,
		ForeignSkills: []ForeignSkillRepository{{
			Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "two", Path: "two"}},
		}},
	})
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{
		Links: map[string][]string{"agents": {"reviewer.md"}},
	})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdApply(nil); err != nil {
			t.Fatal(err)
		}
	})

	assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "reviewer.md"))
	if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "skills", "two")); !os.IsNotExist(err) {
		t.Fatalf("explicit apply unexpectedly linked remote skill, lstat err = %v", err)
	}
}

func TestCmdApplySkillTargetConflictHasNoSideEffects(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "duplicate", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "duplicate", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	repositories := []ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "duplicate", Path: "duplicate"}},
	}}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: sourceRoot, ForeignSkills: repositories,
	})
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))

	withWorkingDir(t, projectRoot, func() {
		err := cmdApply([]string{"--all"})
		if err == nil || !strings.Contains(err.Error(), "target conflict") {
			t.Fatalf("apply conflict error = %v, want target conflict", err)
		}
	})

	if _, err := os.Lstat(filepath.Join(projectRoot, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("conflicting apply changed target root, lstat err = %v", err)
	}
}

func TestCmdLinkWritesAndMergesProjectConfig(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "reviewer.md"))
	mkdirTestDir(t, projectRoot)

	var stateConfigPath string
	withWorkingDir(t, projectRoot, func() {
		if err := cmdLink([]string{"--src", sourceRoot, "skills", "cat"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"--src", sourceRoot, "agents", "reviewer.md"}); err != nil {
			t.Fatal(err)
		}
		var err error
		stateConfigPath, err = currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
	})

	// v0.3.0: link declarations live per target under "targets" (schemaVersion 2).
	view, err := readProjectConfigView(stateConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if view.SchemaVersion != schemaVersion2 {
		t.Fatalf("schemaVersion = %d, want %d", view.SchemaVersion, schemaVersion2)
	}
	canonical, err := canonicalAbsolutePath(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if view.ProjectRoot != canonical {
		t.Fatalf("projectRoot = %q, want %q", view.ProjectRoot, canonical)
	}
	if view.SourceRoot != sourceRoot {
		t.Fatalf("sourceRoot = %q, want %q", view.SourceRoot, sourceRoot)
	}
	legacy := readConfigForTest(t, stateConfigPath)
	if legacy.TargetRoot != defaultTargetRoot {
		t.Fatalf("targetRoot = %q, want %q", legacy.TargetRoot, defaultTargetRoot)
	}
	var scoped Config
	ok := false
	for _, target := range view.Targets {
		if sameTargetPath(target.TargetRoot, defaultTargetRoot) {
			scoped, ok = configForViewTarget(view, target.TargetRoot)
		}
	}
	if !ok {
		t.Fatalf("missing %s target in %s", defaultTargetRoot, stateConfigPath)
	}
	if strings.Join(scoped.Links["skills"], ",") != "cat" {
		t.Fatalf("skills config = %v, want cat", scoped.Links["skills"])
	}
	if strings.Join(scoped.Links["agents"], ",") != "reviewer.md" {
		t.Fatalf("agents config = %v, want reviewer.md", scoped.Links["agents"])
	}
	raw := readRawJSONMap(t, stateConfigPath)
	if _, hasForeign := raw["foreignSkills"]; hasForeign {
		t.Fatalf("project config should not contain foreignSkills: %s", raw)
	}
}

func TestCmdLinkLeavesOnlySkillLinkInProject(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "project")
	sourceRoot := filepath.Join(tmp, "src")
	setTestHome(t, home)
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdLink([]string{"--src", sourceRoot, "skills", "custom/one"}); err != nil {
			t.Fatal(err)
		}
	})

	projectEntries, err := os.ReadDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(projectEntries) != 1 || projectEntries[0].Name() != ".claude" || !projectEntries[0].IsDir() {
		t.Fatalf("project entries = %v, want only .claude directory", projectEntries)
	}
	claudeEntries, err := os.ReadDir(filepath.Join(projectRoot, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	if len(claudeEntries) != 1 || claudeEntries[0].Name() != "skills" || !claudeEntries[0].IsDir() {
		t.Fatalf(".claude entries = %v, want only skills directory", claudeEntries)
	}
	target := filepath.Join(projectRoot, ".claude", "skills", "one")
	assertLinkedTo(t, target, filepath.Join(sourceRoot, "skills", "custom", "one"))

	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, filepath.Join(stateDir, configFileName))
	lockFile, err := lockPathForProject(projectRoot, filepath.Join(projectRoot, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, lockFile)
}

func TestCmdUnlinkRemovesSelectorAndPreventsResurrection(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "two", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom/one", "custom/two"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"skills", "one"}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "skills", "one")); !os.IsNotExist(err) {
			t.Fatalf("skill one should be removed, lstat err = %v", err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "two"))

		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managed, _, err := readConfigIfExists(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(managed.Links["skills"], ",") != "custom/two" {
			t.Fatalf("managed links after unlink = %v, want [custom/two]", managed.Links["skills"])
		}

		// Re-running apply must NOT resurrect skill one.
		if err := cmdApply(nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "skills", "one")); !os.IsNotExist(err) {
			t.Fatalf("apply resurrected unlinked skill one, lstat err = %v", err)
		}

		// Removing the last skill removes the skills key entirely.
		if err := cmdUnlink([]string{"skills", "custom/two"}); err != nil {
			t.Fatal(err)
		}
		managed, _, err = readConfigIfExists(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := managed.Links["skills"]; exists {
			t.Fatalf("expected skills key removed from managed.Links, got %#v", managed.Links)
		}
	})
}

func TestCmdUnlinkSplitsCategoryAndWildcardSelectors(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "two", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "a.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "b.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "cat"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"rules", "*"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"skills", "one"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"rules", "a.md"}); err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managed, _, err := readConfigIfExists(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(managed.Links["skills"], ",") != "cat/two" {
			t.Fatalf("split skills selector = %v, want [cat/two]", managed.Links["skills"])
		}
		if strings.Join(managed.Links["rules"], ",") != "b.md" {
			t.Fatalf("split rules selector = %v, want [b.md]", managed.Links["rules"])
		}
		if err := cmdApply(nil); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "skills", "one")); !os.IsNotExist(err) {
		t.Fatalf("apply resurrected split skill one, lstat err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "rules", "a.md")); !os.IsNotExist(err) {
		t.Fatalf("apply resurrected split rule a.md, lstat err = %v", err)
	}
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "two"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "b.md"))
}

func TestCmdUnlinkRejectsGroupOwnedSkillAtomically(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "two", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: sourceRoot})
	writeTestGroups(t, map[string][]string{"dev": {"local/one"}})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/two"}); err != nil {
			t.Fatal(err)
		}
		err := cmdUnlink([]string{"skills", "one", "two"})
		if err == nil || !strings.Contains(err.Error(), "dev") || !strings.Contains(err.Error(), "unimport") {
			t.Fatalf("unlink group-owned skill error = %v, want group conflict error", err)
		}
	})
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
	assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "two"))
}

func TestCmdUnlinkDryRunAndExternalConfigDoNotModifyConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	extConfig := filepath.Join(tmp, "external.json")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, extConfig, Config{SourceRoot: sourceRoot, Links: map[string][]string{"skills": {"custom/one"}}})
	extBefore, err := os.ReadFile(extConfig)
	if err != nil {
		t.Fatal(err)
	}

	withWorkingDir(t, projectRoot, func() {
		if err := cmdLink([]string{"--src", sourceRoot, "skills", "custom/one"}); err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managedBefore, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"--dry-run", "skills", "one"}); err != nil {
			t.Fatal(err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "one"))
		managedAfterDryRun, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if string(managedBefore) != string(managedAfterDryRun) {
			t.Fatalf("dry-run modified managed config")
		}

		// With external --config, physical link is removed but neither external nor managed config is rewritten.
		if err := cmdUnlink([]string{"--config", extConfig, "skills", "one"}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(projectRoot, ".claude", "skills", "one")); !os.IsNotExist(err) {
			t.Fatalf("expected skill removed via --config unlink, lstat err = %v", err)
		}
		extAfter, err := os.ReadFile(extConfig)
		if err != nil {
			t.Fatal(err)
		}
		if string(extBefore) != string(extAfter) {
			t.Fatalf("unlink modified external --config file")
		}
		managedAfterExt, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if string(managedBefore) != string(managedAfterExt) {
			t.Fatalf("unlink with --config modified managed project config")
		}
	})
}

func TestLinkItemsRecordsLinkType(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	sourceRoot := filepath.Join(tmp, "src")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	source := filepath.Join(sourceRoot, "rules", "memory.md")
	target := filepath.Join(targetRoot, "rules", "memory.md")
	writeTestFile(t, source)

	_, err := linkItems([]LinkItem{{
		Kind:   "rules",
		Name:   "memory.md",
		Source: source,
		Target: target,
	}}, Options{TargetRoot: targetRoot})
	if err != nil {
		t.Fatal(err)
	}

	lock := readTestLock(t, targetRoot)
	if len(lock.Entries) != 1 {
		t.Fatalf("lock entries = %d, want 1: %#v", len(lock.Entries), lock.Entries)
	}
	wantType := "symlink"
	if runtime.GOOS == "windows" {
		wantType = "hardlink"
	}
	if lock.Entries[0].LinkType != wantType {
		t.Fatalf("linkType = %q, want %s", lock.Entries[0].LinkType, wantType)
	}
}

func TestLinkItemsRejectsRealDirectoryReplacingRecordedJunction(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	source := filepath.Join(tmp, "src", "skills", "custom", "one")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	target := filepath.Join(targetRoot, "skills", "one")
	mkdirTestDir(t, source)
	// Plain real directory (NOT a junction or symlink) must NEVER be treated as already linked.
	mkdirTestDir(t, target)
	if err := writeLock(targetRoot, Lock{Entries: []LockEntry{{
		Kind:     "skills",
		Name:     "one",
		Group:    "custom",
		Source:   source,
		Target:   target,
		LinkType: "junction",
	}}}); err != nil {
		t.Fatal(err)
	}

	_, err := linkItems([]LinkItem{{
		Kind:   "skills",
		Name:   "one",
		Group:  "custom",
		Source: source,
		Target: target,
	}}, Options{TargetRoot: targetRoot})
	if err == nil {
		t.Fatalf("expected linkItems to reject a real directory replacing a recorded junction")
	}
}

func TestLinkItemsSkipsVerifiedHardlinkAndRejectsReplacedFile(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	source := filepath.Join(tmp, "src", "rules", "memory.md")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	target := filepath.Join(targetRoot, "rules", "memory.md")
	writeTestFile(t, source)
	mkdirTestDir(t, filepath.Dir(target))
	if err := os.Link(source, target); err != nil {
		t.Skipf("os.Link unsupported in this environment: %v", err)
	}
	if err := writeLock(targetRoot, Lock{Entries: []LockEntry{{
		Kind:     "rules",
		Name:     "memory.md",
		Source:   source,
		Target:   target,
		LinkType: "hardlink",
	}}}); err != nil {
		t.Fatal(err)
	}

	// Genuine hardlink to source must be skipped cleanly.
	if _, err := linkItems([]LinkItem{{
		Kind:   "rules",
		Name:   "memory.md",
		Source: source,
		Target: target,
	}}, Options{TargetRoot: targetRoot}); err != nil {
		t.Fatalf("expected valid hardlink to be skipped: %v", err)
	}

	// Replace with an independent regular file: must be rejected!
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, target)
	if _, err := linkItems([]LinkItem{{
		Kind:   "rules",
		Name:   "memory.md",
		Source: source,
		Target: target,
	}}, Options{TargetRoot: targetRoot}); err == nil {
		t.Fatalf("expected linkItems to reject an unrelated regular file replacing a recorded hardlink")
	}
}

func TestUnlinkRemovesHardlinkRecordedInLock(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	source := filepath.Join(tmp, "src", "rules", "memory.md")
	targetRoot := filepath.Join(tmp, "project", ".claude")
	target := filepath.Join(targetRoot, "rules", "memory.md")
	writeTestFile(t, source)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, target); err != nil {
		t.Skipf("hardlink unavailable on this filesystem: %v", err)
	}
	if err := writeLock(targetRoot, Lock{Entries: []LockEntry{{
		Kind:     "rules",
		Name:     "memory.md",
		Source:   source,
		Target:   target,
		LinkType: "hardlink",
	}}}); err != nil {
		t.Fatal(err)
	}

	if err := unlinkItems(Config{TargetRoot: targetRoot}, Options{}, "rules", []string{"memory.md"}, false); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("hardlink target should be removed, lstat err = %v", err)
	}
	assertPathExists(t, source)
	lock := readTestLock(t, targetRoot)
	if len(lock.Entries) != 0 {
		t.Fatalf("lock entries = %d, want 0: %#v", len(lock.Entries), lock.Entries)
	}
}

func TestCmdUnlinkUsesLockWithoutConfiguredSourceRoot(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	source := filepath.Join(tmp, "src", "rules", "memory.md")
	projectRoot := filepath.Join(tmp, "project")
	targetRoot := filepath.Join(projectRoot, ".claude")
	target := filepath.Join(targetRoot, "rules", "memory.md")
	writeTestFile(t, source)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, target); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, projectRoot, func() {
		if err := writeLock(targetRoot, Lock{Entries: []LockEntry{{
			Kind:     "rules",
			Name:     "memory.md",
			Source:   source,
			Target:   target,
			LinkType: "symlink",
		}}}); err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"rules", "memory.md"}); err != nil {
			t.Fatal(err)
		}
	})

	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("target should be removed, lstat err = %v", err)
	}
}

func TestLoadEffectiveConfigDoesNotReadLegacyRootConfig(t *testing.T) {
	tmp := t.TempDir()
	setTestHome(t, filepath.Join(tmp, "home"))
	projectRoot := filepath.Join(tmp, "project")
	sourceRoot := filepath.Join(tmp, "src")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "cat", "one", "README.md"))
	mkdirTestDir(t, projectRoot)
	writeTestConfig(t, filepath.Join(projectRoot, configFileName), Config{SourceRoot: sourceRoot})

	withWorkingDir(t, projectRoot, func() {
		cfg, err := loadEffectiveConfig(Options{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.SourceRoot != "" {
			t.Fatalf("sourceRoot = %q, want legacy root config ignored", cfg.SourceRoot)
		}
	})
}

func TestNormalizeKindPreservesGenericKind(t *testing.T) {
	if got := normalizeKind("Rules"); got != "Rules" {
		t.Fatalf("normalizeKind generic = %q, want Rules", got)
	}
	if got := normalizeKind("skill"); got != "skills" {
		t.Fatalf("normalizeKind skill alias = %q, want skills", got)
	}
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("test\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func writeResolverRemoteSkillsLock(t *testing.T, home string, entries []RemoteSkillLockEntry) {
	var selectors []RemoteWildcardSelectorLock
	seen := map[string]struct{}{}
	for _, entry := range entries {
		if _, wildcard := foreignSkillWildcardParent(entry.ConfiguredPath); !wildcard {
			continue
		}
		key := portableNameKey(entry.Repo) + "\x00" + entry.ConfiguredPath
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		selectors = append(selectors, RemoteWildcardSelectorLock{
			Repo: entry.Repo, Repository: entry.Repository, Ref: entry.Ref, Path: entry.ConfiguredPath,
		})
	}
	writeResolverRemoteSkillsLockState(t, home, entries, selectors)
}

func writeResolverRemoteSkillsLockState(t *testing.T, home string, entries []RemoteSkillLockEntry, selectors []RemoteWildcardSelectorLock) {
	t.Helper()
	stateDir := filepath.Join(home, configDirName)
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeRemoteSkillsLock(filepath.Join(stateDir, remoteSkillsLockFileName), RemoteSkillsLock{
		Version: remoteSkillsLockVersion, Entries: entries, WildcardSelectors: selectors,
	}); err != nil {
		t.Fatal(err)
	}
}

func resolverExactRemoteLockEntries(repositories []ForeignSkillRepository) []RemoteSkillLockEntry {
	var entries []RemoteSkillLockEntry
	for _, repository := range repositories {
		for _, skill := range repository.Skills {
			if _, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path)); wildcard {
				continue
			}
			path := normalizedForeignSkillPath(skill.Path, false)
			entries = append(entries, RemoteSkillLockEntry{
				Repo: repository.Repo, Name: skill.Name, Repository: repository.Repository, Ref: repository.Ref,
				Path: path, ConfiguredPath: path,
			})
		}
	}
	return entries
}

func writeTestConfig(t *testing.T, path string, cfg Config) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}

func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOMEDRIVE", "")
	t.Setenv("HOMEPATH", "")
}

func mkdirTestDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
}

func assertPathExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected path to exist %s: %v", path, err)
	}
}

func assertLinkedTo(t *testing.T, target, source string) {
	t.Helper()
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && info.Mode().IsRegular() {
		sourceInfo, err := os.Stat(source)
		if err != nil || !os.SameFile(info, sourceInfo) {
			t.Fatalf("%s is not a hardlink to %s: %v", target, source, err)
		}
		return
	}
	dest, err := os.Readlink(target)
	if err != nil || !samePathOrSameEval(dest, source, filepath.Dir(target)) {
		t.Fatalf("link %s points to %q, want %q: %v", target, dest, source, err)
	}
}

func readTestLock(t *testing.T, targetRoot string) Lock {
	t.Helper()
	lock, err := readLock(targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func indexOf(values []string, want string) int {
	for i, v := range values {
		if v == want {
			return i
		}
	}
	return -1
}

func readRawJSONMap(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func withWorkingDir(t *testing.T, dir string, fn func()) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(old); err != nil {
			t.Fatal(err)
		}
	}()
	fn()
}

func itemSet(items []LinkItem) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		out[it.Target] = it.Source
	}
	return out
}

// readConfigForTest loads a project state file through the production
// v2-aware reader (schemaVersion-aware legacy projection).
func readConfigForTest(t *testing.T, path string) Config {
	t.Helper()
	cfg, _, err := readConfigIfExists(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
