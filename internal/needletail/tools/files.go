package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sandbox"
)

const (
	readDefaultLines = 500
	readMaxLines     = 2000
	readMaxBytes     = 100_000
	lineMaxBytes     = 2000
	searchDefault    = 50
	searchMax        = 500
	searchFileMax    = 2 << 20
	searchScanMax    = 20_000 // files visited per search
	patchMaxBytes    = 8 << 20
)

// protected are home paths the file tools never write: the runtime's own files and what the
// managing tools keep (cron/ is cronjob_manage's: its bounds and the messaging policy for an
// agent job's targets; .swarm/ holds booted.json, by which skill_manage refuses to delete a repo
// skill; logs/ holds the Luau audit; memories/ changes only through the memory tool, with its
// bounds and scrub; SOUL.md only through review; .needletail-tmp/ is the runtime's temp dir;
// manual/ is the runtime's manual, written at every boot). The file tools run in the runtime,
// which owns all of them, so this list is what keeps them out; with the uid split the agent's
// commands cannot write them either (docs/needletail.md §7).
var protected = []string{"sessions", "state", "needletail.yaml", "cron", "logs", ".swarm", "SOUL.md", "memories", fsx.TmpDir, FileStore, fsx.ManualDir}

// FileStore is the home's store of people's uploads (attach.Root): client data, per conversation,
// the runtime's own. The file tools never reach it; view_file shows a conversation its own.
const FileStore = "files"

// skipDirs are never searched: the runtime's files, VCS and dependency trees.
var skipDirs = map[string]bool{".git": true, "node_modules": true, "__pycache__": true, ".venv": true}

// isProtected compares case-folded: on a case-insensitive home Cron/ is cron/.
func isProtected(rel string) bool { return under(rel, protected) }

// under is whether rel (slash-separated, relative to the home) is one of the home's top-level
// entries names or below one, compared as Unicode case folds (strings.EqualFold: ſ is s, K is
// k), not lower-cased: on a case-insensitive home any spelling the filesystem folds together is
// the same entry.
func under(rel string, names []string) bool {
	first, _, _ := strings.Cut(rel, "/")
	for _, n := range names {
		if strings.EqualFold(first, n) {
			return true
		}
	}
	return false
}

// writable resolves p for a write: inside the sandbox, not a protected runtime file and not
// another conversation's work directory. A tainted run (UntrustedWhy) writes only in its own
// work directory (work/<conversation>/, made when missing): anywhere else (the home, skills/ and
// scripts/, which run later as the agent's own, /shared) needs a person's approval
// (docs/needletail.md §7).
func writable(ctx context.Context, env *Env, p string) (string, error) {
	real, err := env.Sandbox.Resolve(p)
	if err != nil {
		return "", err
	}
	rel, home := env.Sandbox.HomeRel(real)
	if home && isProtected(rel) {
		return "", fmt.Errorf("%s is the runtime's own file and cannot be written with the file tools", rel)
	}
	why := UntrustedWhy(ctx, env)
	if _, inArea := inWork(rel); home && inArea && why == "" {
		// an unmarked run's writes never go to work/: a trusted run's commands cannot reach it (the
		// work area's group is a tainted run's), so a draft written there could not be read back by a
		// script; a screened run's commands work in their own work directory, not through the file tools
		return "", unmarkedWork(ctx, env, rel)
	}
	if home && otherWork(env, rel) {
		return "", fmt.Errorf("%s is another conversation's work directory (yours is %s/)", rel, WorkRel(conversationOf(env)))
	}
	if why != "" {
		if !home || !ownWork(env, rel) {
			// put to a person only when it goes where the card says: no symlink in the path
			if err := env.Sandbox.LinkFree(p); err != nil {
				return "", fmt.Errorf("refused: %v; a write a person is asked to approve must name the real path (%s), with no symlink in it", err, env.Sandbox.Display(real))
			}
			return "", messaging.NeedsApproval(fmt.Sprintf("a write to %s (outside this conversation's work directory %s/, where its writes go)", env.Sandbox.Display(real), WorkRel(conversationOf(env))), why)
		}
	}
	if why == "" && home && (runLater(rel) || hiddenConfig(rel)) {
		// a run that took in screened web content writes what runs later as the agent's own
		// (skills/, scripts/) or what its tools read as configuration (the home's hidden
		// entries) only with a person (docs/needletail.md §7, "Screened web content")
		if sw := AuthorityWhy(ctx, env); sw != "" {
			if err := env.Sandbox.LinkFree(p); err != nil {
				return "", fmt.Errorf("refused: %v; a write a person is asked to approve must name the real path (%s), with no symlink in it", err, env.Sandbox.Display(real))
			}
			need := messaging.NeedsApproval(fmt.Sprintf("a write to %s (skills/ and scripts/ run later as your own; hidden entries are your tools' configuration)", env.Sandbox.Display(real)), sw)
			if a, ok := messaging.AsApproval(need); ok {
				a.HumanOnly = true
			}
			return "", need
		}
	}
	if messaging.Endorsed(ctx) != "" {
		// the approved write: refused when its path gained a symlink since the card was shown
		if err := env.Sandbox.LinkFree(p); err != nil {
			return "", fmt.Errorf("refused: %v (it appeared after the approval card was shown: the write would not go where the card said)", err)
		}
	}
	if home && ownWork(env, rel) {
		if _, err := EnsureWork(env); err != nil {
			return "", err
		}
	}
	if info, err := os.Stat(real); err == nil && info.IsDir() {
		return "", fmt.Errorf("%s is a directory", env.Sandbox.Display(real))
	}
	return real, nil
}

