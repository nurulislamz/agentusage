package shared

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnyPathModifiedAfter_SeesNestedFileChanges(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "projects", "-home-user")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(project, "session.jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{session, project, filepath.Join(root, "projects")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)

	if AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nothing modified since cutoff, want false")
	}

	// Appending to a nested session log leaves every directory mtime alone.
	if err := os.WriteFile(session, []byte("{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "projects"), old, old); err != nil {
		t.Fatal(err)
	}
	if !AnyPathModifiedAfter([]string{filepath.Join(root, "projects")}, since) {
		t.Fatal("nested session file was appended, want true")
	}
}
