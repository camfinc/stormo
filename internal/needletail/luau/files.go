package luau

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/jail"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"golang.org/x/sys/unix"
)

// Files by path (docs/needletail.md §5.3): what a script does with a file larger than its memory, or
// not text. The bytes move in the host, descriptor to descriptor; the script names paths.

const (
	// maxCoreWrite is what the core's fs_write carries (pkg/core maxWrite).
	maxCoreWrite = 1 << 20
	// stagePrefix names a file being written beside its target; the core's scan of the shared space
	// leaves these out, as it does its own.
	stagePrefix   = ".fs_write-"
	scratchPrefix = "luau-"
	scratchLife   = 24 * time.Hour
	scratchMode   = 0o2770 // the group: the agent's commands read and write it too
)

func firstSeg(rel string) string { s, _, _ := strings.Cut(rel, "/"); return s }

// ---- scratch --------------------------------------------------------------------------------

// fsScratch makes a directory of the run's own for temporary files: below the conversation's
// work directory when the run or its conversation holds words it may not obey or screened web
// content (where the commands of such a run can reach it too), else below the commands' TMPDIR. No cap is
// needed for it, and it covers nothing beside it: other runs' files are there. What is left is
// removed after a day, so the conversation's next commands and tools still find it.
func fsScratch(ctx context.Context, c *Call, _ json.RawMessage) (any, error) {
	bare := messaging.WithoutEndorsed(ctx) // an approval lifts a gate, never the jail
	parent := jail.TmpDir
	screened := messaging.ScreenedWhy(bare) != "" || c.rt.Screened != nil && c.rt.Screened(bare, c.Session) != ""
	if c.quarantined(bare) != "" || screened {
		if err := c.ensureWork(); err != nil {
			return nil, err
		}
		parent = tools.WorkRel(c.conversation())
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, errf("io", "fs.scratch: %v", err)
	}
	p := place{root: c.rt.Home, rel: parent + "/" + scratchPrefix + hex.EncodeToString(b[:])}
	if err := p.mkdir(scratchMode); err != nil {
		return nil, err
	}
	st, err := p.lstat()
	if err != nil {
		return nil, ioErr(p, err)
	}
	sweepScratch(filepath.Join(c.rt.Home, filepath.FromSlash(parent)), c.rt.now())
	c.mu.Lock()
	c.scratch = append(c.scratch, scratchDir{rel: p.rel, dev: uint64(st.Dev), ino: uint64(st.Ino)})
	c.mu.Unlock()
	return p.rel, nil
}

// scratchDir is a scratch directory the run made, and the directory itself (one put in its place
// is not it).
type scratchDir struct {
	rel      string
	dev, ino uint64
}

// ensureWork makes the run's conversation's work directory (tools.EnsureWork), the runtime's.
func (c *Call) ensureWork() error {
	env := &tools.Env{Home: c.rt.Home, Session: c.Session, Conversation: c.rt.Conversation}
	if _, err := tools.EnsureWork(env); err != nil {
		return errf("unavailable", "the conversation's work directory: %v", err)
	}
	return nil
}

// inScratch: p is one of the run's own scratch directories or in one.
func (c *Call) inScratch(p place) bool {
	if p.shared {
		return false
	}
	c.mu.Lock()
	dirs := append([]scratchDir(nil), c.scratch...)
	c.mu.Unlock()
	for _, s := range dirs {
		if p.rel == s.rel || strings.HasPrefix(p.rel, s.rel+"/") {
			st, err := place{root: c.rt.Home, rel: s.rel}.lstat()
			return err == nil && uint64(st.Dev) == s.dev && uint64(st.Ino) == s.ino
		}
	}
	return false
}

// conversation is the run's (its session's root).
func (c *Call) conversation() string {
	if c.rt.Conversation != nil && c.Session != "" {
		if r := c.rt.Conversation(c.Session); r != "" {
			return r
		}
	}
	return c.Session
}

var scratchName = regexp.MustCompile(`^` + scratchPrefix + `[0-9a-f]{16}$`)