// unmarkedWork is the refusal of an unmarked run's write into work/ (docs/needletail.md §7): the
// file tools write there only in a marked conversation, so it names where a draft goes instead. A
// screened conversation's commands start in work/<conversation>/ and read the home but its hidden
// entries, so its draft goes in the home outside them ($TMPDIR, the home's .tmp, is one).
func unmarkedWork(ctx context.Context, env *Env, rel string) error {
	if AuthorityWhy(ctx, env) != "" {
		return fmt.Errorf("%s is in work/, which the file tools write only in a marked conversation: this conversation is screened, not "+
			"marked. Write it in your home instead, outside its hidden entries (not .tmp/), where this conversation's commands can read "+
			"it (manual/environment.md, \"Files\")", rel)
	}
	where := "your home"
	if env.TmpDir != "" {
		tmp := env.TmpDir
		if r, err := filepath.Rel(env.Home, tmp); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			tmp = filepath.ToSlash(r)
		}
		where = "$TMPDIR (" + tmp + "/, emptied at every start) or your home"
	}
	return fmt.Errorf("%s is in work/, which the file tools write only in a marked conversation: this conversation is not marked. "+
		"Write it to %s instead (manual/environment.md says what is kept)", rel, where)
}

// runLater: rel (slash-separated, relative to the home) is in skills/ or scripts/, which the
// runtime loads or runs later as the agent's own (a job's skills, Luau tools and handlers, job
// scripts). Compared case-folded, as isProtected does.
func runLater(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	return strings.EqualFold(first, "skills") || strings.EqualFold(first, "scripts")
}

