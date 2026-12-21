package core

import (
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/camfinc/stormo/pkg/aws"
	"github.com/camfinc/stormo/pkg/contacts"
	"github.com/camfinc/stormo/pkg/link"
	"github.com/camfinc/stormo/pkg/local"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/camfinc/stormo/pkg/core/llm"
	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/learning"
	"github.com/camfinc/stormo/pkg/manifest"
	"github.com/camfinc/stormo/pkg/secrets"
	"github.com/camfinc/stormo/pkg/shared"
	"github.com/camfinc/stormo/pkg/version"
)

// The core service (docs/core.md). A host process on loopback; agent containers reach it as
// host.docker.internal:18600 (on Linux through a bridge listener, bridge.go). It serves the LLM
// gateway, the agents' hook ingest and the office UI over the fleet registry, and keeps its
// records in core.db.

// Port is the core's default port.
const Port = 18600

// activePort is the port of the instance the CLI works on (set by Command and serve).
var activePort int

// CorePort is the current instance's core port (instance.CorePort), else SWARM_CORE_PORT, else Port.
func CorePort() int {
	if activePort > 0 {
		return activePort
	}
	if n, err := strconv.Atoi(os.Getenv("SWARM_CORE_PORT")); err == nil && n > 0 {
		return n
	}
	return Port
}

// CoreDir is the core's state under the instance (.swarm/core).
func CoreDir(root string) string { return filepath.Join(root, ".swarm", "core") }

// AuthDir holds the one ChatGPT sign-in (0600, gitignored under .swarm/), local and under the
// owner's control.
func AuthDir(root string) string { return filepath.Join(CoreDir(root), "auth") }

// ChatGPTPaths are a ChatGPT connection's sign-in files: the default connection's are the
// original ones (auth/chatgpt.json); another's tokens live in auth/<name>/. The registration (the
// host id and the app's client id) is shared: one app on one host, several accounts signed in to
// it. Kept in this one function so giving each connection its own registration is a path change.
func ChatGPTPaths(root, connection string) llm.AuthPaths {
	dir := AuthDir(root)
	if connection == "" || connection == instance.DefaultChatGPT {
		return llm.Paths(dir)
	}
	p := llm.Paths(filepath.Join(dir, connection))
	p.Registration = llm.Paths(dir).Registration
	return p
}

var (
	//go:embed ui/index.html
	indexHTML string
	//go:embed ui/app.js
	appJS []byte
	//go:embed ui/style.css
	styleCSS []byte
	//go:embed ui/review.html
	reviewHTML string
	//go:embed ui/review.js
	reviewJS []byte
)

var uiFiles = map[string]struct {
	body []byte
	ct   string
}{
	"/ui/app.js":    {appJS, "text/javascript;charset=utf-8"},
	"/ui/style.css": {styleCSS, "text/css;charset=utf-8"},
	"/ui/review.js": {reviewJS, "text/javascript;charset=utf-8"},
}

var (
	avatarPath = regexp.MustCompile(`^/avatars/([a-z][a-z0-9-]*)\.png$`)
	// A room's picture (stormo.yaml office.units.<unit>.frames[n]).
	framePath = regexp.MustCompile(`^/office/frames/([a-z0-9][a-z0-9_-]*)/([0-9])$`)
	agentPath = regexp.MustCompile(`^/api/agents/([a-z][a-z0-9-]*)/(timeline|activity)$`)
)

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// CoreOptions configure StartCore.
type CoreOptions struct {
	Inst *instance.Instance
	// Port to listen on (127.0.0.1); 0 picks a free one.
	Port int
	// Bridge are extra hosts to listen on, same port, for agent containers (BridgeHosts); they
	// serve only the model gateway and /health.
	Bridge []string
	// Gateway options; Auth and Keys default to the instance's sign-in and core keys.
	Gateway llm.GatewayOptions
	// Fleet registry for the UI; nil starts one unless NoFleet (tests skip the compose poller).
	Fleet   *Fleet
	NoFleet bool
	// DB is core.db; nil opens the instance's (.swarm/core/core.db).
	DB *DB
	// TablesPath is tables.db (docs/tables.md); "" is the instance's beside core.db, or a
	// temporary one when DB was given (tests).
	TablesPath string
	// Keys map core keys to agents; nil reads the instance's secrets file.
	Keys *AgentKeys
	// CapabilityGrants, Container, Services and CapabilityImage replace the broker's manifest grants,
	// docker and template builds (tests).
	CapabilityGrants func(agent string) []string
	Services         *link.Services
	CapabilityImage  func(template string) error
	// CapabilityJobs and CapabilityNow replace the jobs' folder and the broker's clock (tests).
	CapabilityJobs string
	CapabilityNow  func() time.Time
	// CapabilityKeepEvery is how often always-on services are checked (default 15 s; tests).
	CapabilityKeepEvery time.Duration
	// Conversations drives an agent's chat for linked devices; nil reaches its engine (tests).
	Conversations func(agent string) (engine.Conversations, error)
	Container     func(ctx context.Context, image string, command []string, env map[string]string, input []byte, jobDir string) ([]byte, error)
	// Lifecycle acts on agents (start/stop/restart through the core); nil fields take pkg/ops.
	Lifecycle LifecycleOps
	// OwnerToken authorises owner reads; "" reads (or mints) .swarm/core/owner.token.
	OwnerToken string
	// The bus's view of the fleet, wake runs and Slack mirror; nil takes the fleet's, a run through
	// each agent's engine API with its API key, and its Slack home channel.
	Roster   func() []BusAgent
	Wake     WakeFn
	Mirror   MirrorFn
	NoMirror bool
	// WorkdirRoot is the shared space the core tracks; "" is the instance's workdir/.
	WorkdirRoot string
	// LearnDeps are the learning cycle's nap, dream and counts; zero values take the real ones.
	LearnDeps LearnDeps
}

