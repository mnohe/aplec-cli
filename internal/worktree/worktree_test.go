package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeCreateInspectAndSafeCleanup(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "product")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		output, err := git(ctx, repo, args...)
		if err != nil {
			t.Fatal(err)
		}
		return string(output)
	}
	run("init", "-q")
	run("config", "user.name", "Synthetic test")
	run("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "file.txt")
	run("commit", "-qm", "Initial fixture")
	target := filepath.Join(root, "work tree")
	created, err := Create(ctx, repo, target, "feature/inspection", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if created.Path != target || created.Branch != "feature/inspection" {
		t.Fatalf("wrong worktree: %+v", created)
	}
	entries, err := List(ctx, repo)
	if err != nil || len(entries) != 2 {
		t.Fatalf("list: %+v, %v", entries, err)
	}
	if err := Remove(ctx, repo, repo); err == nil {
		t.Fatal("primary checkout removal allowed")
	}
	if err := os.WriteFile(filepath.Join(target, "file.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diff, err := Diff(ctx, target, "HEAD")
	if err != nil || !strings.Contains(diff, "+changed") {
		t.Fatalf("diff: %s, %v", diff, err)
	}
	if err := Remove(ctx, repo, target); err == nil {
		t.Fatal("dirty worktree removal allowed")
	}
	if data, _ := os.ReadFile(filepath.Join(target, "file.txt")); string(data) != "changed\n" {
		t.Fatal("rejected cleanup damaged work")
	}
	if err := os.WriteFile(filepath.Join(target, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(ctx, repo, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("clean worktree not removed: %v", err)
	}
	if _, err := Create(ctx, repo, repo, "feature/no-overwrite", "HEAD"); err == nil {
		t.Fatal("existing target accepted")
	}
	if _, err := Create(ctx, repo, target, "-invalid", "HEAD"); err == nil {
		t.Fatal("option-like branch accepted")
	}
}