// openRead opens a resolved path for reading: a regular file only (a FIFO would block the call,
// and the turn with it, until a writer came), never through a symlink swapped in since Resolve,
// in any component: the file is reached by descriptor from its root (fsx.OpenFileBelow, every
// directory and the file opened with O_NOFOLLOW), so a directory the agent's commands swap for a
// link to the runtime's sessions/ or logs/ is not read through.
func openRead(env *Env, real, display string) (*os.File, os.FileInfo, error) {
	if rel, home := env.Sandbox.HomeRel(real); home && strings.EqualFold(rel, "memories/RECORDS.md") {
		return nil, nil, fmt.Errorf("%s is the private memory archive; use memory_search to read records within this conversation's audience", display)
	}
	if rel, home := env.Sandbox.HomeRel(real); home && under(rel, []string{FileStore}) {
		return nil, nil, fmt.Errorf("%s is in the store of files people sent (the runtime's own): use view_file to look at this conversation's", display)
	}
	if runtimeDir(env, real) {
		return nil, nil, fmt.Errorf("%s is private runtime data; use session_search for conversation history or cronjob_manage list for job status", display)
	}
	if rel, home := env.Sandbox.HomeRel(real); home && otherWork(env, rel) {
		return nil, nil, fmt.Errorf("%s is another conversation's work directory: each conversation reads only its own", display)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", display, unwrapPath(err))
	}
	if info.IsDir() {
		return nil, nil, fmt.Errorf("%s is a directory: use search_files with target files to list it", display)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", display)
	}
	root, rel, ok := env.Sandbox.Below(real)
	if !ok {
		return nil, nil, fmt.Errorf("%s: %w", display, sandbox.ErrOutside)
	}
	f, err := fsx.OpenFileBelow(root, rel, os.O_RDONLY, 0, false)
	switch {
	case errors.Is(err, fsx.ErrLink):
		return nil, nil, fmt.Errorf("%s: a symlink is in its path (the path changed after it was resolved)", display)
	case errors.Is(err, fsx.ErrNotRegular):
		return nil, nil, fmt.Errorf("%s is not a regular file", display)
	case err != nil:
		return nil, nil, fmt.Errorf("%s: %w", display, unwrapPath(err))
	}
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s is not a regular file", display)
	}
	// Path aliases (including a preexisting hardlink in ordinary workspace files)
	// must not bypass the archive's audience-aware reader.
	if archive, statErr := os.Stat(filepath.Join(env.Home, "memories", "RECORDS.md")); statErr == nil && os.SameFile(got, archive) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s is the private memory archive; use memory_search to read records within this conversation's audience", display)
	}
	return f, got, nil
}

// OpenAgentFile opens a file the agent names to stream it, under read_file's rules (ReadAgentFile),
// and gives it, its size and the path as the agent sees it. cap_attach's path uses it.
func OpenAgentFile(env *Env, p string) (*os.File, int64, string, error) {
	if env == nil {
		return nil, 0, "", errors.New("files are read only in an agent's conversation")
	}
	real, err := env.Sandbox.Resolve(p)
	if err != nil {
		return nil, 0, "", err
	}
	display := env.Sandbox.Display(real)
	f, info, err := openRead(env, real, display)
	if err != nil {
		return nil, 0, display, err
	}
	return f, info.Size(), display, nil
}

// ReadAgentFile reads a file the agent names (relative to the home, or absolute in the shared
// space) under read_file's rules: no private runtime data, no store of uploads, no other
// conversation's work directory, a regular file reached without links, of at most max bytes. It
// gives the bytes and the path as the agent sees it. send_message's files and view_file's path use it.
func ReadAgentFile(env *Env, p string, max int64) ([]byte, string, error) {
	if env == nil {
		return nil, "", errors.New("files are read only in an agent's conversation")
	}
	real, err := env.Sandbox.Resolve(p)
	if err != nil {
		return nil, "", err
	}
	display := env.Sandbox.Display(real)
	f, info, err := openRead(env, real, display)
	if err != nil {
		return nil, display, err
	}
	defer f.Close()
	if info.Size() > max {
		return nil, display, fmt.Errorf("%s is %d MB, over the %d MB a file may have here", display, info.Size()>>20, max>>20)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, display, err
	}
	if int64(len(data)) > max {
		return nil, display, fmt.Errorf("%s grew past %d MB while it was read", display, max>>20)
	}
	return data, display, nil
}

// writeFile replaces the content of the resolved path real (created with mode when missing): a
// regular file only, opened without following a final symlink, and only when the path still
// resolves to itself and names the file opened (nothing was swapped in since Resolve). The file
// is truncated only after those checks.
func writeFile(env *Env, real string, body []byte, mode os.FileMode) error {
	display := env.Sandbox.Display(real)
	if info, err := os.Lstat(real); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", display)
	}
	// The file is reached by descriptor from its root (the home or a shared layer), never
	// through a symlink, its directories made on the way: a directory the agent's commands
	// swap for a link after the checks cannot send the write to the runtime's own files.
	root, rel, ok := env.Sandbox.Below(real)
	if !ok {
		return fmt.Errorf("%s: %w", display, sandbox.ErrOutside)
	}
	f, err := fsx.OpenFileBelow(root, rel, os.O_WRONLY|os.O_CREATE, mode, true)
	if err != nil {
		return fmt.Errorf("%s: %w", display, unwrapPath(err))
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	again, err := env.Sandbox.Resolve(real)
	now, serr := os.Lstat(real)
	if err != nil || again != real || serr != nil || !os.SameFile(opened, now) {
		return fmt.Errorf("%s moved while writing", display)
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		return err
	}
	return f.Close()
}