// capJobPath is one capability job for the owner, and its cancel.
var capJobPath = regexp.MustCompile(`^/api/capabilities/jobs/([0-9]{1,18})(/cancel)?$`)

// capUploadPath is an agent's upload to its waiting capability job.
var capUploadPath = regexp.MustCompile(`^/v1/capabilities/jobs/([0-9]{1,18})/files$`)

// capabilityPath is the owner's wake and sleep of a service capability.
var capabilityPath = regexp.MustCompile(`^/api/capabilities/([a-z][a-z0-9.-]*)/(wake|sleep)$`)

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Core is a running core service.
type Core struct {
	Server  *http.Server
	Addr    *net.TCPAddr
	Bridges []*net.TCPAddr
	bridge  []*http.Server
	// Public is the listener beyond loopback (core.listen), nil without one; TLS unless core.tls is off.
	Public       *net.TCPAddr
	PublicTLS    bool
	publicServer *http.Server
	// Gateway is the default ChatGPT connection's; Gateways routes every agent to its own.
	Gateway  *llm.Gateway
	Gateways *llm.Gateways
	Fleet    *Fleet
	Office   *Office
	DB       *DB
	// Tables are the agents' shared tables (tables.db).
	Tables  *Tables
	Monitor *Monitor
	Bus     *Bus
	Returns *Returns
	Workdir *Workdir
	Learner *Learner
	MCP     *MCP
	// Links are the agents' live wires (pkg/link); Runners the runners' (keyed by placement).
	Links   *LinkHub
	Runners *LinkHub
	// Broker runs capability jobs for agents.
	Broker *Broker
	// Relay keeps the files agents cannot take in themselves (relay:<id>).
	Relay *Relay
	// ingress holds the per-boot keys of ingress capabilities (the device gateway); devices the
	// in-memory part of linked devices; conversations drives an agent's chat (tests replace it).
	ingress       *IngressKeys
	devices       deviceState
	conversations func(agent string) (engine.Conversations, error)
	keys          *AgentKeys
	inst          *instance.Instance
	lifecycle     LifecycleOps
	owner         string
	// loopbackTrust: direct loopback requests may read the open views without a token.
	loopbackTrust bool
	ownDB         bool
	// tablesTmp is the temporary directory holding tables.db when the caller gave core.db (tests)
	tablesTmp string
	// slackDirs caches each agent's Slack directory for the owner's pickers (in memory only).
	slackDirs slackDirectories
	whatsapp  whatsappConnections
	// contacts is the instance's contacts.yaml as it changes; contactSecret what guest names are
	// hashed with (docs/whatsapp.md, "Contact keys").
	contacts      *contacts.Live
	contactSecret []byte
	stop          chan struct{}
	once          sync.Once
}

// StopOffice stops the office timer (and the fleet's timers if the core started them).
func (c *Core) StopOffice() { c.once.Do(func() { close(c.stop) }) }

// Close stops the office and the HTTP servers.
func (c *Core) Close() error {
	c.StopOffice()
	c.closeWhatsApp()
	if c.publicServer != nil {
		_ = c.publicServer.Close()
	}
	if c.Links != nil {
		c.Links.Close()
	}
	if c.Runners != nil {
		c.Runners.Close()
	}
	for _, b := range c.bridge {
		_ = b.Close()
	}
	err := c.Server.Close() // first: a stopping core no longer answers, so `core up` never takes it for a running one
	if c.Broker != nil {
		c.Broker.o.Services.StopAll() // capability workers sleep with the core
	}
	if c.ownDB {
		c.DB.Close()
	}
	if c.Tables != nil {
		c.Tables.Close()
		if c.tablesTmp != "" {
			_ = os.RemoveAll(c.tablesTmp)
		}
	}
	return err
}

// caller is who a request comes from: the owner (owner token) or an agent (its core key).
func (c *Core) caller(r *http.Request) Caller {
	who := callerOf(r, c.owner, c.keys, c.DB)
	if who == (Caller{}) && c.ingress != nil {
		// An ingress key works only while its worker is awake: asleep or booting (an old key until the
		// new boot replaces it), it is dead.
		if m := bearer.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
			// The key is looked up again once the worker is seen awake: a key from an earlier boot
			// is gone by then (each boot replaces it before it is awake), so state and key agree.
			if name, ok := c.ingress.Capability(m[1]); ok && c.Broker != nil && c.Broker.o.Services.State(name).State == "awake" {
				if again, ok := c.ingress.Capability(m[1]); ok && again == name {
					who = Caller{Ingress: name}
				}
			}
		}
	}
	return who
}