// sweepScratch removes the scratch directories in dir that are over a day old (best effort): only
// the runtime's own (a command's directory of the same name is the agent's), never following a link.
func sweepScratch(dir string, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() || !scratchName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// scratch_dir's own: the runtime's, with its mode (no file tool or command makes that)
		st, ok := info.Sys().(*syscall.Stat_t)
		own := ok && int(st.Uid) == os.Geteuid() && info.Mode()&(os.ModePerm|os.ModeSetgid|os.ModeSticky) == os.ModeSetgid|0o770
		if own && now.Sub(info.ModTime()) > scratchLife {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// ---- bytes through the script ------------------------------------------------------------------

// bytes is the content a script gave, as the file gets it.
func (o fileOpts) bytes(name, content string) ([]byte, error) {
	switch o.Encoding {
	case "":
		return []byte(content), nil
	case "base64":
		b, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			return nil, errf("bad_args", "%s: content is not base64 (base64_encode makes it)", name)
		}
		return b, nil
	}
	return nil, errf("bad_args", `%s: encoding is "base64" or nothing`, name)
}

// readChunk is what read_file answers of an open file: all of it, or the range the options name, as
// text or in base64. It is charged what was read, however the file grows meanwhile.
func (c *Call) readChunk(p place, f *os.File, size int64, o fileOpts) (any, error) {
	if o.Offset < 0 || o.Limit < 0 || o.Encoding != "" && o.Encoding != "base64" {
		return nil, errf("bad_args", `fs.read: {offset, limit} are bytes from 0, encoding is "base64" or nothing`)
	}
	most := int64(maxText)
	if o.Encoding != "" {
		most = maxChunk
	}
	ranged := o.Limit > 0
	if ranged {
		most = min(most, o.Limit)
	} else if size-o.Offset > most {
		return nil, errf("too_large", "%s is %d bytes, over the %d one read carries: read it in ranges ({offset, limit}), or work on it by path "+
			"(copy_file, hash_file, http_request's file, a capability)", display(p), size, most)
	}
	left := c.readLeft()
	if min(most, size-o.Offset) > left {
		return nil, errf("quota", "the run's read quota (%d bytes) is used up", ReadQuota)
	}
	b, err := io.ReadAll(io.LimitReader(io.NewSectionReader(f, o.Offset, most), left))
	if err != nil {
		return nil, ioErr(p, err)
	}
	if err := c.quota(int64(len(b)), 0); err != nil {
		return nil, err
	}
	if held, err := c.holdsSecret(f, o.Offset, b, o.Encoding != "" || ranged || o.Offset > 0); err != nil {
		return nil, ioErr(p, err)
	} else if held {
		return nil, errf("refused", "%s holds a secret of yours: read it whole as text (masked)", display(p))
	}
	if o.Encoding != "" {
		return base64.StdEncoding.EncodeToString(b), nil
	}
	if ranged && o.Offset+int64(len(b)) < size {
		if b = wholeRunes(b); len(b) == 0 {
			return nil, errf("bad_args", "the range is smaller than the character at %d: ask for more (limit)", o.Offset)
		}
	}
	if !utf8.Valid(b) {
		return nil, errf("not_text", `%s is not UTF-8 text: read it with {encoding = "base64"} and base64_decode, or work on it by path`, display(p))
	}
	return string(b), nil
}

// wholeRunes is b without a character a range cut at its end (empty when that is all of it).
func wholeRunes(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}

// secretReach is how far past a range a secret that crosses its edge is looked for: longer than
// any key or token a redactor knows.
const secretReach = 4096

// holdsSecret: the bytes b read at off, or a secret crossing their edges, would be masked as text
// (the redactor's and the run's known values), which base64 or a range would carry unmasked. What is
// looked at is b itself, with up to secretReach bytes read on either side.
func (c *Call) holdsSecret(f *os.File, off int64, b []byte, check bool) (bool, error) {
	if !check || len(b) == 0 {
		return false, nil
	}
	from := max(0, off-secretReach)
	before := make([]byte, off-from)
	m, err := f.ReadAt(before, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	after := make([]byte, secretReach)
	k, err := f.ReadAt(after, off+int64(len(b)))
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	s := string(before[:m]) + string(b) + string(after[:k])
	return c.rt.redact(s) != s, nil
}

// ---- files by path -----------------------------------------------------------------------------

// moves charges n bytes moved by path.
func (c *Call) moves(n int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.moved+n > maxMoved {
		return errf("quota", "the run may copy and save %d MB in all", maxMoved>>20)
	}
	c.moved += n
	return nil
}

// metered writes to w, charging the run, until its context ends.
type metered struct {
	ctx context.Context
	c   *Call
	w   io.Writer
}

func (m metered) Write(b []byte) (int, error) {
	if m.ctx.Err() != nil {
		return 0, errf("timeout", "the run ended while the file was written")
	}
	if err := m.c.moves(int64(len(b))); err != nil {
		return 0, err
	}
	return m.w.Write(b)
}

// store puts what write gives in p: whole or not at all. In the home it replaces a file that is
// there; the shared space takes only new files this way (publish).
func (c *Call) store(ctx context.Context, p place, write func(io.Writer) error) error {
	if p.shared {
		return c.publish(ctx, p, write)
	}
	return c.committed(p, p.staged(false, write))
}

// committed is a home write's outcome: one that has its name but not its mode is logged, and done.
func (c *Call) committed(p place, err error) error {
	if errors.Is(err, errPublishedPrivate) {
		c.rt.logf("luau %s: %s: %v", c.Tool, display(p), err)
		return nil
	}
	return err
}

// publish puts a new file in the shared space beside the core's fs_write, which carries text of at
// most 1 MB: written next to its name, given the name only if nothing has it (so no other writer's
// file is ever replaced, whatever the locks say), then told to the core as the agent's.
func (c *Call) publish(ctx context.Context, p place, write func(io.Writer) error) error {
	v, err := c.core(ctx, "fs_info", map[string]any{"path": p.agent})
	if err != nil {
		return err
	}
	// read strictly: an answer that is not fs_info's refuses the write
	var info struct {
		Exists *bool `json:"exists"`
		Locks  []struct {
			Owner, Kind, Expires string
		} `json:"locks"`
	}
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &info) != nil || info.Exists == nil || info.Locks == nil {
		return errf("core", "fs_info on %s: not an answer the write can rely on", p.agent)
	}
	if *info.Exists {
		return exists(p)
	}
	for _, l := range info.Locks {
		if l.Kind != "soft" && (c.rt.Agent == "" || l.Owner != c.rt.Agent) {
			return errf("locked", "not written: %s holds a %s lock on it until %s", l.Owner, l.Kind, l.Expires)
		}
	}
	if err := p.staged(true, write); errors.Is(err, errPublishedPrivate) {
		c.rt.logf("luau %s: %s: %v", c.Tool, p.agent, err)
	} else if err != nil {
		return err
	}
	c.mu.Lock()
	c.touched = append(c.touched, p.agent)
	c.mu.Unlock()
	if _, err := c.core(ctx, "fs_note", map[string]any{"path": p.agent, "action": "created"}); err != nil {
		c.rt.logf("luau %s: %s is written, but the core was not told: %v", c.Tool, p.agent, err)
	}
	return nil
}

// staged writes a file beside p and gives it p's name once whole: onlyNew, if nothing has the name.
func (p place) staged(onlyNew bool, write func(io.Writer) error) error {
	dir, last, err := p.parent(true)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	if last == "" {
		return errf("not_file", "%s is not a regular file", display(p))
	}
	mode := uint32(fsx.FilePerm)
	var st unix.Stat_t
	if err := unix.Fstatat(dir, last, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		switch {
		case uint32(st.Mode)&unix.S_IFMT == unix.S_IFLNK:
			return errf("symlink", "%s: a symlink is in the way (Luau never follows symlinks)", display(p))
		case uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG:
			return errf("not_file", "%s is not a regular file", display(p))
		case onlyNew:
			return exists(p)
		}
		mode = uint32(st.Mode) & 0o777
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return errf("io", "%s: %v", display(p), err)
	}
	// the runtime's alone (0600) until it has its name, so no command or other writer changes its
	// bytes meanwhile; the name it is published under is checked to hold it after
	tmp := stagePrefix + hex.EncodeToString(b[:])
	fd, err := unix.Openat(dir, tmp, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return ioErr(p, err)
	}
	f := os.NewFile(uintptr(fd), display(p))
	defer f.Close()
	var own unix.Stat_t
	if err := unix.Fstat(fd, &own); err != nil {
		_ = unix.Unlinkat(dir, tmp, 0)
		return ioErr(p, err)
	}
	ours := func(name string) bool {
		var st unix.Stat_t
		return unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Dev == own.Dev && st.Ino == own.Ino
	}
	drop := func() {
		if ours(tmp) {
			_ = unix.Unlinkat(dir, tmp, 0)
		}
	}
	if err := write(f); err != nil {
		drop()
		return ioErr(p, err)
	}
	if !ours(tmp) {
		return errf("changed", "%s: the file being written was replaced: nothing written", display(p))
	}
	if !onlyNew {
		if err := unix.Renameat(dir, tmp, dir, last); err != nil {
			drop()
			return ioErr(p, err)
		}
	} else {
		// a link fails when the name is taken, in one step: no check another writer can slip past
		err := unix.Linkat(dir, tmp, dir, last, 0)
		drop()
		if errors.Is(err, unix.EEXIST) {
			return exists(p)
		} else if err != nil {
			return ioErr(p, err)
		}
	}
	if !ours(last) {
		return errf("changed", "%s: another file took the name while it was written", display(p))
	}
	// published: a mode it could not take is said in the log, not as a failed write
	if err := f.Chmod(os.FileMode(mode)); err != nil {
		return fmt.Errorf("%w: %v", errPublishedPrivate, err)
	}
	return nil
}

// errPublishedPrivate: the file has its name, but kept the staging's mode (0600).
var errPublishedPrivate = errors.New("written, but its mode could not be set")

func exists(p place) error {
	return errf("exists", "%s exists: large and binary files only go to a new name in the shared space", display(p))
}

// mkdir makes p and what is missing above it; the last with mode.
func (p place) mkdir(mode uint32) error {
	dir, last, err := p.parent(true)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	if last == "" {
		return nil
	}
	_, missing := p.lstat()
	fd, err := openDir(dir, last, true)
	if err != nil {
		return ioErr(p, err)
	}
	defer unix.Close(fd)
	if missing != nil {
		if err := unix.Fchmod(fd, mode); err != nil {
			return ioErr(p, err)
		}
	}
	return nil
}

// source opens the file a script names to take as a whole: one it may read, and never the memory's store.
func (c *Call) source(name, file string) (place, *os.File, int64, error) {
	in, _ := json.Marshal(map[string]string{"path": file})
	p, err := c.readPlace(name, in)
	if err != nil {
		return place{}, nil, 0, err
	}
	f, err := p.openFile(os.O_RDONLY, false)
	if err != nil {
		return place{}, nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return place{}, nil, 0, ioErr(p, err)
	}
	if p.shared && c.memoryInode(info) || !p.shared && c.memoryFile(p.rel, info) {
		f.Close()
		return place{}, nil, 0, errf("refused", "%s is the memory's store: it stays where it is (search_memory reads it)", display(p))
	}
	return p, f, info.Size(), nil
}

type fromTo struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func fromToArgs(name string, in json.RawMessage) (fromTo, error) {
	var a fromTo
	if err := json.Unmarshal(in, &a); err != nil || a.From == "" || a.To == "" {
		return a, errf("bad_args", "%s needs two paths, from and to", name)
	}
	return a, nil
}

func fsCopy(ctx context.Context, c *Call, in json.RawMessage) (any, error) {
	a, err := fromToArgs("fs.copy", in)
	if err != nil {
		return nil, err
	}
	_, f, _, err := c.source("fs.copy", a.From)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	to, err := c.writePlace(ctx, "fs.copy", pathArgs{Path: a.To})
	if err != nil {
		return nil, err
	}
	return nil, c.store(ctx, to, func(w io.Writer) error { _, err := io.Copy(metered{ctx, c, w}, f); return err })
}

func fsMkdir(ctx context.Context, c *Call, in json.RawMessage) (any, error) {
	a, err := pathArg(in)
	if err != nil {
		return nil, err
	}
	p, err := c.writePlace(ctx, "fs.mkdir", a)
	if err != nil {
		return nil, err
	}
	if p.shared {
		return nil, errf("unsupported", "fs.mkdir: a directory of the shared space is made by the first file written in it")
	}
	return nil, p.mkdir(fsx.DirPerm)
}

func fsHash(ctx context.Context, c *Call, in json.RawMessage) (any, error) {
	a, err := pathArg(in)
	if err != nil {
		return nil, err
	}
	p, f, _, err := c.source("fs.hash", a.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(metered{ctx, c, h}, f)
	if err != nil {
		return nil, ioErr(p, err)
	}
	return map[string]any{"sha256": hex.EncodeToString(h.Sum(nil)), "size": n, "type": fileType(path.Ext(p.rel))}, nil
}