// WriteShared writes body to p, a file in the agent's shared space (/shared/group or
// /shared/<unit>, never its home), under write_file's rules: a tainted run's write there waits for
// a person (under approvals.marked internal too: a shared file keeps no mark), and the core is told
// of it as of a file tool's write (fs_note). An existing file is replaced only with overwrite. It
// gives the path as the agent sees it. file_share uses it.
func WriteShared(ctx context.Context, env *Env, p string, body []byte, overwrite bool) (string, error) {
	if env == nil {
		return "", errors.New("files are written only in an agent's conversation")
	}
	resolved, err := env.Sandbox.Resolve(p)
	if err != nil {
		return "", err
	}
	if !env.Sandbox.InShared(resolved) {
		return "", fmt.Errorf("%s is not in your shared space (/shared/group or your unit's /shared/<unit>)", env.Sandbox.Display(resolved))
	}
	real, err := writable(ctx, env, p)
	if err != nil {
		return "", err
	}
	display := env.Sandbox.Display(real)
	mode := os.FileMode(fsx.FilePerm)
	if info, err := os.Lstat(real); err == nil {
		if !overwrite {
			return "", fmt.Errorf("%s exists: give another path or name, or overwrite: true to replace it", display)
		}
		mode = info.Mode().Perm()
	}
	if err := writeFile(env, real, body, mode); err != nil {
		return "", err
	}
	noteShared(ctx, env, real)
	if env.Touched != nil {
		env.Touched(display) // the tool_done hook names it (its arguments may name only an agent)
	}
	return display, nil
}

// noteSkillRead counts a read of a skill's SKILL.md with read_file as a view of it (skill_view
// is the tool for it, but a model may use either).
func noteSkillRead(env *Env, real string) {
	if env.Skills == nil || filepath.Base(real) != "SKILL.md" {
		return
	}
	rel, ok := env.Sandbox.HomeRel(real)
	if !ok || !strings.HasPrefix(rel, "skills/") {
		return
	}
	if s, err := env.Skills.Find(rel); err == nil && s.Path == rel {
		env.Skills.Viewed(env.Session, s)
	}
}

func noteShared(ctx context.Context, env *Env, real string) {
	if env.SharedWrite != nil && env.Sandbox.InShared(real) {
		env.SharedWrite(ctx, real)
	}
}

// ---- read_file -------------------------------------------------------------------------------

func readFileTool() Tool {
	return Tool{
		Name: "read_file",
		Description: "Read a nonprivate text file from the agent's home (relative paths) or its shared space (/shared/group, " +
			"/shared/<unit>). sessions/, state/ and logs/ are private: use session_search for history. " +
			"memories/RECORDS.md is private: use memory_search for audience-scoped records. " +
			"Lines come numbered as LINE|text; use offset and limit to page through long files.",
		Schema: schema(`{"type":"object","properties":{
"path":{"type":"string","description":"File path, relative to the home or absolute."},
"offset":{"type":"integer","description":"First line to return, from 1 (default 1)."},
"limit":{"type":"integer","description":"Lines to return (default 500, at most 2000)."}},
"required":["path"]}`),
		Run: func(_ context.Context, env *Env, raw json.RawMessage) (any, error) {
			var a struct {
				Path   string `json:"path"`
				Offset int    `json:"offset"`
				Limit  int    `json:"limit"`
			}
			if err := decode(raw, &a); err != nil {
				return nil, err
			}
			real, err := env.Sandbox.Resolve(a.Path)
			if err != nil {
				return nil, err
			}
			out, err := readLines(env, real, env.Sandbox.Display(real), a.Offset, a.Limit)
			if err == nil {
				noteSkillRead(env, real)
			}
			return out, err
		},
	}
}

type readResult struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	TotalLines int    `json:"total_lines"`
	Truncated  bool   `json:"truncated,omitempty"`
	Next       int    `json:"next_offset,omitempty"`
}

