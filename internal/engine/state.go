package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// FileState is what we knew about a path the last time it was in sync.
// Size and Mtime are the *local* values, used to skip re-hashing unchanged files.
type FileState struct {
	Dir   bool   `json:"d,omitempty"`
	Hash  string `json:"h,omitempty"`
	Size  int64  `json:"s,omitempty"`
	Mtime int64  `json:"m,omitempty"`
}

type State struct {
	Server string                `json:"server"`
	Root   string                `json:"root"`
	Cursor int64                 `json:"cursor"`
	Files  map[string]*FileState `json:"files"`
	// Remote changes that could not be applied yet (file locked, disk full...).
	Retry map[string]Entry `json:"retry,omitempty"`
	// The user's rights, as last sent by the server (nil: no restriction).
	Perms *Perms `json:"perms,omitempty"`
}

func loadState(file, server, root string) *State {
	st := &State{}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, st)
	}
	// A state belongs to one server + folder pair; start over if either changed.
	if st.Server != server || !strings.EqualFold(filepath.Clean(st.Root), filepath.Clean(root)) {
		st = &State{Server: server, Root: root}
	}
	if st.Files == nil {
		st.Files = map[string]*FileState{}
	}
	if st.Retry == nil {
		st.Retry = map[string]Entry{}
	}
	return st
}

func (s *State) save(file string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// ---------- rights ----------

// Level is an access level on a folder and its content.
type Level int

const (
	LevelNone Level = iota
	LevelRead
	LevelWrite
)

var levelNames = []string{"none", "read", "write"}

func (l Level) MarshalJSON() ([]byte, error) {
	if l < LevelNone || l > LevelWrite {
		l = LevelNone
	}
	return json.Marshal(levelNames[l])
}

func (l *Level) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*l = LevelNone
	for i, n := range levelNames {
		if n == s {
			*l = Level(i)
		}
	}
	return nil
}

// PermRule: the user has Level on Path and below, down to a deeper rule.
type PermRule struct {
	Path  string `json:"path"`
	Level Level  `json:"level"`
}

type Perms struct {
	Admin bool             `json:"admin,omitempty"`
	At    map[string]Level `json:"at,omitempty"`
}

func newPerms(admin bool, rules []PermRule) *Perms {
	p := &Perms{Admin: admin, At: map[string]Level{}}
	for _, r := range rules {
		p.At[r.Path] = r.Level
	}
	return p
}

func parentPath(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// Level returns the user's access level on p ("" = root).
func (s *State) Level(p string) Level {
	if s.Perms == nil || s.Perms.Admin {
		return LevelWrite
	}
	for q := p; ; q = parentPath(q) {
		if l, ok := s.Perms.At[q]; ok {
			return l
		}
		if q == "" {
			return LevelNone
		}
	}
}

func (s *State) CanRead(p string) bool  { return s.Level(p) >= LevelRead }
func (s *State) CanWrite(p string) bool { return s.Level(p) >= LevelWrite }

// CanRemove: deleting or moving p changes its parent folder too.
func (s *State) CanRemove(p string) bool { return s.CanWrite(p) && s.CanWrite(parentPath(p)) }

// forgetTree removes p and everything below it.
func (s *State) forgetTree(p string) {
	delete(s.Files, p)
	prefix := p + "/"
	for k := range s.Files {
		if strings.HasPrefix(k, prefix) {
			delete(s.Files, k)
		}
	}
}

// ---------- ignore rules ----------

const tmpDirName = ".syncdoc-tmp"

// Ignored reports whether a file name must never be synchronised.
func Ignored(name string) bool {
	l := strings.ToLower(name)
	switch {
	case strings.HasPrefix(l, ".syncdoc"),
		strings.HasPrefix(l, "~$"), // Office lock files
		strings.HasPrefix(l, ".~lock."),
		strings.HasPrefix(l, "~wr"), strings.HasSuffix(l, ".tmp"),
		strings.HasSuffix(l, ".crdownload"), strings.HasSuffix(l, ".part"), strings.HasSuffix(l, ".partial"),
		l == "thumbs.db", l == "desktop.ini", l == ".ds_store", l == "$recycle.bin", l == "system volume information":
		return true
	}
	return false
}

var winReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true}

// validWindowsPath reports whether every segment of a remote path can exist on NTFS.
func validWindowsPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return false
		}
		if strings.ContainsAny(seg, `<>:"\|?*`) {
			return false
		}
		for _, r := range seg {
			if r < 32 || r == unicode.ReplacementChar {
				return false
			}
		}
		base := strings.ToLower(seg)
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		if winReserved[base] {
			return false
		}
	}
	return true
}
