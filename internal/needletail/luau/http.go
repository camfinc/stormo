package luau

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/netguard"
)

// nt.http bounds.
const (
	maxRedirects = 3
	maxBody      = 5 << 20
	callCap      = 20 * time.Second
	maxReqBody   = 4 << 20
	maxUpload    = 128 << 20       // a request's file
	maxSave      = 512 << 20       // a response saved to a file
	uploadCap    = 5 * time.Minute // a request that sends or saves one
)

// internal and the other address checks are netguard's (shared with web_extract).
func internal(a netip.Addr) bool { return netguard.Internal(a) }

type httpArgs struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Body      *string           `json:"body"`
	TimeoutMS int               `json:"timeout_ms"`
	File      *uploadArgs       `json:"file"`
	// Save is where a 2xx answer's body goes instead of to the script, streamed (saveBody).
	Save string `json:"save"`
}

// uploadArgs is a file a request sends as multipart/form-data: streamed from the disk, never through
// the script's memory (a video is larger than a script may hold).
type uploadArgs struct {
	Path string `json:"path"`
	// Field is the form field ("file"); Name the file name the server sees (the path's); Type its
	// content type (by the name's extension).
	Field  string            `json:"field"`
	Name   string            `json:"name"`
	Type   string            `json:"type"`
	Fields map[string]string `json:"fields"` // other form fields, sent before it
}

// sensitive headers are dropped when a redirect leaves the host they were set for.
var sensitive = []string{"authorization", "cookie", "proxy-authorization"}

