//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsJunctionSpacesAndUnicodeLifecycle(t *testing.T) {
	base := t.TempDir()
	srcDir := filepath.Join(base, "src skills", "技能 & test (1)")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(srcDir, "SKILL.md")
	const wantContent = "# Unicode Junction Skill\n"
	if err := os.WriteFile(skillFile, []byte(wantContent), 0644); err != nil {
		t.Fatal(err)
	}

	targetParent := filepath.Join(base, "target root", "workspace 空间")
	if err := os.MkdirAll(targetParent, 0755); err != nil {
		t.Fatal(err)
	}
	targetLink := filepath.Join(targetParent, "技能 link (1)")

	linkType, err := createLink(LinkItem{
		Kind:   "skills",
		Name:   "技能 link (1)",
		Source: srcDir,
		Target: targetLink,
	}, Options{})
	if err != nil {
		t.Fatalf("createLink failed: %v", err)
	}
	if linkType != "junction" {
		t.Fatalf("expected junction linkType, got %q", linkType)
	}

	dest, err := os.Readlink(targetLink)
	if err != nil {
		t.Fatalf("os.Readlink(%s) failed: %v", targetLink, err)
	}
	if !sameCanonicalPath(dest, srcDir) {
		t.Fatalf("expected junction target %q, got %q", srcDir, dest)
	}

	data, err := os.ReadFile(filepath.Join(targetLink, "SKILL.md"))
	if err != nil {
		t.Fatalf("read through junction failed: %v", err)
	}
	if string(data) != wantContent {
		t.Fatalf("unexpected content through junction: %q", string(data))
	}

	// Verify on-disk identity verification recognizes the real junction.
	exists, err := checkLinkRemoval(targetParent, LockEntry{
		Kind:     "skills",
		Name:     "技能 link (1)",
		Source:   srcDir,
		Target:   targetLink,
		LinkType: "junction",
	})
	if err != nil || !exists {
		t.Fatalf("checkLinkRemoval rejected valid junction: exists=%v err=%v", exists, err)
	}

	// Remove junction without touching source directory.
	if err := os.Remove(targetLink); err != nil {
		t.Fatalf("os.Remove junction failed: %v", err)
	}
	if _, err := os.Lstat(targetLink); !os.IsNotExist(err) {
		t.Fatalf("expected junction removed, stat err=%v", err)
	}
	if _, err := os.Stat(skillFile); err != nil {
		t.Fatalf("source skill file should remain intact after unlinking junction: %v", err)
	}
}

func TestIsWindowsUNCPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`\\server\share\skills`, true},
		{`\\?\UNC\server\share\skills`, true},
		{`C:\Users\dev\skills`, false},
		{`\\?\C:\Users\dev\skills`, false},
	}
	for _, tc := range cases {
		if got := isWindowsUNCPath(tc.path); got != tc.want {
			t.Fatalf("isWindowsUNCPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
