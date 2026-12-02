package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestReadOnlyFolder needs an admin account (SYNCDOC_TEST_USER): it creates a
// user and shares a folder with them, read-only then writable, then revokes it.
func TestReadOnlyFolder(t *testing.T) {
	url := os.Getenv("SYNCDOC_TEST_URL")
	if url == "" {
		t.Skip("SYNCDOC_TEST_URL not set")
	}
	ctx := context.Background()
	adminTok, err := Login(ctx, url, os.Getenv("SYNCDOC_TEST_USER"), os.Getenv("SYNCDOC_TEST_PASSWORD"), "admin-test")
	if err != nil {
		t.Fatal(err)
	}
	admin := NewClient(url, adminTok)
	id := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	user, share := "ro"+id, "Partage"+id
	if err := admin.doJSON(ctx, "POST", "/api/admin/users", map[string]any{"name": user, "password": "password-" + id}, nil); err != nil {
		t.Fatal("create user: ", err)
	}
	if _, err := admin.Upload(ctx, share+"/doc.txt", strings.NewReader("server"), 6, time.Now().Add(-time.Hour).UnixMilli(), "", nil); err != nil {
		t.Fatal(err)
	}
	setLevel := func(level string) {
		t.Helper()
		rules := []map[string]string{}
		if level != "" {
			rules = append(rules, map[string]string{"subject": "u:" + user, "level": level})
		}
		if err := admin.doJSON(ctx, "PUT", "/api/acl", map[string]any{"path": share, "rules": rules}, nil); err != nil {
			t.Fatal("acl: ", err)
		}
	}
	setLevel("read")

	tok, err := Login(ctx, url, user, "password-"+id, "U")
	if err != nil {
		t.Fatal(err)
	}
	u, root := newEngine(t, url, tok, "U")
	syncOK(t, u)
	if got := read(root, share+"/doc.txt"); got != "server" {
		t.Fatalf("shared file = %q, tree %v", got, listTree(root))
	}
	if _, err := os.Stat(filepath.Join(root, user)); err != nil {
		t.Fatal("home folder missing: ", listTree(root))
	}

	// an edit in the read-only folder is kept aside and the original comes back
	write(t, root, share+"/doc.txt", "local edit")
	syncOK(t, u)
	if got := read(root, share+"/doc.txt"); got != "server" {
		t.Fatalf("after edit = %q", got)
	}
	found := false
	for _, p := range listTree(root) {
		if strings.Contains(p, "(conflit U") && read(root, p) == "local edit" {
			found = true
		}
	}
	if !found || u.ReadOnly() == 0 {
		t.Fatalf("edit copy missing (readonly=%d): %v", u.ReadOnly(), listTree(root))
	}

	// a deletion in the read-only folder is undone
	os.Remove(filepath.Join(root, share, "doc.txt"))
	syncOK(t, u)
	if got := read(root, share+"/doc.txt"); got != "server" {
		t.Fatalf("after delete = %q", got)
	}

	// a new file stays local; the home folder is writable
	write(t, root, share+"/new.txt", "new")
	write(t, root, user+"/mine.txt", "mine")
	syncOK(t, u)
	var sink strings.Builder
	if _, err := admin.Download(ctx, share+"/new.txt", &sink); err != ErrNotFound {
		t.Fatalf("new.txt reached the server: %v", err)
	}
	if _, err := admin.Download(ctx, user+"/mine.txt", &sink); err != nil {
		t.Fatalf("mine.txt: %v", err)
	}

	// write access granted: the pending file goes up
	setLevel("write")
	syncOK(t, u)
	sink.Reset()
	if _, err := admin.Download(ctx, share+"/new.txt", &sink); err != nil || sink.String() != "new" {
		t.Fatalf("after grant: %v %q", err, sink.String())
	}

	// access revoked: the folder's synced files disappear locally
	setLevel("")
	syncOK(t, u)
	if _, err := os.Stat(filepath.Join(root, share, "doc.txt")); !os.IsNotExist(err) {
		t.Fatalf("doc.txt still here after revoke: %v", listTree(root))
	}
	if read(root, user+"/mine.txt") != "mine" {
		t.Fatal("home content lost")
	}

	_ = admin.doJSON(ctx, "DELETE", "/api/files/"+share, nil, nil)
	_ = admin.doJSON(ctx, "DELETE", "/api/admin/users/"+user, nil, nil)
}
