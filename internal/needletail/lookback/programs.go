// Package lookback finds work an agent repeats by hand: the inline programs its terminal
// commands run (a heredoc or -c script, a file written and run in one command) grouped into
// themes by what they work on, counted by the conversations, jobs and days that wrote them
// (docs/needletail.md §4.15). It reads the session files and writes nothing: a measure for the
// owner (needletail lookback), before anything is told to the agent.
package lookback

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"slices"
	"strings"
)

// MinProgram is the size from which an inline program counts: shorter ones are one-liners.
const MinProgram = 200

// Program is an inline program a terminal command runs.
type Program struct {
	Lang string `json:"lang"`
	Size int    `json:"size"`
	// Resources are what it works on: database files, the agent's own modules, hosts.
	Resources []string `json:"resources"`
	// Ops are what it does with them: the tables it reads, its own modules' functions it calls.
	Ops []string `json:"ops"`
	// Hash is the program's text, normalized (spaces), as a short sha256: equal programs.
	Hash string `json:"hash"`
}

var (
	interp       = regexp.MustCompile(`(?:^|[\s;&|(/])(python3?|node|ruby|perl|sqlite3|bash|sh)(?:[\s;&|)]|$)`)
	heredoc      = regexp.MustCompile(`<<(-?)\s*(['"]?)([A-Za-z_][A-Za-z0-9_]*)['"]?`)
	written      = regexp.MustCompile(`(?:cat\s*>{1,2}|tee\s+(?:-a\s+)?)\s*['"]?([^\s'"<>|;&]+\.(?:py|js|mjs|sql|sh|rb|pl))\b`)
	writtenAfter = regexp.MustCompile(`^\s*(?:>{1,2}|\|\s*tee\s+(?:-a\s+)?)\s*['"]?([^\s'"<>|;&]+\.(?:py|js|mjs|sql|sh|rb|pl))\b`)
	inlineFlag   = regexp.MustCompile(`(?:^|[\s;&|(/])(python3?|node|ruby|perl|bash|sh)\b[^;&|\n]*?\s-(?:c|e)\s+('(?:[^']*)'|"(?:[^"\\]|\\.)*")`)
	dbFile       = regexp.MustCompile(`([A-Za-z0-9_.-]+\.(?:db|sqlite3?))\b`)
	pyImport     = regexp.MustCompile(`(?m)^\s*(?:from\s+([A-Za-z_][\w.]*)\s+import\s|import\s+([A-Za-z_][\w.]*)(?:\s+as\s+([A-Za-z_]\w*))?\s*(?:,|$|#))`)
	pyMulti      = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z_][\w., ]*)$`)
	jsRequire    = regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*require\(\s*['"]([^'"]+)['"]\s*\)|require\(\s*['"]([^'"]+)['"]\s*\)|from\s+['"]([^'"]+)['"]`)
	host         = regexp.MustCompile(`https?://([A-Za-z0-9.-]+\.[A-Za-z]{2,})`)
	table        = regexp.MustCompile(`(?i)\b(?:from|join)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	spaces       = regexp.MustCompile(`\s+`)
	stdCall      = regexp.MustCompile(`\b([a-z_][a-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	fileKind     = regexp.MustCompile(`(?i)\.(json|png|jpe?g|webp|gif|mp4|mov|webm|wav|mp3|m4a|html|md|txt|ya?ml|csv|pdf|srt|vtt)\b`)
	runs         = regexp.MustCompile(`(?:subprocess\.(?:run|check_output|check_call|call|Popen)|execFileSync|spawnSync|execSync)\(\s*\[?\s*['"]([\w./-]+)`)
	importLine   = regexp.MustCompile(`(?m)^\s*(?:from\s+\S+\s+import\b|import\s)[^\n]*$`)
)

// Programs are the inline programs command runs, of MinProgram bytes or more: a heredoc to an
// interpreter, a heredoc written to a file the command then runs, and -c/-e scripts on its
// command lines (not inside a heredoc's body).
func Programs(command string) []Program {
	var out []Program
	var shell []string // the command's own lines, the heredocs' bodies aside
	lines := strings.Split(command, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		shell = append(shell, line)
		for _, m := range heredoc.FindAllStringSubmatchIndex(line, -1) {
			before, after := line[:m[0]], line[m[1]:]
			lang, file := "", ""
			// an interpreter reading the heredoc runs it (its output may go to a file: python3
			// <<PY > out.py); cat or tee writing it makes a file, a program if the command runs it
			if w := written.FindStringSubmatch(before); w != nil {
				file = w[1]
			} else if x := interp.FindAllStringSubmatch(before, -1); x != nil {
				lang = langOf(x[len(x)-1][1])
			} else if w := writtenAfter.FindStringSubmatch(after); w != nil {
				file = w[1]
			}
			tag, dash := line[m[6]:m[7]], line[m[2]:m[3]] == "-"
			var body []string
			j := i + 1
			for ; j < len(lines); j++ {
				l := lines[j]
				if dash {
					l = strings.TrimLeft(l, "\t")
				}
				if strings.TrimRight(l, " \r") == tag {
					break
				}
				body = append(body, lines[j])
			}
			if file != "" && runsFile(strings.Join(lines[min(j+1, len(lines)):], "\n"), file) {
				lang = langOf(path.Ext(file)) // a file written and run: a program
			}
			if lang != "" {
				if p, ok := program(lang, strings.Join(body, "\n"), before); ok {
					out = append(out, p)
				}
			}
			i = j // the body is not a command line
			break
		}
	}
	text := strings.Join(shell, "\n")
	for _, m := range inlineFlag.FindAllStringSubmatchIndex(text, -1) {
		lit := text[m[4]:m[5]]
		body := lit[1 : len(lit)-1]
		if lit[0] == '"' {
			body = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`).Replace(body)
		}
		// its own command without the script: the arguments (a database) are the invocation,
		// up to the separators around it (another command on the line is not its own)
		from := 0
		if k := strings.LastIndexAny(text[:m[0]+1], ";&|\n"); k >= 0 {
			from = k + 1
		}
		to := len(text)
		if k := strings.IndexAny(text[m[5]:], ";&|\n"); k >= 0 {
			to = m[5] + k
		}
		if p, ok := program(langOf(text[m[2]:m[3]]), body, text[from:m[4]]+text[m[5]:to]); ok {
			out = append(out, p)
		}
	}
	return out
}

// runsFile: rest (the command after a heredoc) runs file: an interpreter given it, or it run
// as ./name (cat or ls naming it is not a run).
func runsFile(rest, file string) bool {
	base := path.Base(file)
	for _, m := range interp.FindAllStringIndex(rest, -1) {
		tail := rest[m[1]:]
		if k := strings.IndexAny(tail, ";&|\n"); k >= 0 {
			tail = tail[:k]
		}
		if strings.Contains(tail, base) {
			return true
		}
	}
	return strings.Contains(rest, "./"+base)
}

func langOf(s string) string {
	switch strings.TrimPrefix(s, ".") {
	case "python", "python3", "py":
		return "python"
	case "node", "js", "mjs":
		return "node"
	case "ruby", "rb":
		return "ruby"
	case "perl", "pl":
		return "perl"
	case "sqlite3", "sql":
		return "sqlite"
	case "bash", "sh":
		return "shell"
	}
	return ""
}

// stdlib are modules every program imports: not the agent's own.
var stdlib = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`os sys json re time datetime pathlib sqlite3 statistics collections math itertools
		functools subprocess urllib http csv glob shutil hashlib base64 random typing zoneinfo textwrap argparse io tempfile
		uuid string decimal fractions copy pprint struct gzip zipfile tarfile fnmatch operator dataclasses enum traceback
		logging contextlib html xml email mimetypes socket ssl threading concurrent queue signal platform getpass locale
		unicodedata difflib bisect heapq array secrets calendar shlex inspect ast codecs binascii warnings abc numbers
		fs path child_process util https crypto url stream events assert zlib readline process buffer timers net dns`) {
		stdlib[m] = true
	}
}

// program is body's Program; invocation is the command line that runs it (sqlite3 names its
// database there).
func program(lang, body, invocation string) (Program, bool) {
	if len(body) < MinProgram {
		return Program{}, false
	}
	p := Program{Lang: lang, Size: len(body)}
	res, ops := map[string]bool{}, map[string]bool{}
	for _, m := range dbFile.FindAllStringSubmatch(invocation+"\n"+body, -1) {
		res[strings.ToLower(m[1])] = true
	}
	// the agent's own modules, by the name a program calls them
	own := map[string]string{}
	add := func(name, alias string) {
		top := strings.Split(name, ".")[0]
		if top == "" || stdlib[top] || strings.HasPrefix(top, "_") {
			return
		}
		res["module:"+top] = true
		own[top] = top
		if alias != "" {
			own[alias] = top
		}
	}
	var imports [][2]string // module, alias
	switch lang {
	case "python":
		imports = pyImports(body)
		for _, im := range imports {
			add(im[0], im[1])
		}
	case "node":
		for _, m := range jsRequire.FindAllStringSubmatch(body, -1) {
			name := m[2] + m[3] + m[4]
			if strings.HasPrefix(name, "node:") {
				continue
			}
			add(strings.TrimSuffix(path.Base(name), path.Ext(name)), m[1])
		}
	}
	for _, m := range host.FindAllStringSubmatch(body, -1) {
		res["host:"+strings.ToLower(m[1])] = true
	}
	// tables: SQL's FROM and JOIN, not Python's `from x import`
	for _, m := range table.FindAllStringSubmatch(importLine.ReplaceAllString(body, ""), -1) {
		t := strings.ToLower(m[1])
		if t != "the" && t != "a" && t != "an" { // prose in a string, not SQL
			ops["table:"+t] = true
		}
	}
	for alias, mod := range own {
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(alias) + `\.([A-Za-z_]\w*)\s*\(`)
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			ops[mod+"."+m[1]] = true
		}
	}
	if len(res) == 0 {
		// nothing of its own to find it by: what it does with the system's modules, the kinds of
		// file it touches and the programs it runs
		std := map[string]bool{}
		for _, im := range imports {
			if top := strings.Split(im[0], ".")[0]; stdlib[top] {
				std[top] = true
				if im[1] != "" {
					std[im[1]] = true
				}
			}
		}
		for _, m := range stdCall.FindAllStringSubmatch(body, -1) {
			if std[m[1]] {
				ops[m[1]+"."+m[2]] = true
			}
		}
		for _, m := range fileKind.FindAllStringSubmatch(body, -1) {
			ops["file:"+strings.Replace(strings.ToLower(m[1]), "jpeg", "jpg", 1)] = true
		}
		for _, m := range runs.FindAllStringSubmatch(body, -1) {
			ops["run:"+path.Base(m[1])] = true
		}
	}
	p.Resources, p.Ops = keys(res), keys(ops)
	sum := sha256.Sum256([]byte(strings.TrimSpace(spaces.ReplaceAllString(body, " "))))
	p.Hash = hex.EncodeToString(sum[:6])
	return p, true
}

// pyImports are a Python program's imports: from x import …, import x [as y], import x, y.
func pyImports(body string) [][2]string {
	var out [][2]string
	for _, m := range pyImport.FindAllStringSubmatch(body, -1) {
		if m[1] != "" {
			out = append(out, [2]string{m[1], ""})
		} else {
			out = append(out, [2]string{m[2], m[3]})
		}
	}
	for _, m := range pyMulti.FindAllStringSubmatch(body, -1) {
		for _, part := range strings.Split(m[1], ",") {
			f := strings.Fields(part)
			if len(f) == 3 && f[1] == "as" {
				out = append(out, [2]string{f[0], f[2]})
			} else if len(f) == 1 {
				out = append(out, [2]string{f[0], ""})
			}
		}
	}
	return out
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