func httpRequest(ctx context.Context, c *Call, in json.RawMessage) (any, error) {
	var a httpArgs
	if err := json.Unmarshal(in, &a); err != nil {
		return nil, errf("bad_args", "http.request: %v (url and method strings, headers a table of strings, body a string)", err)
	}
	if a.Method == "" {
		a.Method = http.MethodGet
	}
	a.Method = strings.ToUpper(a.Method)
	switch a.Method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
	default:
		return nil, errf("bad_args", "http.request: method %q", a.Method)
	}
	// a tainted run (docs/needletail.md §7) reads the web, never writes to it, and never as the
	// agent: GET and HEAD only, and none of the http_secrets
	// a run that took in screened web content reaches out as a marked one does: a page is never
	// the authority for a write elsewhere or for the owner's credentials (§7, "Screened web content")
	tainted := c.quarantined(ctx) != "" || messaging.ScreenedWhy(ctx) != ""
	if tainted && a.Method != "GET" && a.Method != "HEAD" {
		return nil, errf("refused", "http.request: %s from a run that has taken in words you may not obey: only GET and HEAD (reading) are allowed here", a.Method)
	}
	if a.Body != nil && len(*a.Body) > maxReqBody {
		return nil, errf("too_large", "http.request: the body is over %d bytes", maxReqBody)
	}
	timeout := callCap
	var up *upload
	if a.File != nil {
		if a.Method != "POST" && a.Method != "PUT" || a.Body != nil {
			return nil, errf("bad_args", "http.request: a file goes with POST or PUT and no body")
		}
		var err error
		if up, err = c.openUpload(a.File); err != nil {
			return nil, err
		}
		defer up.f.Close()
		timeout = uploadCap
	}
	var dest place
	if a.Save != "" {
		// a saved file is bytes nobody redacted: no credential goes out with the request that makes
		// it, so none can come back in it
		if a.Method != "GET" || a.Body != nil || a.File != nil {
			return nil, errf("bad_args", "http.request: save goes with GET alone")
		}
		var err error
		if dest, err = c.writePlace(ctx, "http.request", pathArgs{Path: a.Save}); err != nil {
			return nil, err
		}
		timeout = uploadCap
	}
	if a.TimeoutMS > 0 && time.Duration(a.TimeoutMS)*time.Millisecond < timeout {
		timeout = time.Duration(a.TimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ctx = context.WithValue(ctx, callKey{}, c) // the dialer checks addresses against c's caps

	u, err := c.checkURL(a.URL)
	if err != nil {
		return nil, err
	}
	origin := normHost(u.Hostname())
	client := c.rt.httpClient(timeout)
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, a.Method, u.String(), nil)
		if err != nil {
			return nil, errf("bad_args", "http.request: %v", err)
		}
		if a.Body != nil && (a.Method != "GET" && a.Method != "HEAD") {
			req.Body = io.NopCloser(strings.NewReader(*a.Body))
			req.ContentLength = int64(len(*a.Body))
		}
		if up != nil {
			req.Body, req.ContentLength = up.body(), up.size
		}
		for k, v := range a.Headers {
			lk := strings.ToLower(k)
			if lk == "host" || lk == "content-length" || lk == "transfer-encoding" || lk == "connection" {
				continue
			}
			if normHost(u.Hostname()) != origin && contains(sensitive, lk) {
				continue
			}
			req.Header.Set(k, v)
		}
		if up != nil {
			req.Header.Set("Content-Type", up.contentType)
		}
		if m := c.rt.refusedMethod(req); m != "" {
			return nil, errf("refused", "http.request: %s to %s: its credentials only allow %s", req.Method, req.URL.Hostname(), m)
		}
		if !c.rt.writable(req) {
			return nil, errf("refused", "http.request: %s %s: its credentials may not change anything there", req.Method, req.URL.Path)
		}
		if a.Save != "" && c.rt.hasSecret(req.URL.Hostname()) {
			return nil, errf("refused", "http.request: %s has credentials of yours, so its answers go to the script (masked), never straight to a file", req.URL.Hostname())
		}
		if !tainted {
			c.rt.inject(req)
		}
		res, err := client.Do(req)
		if err != nil {
			var he *hostError
			if errors.As(err, &he) {
				return nil, he
			}
			if ctx.Err() != nil {
				return nil, errf("timeout", "http.request: %s timed out", u.Host)
			}
			return nil, errf("http", "http.request %s: %v", u.Host, unwrapURL(err))
		}
		if loc := res.Header.Get("Location"); isRedirect(res.StatusCode) && loc != "" {
			res.Body.Close()
			if up != nil {
				return nil, errf("http", "http.request: the server redirected an upload: send it to the final address")
			}
			if hop+1 > maxRedirects {
				return nil, errf("http", "http.request: more than %d redirects", maxRedirects)
			}
			next, err := u.Parse(loc)
			if err != nil {
				return nil, errf("http", "http.request: bad redirect: %v", err)
			}
			if u, err = c.checkURL(next.String()); err != nil {
				return nil, err
			}
			if res.StatusCode == http.StatusSeeOther || (res.StatusCode == 301 || res.StatusCode == 302) && a.Method == "POST" {
				a.Method, a.Body = "GET", nil
			}
			continue
		}
		defer res.Body.Close()
		if a.Save != "" && res.StatusCode >= 200 && res.StatusCode < 300 {
			return c.saveBody(ctx, dest, u, res)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
		if err != nil {
			return nil, errf("http", "http.request %s: reading the body: %v", u.Host, err)
		}
		if len(body) > maxBody {
			return nil, errf("too_large", "http.request: the response is over %d bytes", maxBody)
		}
		out := answer(u, res)
		out["body"] = string(body)
		return out, nil
	}
}

