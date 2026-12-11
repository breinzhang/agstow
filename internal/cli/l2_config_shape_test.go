package cli

// L2 regressions for malformed project-state shapes:
//   - a config with no schemaVersion whose "targets" field is NOT an object
//     (array/string) must be rejected explicitly instead of silently parsed
//     as an empty v1 record;
//   - duplicate top-level "targets" keys must be rejected (uniqueJSONObject).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRawState(t *testing.T, body string) string {
	t.Helper()
	_, _, project := newAgentsFixture(t)
	statePath := mustStatePath(t)
	if err := os.MkdirAll(filepath.Dir(statePath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_ = project
	return statePath
}

func TestNonObjectTargetsFieldRejected(t *testing.T) {
	for name, body := range map[string]string{
		"array":  `{"sourceRoot": "/tmp/src", "targets": [".claude"]}`,
		"string": `{"sourceRoot": "/tmp/src", "targets": ".claude"}`,
	} {
		t.Run(name, func(t *testing.T) {
			statePath := writeRawState(t, body)
			if _, _, err := readConfigIfExists(statePath); err == nil {
				t.Fatalf("non-object targets must be rejected:\n%s", body)
			} else if !strings.Contains(err.Error(), "targets must be an object") {
				t.Fatalf("unexpected error %v for:\n%s", err, body)
			}
		})
	}
}

func TestDuplicateTargetsKeyRejected(t *testing.T) {
	statePath := writeRawState(t, `{"sourceRoot": "/tmp/src", "targets": {".claude": {}}, "targets": {".cursor": {}}}`)
	if _, err := readProjectConfigView(statePath); err == nil {
		t.Fatal("duplicate targets keys must be rejected")
	}
}
