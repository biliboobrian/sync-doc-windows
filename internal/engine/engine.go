// Package engine implements two-way synchronisation between a local folder
// and a SyncDoc server. It is OS-independent except for the folder watcher.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type StatusKind int

const (
	Idle StatusKind = iota
	Syncing
	Paused
	Offline
	Failed
	NeedLogin
)

type Status struct {
	Kind     StatusKind
	Text     string
	LastSync time.Time
}

type Options struct {
	Server    string
	Token     string
	Root      string // local folder
	StateFile string
	Device    string // used in conflict file names
	// Optional callbacks, called from engine goroutines.
	OnStatus   func(Status)
	OnConflict func(localPath string)
	Logf       func(format string, args ...any)
	PollWait   int // long-poll duration in seconds (default 60)
}

type Engine struct {
	opt  Options
	api  *Client
	st   *State
	root string

	cursor  atomic.Int64 // copy of st.Cursor for the poll goroutine
	paused  atomic.Bool
	trigger chan struct{}

	debounceMu sync.Mutex
	debounce   *time.Timer

	statusMu sync.Mutex
	status   Status

	// per-cycle bookkeeping (only touched by the sync goroutine)
	failures []string
	again    bool // something changed during the cycle: run again soon
	readonly int  // local changes not sent because the folder is read-only
}

func New(opt Options) *Engine {
	if opt.PollWait <= 0 {
		opt.PollWait = 60
	}
	if opt.Logf == nil {
		opt.Logf = log.Printf
	}
	if opt.Device == "" {
		opt.Device, _ = os.Hostname()
	}
	root, _ := filepath.Abs(opt.Root)
	e := &Engine{opt: opt, api: NewClient(opt.Server, opt.Token), root: root, trigger: make(chan struct{}, 1)}
	e.st = loadState(opt.StateFile, opt.Server, root)
	e.cursor.Store(e.st.Cursor)
	return e
}

func (e *Engine) API() *Client { return e.api }

// Trigger asks for a sync as soon as possible.
func (e *Engine) Trigger() {
	select {
	case e.trigger <- struct{}{}:
	default:
	}
}

// fsChanged debounces bursts of file-system events.
func (e *Engine) fsChanged() {
	e.debounceMu.Lock()
	defer e.debounceMu.Unlock()
	if e.debounce == nil {
		e.debounce = time.AfterFunc(1500*time.Millisecond, e.Trigger)
	} else {
		e.debounce.Reset(1500 * time.Millisecond)
	}
}

func (e *Engine) SetPaused(p bool) {
	e.paused.Store(p)
	if p {
		e.setStatus(Paused, "En pause")
	} else {
		e.Trigger()
	}
}

func (e *Engine) Paused() bool { return e.paused.Load() }

func (e *Engine) Status() Status {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	return e.status
}

func (e *Engine) setStatus(k StatusKind, text string) {
	e.statusMu.Lock()
	e.status.Kind, e.status.Text = k, text
	if k == Idle {
		e.status.LastSync = time.Now()
	}
	s := e.status
	e.statusMu.Unlock()
	if e.opt.OnStatus != nil {
		e.opt.OnStatus(s)
	}
}

// Run synchronises until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) {
	go e.pollLoop(ctx)
	go Watch(ctx, e.root, e.fsChanged)

	periodic := time.NewTicker(5 * time.Minute)
	defer periodic.Stop()
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	backoff := 5 * time.Second
	e.Trigger()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.trigger:
		case <-periodic.C:
		case <-retry.C:
		}
		if e.paused.Load() {
			e.setStatus(Paused, "En pause")
			continue
		}
		err := e.SyncOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			backoff = 5 * time.Second
			if e.again {
				retry.Reset(3 * time.Second)
			}
		case errors.Is(err, ErrUnauthorized):
			e.setStatus(NeedLogin, err.Error())
		default:
			kind := Failed
			if isNetwork(err) {
				kind = Offline
				err = errors.New("serveur injoignable")
			}
			e.setStatus(kind, err.Error())
			e.opt.Logf("sync: %v (retry in %s)", err, backoff)
			retry.Reset(backoff)
			if backoff < 5*time.Minute {
				backoff *= 2
			}
		}
	}
}