// answer is what a script learns of a response besides its body: set_cookies apart, since joined
// as the other headers are they cannot be told from each other.
func answer(u *url.URL, res *http.Response) map[string]any {
	headers := map[string]string{}
	for k, v := range res.Header {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	out := map[string]any{"status": res.StatusCode, "headers": headers, "url": u.String()}
	if cookies := res.Header.Values("Set-Cookie"); len(cookies) > 0 {
		out["set_cookies"] = cookies
	}
	return out
}

// saveBody streams a response to the file the script named, which appears once it is whole.
func (c *Call) saveBody(ctx context.Context, dest place, u *url.URL, res *http.Response) (any, error) {
	if res.ContentLength > maxSave {
		return nil, errf("too_large", "http.request: the response is %d MB, over the %d a file may have", res.ContentLength>>20, maxSave>>20)
	}
	sum := sha256.New()
	var size int64
	err := c.store(ctx, dest, func(w io.Writer) error {
		n, err := io.Copy(io.MultiWriter(metered{ctx, c, w}, sum), io.LimitReader(res.Body, maxSave+1))
		size = n
		var he *hostError
		switch {
		case errors.As(err, &he):
			return he
		case ctx.Err() != nil:
			return errf("timeout", "http.request: %s timed out after %d bytes", u.Host, n)
		case err != nil:
			return errf("http", "http.request %s: the download broke off after %d bytes: %v", u.Host, n, unwrapURL(err))
		case n > maxSave:
			return errf("too_large", "http.request: the response is over %d MB", maxSave>>20)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := answer(u, res)
	out["path"], out["size"], out["sha256"], out["type"] = display(dest), size, hex.EncodeToString(sum.Sum(nil)), res.Header.Get("Content-Type")
	return out, nil
}

func isRedirect(code int) bool {
	return code == 301 || code == 302 || code == 303 || code == 307 || code == 308
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func normHost(h string) string                { return netguard.NormHost(h) }
func parsePort(s string) (int, bool)          { return netguard.ParsePort(s) }
func hostPort(u *url.URL) (string, int, bool) { return netguard.HostPort(u) }

// checkURL refuses anything but HTTPS to a host the tool may reach. The URL it returns has its
// host and port in the form every later check compares (the dialer sees the port as a number).
func (c *Call) checkURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errf("bad_args", "http.request: %q is not an absolute URL", raw)
	}
	if u.Scheme != "https" {
		return nil, errf("denied", "http.request: only https is allowed (%s)", u.Scheme)
	}
	if u.User != nil {
		return nil, errf("bad_args", "http.request: credentials in the URL are not allowed")
	}
	host, port, ok := hostPort(u)
	if !ok {
		return nil, errf("bad_args", "http.request: %q has no valid host and port (1-65535)", raw)
	}
	if u.Port() != "" {
		u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	if !c.Caps.HTTP(host) {
		return nil, c.deny("http.request", "http:"+host)
	}
	if c.rt.isCore(host, port) {
		return nil, errf("denied", "http.request: the swarm core is reached with nt.core, not http")
	}
	return u, nil
}

// isCore: host:port (normalized) is one of the core's (or its relay's) addresses.
func (rt *Runtime) isCore(host string, port int) bool {
	host = normHost(host)
	for _, s := range rt.CoreURLs {
		cu, err := url.Parse(s)
		if err != nil || cu.Host == "" {
			continue
		}
		if ch, cp, ok := hostPort(cu); ok && ch == host && cp == port {
			return true
		}
	}
	return false
}

// coreAddr: ip:port is where the core listens.
func (rt *Runtime) coreAddr(ctx context.Context, ip netip.Addr, port int) bool {
	for _, s := range rt.CoreURLs {
		cu, err := url.Parse(s)
		if err != nil || cu.Host == "" {
			continue
		}
		ch, cp, ok := hostPort(cu)
		if !ok || cp != port {
			continue
		}
		addrs, _ := rt.lookup(ctx, ch)
		for _, a := range addrs {
			if a.Unmap() == ip.Unmap() {
				return true
			}
		}
	}
	return false
}

func (rt *Runtime) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	if rt.resolve != nil {
		return rt.resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// refusedMethod is the methods an http_secrets entry for the request's host allows, when the
// request's method is not one of them ("" when it may go): the limit holds whether or not the
// value is set or injected, so a key meant only to read is never used to write.
func (rt *Runtime) refusedMethod(req *http.Request) string {
	host := normHost(req.URL.Hostname())
	for _, s := range rt.HTTPSecrets {
		if hostMatch(normHost(s.Host), host) && !s.Allows(req.Method) {
			return strings.Join(s.Methods, ", ")
		}
	}
	return ""
}

// writable is whether the http_secrets of the request's host let it change something at its path
// (write_paths), whoever runs it. Reads always pass.
func (rt *Runtime) writable(req *http.Request) bool {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return true
	}
	host := normHost(req.URL.Hostname())
	for _, s := range rt.HTTPSecrets {
		if hostMatch(normHost(s.Host), host) && !s.AllowsWrite(req.URL) {
			return false
		}
	}
	return true
}

// upload is a request's file, opened and measured, with the form around it.
type upload struct {
	f           *os.File
	head, tail  []byte
	fileSize    int64
	size        int64
	contentType string
}

// mediaTypes are the audio and video types Go knows only from the system's own table, which a slim
// image does not have.
var mediaTypes = map[string]string{".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".wav": "audio/wav"}

func fileType(ext string) string {
	ext = strings.ToLower(ext)
	if t := mediaTypes[ext]; t != "" {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

func (u *upload) body() io.ReadCloser {
	return io.NopCloser(io.MultiReader(bytes.NewReader(u.head), io.LimitReader(u.f, u.fileSize), bytes.NewReader(u.tail)))
}

// openUpload opens the file a request sends: one the script may read (fs.read), a regular file of at
// most maxUpload, and never the memory's store. It costs none of the read quota: nothing of it
// reaches the script.
func (c *Call) openUpload(a *uploadArgs) (*upload, error) {
	in, _ := json.Marshal(map[string]string{"path": a.Path})
	p, err := c.readPlace("http.request", in)
	if err != nil {
		return nil, err
	}
	f, err := p.openFile(os.O_RDONLY, false)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
		err = ioErr(p, err)
	case !info.Mode().IsRegular():
		err = errf("bad_args", "%s is not a file", display(p))
	case p.shared && c.memoryInode(info), !p.shared && c.memoryFile(p.rel, info):
		err = errf("refused", "%s is the memory's store: it is never sent", display(p))
	case info.Size() > maxUpload:
		err = errf("too_large", "%s is over %d MB", display(p), maxUpload>>20)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	field, name, typ := a.Field, a.Name, a.Type
	if field == "" {
		field = "file"
	}
	if name == "" {
		name = path.Base(filepath.ToSlash(p.rel))
	}
	if typ == "" {
		typ = fileType(path.Ext(name))
	}
	for _, v := range []string{field, name, typ} {
		if strings.ContainsAny(v, "\r\n") {
			f.Close()
			return nil, errf("bad_args", "http.request: a line break in the file's field, name or type")
		}
	}
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	keys := make([]string, 0, len(a.Fields))
	for k := range a.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_ = w.WriteField(k, a.Fields[k]) // to memory: it cannot fail
	}
	esc := strings.NewReplacer("\\", "\\\\", `"`, "\\\"")
	_, _ = w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="%s"; filename="%s"`, esc.Replace(field), esc.Replace(name))},
		"Content-Type":        {typ},
	})
	u := &upload{f: f, head: append([]byte(nil), b.Bytes()...), fileSize: info.Size(), contentType: w.FormDataContentType()}
	b.Reset()
	_ = w.Close()
	u.tail = append([]byte(nil), b.Bytes()...)
	u.size = int64(len(u.head)) + u.fileSize + int64(len(u.tail))
	return u, nil
}

// hasSecret: an http_secrets entry is for host.
func (rt *Runtime) hasSecret(host string) bool {
	for _, s := range rt.HTTPSecrets {
		if hostMatch(normHost(s.Host), normHost(host)) {
			return true
		}
	}
	return false
}

// inject adds the http_secrets headers for the request's host; nothing else ever sees them.
func (rt *Runtime) inject(req *http.Request) {
	host := normHost(req.URL.Hostname())
	for _, s := range rt.HTTPSecrets {
		if !hostMatch(normHost(s.Host), host) || rt.Secret == nil {
			continue
		}
		v := rt.Secret(s.Env)
		if v == "" {
			continue
		}
		t := s.Template
		if t == "" {
			t = "{value}"
		}
		req.Header.Set(s.Header, strings.ReplaceAll(t, "{value}", v))
	}
}

type callKey struct{}

// httpClient dials only the address it resolved and checked, never through a proxy, and follows
// no redirect itself (httpRequest does, checking each).
func (rt *Runtime) httpClient(wait time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: wait,
		MaxIdleConns:          1,
		DisableKeepAlives:     true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, portText, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			port, ok := parsePort(portText)
			if !ok {
				return nil, errf("bad_args", "http.request: %q is not a port", portText)
			}
			c, _ := ctx.Value(callKey{}).(*Call)
			addrs, err := rt.lookup(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(addrs) == 0 {
				return nil, fmt.Errorf("%s has no address", host)
			}
			ip := addrs[0]
			for _, a := range addrs {
				if netguard.Metadata(a) {
					return nil, errf("denied", "http.request: %s resolves to a metadata address", host)
				}
				if internal(a) && (c == nil || !isIPHost(host) || !c.Caps.HTTPExact(host)) {
					return nil, errf("denied", "http.request: %s resolves to an internal address (%s); grant the exact IP to reach it", host, a)
				}
				if rt.coreAddr(ctx, a, port) {
					return nil, errf("denied", "http.request: %s is the swarm core; use nt.core", host)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		},
	}
	if rt.rootCAs != nil {
		tr.TLSClientConfig = rt.rootCAs.Clone()
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func isIPHost(h string) bool { _, err := netip.ParseAddr(h); return err == nil }