func readLines(env *Env, real, display string, offset, limit int) (any, error) {
	f, _, err := openRead(env, real, display)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 8192)
	n, _ := io.ReadFull(f, head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return nil, fmt.Errorf("%s looks binary", display)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 {
		limit = readDefaultLines
	}
	limit = min(limit, readMaxLines)
	res := readResult{Path: display}
	var b strings.Builder
	br := bufio.NewReaderSize(f, 64<<10)
	line := 0
	var buf []byte
	for {
		// at most lineMaxBytes and a line ending of each line is held, however long it is
		kept, raw, err := readLine(br, lineMaxBytes+2, buf)
		buf = kept
		if raw == 0 && err != nil {
			break
		}
		line++
		if line >= offset && line < offset+limit && !res.Truncated {
			s := string(kept)
			if raw > len(kept) {
				s = s[:lineMaxBytes] + "…"
			} else if s = strings.TrimRight(s, "\r\n"); len(s) > lineMaxBytes {
				s = s[:lineMaxBytes] + "…"
			}
			entry := fmt.Sprintf("%6d|%s\n", line, strings.ToValidUTF8(s, "�"))
			if b.Len()+len(entry) > readMaxBytes {
				res.Truncated, res.Next = true, line
			} else {
				b.WriteString(entry)
			}
		} else if line == offset+limit && !res.Truncated {
			res.Truncated, res.Next = true, line
		}
		if err != nil {
			break
		}
	}
	res.Content, res.TotalLines = b.String(), line
	return res, nil
}

// readLine reads one line (up to and including '\n', or to the end) keeping its first keep
// bytes in buf: the kept bytes, the line's full length and the read error (io.EOF at the end).
func readLine(br *bufio.Reader, keep int, buf []byte) ([]byte, int, error) {
	buf = buf[:0]
	raw := 0
	for {
		frag, err := br.ReadSlice('\n')
		if room := keep - len(buf); room > 0 {
			buf = append(buf, frag[:min(room, len(frag))]...)
		}
		raw += len(frag)
		if err == bufio.ErrBufferFull {
			continue
		}
		return buf, raw, err
	}
}

func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// ---- write_file ------------------------------------------------------------------------------

func writeFileTool() Tool {
	return Tool{
		Name: "write_file",
		Description: "Create or overwrite a text file in the agent's home or shared space with the given content " +
			"(parent directories are created). Use patch to change part of an existing file.",
		Schema: schema(`{"type":"object","properties":{
"path":{"type":"string","description":"File path, relative to the home or absolute."},
"content":{"type":"string","description":"The file's complete new content."}},
"required":["path","content"]}`),
		Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
			var a struct {
				Path    string  `json:"path"`
				Content *string `json:"content"`
			}
			if err := decode(raw, &a); err != nil {
				return nil, err
			}
			if a.Content == nil {
				return nil, errors.New("content is required (use an empty string for an empty file)")
			}
			real, err := writable(ctx, env, a.Path)
			if err != nil {
				return nil, err
			}
			mode := os.FileMode(fsx.FilePerm)
			if info, err := os.Stat(real); err == nil {
				mode = info.Mode().Perm()
			}
			if err := writeFile(env, real, []byte(*a.Content), mode); err != nil {
				return nil, err
			}
			noteShared(ctx, env, real)
			return map[string]any{"path": env.Sandbox.Display(real), "bytes_written": len(*a.Content)}, nil
		},
	}
}

// ---- patch -----------------------------------------------------------------------------------

