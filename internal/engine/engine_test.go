package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Integration test against a real server:
//   SYNCDOC_TEST_URL=http://localhost:8080 SYNCDOC_TEST_USER=admin SYNCDOC_TEST_PASSWORD=... go test ./internal/engine
// The user's space must be empty.

var tick = time.Now().Add(-time.Hour)

// write creates a file with a past, strictly increasing mtime (fresh files are skipped as "still being written").
func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tick = tick.Add(time.Second)
	_ = os.Chtimes(p, tick, tick)
}

func read(root, rel string) string {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func listTree(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if p == root || err != nil {
			return nil
		}
		if d.Name() == tmpDirName {
			return filepath.SkipDir
		}
		r, _ := filepath.Rel(root, p)
		out = append(out, filepath.ToSlash(r))
		return nil
	})
	return out
}

func newEngine(t *testing.T, url, token, device string) (*Engine, string) {
	root := t.TempDir()
	e := New(Options{Server: url, Token: token, Root: root, StateFile: filepath.Join(t.TempDir(), "state.json"),
		Device: device, Logf: t.Logf})
	return e, root
}

func syncOK(t *testing.T, e *Engine) {
	t.Helper()
	if err := e.SyncOnce(context.Background()); err != nil {
		t.Fatalf("sync %s: %v", e.opt.Device, err)
	}
}

func TestTwoClients(t *testing.T) {
	url := os.Getenv("SYNCDOC_TEST_URL")
	if url == "" {
		t.Skip("SYNCDOC_TEST_URL not set")
	}
	ctx := context.Background()
	tokA, err := Login(ctx, url, os.Getenv("SYNCDOC_TEST_USER"), os.Getenv("SYNCDOC_TEST_PASSWORD"), "A")
	if err != nil {
		t.Fatal(err)
	}
	tokB, _ := Login(ctx, url, os.Getenv("SYNCDOC_TEST_USER"), os.Getenv("SYNCDOC_TEST_PASSWORD"), "B")
	a, ra := newEngine(t, url, tokA, "A")
	b, rb := newEngine(t, url, tokB, "B")

	// 1. creation propagates, including an empty folder
	write(t, ra, "Docs/note.txt", "v1")
	write(t, ra, "photo.jpg", strings.Repeat("x", 100<<10))
	os.MkdirAll(filepath.Join(ra, "Vide"), 0o755)
	syncOK(t, a)
	syncOK(t, b)
	if got := read(rb, "Docs/note.txt"); got != "v1" {
		t.Fatalf("B note = %q", got)
	}
	if fi, err := os.Stat(filepath.Join(rb, "Vide")); err != nil || !fi.IsDir() {
		t.Fatal("empty folder not synced")
	}

	// 2. an edit on B comes back to A
	write(t, rb, "Docs/note.txt", "v2 from B")
	syncOK(t, b)
	syncOK(t, a)
	if got := read(ra, "Docs/note.txt"); got != "v2 from B" {
		t.Fatalf("A note = %q", got)
	}

	// 3. concurrent edits: nobody loses data
	write(t, ra, "Docs/note.txt", "A edit")
	write(t, rb, "Docs/note.txt", "B edit")
	syncOK(t, a)
	syncOK(t, b) // B sees A's version on pull while its own edit is pending -> conflict copy
	syncOK(t, b)
	syncOK(t, a)
	for _, r := range []string{ra, rb} {
		if got := read(r, "Docs/note.txt"); got != "A edit" {
			t.Fatalf("note = %q in %s", got, r)
		}
		var conflict string
		for _, p := range listTree(r) {
			if strings.Contains(p, "(conflit B") {
				conflict = p
			}
		}
		if conflict == "" || read(r, conflict) != "B edit" {
			t.Fatalf("conflict copy missing in %s: %v", r, listTree(r))
		}
	}

	// 4. a folder move on A is replayed on B (big file copied locally, not re-downloaded)
	if err := os.MkdirAll(filepath.Join(ra, "Archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(ra, "photo.jpg"), filepath.Join(ra, "Archive", "photo.jpg")); err != nil {
		t.Fatal(err)
	}
	syncOK(t, a)
	syncOK(t, b)
	if _, err := os.Stat(filepath.Join(rb, "photo.jpg")); !os.IsNotExist(err) {
		t.Fatal("old photo still on B")
	}
	if got := read(rb, "Archive/photo.jpg"); len(got) != 100<<10 {
		t.Fatal("moved photo missing on B")
	}

	// 5. a deletion on B removes the folder on A
	if err := os.RemoveAll(filepath.Join(rb, "Docs")); err != nil {
		t.Fatal(err)
	}
	syncOK(t, b)
	syncOK(t, a)
	if _, err := os.Stat(filepath.Join(ra, "Docs")); !os.IsNotExist(err) {
		t.Fatalf("Docs still on A: %v", listTree(ra))
	}

	// 6. safety: an emptied folder never wipes the server
	for _, p := range listTree(ra) {
		os.RemoveAll(filepath.Join(ra, p))
	}
	if err := a.SyncOnce(ctx); err == nil || !strings.Contains(err.Error(), "sécurité") {
		t.Fatalf("expected the mass-deletion guard, got %v", err)
	}

	t.Logf("A: %v", listTree(ra))
	t.Logf("B: %v", listTree(rb))
}
