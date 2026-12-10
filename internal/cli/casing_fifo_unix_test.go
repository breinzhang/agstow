//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Round 6 #1: Linking onto an existing FIFO must fail fast with a conflict
// error and NEVER block/hang inside syscall.Open while holding the project lock.
func TestLinkOntoExistingFIFOFailsFastWithoutHanging(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	src := t.TempDir()
	proj := t.TempDir()
	writeFileContent(t, filepath.Join(src, "agents", "item.md"), "# agent\n")

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}

	fifoDir := filepath.Join(proj, ".claude", "agents")
	if err := os.MkdirAll(fifoDir, 0755); err != nil {
		t.Fatalf("mkdir agents dir failed: %v", err)
	}
	fifoPath := filepath.Join(fifoDir, "item.md")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("mkfifo failed: %v", err)
	}

	withWorkingDir(t, proj, func() {
		done := make(chan error, 1)
		go func() {
			done <- cmdLink([]string{"agents", "item.md"})
		}()

		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("expected conflict error when linking onto existing FIFO, got nil")
			}
			if !strings.Contains(strings.ToLower(err.Error()), "exists") && !strings.Contains(strings.ToLower(err.Error()), "conflict") {
				t.Fatalf("expected conflict/exists error, got: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("cmdLink hung on existing FIFO")
		}

		// Verify the FIFO itself was left intact.
		st, err := os.Lstat(fifoPath)
		if err != nil {
			t.Fatalf("expected FIFO to remain intact: %v", err)
		}
		if st.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("expected FIFO mode bit to remain set, got mode %v", st.Mode())
		}
	})
}