func patchTool() Tool {
	return Tool{
		Name: "patch",
		Description: "Edit a text file by replacing old_string with new_string. old_string must match exactly " +
			"(whitespace included) and only once, unless replace_all is true.",
		Schema: schema(`{"type":"object","properties":{
"path":{"type":"string","description":"File path, relative to the home or absolute."},
"old_string":{"type":"string","description":"The exact text to replace."},
"new_string":{"type":"string","description":"The text to put in its place."},
"replace_all":{"type":"boolean","description":"Replace every occurrence (default false)."}},
"required":["path","old_string","new_string"]}`),
		Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
			var a struct {
				Path       string `json:"path"`
				Old        string `json:"old_string"`
				New        string `json:"new_string"`
				ReplaceAll bool   `json:"replace_all"`
			}
			if err := decode(raw, &a); err != nil {
				return nil, err
			}
			if a.Old == "" {
				return nil, errors.New("old_string is empty: use write_file to create a file")
			}
			real, err := writable(ctx, env, a.Path)
			if err != nil {
				return nil, err
			}
			display := env.Sandbox.Display(real)
			f, info, err := openRead(env, real, display)
			if err != nil {
				return nil, err
			}
			tooLarge := fmt.Errorf("%s is too large to patch (%d bytes, at most %d): use the terminal", display, info.Size(), patchMaxBytes)
			if info.Size() > patchMaxBytes {
				_ = f.Close()
				return nil, tooLarge
			}
			body, err := io.ReadAll(io.LimitReader(f, patchMaxBytes+1))
			_ = f.Close()
			if err != nil {
				return nil, unwrapPath(err)
			}
			if len(body) > patchMaxBytes {
				return nil, tooLarge
			}
			s := string(body)
			n := strings.Count(s, a.Old)
			switch {
			case n == 0:
				return nil, fmt.Errorf("old_string not found in %s", env.Sandbox.Display(real))
			case n > 1 && !a.ReplaceAll:
				return nil, fmt.Errorf("old_string occurs %d times in %s: give more context or set replace_all", n, env.Sandbox.Display(real))
			}
			if a.ReplaceAll {
				s = strings.ReplaceAll(s, a.Old, a.New)
			} else {
				s = strings.Replace(s, a.Old, a.New, 1)
			}
			if err := writeFile(env, real, []byte(s), info.Mode().Perm()); err != nil {
				return nil, err
			}
			noteShared(ctx, env, real)
			if !a.ReplaceAll {
				n = 1
			}
			return map[string]any{"path": env.Sandbox.Display(real), "replacements": n}, nil
		},
	}
}

// ---- search_files ----------------------------------------------------------------------------

func searchFilesTool() Tool {
	return Tool{
		Name: "search_files",
		Description: "Search the agent's home or shared space. target \"content\" (default) finds lines matching a " +
			"regular expression; target \"files\" lists files whose name matches a glob (or contains the pattern). " +
			"Use it to list a directory too (target files, pattern *).",
		Schema: schema(`{"type":"object","properties":{
"pattern":{"type":"string","description":"Regular expression (content) or file-name glob (files)."},
"target":{"type":"string","enum":["content","files"],"description":"What to search (default content)."},
"path":{"type":"string","description":"Directory to search (default: the home)."},
"file_glob":{"type":"string","description":"Only search files whose name matches this glob, e.g. *.md (content only)."},
"limit":{"type":"integer","description":"Most results to return (default 50, at most 500)."}},
"required":["pattern"]}`),
		Run: runSearch,
	}
}

type searchArgs struct {
	Pattern  string `json:"pattern"`
	Target   string `json:"target"`
	Path     string `json:"path"`
	FileGlob string `json:"file_glob"`
	Limit    int    `json:"limit"`
}

