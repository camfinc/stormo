package attach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/camfinc/stormo/internal/needletail/tools"
)

// ShareTool is the tool that hands one of this conversation's uploads to another agent through
// the shared space.
const ShareTool = "file_share"

// Handoffs is the group layer's directory file_share puts a file in for the agent named in `to`
// (/shared/group/handoffs/<to>/).
const Handoffs = "handoffs"

// agentID is what file_share takes as `to`: an agent id.
var agentID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ShareTool copies one of the calling conversation's uploads into the agent's shared space
// (/shared/group or /shared/<unit>), where another agent can read it, look at it and hand it to
// its own scripts and jobs: by default /shared/group/handoffs/<to>/<name>. A marked upload is
// refused: a shared file keeps no mark, so its readers would take its sender's content as
// trusted (cap_attach takes it to a job of the agent's own instead). The write is the file
// tools' (tools.WriteShared): inside the shared space only, no overwrite unless asked, a tainted
// run's waits for a person (approvals.marked internal does not change that), and the core is told
// of it (fs_note), which attributes it to the agent.
func (s *Store) ShareTool() tools.Tool {
	return tools.Tool{Name: ShareTool,
		Description: "Put a file someone sent you in this conversation (a photo, a document…) in the shared space, so another agent can " +
			"work on it: to: <agent> puts it in /shared/group/handoffs/<agent>/, or path: a place of yours in /shared. Then attach that " +
			"path to your msg_send to them. Not for a file sent by someone who may not instruct you (cap_attach hands one to your own job).",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"file":{"type":"string","description":"the file's id or name (view_file lists them)"},` +
			`"to":{"type":"string","description":"the agent it is for: the file goes to /shared/group/handoffs/<to>/"},` +
			`"path":{"type":"string","description":"instead of to: where in your shared space (/shared/group/… or /shared/<unit>/…); a path ending in / is a folder"},` +
			`"name":{"type":"string","description":"the file name to give it (default: the name it was sent with)"},` +
			`"overwrite":{"type":"boolean","description":"replace a file already there (default false)"}},"required":["file"]}`),
		Run: func(ctx context.Context, env *tools.Env, raw json.RawMessage) (any, error) {
			var a struct {
				File      string `json:"file"`
				To        string `json:"to"`
				Path      string `json:"path"`
				Name      string `json:"name"`
				Overwrite bool   `json:"overwrite"`
			}
			if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.File) == "" {
				return nil, errors.New("arguments: {file, to | path, name?, overwrite?}")
			}
			to, dir := strings.TrimSpace(a.To), strings.TrimSpace(a.Path)
			if (to == "") == (dir == "") {
				return nil, errors.New("give to (the agent it is for) or path (where in your shared space), not both")
			}
			if env == nil {
				return nil, errors.New("files are shared only in an agent's conversation")
			}
			conv := env.Session
			if env.Conversation != nil {
				if c := env.Conversation(env.Session); c != "" {
					conv = c
				}
			}
			e, err := s.Find(conv, a.File)
			if err != nil {
				return nil, err
			}
			if e.Marked {
				return nil, fmt.Errorf("file %s was sent by someone who may not instruct you: it cannot go to the shared space, where a file keeps no mark "+
					"and its readers would take it as trusted. Hand it to a capability job of yours with cap_attach instead", e.ID)
			}
			if e.Size > MaxBytesOf(e.Kind) {
				return nil, fmt.Errorf("file %s is over the %d MB a shared file may have", e.ID, MaxBytesOf(e.Kind)>>20)
			}
			name := SafeName(e.Name)
			if strings.TrimSpace(a.Name) != "" {
				name = SafeName(a.Name)
			}
			dest := dir
			if to != "" {
				if !agentID.MatchString(to) {
					return nil, fmt.Errorf("to: %q is not an agent id", to)
				}
				group := groupLayer(env)
				if group == "" {
					return nil, errors.New("you have no group shared space (/shared/group): give path, a place of yours in /shared")
				}
				dest = filepath.Join(group, Handoffs, to, name)
			} else if strings.HasSuffix(dir, "/") {
				dest = filepath.Join(dir, name)
			}
			body, err := s.Read(e)
			if err != nil {
				return nil, err
			}
			shown, err := tools.WriteShared(ctx, env, dest, body, a.Overwrite)
			if err != nil {
				return nil, err
			}
			return map[string]any{"path": shown, "file": e.ID, "kind": e.Kind, "mime": e.MIME, "bytes": len(body),
				"note": "attach this path to your msg_send so the other agent gets it"}, nil
		},
	}
}

// groupLayer is the agent's group shared layer as configured (the one named group), "" without.
func groupLayer(env *tools.Env) string {
	for _, r := range env.Sandbox.Shared {
		if filepath.Base(filepath.Clean(r)) == "group" {
			return filepath.Clean(r)
		}
	}
	return ""
}