// pollLoop long-polls the change feed and triggers a sync when something happens remotely.
func (e *Engine) pollLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if e.paused.Load() {
			sleep(ctx, 5*time.Second)
			continue
		}
		r, err := e.api.Changes(ctx, e.cursor.Load(), e.opt.PollWait)
		if err != nil {
			if errors.Is(err, ErrUnauthorized) {
				sleep(ctx, time.Minute)
			} else {
				sleep(ctx, 15*time.Second)
			}
			continue
		}
		if len(r.Changes) > 0 || r.Reset {
			e.Trigger()
			sleep(ctx, 2*time.Second) // give the sync time to advance the cursor
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func isNetwork(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}

// fatal errors abort the whole cycle; others only skip one file.
func fatal(err error) bool {
	return errors.Is(err, ErrUnauthorized) || errors.Is(err, context.Canceled) || isNetwork(err)
}

func (e *Engine) fail(p string, err error) {
	e.opt.Logf("%s: %v", p, err)
	e.failures = append(e.failures, p)
}

// ---------- paths ----------

func (e *Engine) local(p string) string { return filepath.Join(e.root, filepath.FromSlash(p)) }

func (e *Engine) rel(abs string) string {
	r, _ := filepath.Rel(e.root, abs)
	return filepath.ToSlash(r)
}

func (e *Engine) tmpDir() string { return filepath.Join(e.root, tmpDirName) }

func msTime(fi fs.FileInfo) int64 { return fi.ModTime().UnixMilli() }

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// localHash avoids re-hashing a file whose size and mtime did not move since last sync.
func (e *Engine) localHash(abs string, fi fs.FileInfo, st *FileState) (string, error) {
	if st != nil && !st.Dir && st.Size == fi.Size() && st.Mtime == msTime(fi) {
		return st.Hash, nil
	}
	return hashFile(abs)
}

func (e *Engine) record(p string, fi fs.FileInfo, hash string) {
	e.st.Files[p] = &FileState{Hash: hash, Size: fi.Size(), Mtime: msTime(fi)}
}

// conflictName returns "name (conflit DEVICE 2006-01-02 15h04).ext", unique on disk.
func (e *Engine) conflictName(abs string) string {
	dir, base := filepath.Split(abs)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	stamp := time.Now().Format("2006-01-02 15h04")
	for i := 1; ; i++ {
		suffix := ""
		if i > 1 {
			suffix = fmt.Sprintf(" %d", i)
		}
		cand := filepath.Join(dir, fmt.Sprintf("%s (conflit %s %s%s)%s", stem, e.opt.Device, stamp, suffix, ext))
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
}

func (e *Engine) conflictRename(abs string) error {
	dst := e.conflictName(abs)
	if err := os.Rename(abs, dst); err != nil {
		return err
	}
	e.again = true // the copy must be uploaded
	e.opt.Logf("conflict: kept local copy as %s", dst)
	if e.opt.OnConflict != nil {
		e.opt.OnConflict(dst)
	}
	return nil
}

// ---------- sync cycle ----------

// SyncOnce pulls remote changes, then pushes local ones.
func (e *Engine) SyncOnce(ctx context.Context) error {
	e.failures, e.again, e.readonly = nil, false, 0
	fi, err := os.Stat(e.root)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("dossier introuvable : %s", e.root)
	}
	if err := os.MkdirAll(e.tmpDir(), 0o755); err != nil {
		return err
	}
	hideFile(e.tmpDir())
	e.setStatus(Syncing, "Synchronisation…")
	defer func() {
		if err := e.st.save(e.opt.StateFile); err != nil {
			e.opt.Logf("save state: %v", err)
		}
	}()

	if err := e.pull(ctx); err != nil {
		return err
	}
	if err := e.push(ctx); err != nil {
		return err
	}
	if n := len(e.failures); n > 0 {
		e.again = true
		return fmt.Errorf("%d élément(s) non synchronisé(s), nouvel essai bientôt", n)
	}
	if e.readonly > 0 {
		e.setStatus(Idle, fmt.Sprintf("À jour · %d modification(s) locale(s) non envoyée(s) : dossier en lecture seule", e.readonly))
	} else {
		e.setStatus(Idle, "À jour")
	}
	return nil
}

// ReadOnly returns the number of local changes left aside by the last cycle
// because they are in read-only folders.
func (e *Engine) ReadOnly() int { return e.readonly }

func (e *Engine) pull(ctx context.Context) error {
	// changes that failed last time, folders first
	if len(e.st.Retry) > 0 {
		keys := make([]string, 0, len(e.st.Retry))
		for k := range e.st.Retry {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ch := e.st.Retry[k]
			if err := e.applyRemote(ctx, ch); err != nil {
				if fatal(err) {
					return err
				}
				e.fail(k, err)
				continue
			}
			delete(e.st.Retry, k)
		}
	}
	for {
		r, err := e.api.Changes(ctx, e.st.Cursor, 0)
		if err != nil {
			return err
		}
		if r.Perms != nil || r.Admin {
			e.st.Perms = newPerms(r.Admin, r.Perms)
		}
		var present map[string]bool
		if r.Reset {
			e.opt.Logf("full resync (rights changed or server restored)")
			present = make(map[string]bool, len(r.Changes))
		}
		for _, ch := range r.Changes {
			if present != nil {
				present[ch.Path] = true
			}
			if err := e.applyRemote(ctx, ch); err != nil {
				if fatal(err) {
					return err
				}
				e.fail(ch.Path, err)
				e.st.Retry[ch.Path] = ch
				continue
			}
			delete(e.st.Retry, ch.Path)
		}
		if present != nil {
			if err := e.reconcile(present, r.Restore); err != nil {
				return err
			}
		}
		e.st.Cursor = r.Cursor
		e.cursor.Store(r.Cursor)
		if !r.More {
			return nil
		}
		_ = e.st.save(e.opt.StateFile)
	}
}

// reconcile handles what a full snapshot does not mention any more.
// After a change of rights it is gone for us: removed locally, unless edited
// here. After a server restore it was lost by the server: forgotten, so that
// the push uploads it again.
func (e *Engine) reconcile(present map[string]bool, restore bool) error {
	var gone []string
	for p := range e.st.Files {
		if !present[p] {
			gone = append(gone, p)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(gone))) // children first
	for _, p := range gone {
		if restore {
			delete(e.st.Files, p)
			continue
		}
		ch := Entry{Path: p, Deleted: true}
		if err := e.applyRemoteDelete(ch, e.local(p), e.st.Files[p]); err != nil {
			if fatal(err) {
				return err
			}
			e.fail(p, err)
			e.st.Retry[p] = ch
		}
	}
	return nil
}

func (e *Engine) applyRemote(ctx context.Context, ch Entry) error {
	if (runtime.GOOS == "windows" && !validWindowsPath(ch.Path)) || Ignored(filepath.Base(ch.Path)) {
		return nil // cannot exist here; stays on the server
	}
	lp := e.local(ch.Path)
	st := e.st.Files[ch.Path]

	if ch.Deleted {
		return e.applyRemoteDelete(ch, lp, st)
	}
	fi, err := os.Lstat(lp)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	exists := err == nil

	if ch.Dir {
		if exists && !fi.IsDir() {
			if err := e.conflictRename(lp); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(lp, 0o755); err != nil {
			return err
		}
		e.st.Files[ch.Path] = &FileState{Dir: true}
		return nil
	}

	if exists {
		if fi.IsDir() {
			if err := e.conflictRename(lp); err != nil {
				return err
			}
		} else {
			h, err := e.localHash(lp, fi, st)
			if err != nil {
				return err
			}
			if h == ch.Hash { // already identical (e.g. our own upload)
				e.record(ch.Path, fi, h)
				return nil
			}
			if st == nil || st.Dir || h != st.Hash { // modified on both sides
				if err := e.conflictRename(lp); err != nil {
					return err
				}
			}
		}
	}
	return e.download(ctx, ch, lp)
}

func (e *Engine) applyRemoteDelete(ch Entry, lp string, st *FileState) error {
	if st == nil {
		return nil // never synced here: a local file with that name is new and will be uploaded
	}
	fi, err := os.Lstat(lp)
	if os.IsNotExist(err) {
		delete(e.st.Files, ch.Path)
		return nil
	}
	if err != nil {
		return err
	}
	if st.Dir {
		if fi.IsDir() {
			removeJunk(lp)
			// Children were deleted first; if anything is left it is new local
			// content, so the folder is kept and will be uploaded again.
			_ = os.Remove(lp)
		}
		delete(e.st.Files, ch.Path)
		return nil
	}
	if !fi.IsDir() {
		h, err := e.localHash(lp, fi, st)
		if err != nil {
			return err
		}
		if h == st.Hash {
			if err := os.Remove(lp); err != nil {
				return err
			}
		} // else: edited locally after the remote deletion, keep it (re-uploaded as new)
	}
	delete(e.st.Files, ch.Path)
	return nil
}

// removeJunk deletes ignored files (Thumbs.db, desktop.ini...) so a folder can be removed.
func removeJunk(dir string) {
	ents, _ := os.ReadDir(dir)
	for _, d := range ents {
		if !d.IsDir() && Ignored(d.Name()) {
			_ = os.Remove(filepath.Join(dir, d.Name()))
		}
	}
}

// findLocalCopy looks for an in-sync local file with the given content (moves, copies).
func (e *Engine) findLocalCopy(hash, except string) string {
	for p, st := range e.st.Files {
		if st.Dir || st.Hash != hash || p == except {
			continue
		}
		abs := e.local(p)
		if fi, err := os.Lstat(abs); err == nil && fi.Mode().IsRegular() && fi.Size() == st.Size && msTime(fi) == st.Mtime {
			return abs
		}
	}
	return ""
}

func copyFile(dst io.Writer, src string) (string, error) {
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, h), f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (e *Engine) download(ctx context.Context, ch Entry, lp string) error {
	e.setStatus(Syncing, "↓ "+filepath.Base(lp))
	tmp, err := os.CreateTemp(e.tmpDir(), "dl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	var hash string
	if ch.Size > 32<<10 {
		if src := e.findLocalCopy(ch.Hash, ch.Path); src != "" {
			if hash, err = copyFile(tmp, src); err != nil || hash != ch.Hash {
				hash = "" // fall back to a download
				_, _ = tmp.Seek(0, io.SeekStart)
				_ = tmp.Truncate(0)
			}
		}
	}
	if hash == "" {
		hash, err = e.api.Download(ctx, ch.Path, tmp)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil // deleted meanwhile, the next change will tell
		}
		return err
	}
	mt := time.UnixMilli(ch.Mtime)
	_ = os.Chtimes(tmpName, mt, mt)
	if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmpName, lp); err != nil {
		return fmt.Errorf("impossible d'écrire le fichier (ouvert dans une autre application ?) : %w", err)
	}
	fi, err := os.Lstat(lp)
	if err != nil {
		return err
	}
	e.record(ch.Path, fi, hash)
	return nil
}

func (e *Engine) push(ctx context.Context) error {
	seen := map[string]bool{}
	err := filepath.WalkDir(e.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			if abs == e.root {
				return err
			}
			e.fail(e.rel(abs), err)
			if d != nil && d.IsDir() {
				// unreadable folder: do not treat its content as deleted
				e.markSeenTree(e.rel(abs), seen)
				return filepath.SkipDir
			}
			seen[e.rel(abs)] = true
			return nil
		}
		if abs == e.root {
			return nil
		}
		if Ignored(d.Name()) || d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel := e.rel(abs)
		seen[rel] = true
		if d.IsDir() {
			if st := e.st.Files[rel]; st == nil || !st.Dir {
				if !e.st.CanWrite(rel) {
					e.readonly++ // a new folder where we may not write: stays local
					e.markSeenTree(rel, seen)
					return filepath.SkipDir
				}
				if err := e.api.Mkdir(ctx, rel); err != nil {
					if fatal(err) {
						return err
					}
					if errors.Is(err, ErrForbidden) {
						e.readonly++
					} else {
						e.fail(rel, err)
					}
					e.markSeenTree(rel, seen)
					return filepath.SkipDir
				}
				e.st.Files[rel] = &FileState{Dir: true}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			e.fail(rel, err)
			return nil
		}
		if err := e.pushFile(ctx, rel, abs, fi); err != nil {
			if fatal(err) {
				return err
			}
			e.fail(rel, err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	var goneFiles, goneDirs []string
	for p, st := range e.st.Files {
		if seen[p] {
			continue
		}
		if st.Dir {
			goneDirs = append(goneDirs, p)
		} else {
			goneFiles = append(goneFiles, p)
		}
	}
	if len(goneFiles)+len(goneDirs) == 0 {
		return nil
	}
	if len(seen) == 0 {
		// Probably an unplugged drive or a wrong folder: never wipe the server.
		return errors.New("le dossier local est vide : suppression de tous les fichiers du serveur bloquée par sécurité (supprimez-les depuis l'interface web si c'est voulu)")
	}

	kept := map[string]bool{} // paths restored because the server had a newer version
	for _, p := range goneFiles {
		st := e.st.Files[p]
		base := st.Hash
		if !e.st.CanRemove(p) {
			if err := e.restore(ctx, p, st); err != nil {
				return err
			}
			kept[p] = true
			continue
		}
		e.setStatus(Syncing, "✕ "+filepath.Base(p))
		err := e.api.Delete(ctx, p, &base)
		var ce *ConflictError
		switch {
		case errors.Is(err, ErrForbidden):
			if err := e.restore(ctx, p, st); err != nil {
				return err
			}
			kept[p] = true
		case err == nil, errors.Is(err, ErrNotFound):
			delete(e.st.Files, p)
		case errors.As(err, &ce) && ce.Current != nil && !ce.Current.Dir:
			// changed on the server since: bring the new version back instead of deleting it
			delete(e.st.Files, p)
			if err := e.download(ctx, *ce.Current, e.local(p)); err != nil {
				if fatal(err) {
					return err
				}
				e.fail(p, err)
			}
			kept[p] = true
		default:
			if fatal(err) {
				return err
			}
			e.fail(p, err)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(goneDirs))) // deepest first
	for _, p := range goneDirs {
		if e.st.Files[p] == nil {
			continue
		}
		hasKept := false
		for k := range kept {
			if strings.HasPrefix(k, p+"/") {
				hasKept = true
				break
			}
		}
		if hasKept {
			continue
		}
		if !e.st.CanRemove(p) {
			e.readonly++
			_ = os.MkdirAll(e.local(p), 0o755) // read-only folder: put it back
			continue
		}
		err := e.api.Delete(ctx, p, nil)
		if err == nil || errors.Is(err, ErrNotFound) {
			e.st.forgetTree(p)
			continue
		}
		if errors.Is(err, ErrForbidden) {
			e.readonly++
			_ = os.MkdirAll(e.local(p), 0o755)
			continue
		}
		if fatal(err) {
			return err
		}
		e.fail(p, err)
	}
	return nil
}

// restore brings back the server version of a file deleted or edited locally
// in a read-only folder.
func (e *Engine) restore(ctx context.Context, p string, st *FileState) error {
	e.readonly++
	e.opt.Logf("%s: read-only, server version restored", p)
	delete(e.st.Files, p) // recorded again by the download
	err := e.download(ctx, Entry{Path: p, Hash: st.Hash, Size: st.Size, Mtime: st.Mtime}, e.local(p))
	if err != nil && !fatal(err) {
		e.fail(p, err)
		return nil
	}
	return err
}

func (e *Engine) markSeenTree(rel string, seen map[string]bool) {
	seen[rel] = true
	prefix := rel + "/"
	for p := range e.st.Files {
		if strings.HasPrefix(p, prefix) {
			seen[p] = true
		}
	}
}

func (e *Engine) pushFile(ctx context.Context, rel, abs string, fi fs.FileInfo) error {
	st := e.st.Files[rel]
	if st != nil && !st.Dir && st.Size == fi.Size() && st.Mtime == msTime(fi) {
		return nil // unchanged
	}
	if time.Since(fi.ModTime()) < 2*time.Second {
		e.again = true // probably still being written
		return nil
	}
	writable := e.st.CanWrite(rel)
	if !writable && (st == nil || st.Dir) {
		e.readonly++ // new file in a read-only folder: stays local only
		return nil
	}
	hash, err := hashFile(abs)
	if err != nil {
		return err
	}
	if st != nil && !st.Dir && st.Hash == hash { // touched but identical
		e.record(rel, fi, hash)
		return nil
	}
	if !writable {
		// Edited in a read-only folder: keep the edit as a local copy and put
		// the server version back.
		if err := e.conflictRename(abs); err != nil {
			return err
		}
		return e.restore(ctx, rel, st)
	}
	base := ""
	if st != nil && !st.Dir {
		base = st.Hash
	}
	f, err := os.Open(abs)
	if err != nil {
		return err
	}
	e.setStatus(Syncing, "↑ "+fi.Name())
	_, err = e.api.Upload(ctx, rel, f, fi.Size(), msTime(fi), hash, &base)
	f.Close()

	if errors.Is(err, ErrForbidden) { // rights changed since the last pull
		e.readonly++
		return nil
	}
	var ce *ConflictError
	if errors.As(err, &ce) {
		cur := ce.Current
		if cur == nil || cur.Dir || cur.Deleted {
			return err
		}
		if cur.Hash == hash {
			e.record(rel, fi, hash)
			return nil
		}
		// Edited here and on the server: keep ours as a conflict copy, fetch theirs.
		if err := e.conflictRename(abs); err != nil {
			return err
		}
		delete(e.st.Files, rel)
		return e.download(ctx, *cur, abs)
	}
	if err != nil {
		return err
	}
	e.record(rel, fi, hash)
	return nil
}