func runSearch(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
	var a searchArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Pattern == "" {
		return nil, errors.New("pattern is empty")
	}
	if a.Path == "" {
		a.Path = env.Home
	}
	if a.Target == "" {
		a.Target = "content"
	}
	if a.Limit <= 0 {
		a.Limit = searchDefault
	}
	a.Limit = min(a.Limit, searchMax)
	root, err := env.Sandbox.Resolve(a.Path)
	if err != nil {
		return nil, err
	}
	if runtimeDir(env, root) {
		return nil, fmt.Errorf("%s is the runtime's own directory and is not searched", env.Sandbox.Display(root))
	}
	if otherWorkPath(env, root) {
		return nil, fmt.Errorf("%s is another conversation's work directory and is not searched", env.Sandbox.Display(root))
	}
	var re *regexp.Regexp
	switch a.Target {
	case "content":
		if re, err = regexp.Compile(a.Pattern); err != nil {
			return nil, fmt.Errorf("pattern: %v", err)
		}
	case "files":
		if _, err := filepath.Match(a.Pattern, "x"); err != nil {
			return nil, fmt.Errorf("pattern: %v", err)
		}
	default:
		return nil, errors.New(`target must be "content" or "files"`)
	}
	results := []string{}
	truncated := false
	visited := 0
	stop := errors.New("stop")
	// what one entry adds: a directory may be skipped, a regular file is matched
	visit := func(p string, d fs.DirEntry) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if skipDirs[d.Name()] || runtimeDir(env, p) || otherWorkPath(env, p) {
				return fs.SkipDir
			}
			return nil
		}
		if visited++; visited > searchScanMax {
			truncated = true
			return stop
		}
		if !d.Type().IsRegular() {
			return nil
		}
		show := env.Sandbox.Display(p)
		if a.Target == "files" {
			if nameMatch(a.Pattern, d.Name()) {
				results = append(results, show)
			}
		} else if a.FileGlob == "" || nameMatch(a.FileGlob, d.Name()) {
			grep(env, p, show, re, &results, a.Limit+1)
		}
		if len(results) > a.Limit {
			truncated = true
			return stop
		}
		return nil
	}
	// the tree is walked by descriptor from its root (fsx.WalkBelow): a directory swapped for a
	// symlink while the search runs is not entered, so the runtime's own directories stay out
	if info, lerr := os.Lstat(root); lerr == nil && !info.IsDir() {
		err = visit(root, fs.FileInfoToDirEntry(info))
	} else {
		top, rel, ok := env.Sandbox.Split(root)
		if !ok {
			return nil, fmt.Errorf("%s: %w", env.Sandbox.Display(root), sandbox.ErrOutside)
		}
		err = fsx.WalkBelow(top, rel, func(rel string, d fs.DirEntry) error {
			return visit(filepath.Join(top, filepath.FromSlash(rel)), d)
		})
	}
	if err != nil && err != stop && err != fs.SkipDir {
		return nil, err
	}
	if len(results) > a.Limit {
		results = results[:a.Limit]
	}
	return map[string]any{"target": a.Target, "matches": results, "count": len(results), "truncated": truncated}, nil
}

// runtimeDirs are the runtime's own directories in the home, never searched (sessions hold whole
// conversations).
var runtimeDirs = []string{"sessions", "state", "logs", FileStore, fsx.TmpDir}

// runtimeDir: p is one of runtimeDirs or inside one.
func runtimeDir(env *Env, p string) bool {
	rel, ok := env.Sandbox.HomeRel(p)
	return ok && inRuntimeDir(rel)
}

func inRuntimeDir(rel string) bool { return under(rel, runtimeDirs) }

// otherWorkPath: p is in another conversation's work directory (search_files skips it).
func otherWorkPath(env *Env, p string) bool {
	rel, ok := env.Sandbox.HomeRel(p)
	if !ok {
		return false
	}
	conv, in := inWork(rel)
	return in && conv != "" && conv != conversationOf(env)
}

func nameMatch(pattern, name string) bool {
	if !strings.ContainsAny(pattern, "*?[") {
		return strings.Contains(strings.ToLower(name), strings.ToLower(pattern))
	}
	ok, _ := filepath.Match(pattern, name)
	return ok
}

func grep(env *Env, p, show string, re *regexp.Regexp, results *[]string, max int) {
	f, info, err := openRead(env, p, show)
	if err != nil {
		return
	}
	defer f.Close()
	if info.Size() > searchFileMax {
		return
	}
	body, err := io.ReadAll(f)
	if err != nil || bytes.IndexByte(body[:min(len(body), 8192)], 0) >= 0 {
		return
	}
	for i, line := range strings.Split(string(body), "\n") {
		if re.MatchString(line) {
			line = strings.TrimSpace(line)
			if len(line) > 300 {
				line = line[:300] + "…"
			}
			*results = append(*results, fmt.Sprintf("%s:%d: %s", show, i+1, strings.ToValidUTF8(line, "�")))
			if len(*results) >= max {
				return
			}
		}
	}
}

// hiddenConfig: rel (slash-separated, relative to the home) is under a hidden top-level entry the
// agent's tools read as configuration (.config, .netrc, a dotfile…), not its scratch space
// ($TMPDIR's .tmp, caches).
func hiddenConfig(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	if !strings.HasPrefix(first, ".") {
		return false
	}
	switch strings.ToLower(first) {
	case ".tmp", ".cache":
		return false
	}
	return true
}