func marshalCompact(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func writeJSONBody(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(marshalCompact(v))
}

func errBody(code, msg string) map[string]any {
	return map[string]any{"error": map[string]string{"code": code, "message": msg}}
}

// fleetAgentView is a fleet agent with the office's state for it, as /api/fleet serves it.
type fleetAgentView struct {
	FleetAgent
	Office *OfficeState `json:"office"`
	// From the agent's hooks: the tool it is running now. nil until it posts one.
	Live *Live `json:"live"`
	// Its swarm messages: unread, and received and sent in the last day. Counts only.
	Messages BusCounts `json:"messages"`
	// Shared-space locks it holds (count only: paths can name clients).
	Locks int `json:"locks"`
}

type gatewayView struct {
	Login            llm.LoginState            `json:"login"`
	PlanLimitedUntil *string                   `json:"planLimitedUntil"`
	ManageUsageURL   string                    `json:"manageUsageUrl"`
	TermsURL         string                    `json:"termsUrl"`
	DocsURL          string                    `json:"docsUrl"`
	Inflight         int                       `json:"inflight"`
	Queued           int                       `json:"queued"`
	Concurrency      int                       `json:"concurrency"`
	Usage            map[string]llm.AgentUsage `json:"usage"`
	Active           map[string]int            `json:"active"`
}

type fleetView struct {
	PolledAt *string          `json:"polledAt"`
	Units    []FleetUnit      `json:"units"`
	Agents   []fleetAgentView `json:"agents"`
	Now      int64            `json:"now"`
	Robot    RobotState       `json:"robot"`
	Gateway  gatewayView      `json:"gateway"`
}

// instanceView is the instance's look: the page's window.STORMO and /api/instance.
type instanceView struct {
	Name   string                         `json:"name"`
	Org    string                         `json:"org"`
	Slug   string                         `json:"slug"`
	Clocks []instance.Clock               `json:"clocks"`
	Units  map[string]instance.OfficeUnit `json:"units"`
	// Storeys, ground floor first: the unit ids on each ([] for one floor with every unit).
	Floors [][]string `json:"floors"`
}

type coreInstance struct {
	Root string `json:"root"`
	Name string `json:"name"`
	Org  string `json:"org"`
	Slug string `json:"slug"`
}

// coreView is /api/core: the running core's identity.
type coreView struct {
	Service   string       `json:"service"`
	Version   string       `json:"version"`
	API       int          `json:"api"`
	PID       int          `json:"pid"`
	Exe       string       `json:"exe"`
	Port      int          `json:"port"`
	StartedAt string       `json:"startedAt"`
	Instance  coreInstance `json:"instance"`
	// Listen is the listener beyond loopback ("host:port"), TLS whether it serves TLS.
	Listen string `json:"listen,omitempty"`
	TLS    bool   `json:"tls,omitempty"`
}

// StartCore listens on 127.0.0.1 (and o.Bridge) and serves until Close.
func StartCore(o CoreOptions) (*Core, error) {
	inst := o.Inst
	g := o.Gateway
	if g.Auth == nil {
		g.Auth = llm.NewChatGPTAuth(llm.AuthOptions{Paths: llm.Paths(AuthDir(inst.Root))})
	}
	keys := o.Keys
	if keys == nil {
		keys = NewAgentKeys(secrets.Path(inst.Root))
	}
	if g.Keys == nil {
		g.Keys = keys
	}
	db, ownDB := o.DB, false
	if db == nil {
		var err error
		if db, err = OpenDB(DBPath(inst.Root)); err != nil {
			return nil, err
		}
		ownDB = true
	}
	owner := o.OwnerToken
	if owner == "" {
		var err error
		if owner, err = EnsureOwnerToken(inst.Root); err != nil {
			if ownDB {
				db.Close()
			}
			return nil, err
		}
	}
	monitor := NewMonitor(db, keys, Scrubber(learning.NewScrubber(inst)))
	if g.Concurrency == 0 {
		g.Concurrency = llmConcurrency(inst, os.Getenv)
	}
	def := llm.NewGateway(g)
	names, gws := []string{instance.DefaultChatGPT}, []*llm.Gateway{def}
	for _, c := range inst.Connections {
		if c.Kind == instance.KindChatGPT && c.Name != instance.DefaultChatGPT {
			o := g
			o.Auth = llm.NewChatGPTAuth(llm.AuthOptions{Paths: ChatGPTPaths(inst.Root, c.Name)})
			names, gws = append(names, c.Name), append(gws, llm.NewGateway(o))
		}
	}
	gateway := llm.NewGateways(instance.DefaultChatGPT, g.Keys, connectionRoute(inst), names, gws)
	fleet := o.Fleet
	startedFleet := false
	if fleet == nil && !o.NoFleet {
		fleet = NewFleet(FleetOptions{Inst: inst}).Start()
		startedFleet = true
	}
	// The office simulation runs here, once, so every viewer plays back the same thing.
	office := NewOffice(nil)
	var wasUp sync.Map // agent id → it was running or starting at the last tick
	officeTick := func() {
		if fleet == nil {
			return
		}
		for _, e := range fleet.TakeNapEvents() {
			office.NoteNap(e)
		}
		agents := []OfficeAgent{}
		for _, a := range fleet.Snapshot().Agents {
			up := a.State == "running" || a.State == "starting"
			if prev, ok := wasUp.Swap(a.ID, up); ok && prev.(bool) && !up {
				monitor.Forget(a.ID) // it stopped: its open tool calls will never finish
			}
			live := monitor.Live(a.ID)
			agents = append(agents, OfficeAgent{ID: a.ID, State: a.State, Activity: a.Activity, Busy: live != nil && live.Running > 0})
		}
		office.Tick(agents, gateway.Status().Active, time.Now().UnixMilli())
	}
	busy := func(a FleetAgent) bool {
		l := monitor.Live(a.ID)
		return l != nil && l.Running > 0 ||
			a.Activity != nil && (a.Activity.ActiveAgents > 0 || a.Activity.GatewayBusy || len(a.Activity.RunningJobs) > 0) ||
			gateway.Status().Active[a.ID] > 0
	}
	links := NewLinkHub(db)
	if fleet != nil {
		fleet.SetLinks(links)
	}
	// files the core keeps for agents that cannot take them in (a WhatsApp video), as relay:<id>
	relay := NewRelay(filepath.Join(CoreDir(inst.Root), "relay"), nil)
	bo := BusOptions{DB: db, Roster: o.Roster, Wake: o.Wake, Mirror: o.Mirror, Hold: sessionHold(monitor, fleet), Relay: relay}
	if bo.Roster == nil {
		bo.Roster = func() []BusAgent {
			out := []BusAgent{}
			if fleet == nil {
				return out
			}
			for _, a := range fleet.Snapshot().Agents {
				out = append(out, BusAgent{ID: a.ID, Unit: a.Unit, Engine: a.Engine, Running: a.State == "running", Busy: busy(a), Endpoint: a.Endpoint})
			}
			return out
		}
	}
	if bo.Wake == nil && fleet != nil {
		// Over the agent's link when it has one (wherever it runs), else its local API port.
		direct := EngineWake(inst, fleet.APIKey, nil)
		bo.Wake = func(ctx context.Context, a BusAgent, input, session, idempotency string) error {
			if links.Connected(a.ID) {
				return links.Command(ctx, a.ID, link.TypeWake, link.Wake{Input: input, Session: session, Idempotency: idempotency})
			}
			return direct(ctx, a, input, session, idempotency)
		}
	}
	if bo.Mirror == nil && !o.NoMirror {
		bo.Mirror = SlackMirror(inst, nil)
	}
	if bo.Endorsed == nil {
		// the sender's own runtime, with the owner's key: what an agent's scripts never hold
		bo.Endorsed = func(ctx context.Context, agent, session string, message int64, at time.Time) (bool, string, error) {
			conv, err := local.Conversations(inst, agent)
			if err != nil {
				return false, "", err
			}
			en, ok := conv.(engine.Endorsements)
			if !ok {
				return false, "", engine.ErrUnsupported
			}
			return en.EndorsedSend(ctx, session, message, at)
		}
	}
	bus := NewBus(bo)
	wroot := o.WorkdirRoot
	if wroot == "" {
		wroot = shared.LocalDir(inst.Root)
	}
	workdir := NewWorkdir(WorkdirOptions{Root: wroot, DB: db, Monitor: monitor, Roster: bo.Roster,
		Units: func() []string { return manifest.UnitIDs(inst.Root) }})
	runners := NewLinkHub(db)
	ingress := NewIngressKeys()
	var coreURL atomic.Value // set once the core listens; the ingress worker boots only then
	broker := NewBroker(BrokerOptions{Inst: inst, DB: db, Runners: runners, Scrub: Scrubber(learning.NewScrubber(inst)),
		Grants: o.CapabilityGrants, Container: o.Container, Services: o.Services, Image: o.CapabilityImage, Workdir: workdir, Notify: bus.Notify,
		JobsDir: o.CapabilityJobs, Now: o.CapabilityNow, Ingress: ingress, KeepEvery: o.CapabilityKeepEvery, Relay: relay,
		CoreURL: func() string {
			u, _ := coreURL.Load().(string)
			return u
		},
		Secret: func(name string) (string, bool) {
			f, err := secrets.Load(secrets.Path(inst.Root))
			if err != nil {
				return "", false
			}
			return secrets.SharedValue(f, name)
		}})
	broker.Recover() // before anything is served: a job of this run is never taken for a leftover
	var c *Core
	tablesPath, tablesTmp := o.TablesPath, ""
	if tablesPath == "" {
		tablesPath = TablesPath(inst.Root)
		if !ownDB {
			dir, err := os.MkdirTemp("", "stormo-tables-")
			if err != nil {
				return nil, err
			}
			tablesPath, tablesTmp = filepath.Join(dir, "tables.db"), dir
		}
	}
	tables, err := OpenTables(TablesOptions{Path: tablesPath, Root: inst.Root, SecretPrefix: inst.Names.Secret,
		Notify: func(agent, subject, body string) {
			if err := bus.Notify(agent, subject, body, nil); err != nil {
				log.Printf("tables: telling %s: %v", agent, err)
			}
		},
		Apply: ApplyToAgentYAML(inst)})
	if err != nil {
		if ownDB {
			db.Close()
		}
		return nil, err
	}
	tables.Refresh(true)
	mcp := NewMCP(keys, BusTools(bus), WorkdirTools(workdir), CapabilityTools(broker), WhatsAppTools(func() *Core { return c }), TableTools(tables), AgentTools(func() *Fleet { return fleet }, broker))
	mcp.Guard = func(tool string, call ToolCall) error {
		if c.Returns == nil {
			return nil
		}
		return c.Returns.guard(tool, call)
	}
	deps := o.LearnDeps
	if deps.NapNow == nil {
		// A nap now: the agent's sidecar takes it over the link, else `docker compose exec` locally.
		deps.NapNow = func(id string) error {
			if links.Connected(id) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				return links.Command(ctx, id, link.TypeNap, link.Nap{Reason: "learn"})
			}
			return local.NapNow(inst, id)
		}
	}
	learner := NewLearner(LearnerOptions{Inst: inst, DB: db, Roster: bo.Roster, Deps: deps, Gateways: gateway})
	c = &Core{Gateway: def, Gateways: gateway, Fleet: fleet, Office: office, DB: db, Monitor: monitor, Bus: bus, Workdir: workdir, Learner: learner, MCP: mcp, Links: links, Runners: runners, Broker: broker,
		Relay: relay, inst: inst, keys: keys, owner: owner, loopbackTrust: inst.CoreLoopbackTrust, ownDB: ownDB, Tables: tables, tablesTmp: tablesTmp, stop: make(chan struct{}), ingress: ingress, conversations: o.Conversations}
	if c.contactSecret, err = contacts.Secret(filepath.Join(CoreDir(inst.Root), "contacts.secret")); err != nil {
		log.Printf("contacts: the secret could not be kept (%v): guest names change at the next start", err)
	}
	c.contacts = contacts.Watch(inst.Root, func(err error) {
		log.Printf("contacts: %v; the last good list stays in use", err)
		_ = db.RaiseFinding("core", "contacts_invalid", "medium", err.Error(), time.Now().UnixMilli())
	})
	// the return paths: a request from a person's conversation brings its outcome back there
	c.Returns = NewReturns(ReturnsOptions{DB: db, Bus: bus,
		Settings: func(agent string) *manifest.Returns {
			a, err := manifest.Load(inst.Root, agent, inst.Names.Secret)
			if err != nil {
				return nil
			}
			return a.Returns
		},
		Requester: func(agent, chat, name, number string) string {
			n := c.whatsappNames(agent)
			if !n.On || name == "" && number == "" {
				return name
			}
			return n.Requester(chat, name, number)
		},
		Mode:    func() string { return inst.CoreReturns },
		Channel: func(agent string) (engine.ChannelTurns, error) { return local.ChannelTurns(inst, agent) },
		Poster: func(agent string) (ReturnPoster, error) {
			c.whatsapp.Lock()
			defer c.whatsapp.Unlock()
			if conn := c.whatsapp.clients[agent]; conn != nil {
				return conn, nil
			}
			return nil, fmt.Errorf("%s has no WhatsApp connection on this core", agent)
		}})
	go bus.Run(c.stop, 5*time.Second)
	go c.Returns.Run(c.stop, 5*time.Second)
	go workdir.Run(c.stop, 5*time.Second)
	if inst.CoreStorage != "" && o.WorkdirRoot == "" {
		m := &Mirror{Dir: wroot, URI: inst.CoreStorage, Region: inst.Aws.Region, CLI: aws.Exec}
		if m.Region == instance.Unset {
			m.Region = ""
		}
		go m.Run(c.stop, 5*time.Minute)
	}
	go learner.Run(c.stop, time.Minute)
	go links.WatchLost(c.stop, time.Minute, 10*time.Minute)
	go broker.Run(c.stop)
	go relay.Run(c.stop, time.Hour)
	c.lifecycle = o.Lifecycle
	if c.lifecycle.Local == nil || c.lifecycle.Remote == nil {
		def := defaultLifecycle(inst, learner.o.Deps.Restart)
		if c.lifecycle.Local == nil {
			c.lifecycle.Local = def.Local
		}
		if c.lifecycle.Remote == nil {
			c.lifecycle.Remote = def.Remote
		}
	}
	go func() {
		office := time.NewTicker(time.Second)
		prune := time.NewTicker(time.Hour)
		minute := time.NewTicker(time.Minute)
		defer office.Stop()
		defer prune.Stop()
		defer minute.Stop()
		_ = monitor.Prune()
		for {
			select {
			case <-c.stop:
				if startedFleet {
					fleet.Stop()
				}
				return
			case <-office.C:
				officeTick()
			case <-minute.C:
				c.PruneDeviceTurns() // finished replies leave memory on time, traffic or not
				tables.Tick()        // definitions changed in agent.yaml, and the hourly snapshot
			case <-prune.C:
				if err := monitor.Prune(); err != nil {
					log.Printf("core.db prune: %v", err)
				}
				if err := bus.Prune(RetainMessages); err != nil {
					log.Printf("core.db prune: %v", err)
				}
				if err := broker.Prune(30 * 24 * time.Hour); err != nil {
					log.Printf("core.db prune: %v", err)
				}
				if ids, err := db.ExpireIdleDevices(time.Duration(inst.CoreDevicesIdleDays)*24*time.Hour, time.Now()); err != nil {
					log.Printf("core.db prune: %v", err)
				} else {
					for _, id := range ids {
						db.Audit("core", "device.revoke", id, "idle")
					}
				}
			}
		}
	}()

	index := strings.ReplaceAll(indexHTML, "{{name}}", htmlEscaper.Replace(inst.Name))
	clocks := inst.Clocks
	if clocks == nil {
		clocks = []instance.Clock{}
	}
	units := inst.OfficeUnits
	if units == nil {
		units = map[string]instance.OfficeUnit{}
	}
	// The instance's look, for the page (window.STORMO) and other clients (/api/instance).
	floors := inst.OfficeFloors
	if floors == nil {
		floors = [][]string{}
	}
	look := instanceView{inst.Name, inst.Org, inst.Slug, clocks, units, floors}
	cfg := marshalCompact(look)
	index = strings.Replace(index, "{{instance}}", strings.ReplaceAll(string(cfg), "<", `<`), 1)
	startedAt := time.Now().UTC().Format(time.RFC3339)

	handler := func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("core error: %v", rec)
				writeJSONBody(w, 500, errBody("core_internal", "internal error"))
			}
		}()
		path := r.URL.Path
		get := r.Method == http.MethodGet
		who := c.caller(r)
		if need, ok := c.needs(r, who); !ok {
			if who.Owner {
				writeJSONBody(w, 403, errBody("forbidden", "this needs the "+need.String()+" scope"))
			} else {
				writeJSONBody(w, 401, errBody("unauthorized", "a token is required (Authorization: Bearer …)"))
			}
			return
		}
		if c.handleAdmin(w, r, who) {
			return
		}
		if !inst.CoreWebUI && (path == "/" || path == "/review" || uiFiles[path].body != nil) {
			writeJSONBody(w, 404, errBody("not_found", "the browser view is off: use the Stormo app, or set core.web_ui: true in stormo.yaml"))
			return
		}
		switch {
		case get && path == "/health":
			s := gateway.Status()
			writeJSONBody(w, 200, map[string]any{"status": "ok", "service": "swarm-core", "login": s.Login, "planLimitedUntil": s.PlanLimitedUntil,
				"version": version.String(), "api": version.API})
			return
		case strings.HasPrefix(path, "/api/ingress/"):
			c.handleIngress(w, r, who, bo.Roster)
			return
		case path == "/api/devices" || strings.HasPrefix(path, "/api/devices/"):
			c.handleDevices(w, r, who)
			return
		case path == "/api/tables" || strings.HasPrefix(path, "/api/tables/"):
			c.handleTables(w, r, who)
			return
		case get && path == "/api/core":
			// Which binary and which instance this core is, for clients deciding whether to attach.
			// Host paths never reach agent containers (bridge listeners serve no /api); beyond
			// loopback it takes a read token.
			v := coreView{Service: "swarm-core", Version: version.String(), API: version.API, PID: os.Getpid(), Exe: version.Exe(), Port: c.Addr.Port,
				StartedAt: startedAt, Instance: coreInstance{inst.Root, inst.Name, inst.Org, inst.Slug}, TLS: c.PublicTLS}
			if c.Public != nil {
				v.Listen = c.Public.String()
			}
			writeJSONBody(w, 200, v)
			return
		case get && path == "/api/instance":
			writeJSONBody(w, 200, look)
			return
		case get && path == "/api/gateway/models":
			// A ChatGPT connection's plan catalog, fetched now if the cached one is stale.
			name := r.URL.Query().Get("connection")
			if name == "" {
				name = instance.DefaultChatGPT
			}
			writeJSONBody(w, 200, map[string]any{"connection": name, "models": gateway.Get(name).Models(r.Context())})
			return
		case get && path == "/api/gateway":
			// Loopback only (bridge listeners never route /api); no secrets in it.
			writeJSONBody(w, 200, gateway.Status())
			return
		case get && path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(index))
			return
		case get && path == "/api/fleet":
			// No account email: the office shows plan state, not who signed in.
			s := gateway.Status()
			officeTick()
			fs := FleetSnapshot{Units: []FleetUnit{}, Agents: []FleetAgent{}}
			if fleet != nil {
				fs = fleet.Snapshot()
			}
			view := fleetView{PolledAt: fs.PolledAt, Units: fs.Units, Agents: []fleetAgentView{}, Now: time.Now().UnixMilli(), Robot: office.Robot(),
				Gateway: gatewayView{s.Login, s.PlanLimitedUntil, s.ManageUsageURL, s.TermsURL, s.DocsURL, s.Inflight, s.Queued, s.Concurrency, s.Usage, s.Active}}
			counts, _ := bus.Counts()
			locks := workdir.LockCounts()
			for _, a := range fs.Agents {
				view.Agents = append(view.Agents, fleetAgentView{a, office.State(a.ID), monitor.Live(a.ID), counts[a.ID], locks[a.ID]})
			}
			writeJSONBody(w, 200, view)
			return
		case strings.HasPrefix(path, "/ingest/"):
			monitor.Handle(w, r)
			return
		case path == "/mcp":
			mcp.Handle(w, r)
			return
		case path == link.Path:
			if who.Agent == "" {
				writeJSONBody(w, 401, errBody("unauthorized", "the link takes an agent's core key"))
				return
			}
			links.Handle(w, r, who.Agent)
			return
		case get && path == "/review":
			// The page holds no data: it reads the owner token from its URL fragment and asks /api/review.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = w.Write([]byte(strings.ReplaceAll(reviewHTML, "{{name}}", htmlEscaper.Replace(inst.Name))))
			return
		case whatsappPath.MatchString(path):
			if m := whatsappPath.FindStringSubmatch(path); m[2] != "" {
				c.handleWhatsAppGroups(w, r, m[1])
			} else {
				c.handleWhatsApp(w, r, m[1])
			}
			return
		case slackDirectoryPath.MatchString(path):
			m := slackDirectoryPath.FindStringSubmatch(path)
			c.handleSlackDirectory(w, r, m[1], m[2] == "/dm")
			return
		case runtimeLearningPath.MatchString(path):
			c.handleRuntimeLearning(w, r, runtimeLearningPath.FindStringSubmatch(path)[1], bo.Roster)
			return
		case path == "/api/review":
			c.handleReview(w, r, bo.Roster)
			return
		case path == "/api/review/original":
			c.handleReviewOriginal(w, r)
			return
		case r.Method == http.MethodPost && lifecyclePath.MatchString(path):
			m := lifecyclePath.FindStringSubmatch(path)
			c.handleLifecycle(w, r, who, m[1], m[2], bo.Roster)
			return
		case get && path == "/api/capabilities":
			v, err := broker.View(manifest.AgentIDs(inst.Root))
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read capabilities"))
				return
			}
			writeJSONBody(w, 200, v)
			return
		case capJobPath.MatchString(path) && (get || r.Method == http.MethodPost):
			// One job for the owner (GET), or the owner's cancel (POST …/cancel).
			m := capJobPath.FindStringSubmatch(path)
			id, _ := strconv.ParseInt(m[1], 10, 64)
			var j *JobView
			var err error
			switch {
			case get && m[2] == "":
				j, err = broker.OwnerJob(id)
			case r.Method == http.MethodPost && m[2] == "/cancel":
				j, err = broker.CancelAsOwner(id, who.Actor())
			default:
				writeJSONBody(w, 405, errBody("method", "GET a job, POST …/cancel"))
				return
			}
			if err != nil {
				var te ToolError
				if errors.As(err, &te) {
					writeJSONBody(w, 404, errBody("not_found", err.Error()))
				} else {
					writeJSONBody(w, 500, errBody("core_internal", "could not read the job"))
				}
				return
			}
			writeJSONBody(w, 200, j)
			return
		case r.Method == http.MethodPost && capUploadPath.MatchString(path):
			// An agent's file for its own waiting job, streamed into the job's folder.
			if who.Agent == "" {
				writeJSONBody(w, 401, errBody("unauthorized", "an agent's core key uploads to its own job"))
				return
			}
			id, _ := strconv.ParseInt(capUploadPath.FindStringSubmatch(path)[1], 10, 64)
			j, err := broker.Upload(who.Agent, id, r.URL.Query().Get("name"), r.Body, r.ContentLength)
			if err != nil {
				code := 500
				var te ToolError
				if errors.As(err, &te) {
					code = 409
				}
				writeJSONBody(w, code, errBody("refused", err.Error()))
				return
			}
			writeJSONBody(w, 200, j)
			return
		case r.Method == http.MethodPost && capabilityPath.MatchString(path):
			m := capabilityPath.FindStringSubmatch(path)
			var st link.ServiceState
			var err error
			if m[2] == "wake" {
				st, err = broker.Wake(m[1])
			} else {
				st, err = broker.Sleep(m[1])
			}
			c.DB.Audit(who.Actor(), "cap."+m[2], m[1], errString(err))
			if err != nil {
				writeJSONBody(w, 409, errBody("refused", err.Error()))
				return
			}
			writeJSONBody(w, 200, map[string]any{"capability": m[1], "service": st})
			return
		case get && path == "/api/capabilities/jobs":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			jobs, err := broker.Jobs(limit)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read jobs"))
				return
			}
			writeJSONBody(w, 200, map[string]any{"jobs": jobs})
			return
		case get && path == "/api/placements":
			writeJSONBody(w, 200, map[string]any{"placements": c.placements()})
			return
		case path == link.RunnerPath:
			c.handleRunner(w, r, who)
			return
		case strings.HasPrefix(path, "/api/sync/"):
			c.handleSync(w, r, who, bo.Roster)
			return
		case get && path == "/api/learning":
			// Schedule and counts per agent: no lesson text, so no key.
			v, err := learner.View(10)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read learning cycles"))
				return
			}
			writeJSONBody(w, 200, v)
			return
		case r.Method == http.MethodPost && path == "/api/learn":
			// Writes agents' learnings in the working tree: the owner only.
			if !c.caller(r).Owner {
				writeJSONBody(w, 401, errBody("unauthorized", "the owner token is required"))
				return
			}
			var req struct {
				Agents []string `json:"agents"`
				Force  bool     `json:"force"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && err != io.EOF {
				writeJSONBody(w, 400, errBody("bad_request", "body is {agents, force}"))
				return
			}
			id, err := learner.Start("manual", req.Agents, req.Force)
			if errors.Is(err, ErrCycleRunning) {
				writeJSONBody(w, 409, errBody("conflict", err.Error()))
				return
			}
			if err != nil {
				writeJSONBody(w, 400, errBody("bad_request", err.Error()))
				return
			}
			c.DB.Audit(who.Actor(), "learn.start", strings.Join(req.Agents, " "), fmt.Sprintf("cycle=%d force=%v", id, req.Force))
			writeJSONBody(w, 202, map[string]any{"cycle": id})
			return
		case get && path == "/api/workdir":
			// File names can name clients: the owner only.
			if !c.caller(r).Owner {
				writeJSONBody(w, 401, errBody("unauthorized", "the owner token is required"))
				return
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			v, err := workdir.Owner(limit)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read the workdir"))
				return
			}
			writeJSONBody(w, 200, v)
			return
		case get && strings.HasPrefix(path, "/api/workdir/"):
			// File names and contents can name clients: the owner only.
			if !c.caller(r).Owner {
				writeJSONBody(w, 401, errBody("unauthorized", "the owner token is required"))
				return
			}
			p := r.URL.Query().Get("path")
			var v any
			var err error
			switch path {
			case "/api/workdir/layers":
				v = map[string]any{"layers": workdir.Layers()}
			case "/api/workdir/ls":
				var es []Entry
				if es, err = workdir.Ls(Owner, p); err == nil {
					v = map[string]any{"path": p, "entries": es}
				}
			case "/api/workdir/info":
				v, err = workdir.Info(Owner, p)
			case "/api/workdir/file":
				v, err = workdir.Read(Owner, p)
			default:
				writeJSONBody(w, 404, errBody("not_found", "no such route"))
				return
			}
			var te ToolError
			if errors.As(err, &te) {
				writeJSONBody(w, 400, errBody("bad_request", te.Error()))
				return
			}
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read the workdir"))
				return
			}
			writeJSONBody(w, 200, v)
			return
		case path == "/api/returns":
			// the return paths' diagnostics: the owner only
			if !c.caller(r).Owner {
				writeJSONBody(w, 401, errBody("unauthorized", "the owner token is required"))
				return
			}
			if get && path == "/api/returns" {
				limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
				rows, err := c.Returns.List(r.URL.Query().Get("agent"), limit)
				if err != nil {
					writeJSONBody(w, 500, errBody("core_internal", "could not read the returns"))
					return
				}
				writeJSONBody(w, 200, map[string]any{"returns": rows})
				return
			}
			writeJSONBody(w, 404, errBody("not_found", "GET /api/returns"))
			return
		case get && (path == "/api/messages" || path == "/api/findings"):
			// Bodies, subjects and evidence can hold client data: the owner only.
			if !c.caller(r).Owner {
				writeJSONBody(w, 401, errBody("unauthorized", "the owner token is required"))
				return
			}
			q := r.URL.Query()
			limit, _ := strconv.Atoi(q.Get("limit"))
			if path == "/api/messages" {
				threads, err := bus.Threads(q.Get("agent"), limit, true)
				if err != nil {
					writeJSONBody(w, 500, errBody("core_internal", "could not read messages"))
					return
				}
				writeJSONBody(w, 200, map[string]any{"threads": threads})
				return
			}
			if limit <= 0 || limit > 500 {
				limit = 100
			}
			fs, err := db.Findings(q.Get("all") == "1", limit)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read findings"))
				return
			}
			writeJSONBody(w, 200, map[string]any{"findings": fs})
			return
		}
		if get && path == "/api/timeline" {
			// The fleet over time: when each agent was at work, for the last hours (the retention at most).
			hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
			if hours <= 0 {
				hours = 6
			}
			if max := int(RetainActivity / time.Hour); hours > max {
				hours = max
			}
			now := time.Now()
			from := now.Add(-time.Duration(hours) * time.Hour)
			spans, err := monitor.Spans(from)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read the timeline"))
				return
			}
			writeJSONBody(w, 200, map[string]any{"now": now.UnixMilli(), "from": from.UnixMilli(), "gapMs": SpanGap.Milliseconds(), "agents": spans})
			return
		}
		if m := agentPath.FindStringSubmatch(path); m != nil && get {
			// timeline: event, tool and time only (the office's agent page). activity: with sessions
			// and previews, which can hold client data: the owner, or that agent itself.
			private := m[2] == "activity"
			if private {
				who := c.caller(r)
				if !who.Owner && who.Agent != m[1] {
					writeJSONBody(w, 401, errBody("unauthorized", "activity previews need the owner token or the agent's own key"))
					return
				}
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			rows, err := monitor.Timeline(m[1], limit, private)
			if err != nil {
				writeJSONBody(w, 500, errBody("core_internal", "could not read the timeline"))
				return
			}
			writeJSONBody(w, 200, map[string]any{"agent": m[1], "live": monitor.Live(m[1]), "entries": rows})
			return
		}
		if f, ok := uiFiles[path]; ok && get {
			w.Header().Set("Content-Type", f.ct)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(f.body)
			return
		}
		if m := framePath.FindStringSubmatch(path); m != nil && get {
			n, _ := strconv.Atoi(m[2])
			file := inst.FramePath(m[1], n)
			st, err := os.Stat(file)
			if file == "" || err != nil || st.IsDir() || st.Size() > 12<<20 {
				writeJSONBody(w, 404, errBody("not_found", "no such picture"))
				return
			}
			body, err := os.ReadFile(file)
			if err != nil {
				writeJSONBody(w, 404, errBody("not_found", "no such picture"))
				return
			}
			w.Header().Set("Content-Type", http.DetectContentType(body))
			w.Header().Set("Cache-Control", "max-age=300")
			_, _ = w.Write(body)
			return
		}
		if m := avatarPath.FindStringSubmatch(path); m != nil && get {
			file := ""
			if fleet != nil {
				file = fleet.AvatarPath(m[1])
			}
			body, err := os.ReadFile(file)
			if file == "" || err != nil {
				writeJSONBody(w, 404, errBody("not_found", "no avatar"))
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "max-age=300")
			_, _ = w.Write(body)
			return
		}
		if gateway.Handle(w, r) {
			return
		}
		writeJSONBody(w, 404, errBody("not_found", r.Method+" "+path))
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", o.Port))
	if err != nil {
		c.StopOffice()
		return nil, err
	}
	c.Addr = ln.Addr().(*net.TCPAddr)
	coreURL.Store(manifest.CoreAt(c.Addr.Port).URL)
	bridged := func(w http.ResponseWriter, r *http.Request) {
		if !bridgeRoute(r.URL.Path) {
			writeJSONBody(w, 404, errBody("not_found", r.Method+" "+r.URL.Path))
			return
		}
		handler(w, r)
	}
	bridges := []net.Listener{}
	for _, h := range o.Bridge {
		bl, err := net.Listen("tcp", net.JoinHostPort(h, strconv.Itoa(c.Addr.Port)))
		if err != nil {
			for _, l := range append(bridges, ln) {
				l.Close()
			}
			c.StopOffice()
			return nil, fmt.Errorf("core bridge listener %s (SWARM_CORE_BIND): %w", h, err)
		}
		bridges = append(bridges, bl)
		c.Bridges = append(c.Bridges, bl.Addr().(*net.TCPAddr))
	}
	// Streams can sit silent while the model thinks; the gateway enforces its own timeouts.
	c.Server = &http.Server{Handler: http.HandlerFunc(handler), ReadHeaderTimeout: 30 * time.Second}
	serve := func(s *http.Server, l net.Listener) {
		if err := s.Serve(l); err != nil && err != http.ErrServerClosed {
			log.Printf("core server: %v", err)
		}
	}
	go serve(c.Server, ln)
	if inst.CoreListen != "" {
		pl, err := publicListener(inst, c.Addr.Port)
		if err != nil {
			for _, l := range append(bridges, ln) {
				l.Close()
			}
			c.StopOffice()
			return nil, err
		}
		c.Public = pl.Addr().(*net.TCPAddr)
		c.PublicTLS = !inst.CoreTLS.Off
		c.publicServer = &http.Server{Handler: http.HandlerFunc(handler), ReadHeaderTimeout: 30 * time.Second}
		go serve(c.publicServer, pl)
	}
	for _, bl := range bridges {
		b := &http.Server{Handler: http.HandlerFunc(bridged), ReadHeaderTimeout: 30 * time.Second}
		c.bridge = append(c.bridge, b)
		go serve(b, bl)
	}
	c.startWhatsApp()
	return c, nil
}

// connectionRoute is which ChatGPT connection an agent's calls use: its manifest's
// model.local.connection, re-read at most every 30 s.
func connectionRoute(inst *instance.Instance) func(agent string) string {
	var mu sync.Mutex
	cache := map[string]string{}
	at := map[string]time.Time{}
	return func(agent string) string {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := at[agent]; ok && time.Since(t) < 30*time.Second {
			return cache[agent]
		}
		name := ""
		if a, err := manifest.Load(inst.Root, agent, inst.Names.Secret); err == nil && a.Engine.Local != nil {
			name = a.Engine.Local.ConnectionName()
		}
		cache[agent], at[agent] = name, time.Now()
		return name
	}
}

// publicListener is core.listen on the core's port: TLS with the instance's certificate, or plain
// when core.tls is off (instance.Load allows that on a private address only).
func publicListener(inst *instance.Instance, port int) (net.Listener, error) {
	addr := net.JoinHostPort(strings.Trim(inst.CoreListen, "[]"), strconv.Itoa(port))
	if inst.CoreTLS.Off {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("core.listen %s: %w", addr, err)
		}
		return l, nil
	}
	file := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(inst.Root, p)
	}
	cert, err := tls.LoadX509KeyPair(file(inst.CoreTLS.Cert), file(inst.CoreTLS.Key))
	if err != nil {
		return nil, fmt.Errorf("core.tls: %w", err)
	}
	l, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, fmt.Errorf("core.listen %s: %w", addr, err)
	}
	return l, nil
}

// llmConcurrency is how many model calls the gateway runs at once: SWARM_CORE_LLM_CONCURRENCY (an
// operator's override) first, then stormo.yaml's core.llm_concurrency; 0 leaves the gateway's
// default (3).
func llmConcurrency(inst *instance.Instance, getenv func(string) string) int {
	if n, err := strconv.Atoi(getenv("SWARM_CORE_LLM_CONCURRENCY")); err == nil && n > 0 {
		return n
	}
	return inst.CoreLLMConcurrency
}
