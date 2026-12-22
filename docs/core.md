# Stormo core: plan

Status: local first. **Phase 1 (the LLM gateway, on Sign in with ChatGPT) is built** (`pkg/core/`,
`stormo core up|down|status|serve|login|logout`). **The office UI over a polled fleet registry is
built** (`pkg/core/fleet.go`, `pkg/core/ui/`, part of phase 2), and so is `core.db`
(`pkg/core/db.go`). **Phase 3 (activity ingest) is built** (`pkg/core/monitor.go`), and so is
**phase 5 (the message bus over the core's MCP server)** (`pkg/core/bus.go`, `mcp.go`), **phase 4
(the shared workdir: attribution and locks)** (`pkg/core/workdir.go`) and **phase 6 (the learning
cycle)** (`pkg/core/learn.go`). The Phases table
says what each phase has; everything not marked built is design.
AWS comes later and is sketched only where it changes a local decision.

Core is the fleet's control plane. It watches every agent, shows what each one is doing, drives
the learning phase (naps, dream, review queue), checks agents for non-compliance, carries messages
between agents, and owns the shared working directory with attribution and locks. Locally it also
holds the one ChatGPT-subscription login and serves model calls to the other agents.

## Two parts: a service and an agent

| | `swarm-core` **service** | `core` **agent** |
|---|---|---|
| what | deterministic Go process (`pkg/core/`) | a Hermes persona in `units/group` (`agents/core/`) |
| does | gateway, registry, health polling, activity ingest, comms bus, workdir locks, nap/learn scheduling, rule-based compliance checks, web UI | judgement: LLM compliance review of samples, daily fleet digest, triage of findings, talks to people in Slack |
| needs an LLM | only for the review's first pass (§6), through its own gateway or an API connection | yes, through the gateway locally |
| can change production | never | never (alerts and suggests the `swarm` command; the owner runs it) |

The service is useful without the agent; the agent is just another client of the service's MCP
tools, with more permissions (fleet-wide reads, nap triggers). Build the service first.

## Local topology

```
 host (macOS with OrbStack / Docker Desktop, or Linux)             gitignored
 ┌──────────────────────────────────────────────┐
 │ swarm-core  (go,  127.0.0.1:18600)           │  .swarm/core/  core.db, auth/chatgpt.json,
 │  /v1/*      LLM gateway (ChatGPT plan)       │                agent-keys, core.log, pid
 │  /mcp       comms + workdir + fleet tools    │  workdir/      shared files (all agents)
 │  /ingest/*  Hermes outbound hook events      │
 │  /api/*     UI + CLI JSON API, /events SSE   │
 │  /          web UI                           │
 └───────▲──────────────────────────────────────┘
         │ http://host.docker.internal:18600   (on Linux via the docker0 bridge listener)
 ┌───────┴─────────────┐  ┌─────────────────────┐
 │ swarm-atlas         │  │ swarm-<agent> …     │   one compose project per agent (unchanged)
 │  agent  :8642 → 18642│  │                     │   + /workdir bind mount
 │  nap  (trigger :8650)│  │                     │   + mcp_servers.core, hooks.outbound → core
 └─────────────────────┘  └─────────────────────┘
```

Why a host process and not a container:
- it drives the local lifecycle exactly like the `swarm` CLI does (`pkg/ops`: compose, `NapNow`,
  `learn`), with no Docker socket mounted into anything;
- it reads `secrets.local.yaml` directly, so per-agent keys need no rendered copy;
- containers reach a loopback-bound host port through `host.docker.internal` on OrbStack and
  Docker Desktop. Docker Engine on Linux resolves that name (the agent's
  `extra_hosts: host.docker.internal:host-gateway`) to the docker0 bridge address, which loopback
  never sees, so on Linux the core also listens on docker0's IPv4, same port (`pkg/core/bridge.go`).
  That bridge listener serves only `/v1/*` (each call keyed by `SWARM_CORE_KEY`) and `/health`; the
  office, `/api/*` and avatars stay on loopback. `SWARM_CORE_BIND` overrides the addresses
  (comma-separated, e.g. a custom `host-gateway-ip` in daemon.json or a rootless setup) and `none`
  turns the listener off. A host firewall (ufw, firewalld) must let the Docker networks reach
  that port. It serves what agents call, each keyed or signed per agent: `/v1/*`, `/mcp`,
  `/ingest/*`, and `/health`.

**Lifecycle rule.** Core starts, stops, restarts and moves agents only through `pkg/ops`
(`start`, `stop`, `restart`, `handoff`), never raw `docker compose up` or ECS `update-service`.
Those paths carry the one-place guard (`GuardStart` in `pkg/place`): an agent has one Slack
app used locally and on ECS, and runs in exactly one place at a time, since two Socket Mode
connections would split its events. Remote start/stop always goes through `OpsDeps.confirm`,
which in core asks the owner; core never answers it on the owner's behalf. Status reads use
`localSide` / `remoteSide` from `pkg/place`. Nap triggers (`napNow`) exec into a running
sidecar and start nothing, so they are outside the rule.

On AWS (later) the same code runs as an ECS service; only the lifecycle backend changes to the
`remote` branch of `pkg/ops`, and the gateway is switched off (see Phase 1, scope).

**Several instances, several cores.** Each instance's core has its own port: `SWARM_CORE_PORT`,
else `core.port` in stormo.yaml, else the one it picked before (`.swarm/core/port`), else the first
port from 18600 that no other instance on the host claims, that no other instance's core answers
on and that is free. Claims live in `~/.stormo/instances/<id>.json` (`STORMO_HOME` moves it); one
whose instance is gone is dropped. Agents are built against their instance's port, and new agent
ports skip every other instance's `.swarm/ports.json`. Compose projects stay `swarm-<agent id>`:
a command on an agent whose containers another instance created is refused, so two instances on
one host need different agent ids.

**The agent link (built, docs/remote-core.md §1a, §4).** Each agent's `nap` sidecar dials its core
at `/link` (a WebSocket, the agent's core key) and keeps it up: status every 10 s from the agent's
own engine API (so the core sees agents it cannot reach, wherever they run), wake runs and naps
down. The sidecar also runs a relay on `:18690` that the engine's hooks, MCP calls and the workdir
helper use instead of the core: it forwards them, holds hook deliveries and `msg_send` calls in a
bounded spool of its own (`SWARM_LINK_DIR`, never under the home) while the core is away and
delivers them in order when it is back, and fails other MCP calls fast. The model gateway is
called directly; Hermes falls back on its own. The sidecar gets only its core key and the agent's
engine API key (`agents/<id>/data/link.env`), never the agent's other secrets. The core prefers
the link for status, wakes and naps, and falls back to compose and the local API port without
one; a link gone for 10 minutes is a `link_lost` finding. `/api/fleet` shows each agent's `link`.

**Lifecycle and runners (built, docs/remote-core.md §6a).** The core starts, stops and restarts
agents for any client (`POST /api/agents/<id>/start|stop|restart`, operate scope, audited) in a
placement: `local` (compose on the core's host), `remote` (ECS through the AWS CLI with the core's
credentials; the exact plan comes back as 428 until the caller confirms it), or a `runner`
placement declared in stormo.yaml (`placements: {vps: {kind: runner}}`), served by `stormo runner
vps` on that host with `SWARM_CORE_URL` and an operate token (`STORMO_RUNNER_TOKEN`). The runner
dials the core (`/runner`) and carries out orders with its own checkout, as `stormo start` would
there; agents it starts are built for the placement (its `core.urls.<name>`, no ChatGPT gateway).
On ECS, an agent on its core links when the instance names a core for it (`core.urls.remote`):
the task definition gives the nap sidecar its core URL and, from Secrets Manager, only its core key
and engine API key, and `secrets push` then sends the agent's `SWARM_CORE_KEY`.

**Shared space across machines (built, docs/remote-core.md §5).** The core's workdir is the source
of truth. A runner keeps its host's `workdir/` in step with it (`/api/sync/<layer>`, its operate
token, every 15 s): only group and the units of the agents its placement runs. Per file, the side
that changed since they last agreed wins; when both changed, the core's version stays and the
host's comes back as `<name>.conflict-<placement>-<time><ext>` on both. A write lands only if the
file is still what the runner last saw, and never under a hard or temp lock of an agent outside
the placement. Synced changes are attributed by the core's scan, with the agents' `fs_note`
claims, like terminal writes. `core.storage: s3://bucket/prefix` mirrors the workdir to S3: pulled
when the core starts, pushed every 5 minutes and when it stops, with deletions only after a
successful pull. On ECS the agents keep sharing EFS directly.

**Capabilities (built; docs/capabilities.md).** Heavy or shared calls an instance declares
(`capabilities:` in stormo.yaml, from a bundled template or its own) and grants per agent
(`capabilities: [audio.transcribe]` in agent.yaml; `stormo check` refuses an undeclared one). Agents
explore them with `cap_list` and `cap_describe` (docs, input schema, examples; never wakes a worker),
queue jobs with `cap_start` (a `[CORE NOTICE]` bus message wakes them when it ends) or wait up to 45 s
with `cap_run`, and follow or stop them with `cap_status`, `cap_jobs`, `cap_cancel`. The core queues
jobs in core.db, keeps each capability to its `concurrency`, and runs them through a worker that is
never the core itself: `http` POSTs `{job, agent, input}` with headers whose `${NAME}` come from the
core's secrets; `container` runs `docker run --rm -i` per job; `service` boots a long-lived container
on the first job and puts it to sleep after `idle_minutes` (the owner wakes or sleeps one with
`stormo capability wake|sleep`). Containers run with no capabilities and no new privileges, here or on
a runner placement, which fills secrets from its own file. Workers on this host take files from the
agent's own layers and write files back into them, attributed to the agent. Jobs that were running
when the core stopped fail; jobs are kept 30 days. The owner sees the registry, worker states,
grants, queue, this month's spend per agent (`cost_usd` per job that did not fail) and the latest
jobs with scrubbed previews (`GET /api/capabilities`, `/api/capabilities/jobs`, `stormo capability
list|jobs`, the app's Capabilities page); one job's detail carries its output too, scrubbed and cut
at 64 KB (`/api/capabilities/jobs/<id>`), and the owner may cancel any job. Declaring, changing and
removing capabilities (`stormo capability set|remove`, the app) edits stormo.yaml, checked whole
before it is written; the core loads it at its next restart. Every start, cancel, wake and sleep is
audited.

**The roster** (`agent_list`, `pkg/core/roster.go`, 2026-12-12): who the swarm's agents are, so an agent sees who already covers something before building its own watch and whom to ask or hand a dated check to: each agent's id, name, unit and role as its owner wrote them in agent.yaml, whether it runs, its channel kinds and the capabilities granted to it, the caller marked `you`; `unit` filters. Never jobs, prompts, conversations, endpoints or chat ids: what an agent learns about a colleague is what the owner published. A read (`messaging.ReadOnlyCoreTool`): a marked run may call it.

`stormo core up` starts it in the background (pid and log in `.swarm/core/`), `stormo core down`
stops it, `stormo core serve` runs it in the foreground. A core stopped by SIGTERM or SIGINT logs
`swarm core stopping (signal terminated|interrupt)` first, so a stop, a kill (no line) and a crash
(a panic) read differently in core.log. A launchd plist can come later.

## Identity: one key per agent

Every call into core carries `Authorization: Bearer $SWARM_CORE_KEY`. The value is per agent,
stored under `local.agents.<id>.SWARM_CORE_KEY` in `secrets.local.yaml`; core maps key → agent on
each request (reloading the file when it changes), so the caller's identity comes from the key, never
from a field the agent fills in. One key covers the gateway, MCP, ingest and API.

- `stormo secrets init` mints it for every agent with `model.local.via: core` (format 0: `engine.local`) (`LocalOnlySecrets` in
  `pkg/manifest`); the core reloads `secrets.local.yaml` when it changes, so no restart is needed.
- The key is **local-only**: it must never be pushed to Secrets Manager. The manifest needs a
  local-only secret notion (agent-side work, see Handoffs).
- The web UI is bound to loopback and needs no key from a browser on this machine; `/api/*` from a
  container needs an agent key and only exposes what that agent may see.

## 1. LLM gateway (Phase 1, built)

**Several sign-ins (built).** Each ChatGPT connection (stormo.yaml `connections:`, kind `chatgpt`;
docs/instances.md) is its own sign-in with its own plan limit, catalog and concurrency: the core runs
one gateway per connection and routes each agent's calls by its manifest's `model.local.connection`
(the core decides, from the agent's key; an unknown connection gets the default). The default
connection `chatgpt` keeps the original files below; another's tokens live in `auth/<name>/`, and the
registration (host id and the app's client id) is shared, one app with several accounts signed in:
**unverified with a second real account** (`ChatGPTPaths` is the one place to give each its own).
`stormo core login|logout --connection <name>`. The sign-in notice (below) applies to every account.

Core holds the one ChatGPT sign-in and serves model calls to the agents on it (`model.local`).
The sign-in is OpenAI's **Sign in with ChatGPT** with ChatGPT plan usage
(developers.openai.com/siwc/token-sharing-open-source). The engine does not judge whether a use
complies with OpenAI's terms: every sign-in first shows a notice pointing to OpenAI's terms and
documentation (below), and checking them is the operator's responsibility. Its refresh tokens
rotate, so exactly one process holds and refreshes them: core.

- Agent side (unchanged contract): `POST /v1/chat/completions` (streaming and not), `GET /v1/models`,
  `GET /health`, each agent with its own `SWARM_CORE_KEY`.
- Upstream: the public Responses API (`api.openai.com/v1/responses`) with the bearer access token
  only, `store:false`, `stream:true`, `input` as an array; success only on `response.completed`.
  Plan-usage preview rules applied by the translator: system and developer turns go to
  `instructions` (no `system` items); `temperature`, `top_p`, `max_output_tokens`, `metadata` and
  the like are omitted; every agent tool is grouped in one namespace (`agent`), and calls carry it
  back, so the agent sees plain tool names. A forced specific tool becomes `tool_choice: required`.
- Models: after sign-in, `/v1/models` is the plan's catalog (`visibility: "list"`, server order,
  cached 10 min) with a context length when the catalog publishes one (else 272,000); before
  sign-in it serves the configured default (`gpt-6-luna`). A refresh that fails (the token refresh
  behind it, the network) keeps the last catalog, retried a minute later, and logs `llm catalog
  refresh failed`. Only a catalog refuses a model (404 `model_not_found`): before the core first
  reached one, a model the default does not list goes to the upstream, which answers for it.
- Also: images, `reasoning_effort` (clamped to the nearest weaker supported level, never a 400),
  usage, and encrypted reasoning cached in memory by `call_id` and replayed on the next tool turn.
- Errors: plan problems arrive in the stream (`response.failed`), so core holds the HTTP status
  until the first output and maps them: `subscription_sharing_usage_limit_exceeded` → **429**
  (`usage_limit_reached`, `resets_in_seconds`, `Retry-After`; no reset time is published, so core
  holds the plan off for `SWARM_CORE_PLAN_HOLD_SECONDS`, default 900, and answers 429 at once
  meanwhile), `…_usage_unavailable` → **503**, `…_user_not_eligible` / `…_route_not_supported` →
  **403**, `…_invalid_user` → **401** (sign-in marked expired), `…_unsupported_capability` → **400**
  (a core translation bug). Not signed in or refresh rejected → **401**; upstream failure → **502**;
  timeouts → **504**; fleet queue full → **503**. A failure after output has started can only be a
  stream error event.
- Sign-in: `stormo core login` on the machine the core runs on ("Continue with ChatGPT"): browser loopback on
  `127.0.0.1:1455/auth/callback` (`SWARM_CORE_LOGIN_PORT`; an OS-assigned port when busy) with PKCE,
  state and nonce. First sign-in registers with `client_id=dynamic_agent_client`,
  `agent_name_hint=<instance name>` and a stable `ext_agent_host_id` (`urn:uuid:…`); the issued
  `oaiapp_…` client id is saved before the code exchange, and later sign-ins reuse it. The ID token
  is verified against OpenAI's JWKS (signature, issuer, audience, nonce, subject). Tokens and the
  registration live in `.swarm/core/auth/` (0600, gitignored) on that machine, held by the core
  alone: nothing copies them to a secret store, a container or another agent. `stormo core logout`
  drops the tokens and keeps the registration.
- Notice (built): before the sign-in page, `core login` prints `llm.PlanNotice` and links OpenAI's
  Sign in with ChatGPT terms and plan-usage documentation (`llm.SIWC.TermsURL`, `DocsURL`; `step`
  events with `--json`). `/api/gateway` and `/api/fleet`'s gateway carry them as `termsUrl` and
  `docsUrl`. The app shows the notice beside Sign In, in the sign-in sheet and when a ChatGPT
  connection is added; the app's office and the web UI link the terms beside Manage usage. The
  engine does not decide whether a use complies.
- A core on another machine (a home server, a VPS) signs in there, with the browser on yours. The
  callback is a loopback address on the machine running `core login`, so forward the same port to it
  and print the page instead of opening a browser:

  ```
  ssh -L 1455:127.0.0.1:1455 user@host                     # keep this session open
  SWARM_CORE_LOGIN_PORT=1455 stormo core login --no-open   # in it, on the host
  ```

  Open the printed page locally; the callback reaches the host through the forward and the tokens
  never leave it. A port busy on either side: choose one free on both, for both commands. OpenAI
  documents the forward for loopback sign-ins on headless machines (developers.openai.com/codex/auth,
  "Forward the localhost callback over SSH") and self-hosted hosts in
  developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms. Moving an existing sign-in
  between machines (that page's copy procedure) is not built: the copy would carry the first
  machine's host id, which OpenAI wants distinct per host.
- Refresh: only the server refreshes (`grant_type=refresh_token`, `client_id`, `resource`), one at a
  time under a lock shared with `stormo core login`; the rotated token is written atomically before
  use, the file is re-read under the lock, and a refreshed ID token must be the same account.
- Plan UI copy (OpenAI's guidelines): after sign-in "You're using your ChatGPT plan"; status shows
  "Using ChatGPT plan" with **Manage usage** → https://chatgpt.com/settings/usage, which is also the
  action when the limit is hit. The web UI carries the same notice, indicator and link.
- Never logged: tokens, prompt or completion bodies. Logged: agent, model, status, duration, tokens.
- Fleet limits: one plan (and its weekly per-app cap, set by the owner in ChatGPT) is shared by every
  agent: concurrency cap stormo.yaml `core.llm_concurrency` (default 3; the env `SWARM_CORE_LLM_CONCURRENCY` overrides it) and per-agent usage counters.
- Where: wherever the core runs, for the agents on it; they keep OpenRouter as
  `fallback_providers[0]`. An ECS build has no route to a core's gateway (ARCHITECTURE.md, Local
  subscription model): agents on ECS use their API connections.

## 2. Registry and monitoring

Core knows the fleet from `agents/*/agent.yaml` (via `pkg/manifest`) and builds each agent's state
from three sources:

| source | how | gives |
|---|---|---|
| container | `ops.status("local")` (compose ps) every 15 s | running / stopped / starting, health check |
| engine | the agent's engine API through its runtime (`engine.Runtime.Activity`); Hermes: `GET :<port>/health/detailed` with the agent's `API_SERVER_KEY` | `gateway_busy`, `active_agents`, platform states, readiness. **Built** (`pkg/core/fleet.go`): every 3 s for running local agents, `/health/detailed` + `/api/sessions?limit=5` + `/api/jobs` with the agent's `API_SERVER_KEY` (read in the core, never sent on; an agent whose manifest fails to load is retried every 30 s without costing the others their keys); only counts, platform states and the newest session's source and time reach `/api/fleet`, never titles or previews |
| activity | the engine's hooks → `POST /ingest/<engine>` (HMAC-signed, read by `engine.Runtime.ParseHook`); Hermes: `hooks.outbound` → `/ingest/hermes` | session start/end, `pre/post_tool_call` (tool name, short redacted preview), approvals pending. **Built** (`pkg/core/monitor.go`), see below |

Derived state per agent: `down`, `starting`, `idle`, `busy` (current tool and since when),
`waiting` (approval pending), `degraded` (health failing, LLM on fallback, nap sidecar down),
`stale` (no nap within 2× its interval). Transitions are events: stored, streamed to the UI and,
when they matter (down, degraded > 5 min, stale), raised as findings.

**Activity ingest (built).** For an agent on the core (`model.local.via: core`), a local build adds
the core to its Hermes config as an outbound hook target (`hooks.outbound`, name `swarm-core`,
`pkg/engine/hermes`): `on_session_start|end`, `pre|post_tool_call`, `pre_approval_request`,
`post_approval_response`. Hermes posts each one from a background queue (best effort, never
blocking a turn), signed `X-Hermes-Signature-256: sha256=<HMAC-SHA256 of the body>` with the
agent's `SWARM_CORE_KEY` (`secret_env`); the core finds the agent by the key that verifies, refuses
unsigned, unknown or out-of-window deliveries (the timestamp is inside the signed body, ±10 min) and
ignores a repeated `delivery_id`. LLM call hooks are left out on purpose: their payloads carry the
whole conversation, and the gateway already knows which calls are in flight. Outbound targets need
no `hooks_auto_accept` (that gates shell hooks only). From the deliveries the core keeps, per
agent, the tool calls in flight (by `tool_call_id`; one whose `post_tool_call` never came stops
counting after 15 min), open sessions and approvals waiting, served as `live` on `/api/fleet`; the
office's "working" also holds while a tool runs, and its label names the tool. Each delivery is a
row in `core.db` `activity`: event, tool, session and a preview that is the file a tool names, the
first 160 characters of a terminal command, or the names (never values) of other tools' arguments,
run through the instance's PII and secret scrubber. Previews and sessions reach only
`/api/agents/<id>/activity` with the owner token (or that agent's own key) and
`stormo core activity <agent>`; the office's agent panel lists `/timeline` (event, tool, time).
Rows are pruned after 7 days.

"Ping" is the poll above, plus an optional deep ping: `stormo core ping <agent>` sends a short
turn through the agent's API (`/v1/runs`, session `core-ping`) and checks it answers. It costs a
model call, so it is on demand or daily, never every poll.

Retention: activity previews can hold client data, so they live only in `.swarm/core/core.db`,
are pruned after 7 days, and never reach git, S3 or Slack.

## 3. Web UI

**Off by default.** The macOS app (docs/macos-app.md) is the face; the browser pages (`/`, `/review`,
`/ui/*`) are served only with `core.web_ui: true` in stormo.yaml, and otherwise answer 404 with that
hint. The JSON API, the gateway, ingest, MCP and avatars are served either way.

Served by core at `http://127.0.0.1:18600/`, plain HTML + one JS module, no build step, live
updates over SSE (`/api/events`).

- **Fleet**: one card per agent with state, current tool or "idle since", model in use (plan or
  fallback), last nap, pending learnings and skill proposals, open findings, LLM usage today.
- **Agent**: live activity timeline, recent runs and sessions (from the agent's API), its inbox and
  outbox, locks it holds, findings. Actions: **nap now**, **learn** (nap + dream), **restart**
  (`ops.restart`, local), **move** (`ops.handoff` local ⇄ ECS: stop the source, sync naps,
  start the destination; the ECS side waits for the owner's confirmation in the UI), **chat**
  (one turn through its API).
- **Workdir**: file tree with last writer, last change and lock badges; file history.
- **Messages**: the inter-agent bus, by thread.
- **Learning**: per-agent proposals waiting for review with links to the `stormo learn` commands.
  Accepting stays a CLI and human step for now.
- **Findings**: compliance findings by severity, acknowledge or resolve.
- **Gateway**: login state, plan limit status and reset time, per-agent usage, concurrency queue.

Remote actions on AWS (later) are not offered in the UI until the owner decides otherwise.

**Built so far: the office.** `http://127.0.0.1:18600/` opens on a top-down office floor, game-style.
Each unit (`units/*/unit.yaml`) is an office off one of two hallways, with its own floor (wood, carpet
tiles, concrete or library carpet: `office.units` in `stormo.yaml`), windows in the
outer walls and something on the back wall. The middle of the floor is the **server room**, where the
core runs (a glass-walled room with a raised floor, the core rack, a fleet rack with one blade per
agent container, network and UPS racks, cooling), above the **lobby** with the main entrance, the
kitchen and a wall of world clocks (`office.clocks` in `stormo.yaml`, on the core's time). Each agent has its own desk and sits there as its portrait (`persona:` in the manifest,
newest `avatar/<slug>-avatar-vN.png`; `personas/<slug>` in the instance, or a sibling repo under
`SWARM_REPOS_DIR`; initials when there is none). The desk is dressed for the role from the persona's
`desk:` frontmatter (screen app, monitors, props, a floor item; catalog in `personas/README.md`), else
from its unit's defaults. Each agent is a small top-down person (SVG, front, back and side views)
coloured from the persona's `sprite:` block, with its portrait in its name tag. It types at the desk
while working; while idle it leans back, stretches, looks out of the window or walks to the kitchen,
the water cooler or the sofa, and hurries back when work arrives. Agents that start walk in from the
entrance, along the hallway, through their office door to their chair; agents that stop walk out.
The name tag says what the agent is doing ("Working · Slack", "Idle 12m · getting coffee"): that is
the signal, the body's position is flavour. The floor is now; `GET /api/timeline` is the fleet over
time (each agent's hook events of the last hours as stretches of work, times only), which the macOS
app draws as a lane per agent. **The office runs in the core** (`pkg/core/office.go`, a
1 s tick over the fleet snapshot and the gateway's calls in flight): it decides working (held 8 s
across tool gaps), when an idle agent gets up and where it goes, with fixed walk and dwell times, at
most two agents out in the lobby at once. `/api/fleet` carries each agent's `office` state (activity,
phase, start, end, slot, label, working, seq) and the server time `now`; every page plays the same
phases back by server time, so all viewers see the same thing, and a page opened mid-walk joins it
mid-walk. Paths are drawn for each viewer's layout and paced to end when the phase ends. The state is
in memory, not in `core.db`: a restarted core seats everyone again.

**The sync robot.** A small robot docks in the server room. Each agent's nap sidecar saves its home
to the store on its own; when the fleet poll sees a new nap (`latest.json` moved), the core diffs it
with the previous one and the robot rolls to that agent's desk, writes the note ("Atlas's nap ·
2 learning, 1 state"), then goes on to the next queued desk or back to its dock. Naps that land while
a visit is queued fold into it. Notes are counts per file class (learning: memory and skills;
state: databases; raw: conversation logs) and files removed, never paths or contents. The robot
shows the sync, it does not cause it; the first nap seen after a core restart is not visited (there
is nothing to compare it with). `/api/fleet` carries it as `robot` (phase, from, target, timings,
note, the last 8 notes, the queue); clicking it opens its notebook. An office has at least one row
of two desks; an odd count gets an open desk. An agent stopped on purpose (`stopped`: its
containers are down) leaves an "off shift" note on its desk; a container that is there and not
running (`exited`, `dead`…) is **not running** instead: the note names the state in red and it
counts as attention. The meters count each agent once, by what it is doing: working, idle or
attention. What the desk shows comes from `/api/fleet`:

| desk | from |
|---|---|
| seated, screen lit (*at desk*); walking in from the door (*arriving*); grey ghost (*off shift*) | compose state, polled every 10 s |
| typing at the desk, "Working · <source>" (*working*) | the engine is running a turn (`activity.activeAgents`, `gatewayBusy`), a scheduled job is running (`activity.runningJobs`, e.g. a `no_agent` watchdog script, which runs no agent turn at all), or a model call is in flight; held 8 s across gaps; the label names the job when that is the only work, else the newest session's source (Slack, API run) |
| lilac bubble, packets from the rack (*thinking*) | an LLM call in flight through the gateway for that agent |
| screensaver, "Idle 12m", idle wandering (*idle*) | running, nothing running; time since the later of the newest session's last activity and the last scheduled job run |
| red ring and `!` (*needs attention*) | health check `unhealthy`, the nap sidecar not running, or a platform reporting `needs_attention` |
| gold marker with a count | learnings and skill proposals waiting for review |
| core rack lights and slots | sign-in state, plan limit, calls in flight vs the concurrency cap |
| the sync robot at a desk, with a note | a new nap of that agent landed in the store; counts of files changed per class |
| fleet rack blades | one per agent, lit by its state |

Clicking an agent, the rack or a vacant desk opens a panel with the details and the `swarm`
commands to copy. It is read-only for now: the actions listed above (nap, learn, restart, move,
chat) are still CLI steps. The page polls every 2.5 s rather than using SSE, and there is no
`core.db` yet; the activity feed is built in the browser from state changes. Per the plan-usage UI
guidance the core is labelled "Using ChatGPT plan", with a "Manage usage" link that becomes the main
action while the plan limit holds.

## 4. Shared workdir

`workdir/` at the repo root (gitignored), bind-mounted read-write into every agent container at
`/workdir` and read by core on the host. Every agent can read and write everything in it.

**Jail.** The jail is the mount: an agent container sees `/workdir` and nothing else of the host.
`HERMES_WRITE_SAFE_ROOT` (add `/workdir`) only stops Hermes' file tools; Hermes documents that the
terminal tool bypasses it, so it is a guard rail, not the boundary. Inside the jail nothing is
enforced at the filesystem level; attribution and locks are a protocol that core tracks and audits.

**Fit with the existing shared space.** CLAUDE.md requires that an agent only mounts
`/shared/group` and `/shared/<its unit>`. A free-for-all workdir is therefore a **group-scope**
space: it gets the same rules as `/shared/group` (no credentials, no client personal data), and
unit-private material stays in `/shared/<unit>`. Locally, `.swarm/shared/<layer>` moves under
`workdir/` (`workdir/group` = the free-for-all area, `workdir/<unit>` mounted only for that unit).
That keeps one tree for humans to browse and keeps the unit rule. (Open decision 2.)

**Standard access.** Agents use files normally (read, write, terminal) and go through core for
coordination:
- MCP tools (`mcp_servers.core`): `fs_lock`, `fs_unlock`, `fs_renew`, `fs_locks`, `fs_info`
  (last writer, history, lock), `fs_write` (writes through core: checked against locks, attributed
  exactly), `fs_note` (declare "I changed X" after a terminal write).
- A generated workdir skill with a stdlib Python helper (`workdir.py lock|unlock|info|ls`)
  calling the same HTTP API, for terminal use and scripts. It replaces the shared-docs skill locally
  once the workdir lands (the document conventions carry over).

**Attribution.** Last creator or modifier per file comes from, in order of precision:
1. `fs_write` through core (exact);
2. Hermes `post_tool_call` events for file tools (`write_file`, `patch`, …) carrying the path
   (exact, automatic);
3. a host-side watcher on `workdir/` (fs events + periodic hash scan) for everything else (terminal
   writes): the change is recorded; the writer is inferred from which agent's capability job had
   that path among its files then, or which agent had a terminal tool running at that moment, else
   `unknown` (as built: below).

Stored in `core.db` (`files`, `file_events`) and mirrored read-only for plain `ls` users as
`workdir/.swarm/meta/<path>.json`, which agents may read but core alone writes.

**Locks.** Every lock has an owner agent, path or glob, reason, created and expiry time.

| kind | meaning | others | default TTL |
|---|---|---|---|
| `hard` | exclusive, I am writing this | `fs_write` refused; any other write is a compliance finding | 30 min, renewable |
| `soft` | advisory, I am working on it, coordinate first | allowed, but `fs_info`/`fs_write` warn and name the holder | 2 h |
| `temp` | short lease for one operation | as `hard` while held; never renewed, auto-expires | 5 min |

Locks expire on their own, are released when the owner goes `down` (after a short grace period),
and are visible as `workdir/.swarm/locks/<path>.lock.json` so a terminal `ls` shows them too.

**Built (phase 4).** Open decision 2 went the planned way, with one change: the container paths
stay `/shared/<layer>`, the same as EFS on AWS, so the shared-docs skill and every document path
work alike in both places; there is no separate `/workdir` mount.
- *Layout*: `workdir/group` and `workdir/<unit>` at the instance root (gitignored; `stormo new
  instance` adds it), bind-mounted as `/shared/group` and `/shared/<unit>`, only group and the
  agent's own unit (`shared.LocalDir`). `stormo start` and `stormo shared` move an older
  `.swarm/shared/<layer>` there once and leave a symlink behind, so an agent still running on the
  old mount writes into the same directory until it restarts; a layer present in both places is
  left alone with a warning.
- *Tools* (`mcp_servers.core`): `fs_lock(path, kind, reason, minutes)`, `fs_unlock`, `fs_renew`,
  `fs_locks(path?)`, `fs_info(path)` (creator, last writer and how it is known, last 10 changes,
  locks), `fs_ls(dir)`, `fs_write(path, content, mode)` (overwrite, create or append, ≤ 1 MB,
  written atomically), `fs_note(path, action)`. Paths are `/shared/<layer>/…` as the agent sees
  them; a layer the agent does not mount is refused. A lock is on a file, a directory (everything
  under it) or a glob (`**` allowed); two locks conflict when they can name a common file.
- *Helper*: local builds of agents on the core add `workdir.py` (stdlib Python: `lock`, `unlock`,
  `renew`, `locks`, `info`, `ls`, `note`) and a coordination section to the shared-docs skill; it
  calls `/mcp` with `SWARM_CORE_KEY` and `SWARM_CORE_URL`, which the build passes to terminal
  commands (`terminal.env_passthrough`). AWS builds are unchanged.
- *Attribution*: a scan every 5 s (stat, then SHA-256 only when size or mtime moved; a touch is
  not a change) records created, modified and deleted files. The writer is, in order: `fs_write`
  (exact); a file tool's `post_tool_call` naming the path (`tool:write_file`, within 2 min of the
  change; `read_file` and `search_files` claim nothing); `fs_note`. One agent's claims for a path
  within 2 min are one change (a tool's hook and the `fs_note` after it), so a spare never credits
  the next writer's change to it. Else the agents that could have made it, together: one whose
  capability job explains it (the path is under the job's inputs or its out folder and the job
  was running at the change, the file's mtime, a deletion's time being the scan's, or had ended
  at most 10 s before: the cleanup after a job), and each that mounts that layer and had a
  `terminal`, `execute_code` or `process` call running at the file's mtime, or for a deletion at
  any time since the previous scan, so a short `rm` that ended before this scan still counts (from
  the activity timeline). Exactly one is the writer (`capability:<name> (inferred)` or `terminal (inferred)`;
  files the core delivers are recorded exactly, as `capability:<name>`); with none or several,
  `unknown`, which a later `fs_note` claims. The first scan of an empty table only takes stock.
  Locks are released when they expire and 5 minutes after their owner stops; a change by anyone
  else under a `hard` or `temp` lock is marked on the event and raises a `high` `lock_violation`
  finding (by `unknown` when nobody is named). A change several busy agents could have made under
  such a lock is marked too and raises one by `unknown` that names them ("written by a or b (both
  busy)"): `medium` when the lock's owner is one of them (it may be its own write), else `high`.
  A `soft` lock is never breached.
- *Not built*: the `workdir/.swarm/meta` and `.swarm/locks` mirror files. A mirror inside a
  writable mount could be edited by any agent, so `fs_info`, `fs_ls` and `workdir.py` are the
  read paths instead. No fs-event watcher either (no new dependency): the 5 s scan is the watcher.
- *Owner*: `GET /api/workdir` (owner token: live locks, newest changes with paths, files per layer)
  and `stormo core workdir [n]`; the office shows each agent's lock count only.

## 5. Comms between agents

Slack stays the channel for people (and for @mention handoffs people should see). Core adds an
internal bus for agent-to-agent work that should not clutter Slack.

- MCP tools: `msg_send(to, subject, body, thread?, priority?, attach?, due_minutes?, answers?)` where `to` is an agent,
  `unit:<id>` or `group`; `msg_inbox(unread_only)`, `msg_read(id)`, `msg_ack(id)`, `msg_thread(id)`.
  Attachments are workdir paths or `relay:<id>` files the core keeps (**Relay**), never file contents.
- Delivery: stored in `core.db`; if the recipient is idle, core wakes it with a run on its API
  (`POST /v1/runs`, input `[AGENT MESSAGE from <sender>] <subject>, read it with msg_inbox`), the
  same pattern the addressability plugin uses for `[AUTOMATED ALERT]`. A busy recipient gets it at
  its next `msg_inbox`. Urgent messages also mirror to the recipient's Slack home channel. A
  message is not dropped with a turn: one left unanswered is followed up, then its sender is told.
- Loop guards: per-pair rate limit, hop counter and TTL on threads, no wake-up for acks, and a
  fleet-wide cap on wake runs per hour. Breaches become findings.
- Rules: cross-unit messages follow the group rules (no client personal data); the bus is not
  memory (lessons still go through naps and review).

Hermes' kanban board was considered and set aside: its dispatcher spawns workers as local
subprocesses of one Hermes install, which does not fit one container per agent.

**Built (phase 5).**
- *MCP server* (`pkg/core/mcp.go`): `POST /mcp`, Streamable HTTP without sessions or server
  streams (GET and DELETE answer 405), JSON answers, protocol versions 2024-11-05 to 2025-11-25
  (an `initialize` with another version gets the newest). Every request carries the agent's own
  core key, so the caller is never an argument; tools refuse unknown arguments. A tool failure is
  a result with `isError`, so the model reads why. A local build of an agent on the core lists it
  as `mcp_servers.core` (`Authorization: Bearer ${SWARM_CORE_KEY}`, expanded by Hermes from the
  agent's env); Hermes names the tools `mcp_core_msg_send` and so on.
- *Tools*: `msg_send(to, subject, body, thread?, priority?, attach?, due_minutes?, answers?)`, `msg_inbox(unread_only,
  limit)` (short previews), `msg_read(id)` (marks read), `msg_ack(id)`, `msg_thread(id)`. A party
  to a message is its sender or a recipient; nothing else is visible. Subject ≤ 200 characters,
  body ≤ 16 KB, ≤ 10 attachments.
- *`whatsapp_send(chat, text, image?, file?, voice?, mentions?)`* (pkg/core/whatsapp.go): the caller posts on its own linked
  WhatsApp account to a group of its `allowed_groups` or a number of its `allowed_users`, and nowhere
  else; `image` is a PNG or JPEG shared-space path the caller can see (read as `fs_*` reads, up to
  16 MB). `file` is any other such path, up to 64 MB: an H.264 MP4 up to 16 MB goes as a video, the
  rest as a document (`sent_as` in the answer; docs/whatsapp.md). One send is bounded at 50 s, under a
  runtime's 60 s for a tool call. `voice: true` (`with_text`, `say`) posts it as a voice note: the caller's runtime speaks
  it in the agent's voice and puts the Ogg Opus in the call's `_meta.voice` (base64; at most 3 MB,
  with `_meta.voice_with_text: "1"` to send the text after it), never an argument; without one the
  call is refused, never posted as text. `voice_id` asks for that note in another voice (an ElevenLabs
  voice id, the person's ask; the runtime refuses a personal clone): the core posts it only when
  `_meta.voice_id` names that voice, the runtime's word that it spoke it; otherwise refused. A tools/call is at most 4 MiB. Refused for an agent with
  no WhatsApp channel or no linked, connected account on this core (docs/whatsapp.md). Listed to
  every agent, like the other tools.
- *Marked messages*: a message written by a run that holds untrusted input (it read a web page,
  an unverified person's words, another marked message) keeps that mark, `messages.untrusted`
  (migration 13): the sender's runtime puts why in the call's `_meta.untrusted`, never an argument
  (`untrusted` in the arguments is refused as unknown), and the sidecar relay spools the request
  as it is. `msg_read` and `msg_thread` show `untrusted`, and the reader's runtime marks its run
  with it, so the reader's own sends out of the swarm are what waits for a person, not the talk
  between agents (docs/needletail.md §7). `msg_inbox` lists a marked message without its subject
  or preview, so listing never marks; its wake input and urgent mirror leave the subject out.
  *Endorsed since* (migration 16, `messages.origin`): with the mark the runtime names the
  conversation that sent the message (`_meta.session`); the core keeps it when the mark is the run's
  own (never one an outsider's relay file brought, never a malformed id). When the message is read
  (`msg_read`, `msg_thread`, `msg_inbox`), the core asks the sender's runtime, with the owner's key
  (engine.Endorsements, needletail's `GET /v1/sessions/{id}/endorsed?message=&at=`), whether the
  message went out from that conversation through the model's own send and an endorsement has
  covered that send since (a person's `/trust`, an approval's "trust thread", the API, taint decay's
  screen): the runtime answers from its rows, never clocks, so a conversation named by anyone else
  (a script holding the agent's key, a handler) covers nothing. Yes clears the mark for good, on
  that very record (id, sender, time, conversation; logged `bus: message N … mark cleared`), so
  re-reading a conversation's own earlier messages after its owner trusted it no longer marks it
  again. No, no answer (1 s), a runtime that cannot say or a message from before migration 16: the
  mark stays; a no is not asked again for 30 s, and a read asks about 6 at most, the longest unasked
  first. Wake inputs and follow-ups made before such a read still leave the subject out.
- *Attachments* are shared-space paths as agents see them (`/shared/group/…`, `/shared/<unit>/…`),
  normalised; a sender may attach from group or its own unit, and a unit's layer only reaches
  agents of that unit (else refused and a `unit_boundary` finding). Or a file the core keeps for
  the sender (**Relay**, below) as `relay:<id>`: once the message is sent its recipients may use it
  too (a refused send grants nothing), readers get what each is in `relay_files` (name, type, size,
  until when it is kept), and one whose sender may not instruct agents marks the message (its
  `untrusted` reason, when the sender's run gave none).

**Relay.** Files the core keeps for agents that cannot take them in themselves (a WhatsApp video or
document, docs/whatsapp.md): each in `.swarm/core/relay/<id>/` (the file and its record,
`meta.json`: name, type, size, mark, the agents it is granted to, created, expires; nothing in
core.db), at most 200 MB each and 2 GB in all (past it a new file is refused, never an older one
evicted), kept 7 days (pruned at boot and hourly). An agent names one as
`relay:<id>`, only one granted to it: the agent it came to, and those it was sent on to with
`msg_send`. It goes to a capability job (`cap_start` `files`, docs/capabilities.md) or another
agent, never into the shared space and never through the agent itself. (Not the agent sidecar's
HTTP relay, `link`.)
- *Wake*: a round every 5 s and on every send. Each running agent that is idle (no turn, job,
  tool call or gateway call in flight) with unread messages it was not yet woken for gets one run
  on its own API (`POST /v1/runs` with its `API_SERVER_KEY`, `session_id` `swarm-bus-<thread>`,
  `Idempotency-Key` per agent and newest message), input `[AGENT MESSAGE from <sender>] <subject>`
  plus how to read and answer (`msg_send(thread=…, answers=[…])`, the ids of the agents' messages
  only: a core notice woken with them needs no reply, and none goes to `<core>`); never the body.
  A busy agent is woken when it goes idle; a stopped one reads its inbox when it next runs. A failed wake is retried 3 times, then the message waits.
- *Follow-ups* (migration 14): a turn can end without answering what it was woken for (a model
  error, a turn that just stops), and the request must not die with it. A direct message from an
  agent (not `group` or `unit:`, not a core notice) is *unanswered* while its recipient has not
  acked it (`msg_ack`, or a reply's `answers`, which names the messages it answers: one turn can
  bring several, answered in one conversation) and wrote nothing in its thread since. Once the
  recipient was woken for it or read it and has been quiet for 2 min since its last wake, read or
  follow-up, it gets a follow-up wake in the thread's session (`Idempotency-Key` …`-f<n>`, input
  `[AGENT MESSAGE from <sender>] <subject>: a follow-up (n of 2)`), up to 2 tries, while the message
  is younger than 6 h and its thread takes replies (a full thread is a loop guard's end: it is not
  followed up into a new conversation). Nothing holds it but a turn open in the message's thread or in the
  session its last wake ran in (a batch runs in its first message's), confirmed by the agent's own
  state (a turn whose end hook was lost holds nothing), or an approval it asked for there still
  open: the activity monitor's `SessionState` (its hooks, kept 6 h), then the agent's own activity
  (`approvals`: a request waiting for a person, or decided with an outcome no turn of the
  conversation has read yet; it outlives the monitor's 6 h and a core restart, since a request may
  wait days). A try that cannot wake it counts and waits like
  one that did. When the tries ran out, the thread takes no more messages, or the 6 h window closed
  (a stopped recipient, one never woken), with the recipient quiet and nothing holding it, the
  sender gets one core notice in the thread ("Not answered: …", where it stands, the follow-ups and
  the last wake error; no hop of the thread used; the original subject left out when the message is
  marked), asking it to update any person it promised an answer and, if it still matters, to ask someone
  else or a person (or, when the thread was full or too old to be answered in, to send it again in a new
  one), and the recipient a `bus_unanswered` finding. Work still held when the window
  closes (a turn open, an approval waiting) is never closed so: its sender hears once where it
  stands ("Still open: …"), and it stays followed until it is closed, however old. Closing checks the
  recipient's quiet in the notice's own transaction, so a read landing during a round keeps it open. `due_minutes` (1 to
  1440, a message to one agent) sets when the sender wants an answer: past it, unanswered, the
  sender is told once where it stands, however late (one status notice per message: a due time or
  the window). Each wake and notice is checked again just before it happens (a read, a reply or an
  ack can land during a round, and a queued unread wake drops what was read or acked meanwhile);
  one round tries an agent once, woken or not; notices need no wake run, so the cap never holds them.
  Every wake run is a row of `wakes`, which the hourly cap counts. Deliveries from before migration
  14 are left as they were (`told` 2). Recipients show their `followUps`, a message its `due`.
  `BusLimits.FollowUps < 0` turns follow-ups and their notices off (a due time still tells).
- *Returns* (migration 15; `pkg/core/returns.go`, `returnsvc.go`, `returnworker.go`). A request an
  agent sends from a person's conversation brings its outcome back to that person.
  - **Scope (v1):** WhatsApp, the core's own channel, for an agent with `bus.returns` on in its
    agent.yaml (`update_after`, `escalate_after`, `hours`, `timezone`) whose engine runs channel
    turns (`engine.ChannelTurner`) and enforces them. An agent's WhatsApp turns run as channel turns
    when its engine runs them and either enforces them or the agent opted in; any other agent keeps
    the engine's usual chat, whatever its image offers.
  - **Origins and executions.** Each accepted WhatsApp message is an *origin*, recorded before the
    connector claims it with the link that received it: a random id the WhatsApp session keeps, made
    anew at every pairing and unlink (and at open when the session finds itself on another device),
    so a relink, even of the same number, is another link. A new id is used only once it is on disk,
    and rotations are serialised, so memory always holds what was last written. Until a new id is
    kept there is none: no message is taken in (no origin, no turn, no claim) and nothing is posted. Its turn runs as a channel turn, an *execution* the engine admits
    once, with a secret *token* the core issues and the runtime keeps in memory only. Every core call
    of the turn carries `_meta.exec`, `op` and `exec_token`.
  - **Opening a return.** A `msg_send` from that turn to one agent opens a *return*. It is refused
    when:
    - it names an execution the core did not start, another agent's, one without its token, or a
      recovery turn's;
    - its thread ever carried another person's request (a thread is bound to one person for its
      life).

    A send from an update's turn opens a sibling return on the same origin, one deeper, with the same
    escalation time. When the person's request is closed or overdue, the chain is `ReturnChildDepth`
    deep, or the turn was retired (given up while it may still run), it goes as an ordinary message,
    and its result says so (`note`).
  - **Capture.** What comes back is captured in the transaction that creates it, and its delivery to
    the requester becomes the return's for good (`deliveries.owner`, `return_id`); nothing is handed
    back to the bus. The captured events:
    - `answered`: the recipient names the request in `answers`. A message whose answers name requests
      made for different people (open or closed: a closed return still says whose a request was), or
      of more than one open return, is refused.
    - `progress`: another message from the recipient in the request's thread. When the thread holds
      more than one open return it stays the bus's (a `return_ambiguous` finding).
    - `failure`: the bus's "Not answered" notice.
    - `due`: `update_after` of working time with no confirmed update (no message).

    Acks and the bus's "Still open" and "Past its due time" notices are not events. The bus sends no
    such notice about a request a return follows, so the agent never gets a second instruction to
    tell the person. A closed return captures nothing: later messages stay the bus's.
  - **Visibility.** While its return is open, an ordinary turn neither lists a captured message
    (`msg_inbox`) nor reads its words (`msg_thread`): only the return's own turns do (proven by their
    token). Once the return closes it is readable, but never woken.
  - **The state machine** (`returns.go`, pure). States `open`, `updated`, `done` and `expired`;
    escalation is a latch. `Capture`, `Tick`, `Finish` and `Close` each answer the next view and
    actions. Every captured event is settled exactly once: by a delivery's outcome, or by the return
    closing. One delivery runs at a time and covers what is not settled yet; what comes while it runs
    goes in the next.
  - **Deliveries (the outbox).** A delivery moves through `queued`, `running`, `prepared`, `sending`
    and `settled`.
    - It runs a `return` channel turn in the origin's conversation, with an id-only input naming
      what happened and what to read (never the words, which `msg_read` marks as any read does). The
      execution, token and input are kept before the runtime is asked. An answer that never came is
      asked again with the same request (admitted once).
    - The reply ends with a control line alone: `[DONE]`, `[UPDATE]` or `[SILENT]`. A missing,
      inline or conflicting marker is an update, and markers are never posted.
    - The reply is one WhatsApp message of at most 3500 characters, cut short with "…" past it (the
      whole text is kept).
    - Under the posting lane the connector checks the device is the origin's and the chat still
      admitted. The core's fence checks the switch is not `stop`, the agent's returns do not drain,
      and the delivery is still prepared. Then it is `sending`; once WhatsApp's server acknowledges
      it, it is `settled` as confirmed with its id. A delivery found `sending` outside a post (a
      stopped core, a settlement that could not be written) settles as confirmed if this core saw it
      go, else unconfirmed; it is never sent again.
  - **Outcomes** (each settles the delivery's range):
    - **confirmed**: the return is `updated`. A confirmed `[DONE]` closes it as `done`, but only when
      it was not cut short and covered every captured event; otherwise what came meanwhile goes next.
    - **silent**: `[SILENT]`, nothing posted.
    - **unconfirmed**: a send that may have gone (a timeout, a cancelled wait, any error whatsmeow
      does not answer before writing, a core stopped while sending). It is never sent again; a high
      `return_unconfirmed` finding. An unconfirmed `[DONE]` stops the due prompts but leaves the
      return open: a later answer still reaches the person, and starts them again.
    - **failed** (a high `return_undelivered` finding):
      - a send that provably did not go (not connected, refused by the server) is retried as it is,
        up to 6 times, then fails;
      - a turn that failed with no tool call runs again with a new execution (3 tries in all);
      - a turn that may have acted, or the last try, gets one *recovery* turn: it is offered only
        `msg_inbox`, `msg_read` and `msg_thread`, its runtime refuses any other tool, and the core
        refuses a verified recovery execution's other calls. Its reply goes through the same outbox.
        A recovery that fails settles as failed;
      - a turn the runtime no longer knows, or one it never confirmed admitting in 30 minutes, may
        have run and cannot be shown to have stopped: failed, never rerun or recovered;
      - a turn whose reply the runtime forgot (taken, or pruned while the core was away) lost what
        it said: failed, never read as `[SILENT]`. What a result decides is recorded before it is
        taken from the runtime, and a failure's tombstone keeps its state and what it did, so a core
        that stops between the two still decides the same (a recovery turn included).
    - **closed**: the return closed before it went.
  - **Closing.** A return closes as `expired`, with a reason and a high `return_closed` finding, when:
    - the person's chat can no longer be reached (no longer allowed, another device linked, the
      origin gone);
    - the agent opts out;
    - `stormo.yaml` `core.returns: drain` is set;
    - its engine answers it no longer enforces (one that does not answer keeps its last answer).

    Everything captured is settled and nothing is re-woken; a send in flight settles first. A turn
    of it still running is *retired*, not ended: the side door stays shut for its chat until the
    runtime says it ended, then its result is taken (a failed take is tried again each round, as for
    any result decided but not yet taken). It also expires, with a medium finding, once escalated, caught up, idle and quiet
    for seven days. `core.returns: stop` starts and posts nothing more, holding everything as it is
    until `on` or `drain`.
  - **Escalation** (`escalate_after`) raises a high `return_escalated` finding and stops the due
    prompts; captured news still reaches the person.
  - **The guards:** while an update's turn runs for a chat, `whatsapp_send` to that chat is refused,
    whatever the call claims of itself.
  - **A person's own turn** that outlives the connector's wait (10 minutes) is abandoned: the
    connector tells them it could not complete, on a context of its own, and only if they are still
    admitted from the same link (every reply is checked again under the posting lane: admission, and
    the link that received the message). The worker follows the turn
    to its end, records what it did and posts nothing; a request it made still comes back. So is one
    running when the core stopped (only turns older than the core's start).
  - **Diagnostics** (owner only): `GET /api/returns` (`stormo core returns [agent]`) lists each
    return's state, close reason, escalation and updates by outcome, never a requester or a word
    said. Findings are rows (`stormo core findings`): alerting the owner on the high ones is the
    instance's.
  - **Retention.** The bus does not prune a thread an open return is about: the request's, and that
    of anything it captured (an answer may be in a thread of its own). The worker keeps the
    negotiation of an agent with any turn running fresh, so a request made late in a long turn still
    opens its return. After 30 days, a settled delivery's words and an origin's quote and requester
    are cleared; states and ids stay, so a thread stays bound to its person. Tokens are cleared a week
    after their execution ended (a call that late is refused).
  - **Not in v1:**
    - the person's input is not marked structurally: as on the chat path, an unverified sender's
      voice note is a marked file and their text carries a prose warning;
    - a crash after the connector claims a message and before its execution starts loses that turn,
      as on the chat path;
    - the posting log's lines carry no mark.
- *Loop guards* (each breach is refused, and recorded as a finding): 20 messages an hour from one
  agent to another (`bus_rate`), 30 messages per thread (`bus_hops`; 12 until 2026-12-21: on one deployment all nine threads that
  reached it in two weeks carried real work, and the refusal, which called them a loop, sent an agent to
  a person with a finished file; it now says to go on in a new thread), no new message in a thread
  older than 24 h (`bus_thread_ttl`), 30 wake runs an hour across the fleet, follow-ups included
  (`bus_wake_cap`).
- *Urgent* messages are also posted to each recipient's Slack home channel with its own bot token
  (subject only), as its local run is configured.
- *Owner reads*: `GET /api/messages` and `GET /api/findings` (owner token), `stormo core messages
  [agent] [n]` and `stormo core findings [all]`. The office shows counts only (unread, in and out
  today). Threads are deleted 90 days after their last message.

## 6. Learning phase orchestration

Core triggers and sequences the existing nap/dream loop; it does not replace it.

- **Nap trigger**: locally via the same path as `stormo nap-now` (`compose exec nap …`). For AWS
  later, the nap sidecar grows a small authenticated trigger listener (`nap --loop --listen`),
  which also works locally.
- **Learning cycle** (per agent, on a schedule such as nightly, or from the UI): nap now → wait for
  the nap → dream into `learnings/` (working tree only, as today) → count new proposals → notify the
  owner (UI, and Slack through the core agent). Accept, reject and promote stay human
  (`stormo learn …`); the core agent may *recommend* decisions in its digest.
- **Quiet time**: no nap trigger while an agent is `busy` unless forced, and naps across the
  fleet are staggered.
- Core never commits; the dream already writes the working tree only.

**Built (phase 6).**
- *Schedule*: `core.learning` in `stormo.yaml` (`at` "HH:MM", `timezone`, `stagger_minutes`
  default 2, `quiet_wait_minutes` default 30, `agents` default all; docs/instances.md). Off unless
  `at` is set: an unprompted write into `agents/*/learnings` of a checkout someone works in is a
  surprise, so the owner opts in (the example instance, also the scaffold, has it commented out). A missed time (core down) still starts within 6 hours, once a
  day.
- *Cycle* (`pkg/core/learn.go`), agent by agent: a running agent that is busy (a turn, job, tool
  call or model call in flight) is looked at every 30 s for up to `quiet_wait_minutes`, then
  dreamed without a fresh nap; a quiet one is napped (`local.NapNow`, the `stormo nap-now` path,
  which starts nothing); a stopped one is dreamed on its stored naps. Then `loop.Dream` folds its
  naps into `agents/<id>/learnings` (working tree only) and the core counts the lessons and skill
  proposals waiting for review. Scheduled cycles wait `stagger_minutes` between agents; manual
  ones run straight through. One cycle at a time; a cycle a stopped core left running is marked
  `interrupted`.
- *Prune*: after each agent's dream the cycle prunes its naps (`loop.Prune`, ARCHITECTURE.md): the
  naps the dream folded go except the newest 3, and so do bodies nothing refers to. The run
  records what it pruned.
- *Review* (`core.learning.review`, `auto` by default; `manual` leaves every decision to a person;
  the old `auto_accept: false` means manual): after the dream, a first pass over the agent's open
  proposals (lessons, skills, runtime schedules and settings). Rules in code
  (`loop.ReviewCandidates`) hold for a person, without asking any model, what a model must not
  decide: user-profile lessons, anything PII-flagged, lessons shared beyond the agent or seen fewer
  than `auto_accept_min_seen` times, skills holding scripts or binaries (or stale, or over 48 KB),
  schedules with a script (proposed with them or named), a monitor, another model, an explicit
  delivery target or a removed repo job, and settings marked sensitive. Promotions are never proposals. The review's model reads each
  of the rest and answers one JSON verdict: `approve`, or `needs_human` with a reason. Outcome
  evidence never decides what reaches the model; the model judges whether a change is obvious. When
  the agent's engine records outcomes (`engine.OutcomeEvidence`) or any are held for the proposal,
  the model also reads, after the change's delimiters and marked as Stormo's count, the evidence
  summary for its exact version (`loop.EvidenceText`): independent confirmations, failures,
  corrections, attempts, evidence kinds and when it was last confirmed, a `WARNING` line first when
  any failure or correction is recorded, and that views, snapshot sightings, model claims and a
  clean exit are not evidence. An engine that records none (Hermes) adds nothing: its proposals
  read, and hash, as they did before evidence existed. It never
  rejects: a reject purges what the agent learned, and a wrong approval is undone with `stormo learn
  reject`. Anything but a well-formed approve is a pass to a person.
  - Rules: the built-in prompt (`pkg/core/review_prompt.md`, embedded), then the instance's own
    file (`core.learning.review_prompt`, appended; it cannot lift the rules in code). The proposal
    goes in as delimited data; instructions inside it are a reason to pass it on.
  - Model: `review_connection` (default: the default ChatGPT sign-in, called in process through the
    gateway and counted as `core-review`) and `review_model` (default for ChatGPT: the first model
    the plan lists; required for an API connection, which is called with the instance's shared
    key).
  - Verdicts are kept in `core.db` (`review_verdicts`) by agent, proposal, content hash and rules
    hash: an unchanged proposal is not asked about again, and a rules change asks again. A proposal
    shown with evidence is hashed with its exact revision and its evidence summary's revision, so
    new evidence (a failure, a correction, a confirmation) asks again and an approval given before
    it is refused at apply time. At most 40
    model calls per agent per cycle; a model out of reach leaves everything for a person and says
    so in the run.
  - An approval is applied like a person's (`loop.Approve`, working tree only) and records who and
    why: the ledger entry's note, or `by`/`reason` in the watermark, with the model's reason
    scrubbed. An agent opts out with `learning.auto_review: false` in agent.yaml.
  - With `auto_restart`, a running agent the cycle found idle is restarted (`ops.Restart`, local
    only) so approvals apply at once; otherwise they apply on its next restart.
- *Review page* (with `core.web_ui`; `stormo core review` opens `http://127.0.0.1:18600/review`): per agent, the
  proposed lessons (scrubbed text, kind, scope, times seen, PII flags), skill proposals with
  their files and the current version when one exists, the schedules and settings it changed at
  runtime, the accepted lessons, and on each open proposal what the review said or why the rules
  hold it. Accept, reject, share an accepted lesson with the unit or every agent (the ledger's
  promotion rules apply), and restart an agent to apply what was decided.
  The page holds no data: the owner token rides in the URL fragment (never sent to a server or
  a referrer), stays in that tab's session storage, and goes as a bearer to `/api/review`
  (`GET`, `POST {agent, lessons | skill, decision, scope}`) and
  `POST /api/agents/<id>/restart`, owner token only. Decisions are `loop.Decide` /
  `loop.DecideSkill`, the same as `stormo learn`: working tree only. A skill the scrubber flagged
  is accepted only with the agent's own text (`GET /api/review/original`, then `original: true`).
- *Digest*: `.swarm/core/digests/<date>-cycle-<id>.md` (0600): per agent, nap or why not, naps
  folded, new lessons, lessons seen again, skill and cron proposals, what waits for review, and
  the `stormo learn list|skills <agent>` commands. Counts only, never lesson text. Slack delivery
  waits for the core agent (phase 8).
- *Reads and triggers*: `GET /api/learning` (schedule, next start, running cycle, last 10 cycles;
  counts only, no key), `POST /api/learn` `{agents, force}` (owner token; 202 with the cycle id,
  409 while one runs), `stormo core learn [agent…] [--force]` (follows the cycle to its end),
  `stormo core learning`. The office's core panel shows the schedule and the last cycle.

## 7. Compliance validation

Rule-based checks in the service, LLM-judged checks in the core agent. Each produces a finding
`{agent, rule, severity, evidence, first_seen, last_seen, status}` in `core.db`.

Rule-based (service):
- **Drift**: the running baseline (nap `baseline.gitSha` and skill hashes) differs from what
  `stormo build` would produce now; the engine image tag differs from the manifest.
- **Runtime self-modification**: new or changed skills, cron jobs or plugins since boot that are not
  yet proposals; cron jobs that deliver outside the agent's home channel.
- **Secrets**: token patterns (the dream's PII scrubber patterns plus provider key prefixes) in
  `workdir/`, shared layers, messages or activity previews.
- **Client data in group scope**: the PII scrubber run over new files in `workdir/group` and over
  cross-unit messages.
- **Unit boundary**: a message or attachment path that reaches another unit's private layer.
- **Lock violations**: a write to a file under another agent's `hard`/`temp` lock.
- **Liveness**: down, degraded, stale nap, nap sidecar not running, health check failing.
- **Model routing**: an agent stuck on fallback for hours, a local agent calling a provider that is
  not its manifest's, gateway 429 storms.
- **Behaviour signals**: tool-call loops (same tool and arguments repeated), runs stuck in
  `waiting_for_approval`, unusual token burn per agent.

LLM-judged (core agent, sampled, local only): replies that break the agent's `SOUL.md` hard rules
(for example answering an `[AUTOMATED ALERT]` that was not actionable, or client-facing tone when
not flagged client-facing). Samples come from the agent's own API (`/api/sessions/{id}/messages`).
They contain client data, so they are judged locally and only the finding, with a session id and a
redacted excerpt, is kept.

Findings never trigger restarts. Severity `high` is for the owner first; the core stores findings and lists them (`GET /api/findings`), and alerting on them is the instance's.

## 8. The core agent

`agents/core/` in `units/group`, engine Hermes like the others.
- Tools: core's MCP server with the fleet scope (`fleet_status`, `findings_list|ack`,
  `nap_trigger`, `learn_run`, `learn_pending`, `msg_*`, `fs_*`), plus its own Slack app.
- Schedules (Hermes cron): hourly script-only (`no_agent`) health digest that stays silent when
  all is well; a daily fleet digest with learning proposals to review; a weekly compliance sample.
- SOUL: steward, not operator. It reports, explains and recommends; it never restarts anything in
  production, never accepts its own or others' learnings, and never reads unit-private layers.

## Data (core.db, SQLite, `.swarm/core/`)

`agents` (last state), `state_events`, `activity` (7-day retention), `llm_usage`, `messages`,
`deliveries`, `files`, `file_events`, `locks`, `findings`, `learn_runs`. Built so far (schema
version 4): `activity`, `messages`, `deliveries`, `findings`, `files`, `file_events`, `locks`,
`learn_cycles`, `learn_runs`. `auth/chatgpt.json` stays a
separate 0600 file and is never in the database.

The agents' shared tables are a file of their own, `tables.db` beside core.db (docs/tables.md):
the applied definitions (`stormo_tables`), the agents' proposals (`stormo_table_proposals`) and one
`<agent>__<name>` table per declared table, snapshotted into `backups/tables/`.

## HTTP surface

| path | who | purpose |
|---|---|---|
| `GET /health` | anyone | liveness, login state (no secrets) |
| `/v1/chat/completions`, `/v1/models` | agent key | LLM gateway |
| `POST /mcp` (built) | agent key | MCP (streamable HTTP): comms, workdir, fleet tools by scope |
| `POST /ingest/<engine>` (built) | HMAC per agent | an engine's hook events (Hermes: `/ingest/hermes`) |
| `/api/*`, `GET /api/events` (SSE) | loopback browser or agent key | UI and CLI JSON |
| `GET /api/fleet` (built) | loopback, no key yet | roster, cached compose state, review counts, gateway state, each agent's `live` tool; no secrets, no account email |
| `GET /api/agents/<id>/timeline` (built) | loopback | the agent's newest hook events: event, tool, time |
| `GET /api/agents/<id>/activity` (built) | owner token, or that agent's key | the same with sessions and previews |
| `GET /api/messages`, `GET /api/findings`, `GET /api/workdir` (built) | owner token | bus threads in full; findings; workdir locks and changes |
| `GET /api/learning` (built) | loopback | learning schedule and cycles, counts only |
| `/api/tables[/…]` (built) | a person's token | the agents' shared tables people reach, proposals, snapshots (docs/tables.md, api.md) |
| `POST /api/learn` (built) | owner token | start a learning cycle |
| `GET /avatars/<agent>.png` (built) | loopback | the agent's persona portrait, read in place |
| `/`, `/ui/app.js`, `/ui/style.css` (built) | loopback browser | the office UI |

## Repo layout

```
pkg/core/
  server.go            net/http: routing, auth (agent keys), embedded UI (built)
  keys.go              key → agent map from secrets.local.yaml (reload on change) (built)
  db.go                SQLite schema and migrations (built)
  owner.go             the owner token for private reads (built)
  llm/chatgptauth.go   Sign in with ChatGPT: browser PKCE sign-in, ID-token check, single refresher (built)
  llm/translate.go     chat.completions ⇄ Responses API (request, SSE, errors, reasoning cache) (built)
  llm/gateway.go       /v1 routes, concurrency, usage, timeouts, error mapping (built)
  fleet.go             roster from manifests, async compose poller, cached snapshot, avatars (built)
  monitor.go           activity ingest, live state, timeline (built)
  workdir.go           scan, attribution, locks, fs_* tools (built)
  bus.go               messages, delivery, loop guards (built)
  wake.go              wake runs (Hermes /v1/runs) and the urgent Slack mirror (built)
  learn.go             learning cycle: schedule, nap, dream, digest (built)
  compliance.go        rule checks → findings
  mcp.go               MCP server (built: msg_*, fs_*)
  ui/                  index.html, app.js, style.css: the office (built)
docs/core.md           this plan
```

## Handoffs to the agent side

These touch `pkg/engine/hermes`, `pkg/local`, `pkg/manifest` and `agents/*/agent.yaml`,
which another session owns right now:
1. Custom provider → `http://host.docker.internal:18600/v1`, model `gpt-6-luna`, key from
   `SWARM_CORE_KEY`; OpenRouter stays `fallback_providers[0]`; retire the per-agent `auth.json`
   mount and `stormo login` (in progress there).
2. A local-only secret notion so `SWARM_CORE_KEY` is never expected or pushed in AWS.
3. ~~`mcp_servers.core`~~ **Done** (phase 5): `{url: http://host.docker.internal:18600/mcp, headers:
   {Authorization: "Bearer ${SWARM_CORE_KEY}"}, timeout: 60, connect_timeout: 15}`.
4. ~~`hooks.outbound` to `/ingest/hermes`~~ **Done** (phase 3): session, tool and approval events,
   signed with the agent's `SWARM_CORE_KEY`; outbound targets need no `hooks_auto_accept`.
5. ~~`/workdir` bind mount~~ **Done differently** (phase 4): the local shared space moved to
   `workdir/<layer>`, still mounted at `/shared/<layer>` (already in `HERMES_WRITE_SAFE_ROOT`);
   `SWARM_CORE_URL` is set for the helper.
6. `extra_hosts: host.docker.internal:host-gateway` on the agent service (harmless on OrbStack,
   needed on Linux).
7. Drop `API_SERVER_ENABLED` from the engine env: Hermes 0.21.5 never reads it (a ≥16-char
   `API_SERVER_KEY` is what enables the API server).

## Phases

| # | deliverable | done when |
|---|---|---|
| 1 | LLM gateway + `stormo core up/down/serve/login/logout/status` | an agent streams a tool-calling turn through core; plan limit falls back to OpenRouter; tests cover translation, refresh single-flight, error mapping |
| 2 | server skeleton, `core.db`, registry, pollers, fleet page | UI shows every local agent's state live; stopping an agent flips its card within 30 s. **Built**: office UI, registry, compose poller, `core.db` (migrations by `user_version`) |
| 3 | activity ingest + agent page | UI shows the current tool of a busy agent in real time. **Built**: signed ingest, live tool per agent on `/api/fleet` and in the office, agent timeline, `stormo core activity`; the UI polls (2.5 s), no SSE yet |
| 4 | workdir mount, watcher, attribution, locks, `fs_*` MCP tools, workdir skill | two agents contend for a file: the second sees the lock and holder; a terminal write is attributed. **Built** (tested against the scan and a recorded timeline; not yet run with live agents) |
| 5 | comms bus (`msg_*`), wake delivery, loop guards | agent A asks agent B a question and gets an answer with no human in the loop, with no Slack noise. **Built** (tested with a fake agent API; not yet run between two live agents) |
| 6 | learning cycle, nap trigger, schedule, digest | nightly cycle produces proposals and a summary without manual steps. **Built**, opt-in per instance (`core.learning.at`); tested with fake nap and dream |
| 7 | rule-based compliance + findings page | each rule has a test fixture that raises it |
| 8 | `core` Hermes agent (persona, Slack app, cron, MCP scope) | daily digest in Slack; compliance samples judged locally |
| 9 | AWS (later) | core as an ECS service, workdir on EFS as a group access point, Service Connect, gateway disabled |

## Open decisions

1. **Host process vs container for core.** Planned: host process (simplest lifecycle control, no
   Docker socket). Revisit if core should run on a shared machine.
2. ~~**Workdir and the unit rule.**~~ Decided as planned and built (phase 4): `workdir/group` for
   everyone, `workdir/<unit>` for that unit only, replacing `.swarm/shared` locally; containers keep
   the `/shared/<layer>` paths.
3. **Who may trigger naps and learning cycles**: built as the core on the instance's opt-in
   schedule, plus the owner (`stormo core learn`). Still open: whether the core agent (phase 8)
   may trigger them on its own or only suggest.
4. **Alert channel**: a `#swarm-ops` Slack channel through the core agent's app vs. a plain webhook
   from the service (works before the core agent exists).
5. **ChatGPT plan usage: compliance and allocation.** Whether a use complies with OpenAI's Sign in
   with ChatGPT terms and documentation is each operator's to check before the first
   `stormo core login`; the engine shows the notice and links (§1) and does not decide. It is a better
   footing than the Codex-CLI login it replaced (own OAuth client, public API, tokens held by the
   core). Each instance still decides allocation: every agent on the gateway shares one plan and its
   weekly per-app cap, so choose which agents go through the core and which go straight to an API
   connection.
6. **Retention** for activity previews (7 days) and messages (90 days after a thread's last
   message), as built; change `RetainActivity` / `RetainMessages` if the owner decides otherwise.

### Learning evidence contract

`agents/<id>/learnings/evidence-v1.json` is a separate versioned, metadata-only store (0600). Existing ledger lines and usage counts keep their formats. Snapshot sightings and timestamps never count as confirmation; they keep the roles they had before evidence (`auto_accept_min_seen`, and the ranking below once evidence comparisons tie). Existing accepted lessons remain accepted when evidence is absent, and legacy evidence is reported as unknown. Pins remain first in retention ranking; supported knowledge (confirmed, no failure or correction) by confirmations and validation time follows; then, as without evidence, seen count, last seen and id.

Only authorized feedback or task assertions can confirm a result. Views, model claims, snapshots, and a successful process exit cannot. Events are attributed to an exact subject revision and deduplicated by task and underlying source; another snapshot cannot manufacture independent support. Review exposes bounded counts and evidence types rather than source text. Evidence is the review model's input, never a rule (§6 *Review*): `auto_accept_min_seen` still decides when a lesson reaches the model, and `auto_accept_min_confirmations` is read and range-checked for compatibility but unused.

Missing stores initialize at version 1. A store that cannot be read (corrupt, oversized, invalid or an unsupported version) is never rewritten: the dream's merge refuses it (the dream reports that and goes on, see ARCHITECTURE.md), while its readers (the ledger, the compile, the review and its page) read it as no evidence, log a warning once and show it on the review page as the agent's `notices`. Replayed identical events are no-ops; conflicting event IDs and stores over 4,096 events are refused. Updates are locked and atomically replaced. No implicit eviction or conversion from historical usage occurs. Broad deployment still requires a retention/archival policy and measured quality/cost gates; deterministic regression tests do not establish live learning quality.
