# Instances

Stormo is the engine. An **instance** is one organisation's swarm: a portable directory holding its
agents, units, personas, bridge actions and policy docs, marked by `stormo.yaml` at its root. The
engine never names an organisation; everything org-specific lives in the instance, so the same
engine checkout serves any number of instances, and an instance can move between machines, repos
or engine versions without touching engine code.

[`examples/minimal/`](../examples/minimal) is a complete instance (made-up org "Acme", two units,
three agents on needletail). It is the engine's test fixture and the template for a new one.

## Layout

```
<instance>/
  stormo.yaml                    required: marks the instance (schema below)
  units/<unit>/unit.yaml         required: at least `group` plus one unit
  units/<unit>/knowledge/*.md    human-authored policy compiled into that layer's agents
  agents/<id>/agent.yaml         one directory per agent (manifest: ARCHITECTURE.md "Layout")
  agents/<id>/SOUL.md            behavior
  agents/<id>/{skills,plugins,scripts,bench,<engine>}/   optional, as in ARCHITECTURE.md
  agents/<id>/learnings/         written by the dream; reviewed in git
  (`stormo export <agent> [--data]` packs the folder, its persona, its unit's identity and the
  bridge actions it uses into one zip; `--data` adds its naps and secret values. `stormo import`
  unpacks one, renamed with --as or into another unit with --unit, and keeps it only if it checks.)
  agents/<id>/data/              the agent's data, never in git (its own .gitignore): store/ (local
                                 naps), secrets.yaml (its own secret values; shared and unit values
                                 stay in secrets.local.yaml), agent.env (rendered for local runs)
  contacts.yaml                  optional: keys agents see and write instead of phone numbers
                                 (docs/whatsapp.md, "Contact keys"); it holds people's numbers
  personas/<slug>/               optional: look + baked avatar (agent.yaml `persona.path`)
  bridge/actions.yaml            optional: the instance's bridge actions (stormo.yaml `bridge.actions`)
  tests/                         optional: the instance's own tests (see "Tests")
  docs/, CLAUDE.md, README.md    the instance's own docs and rules
  go.mod                         when it has Go tests against the engine (see "Tests")

  # generated, gitignored, never leave the machine
  dist/                          compiled baselines, task definitions, Slack manifests
  .swarm/                        local runtime: nap store, compose, env files, core auth and core.db (PII)
  workdir/                       local shared space: workdir/group, workdir/<unit> (agents' documents, can hold client data)
  secrets.local.yaml             every secret value, 0600
```

Runtime state belongs to the instance, not the engine: moving an instance moves its naps, ports
and local secrets with it, and two instances never share a store.

## `stormo.yaml`

```yaml
name: Acme Swarm          # display name: CLI, office UI, the ChatGPT sign-in page
org: Acme                 # organisation name in text compiled into agents ("shared across all of Acme")
slug: acme                # required, lowercase; the default for every name below
author: Acme Inc          # author of generated engine distributions (default: org)

names:                    # PINNED once anything is deployed: see below
  resource: acme-stormo           # ECS family/service, /ecs/ log group, sidecar image, secret tags
  secret: acme/stormo             # Secrets Manager id prefix: <secret>/<agent>
  state_dir: acme-state           # engine-home dir for manifest `state:` (nap rules follow it)
  knowledge_skill: acme-knowledge # generated skill the agents load by name
  shared_skill: acme-shared-docs  # generated shared-documents skill

scrub:
  token_prefixes: [acme]  # `<prefix>_…` tokens the PII scrubber redacts, on top of the engine's
  kinds:                  # optional: how strict to be with a kind of data (see "How strict")
    phone: { lessons: mask, memory: anywhere }

bridge:
  actions: bridge/actions.yaml    # the instance's bridge actions (see "Plug-in points")

office:
  clocks:                         # lobby wall of the office UI
    - { city: Lisbon, tz: Europe/Lisbon }
  units:                          # each unit's room; set wall and floor for every unit: one left out
    sales:                        # gets a look picked from its id's hash (moodboard puts a photo studio in it)
      hue: "#2dd4bf"
      wall: map                   # map | board | moodboard | shelves: the back wall, and the zone that goes with it
      floor: wood                 # wood | carpet | concrete | library
      head: ana                   # the unit's lead (one of its agents): their own office, "Head of Sales",
                                  # beside the unit's on its floor, in its look (stormo check: an agent of sales)
      mood: social                # the room styled as one: focus | creative | calm | library | social picks its
                                  # floor, wall, accent colours and decor; what is set here wins over it
      decor: [sofa, rug, plants]  # accessories, taking the free corners in order: plant, plants, rug, sofa,
                                  # armchair, bookshelf, books, floor-lamp, side-table, coffee-table, bin
      frames: [office/sales/team.jpg]  # pictures on its walls: .png/.jpg in the instance, up to 6
                                  # (served at /office/frames/<unit>/<n>; stormo check: the files exist)
  floors:                         # storeys, ground floor first: the unit ids on each. Every floor has a
    - [sales, support]            # lobby with the stairs; the ground floor alone the server room, the way
    - [research]                  # in, the clocks and the robot. Without it: one floor with every unit; a
                                  # unit on no floor sits on the ground floor; a unit on two is an error

capabilities:                     # heavy or shared calls the core runs for agents (docs/capabilities.md): granted in agent.yaml capabilities:
  # audio.transcribe: {template: transcribe}   # a bundled template (transcribe, browser, video): a service booted on demand, asleep when idle
  # web.browse: {template: browser, concurrency: 3, env: {BROWSER_ALLOW_PRIVATE: "0"}}   # anything set here wins over the template
  # pdf.ocr:                        # your own service: any image speaking the worker contract (docs/capabilities.md)
  #   kind: service
  #   image: "acme/ocr:2"
  #   port: 8080                    # its HTTP port (default 8080); health: /health
  #   idle_minutes: 10              # asleep after this long without jobs (default 10); boot_minutes: 5
  #   memory_mb: 2048               # limits: memory_mb, shm_mb, cpus
  #   env: {OCR_LANGS: "eng+spa"}   # plain settings; secrets: [NAME] for values from the secrets file
  #   files: both                   # none | in | out | both: jobs take shared files, give files back (placement local only)
  #   docs: "Give PDFs; answers their text and writes .txt files."   # what agents read with cap_describe
  #   input_schema: {type: object, properties: {pages: {type: string}}}
  #   examples: [{pages: "1-3"}]
  # media.bake:
  #   description: Render an image from a prompt; input {prompt, size}, answers {url}
  #   kind: http                    # http: the core POSTs {job, agent, input}; or container: image + command, input on stdin
  #   url: https://render.example/jobs
  #   headers: {Authorization: "Bearer ${RENDER_KEY}"}   # ${NAME}: the core's secret (secrets.local.yaml shared)
  #   concurrency: 2                # jobs at once (default 1)
  #   timeout_minutes: 20           # default 15
  #   cost_usd: 0.4                 # estimated cost of one job, for metering
  # gpu.render: {kind: container, image: "acme/render:1", command: [render], secrets: [RENDER_KEY], placement: gpu}   # placement: local or a runner (container, service)
  # audio.warm: {template: transcribe, always_on: true}   # any service: booted with the core, kept up, never asleep for idling (read_only: true for a read-only root)
  # devices.gateway:              # linked devices sign in here (docs/devices.md): an ingress capability, never granted to agents
  #   template: device-gateway
  #   publish: "127.0.0.1:18630"  # the fixed loopback address your tunnel or proxy points at (below the agents' ports, 18642 up); needs core.loopback_trust: false
  #   env: {CLIENT_IP_HEADER: Cf-Connecting-Ip, CLIENT_COUNTRY_HEADER: Cf-Ipcountry}   # the headers your edge sets
placements:                       # where agents run besides local (compose here) and remote (ECS): docs/remote-core.md §6a
  # vps: {kind: runner}           # a host running `stormo runner vps`; its agents reach the core at core.urls.vps
core:
  port: 18600                     # pin the core's port (default: picked once, free of every other instance on this host, kept in .swarm/core/port)
  # listen: 10.0.0.5              # a second address beyond loopback, same port (docs/remote-core.md); needs tls
  # tls: {cert: certs/core.pem, key: certs/core.key}   # or `off`, allowed only on a private address (a tunnel or VPN encrypts)
  # url: https://core.example:18600   # where agents and clients reach this core (default: a local core at host.docker.internal)
  # urls: {remote: "https://core.internal:18600", vps: "http://10.0.0.5:18600"}   # per placement (remote = ECS; aws also accepted), wins over url
  # storage: s3://acme-shared/workdir   # mirror the shared space to S3 too (pulled at start, pushed every 5 min); default: workdir/ alone (a disk or an EFS mount)
  loopback_trust: true            # direct loopback requests read the fleet's open views without a token (default true; off for a core behind a proxy or on a shared host; must be false with an ingress capability)
  # devices: {idle_days: 30}      # linked devices unseen this long are unlinked (default 30; 0 never). docs/devices.md
  web_ui: false                   # serve the office and review pages in a browser (default false: the macOS app is the face)
  returns: on                     # return paths (docs/core.md §5): on (default), drain (no new returns; queued updates go back to the bus) or stop (no further post, for an emergency)
  llm_concurrency: 3              # model calls the core's gateway runs at once for the whole fleet, per ChatGPT connection (1 to 64; default 3); the env SWARM_CORE_LLM_CONCURRENCY overrides it. Engine-neutral: every agent on the gateway shares it (a needletail agent's own chat lanes are limits.chat_turns)
  learning:                       # the swarm core's learning cycle (docs/core.md §6); off without `at`
    at: "03:00"                   # daily start, 24-hour time; each agent is napped, then dreamed
    timezone: Europe/Lisbon       # for `at` (default: the host's)
    stagger_minutes: 2            # between agents in a scheduled cycle (default 2)
    quiet_wait_minutes: 30        # wait this long for a busy agent, then dream without a fresh nap (default 30)
    agents: [atlas]               # default: every agent
    review: auto                  # after each dream: rules in code hold what needs a person, a model approves what is
                                  # obviously safe and passes the rest to a person; it never rejects (default auto;
                                  # manual: every decision is a person's; the old auto_accept: false means manual)
    review_connection: chatgpt    # the connection the review asks (default: the default ChatGPT sign-in)
    review_model: gpt-5.6-luna    # default for a ChatGPT connection: the first model its plan lists; required for an API one
    review_prompt: review/rules.md  # your own review rules, appended to the built-in ones (a file in the instance)
    auto_accept_min_seen: 1       # a lesson is judged only once seen this many times (default 1)
    # auto_accept_min_confirmations: 1  # deprecated, unused: outcome evidence is the review model's input, not a rule
    auto_restart: false           # restart an idle running agent after the review approved something (needs review: auto)

deploy:
  aws:                            # unset fields render as <unset> and `deploy render` reports them
    account: "123456789012"
    region: us-east-2
    cluster: acme-ecs
    bucket: acme-stormo-naps
    registry: ghcr.io/acme
    execution_role_arn: arn:aws:iam::123456789012:role/ecsTaskExecutionRole
    task_role_arn: arn:aws:iam::123456789012:role/acme-stormo-task
    efs: { file_system_id: fs-…, access_points: { group: fsap-…, sales: fsap-… } }
```

**Pinned names.** Everything under `names:` ends up somewhere that outlives a deploy: ECS service
and task family names, Secrets Manager ids, the `state_dir` the nap rules snapshot, and skill names
the agents' own SOULs and skills refer to. Write them out explicitly once an instance has deployed
anything, and keep a test that asserts them. Renaming one
is a migration, not an edit. `name`, `org`, `author` and `office` are cosmetic and safe to change.

**Scrub.** Everything that crosses from an agent's runtime into git (lessons, skills, schedules,
settings) is scrubbed (`pkg/learning`). The engine's generic rules find secrets (`<prefix>_…`
tokens, hyphenated `sk-…` API keys such as `sk-or-v1-…` and `sk-proj-…`, JSON Web Tokens, bot
tokens, `Bearer …`, Slack tokens), emails, cards and phones. A match must also look like
what its rule is after (`pkg/learning/scrubcheck`), so lookalikes stay as they are: a prefixed token
needs a generated-looking tail (digits and letters, or both cases), so `acme_daily_report` is a name;
a hyphenated key needs a generated run of 16 or more letters and digits between its hyphens and
underscores (digits and letters, or both cases a quarter each), so `sk-daily-report-2024` and a
stylesheet's `sk-spinner-double-bounce` are names; a JSON Web Token's header must decode to JSON naming
its `alg`;
addresses on reserved domains (`example.com`, `.test`, …) and chat group ids (`…@g.us`) are not a
person's; a card is 14 to 19 digits passing Luhn (a 13-digit run is an epoch in milliseconds), not
glued to a slug, a path or a decimal point, and written in groups only if one has four digits; a
phone has a `+` or separators, or is a bare run of 11 or 12 digits, and is never the tail of a
longer digit run, a decimal (`43758.5453`) or a list of decimals. No personal-data hit, the
instance's rules' included, lies inside an encoded blob (a long base64 run: an integrity hash, a
data URI) or a drawing (a quoted string that is wholly SVG path data, a `viewBox`, `points`). Bare national numbers shorter than that (8-digit mobiles, 10 digits without the
country code) are the instance's to add, as a `scrub.rules` entry of kind `phone` shaped like its
own countries' numbers. An instance rule's `require` patterns must each match the hit: use them to
keep a broad pattern off lookalikes (a letter past `F` keeps 6-character codes off hex colours).

**How strict: `scrub.kinds`.** Whether a phone number or a booking code is sensitive depends on the
business, so an instance may choose for each kind: the engine's `card`, `email` and `phone`, and those
of its own `scrub.rules`. Without an entry, a kind has the first value of each setting:

| Setting | Values |
| --- | --- |
| `lessons` | `hold`: a lesson that held it waits for a person. `mask`: it is masked just the same (`[PHONE]`), then reviewed as any other lesson |
| `memory` | `private`: an agent-wide memory (one recalled in every conversation) may not hold it. `anywhere`: it may (the engine's kinds only) |
| `off`, instead of the two | nothing looks for this kind here |

A secret is always masked and held. With `mask`, the entry still records what was found, so promoting
it to a unit or the group is refused as before, and skills, scripts, schedules and settings that hold
something masked still wait for a person. A memory about a person (kind `user`) is never agent-wide, and a learning
the owner exports by hand may hold none of the three engine kinds, whatever is set.
The runtime is given `memory` and `off`: an image older than the setting refuses a `needletail.yaml`
that has it, so roll every agent's image before setting one.

Changing a rule, or turning a kind off, changes what a text scrubs to, so a lesson that was flagged and is no longer comes
back once as a new lesson (its ledger id is its scrubbed text's).

## How the engine finds the instance

First match wins:

1. `--instance <dir>` on any command;
2. `STORMO_INSTANCE`;
3. the nearest `stormo.yaml` at or above the working directory;
4. the nearest at or above the `stormo` binary itself (a binary built inside its instance's
   `stormo/` checkout finds that instance from any directory).

Commands that need no instance (`stormo --help`, `stormo version`) run anywhere; every other one
stops with an error rather than guessing, since an instance's names decide nap paths and secret ids.

Commands print the instance they use (`stormo --help` shows it). `SWARM_HOME` is not the
instance: inside a sidecar it is the agent's engine home.

## Plug-in points

- **Bridge actions.** `bridge.actions` names a YAML file (relative to the instance) listing the
  instance's actions. Each is owned by a unit or `group` (the first segment of its name), and
  `stormo check` refuses an agent listing an action of another unit. Only `check` and the bridge
  read it, never the sidecars:

  ```yaml
  - name: sales.crm.deals.list          # <unit|group>.<system>.<resource>.<verb>
    description: List deals from the CRM (read-only).
    inputSchema: {type: object, properties: {dateFrom: {type: string}}, additionalProperties: false}
    secrets: [CRM_API_TOKEN]            # held by the bridge, not the agent
    mutates: false                      # true needs an explicit approval path
    http:
      method: GET
      url: https://crm.example.com/api/deals
      auth: {bearer_secret: CRM_API_TOKEN}
      query: from_input                 # non-empty input fields become the query string
  ```

- **Personas.** `persona: {path: personas/<slug>}` resolves inside the instance; add
  `repo: <dir>` for a persona kept in a sibling repo (resolved against `SWARM_REPOS_DIR`, default
  the instance's parent). A persona is one agent's look (its office character `sprite:`, its `desk:`
  and the `## Avatar lock` a portrait is baked from), so each agent normally has its own:
  `stormo new agent` with a `look` writes `personas/<id>`, and `stormo look show|set` edits it.
- **Connections** (`connections:`): named ways to reach models, voice and tools APIs, `{name, kind: chatgpt|openrouter|openai|anthropic|custom|elevenlabs|apify|comfy|tavily|brave, base_url?, key?}`;
  `key` is the API key's env var NAME (values stay in the secrets: `stormo secrets set shared NAME`, set once
  for every agent that declares it). Every kind serves models except `elevenlabs`, which serves voice, and
  `apify` (web scraping and data, `https://api.apify.com/v2`), `comfy` (Comfy Cloud image and video
  generation, `https://cloud.comfy.org`), `tavily` and `brave` (web search, `https://api.tavily.com` and
  `https://api.search.brave.com`), which serve tools: APIs the agents' skills and scripts call with the
  key, or for `tavily` and `brave` the provider a needletail agent's `web_search` asks (its
  `engine/needletail/config.yaml` `web.search.provider`; the runtime reads the default key names only). Every
  instance has `openrouter`, `chatgpt`, `elevenlabs` (key `ELEVENLABS_API_KEY`), `apify` (key
  `APIFY_API_TOKEN`), `comfy` (key `COMFY_API_KEY`), `tavily` (key `TAVILY_API_KEY`) and `brave` (key
  `BRAVE_SEARCH_API_KEY`) unless it redefines them.
  An agent's `model.provider` names an API connection serving models (and declares its key under
  `secrets:`); `model.local.connection` names the ChatGPT sign-in the core serves it with (default
  `chatgpt`); `voice.provider` names a voice connection (its key declared too), and
  `core.learning.review_connection` one serving models. An agent uses a tools API by declaring its key under
  `secrets:` or `optional_secrets:`; nothing else names it. `stormo connections add|remove` edits the list;
  `stormo connections voices|check` list a voice connection's voices and what its key may do.
- **Voice** (agent.yaml `voice:`, optional, engine-neutral): `{provider (elevenlabs), id, name, model,
  settings {stability, similarity}, speak (auto|never), listen (true), language, max_seconds (120; 10 to 300)}`.
  Without it the agent has no voice. needletail renders `listen` as its speech-to-text (`stt:`, which
  `voice:` replaces) and `speak: auto` as its `tts:`: the agent answers with a voice note when it
  decides to, and with no `id` picks a voice of its own, proposed for review (docs/needletail.md
  §4.9). Hermes ignores it.
- **Engines.** Agents pick `engine.kind`; what only that engine reads lives in `agents/<id>/engine/<kind>/`
  (format 0: `agents/<id>/<engine>/`). agent.yaml itself is engine-neutral (format 1,
  docs/agent-standard.md); `stormo migrate agent` brings a format-0 agent there. Two engines, one
  per agent, mixed freely in an instance:
  - **needletail** (docs/needletail.md), Stormo's own Go runtime: the example's agents, so an
    instance made from the example template starts on it, and `stormo new agent` borrows the
    instance's most common engine, version and tag. Its settings are
    `engine/needletail/config.yaml` (timezone, Luau grants, Slack listening; the example's atlas
    shows each).
    - **Published images.** The image is public at `ghcr.io/camfinc/needletail` for linux/amd64 and
      linux/arm64. Each release is published as `:<tag>` (pin it with `version: 0.5.2`), and every
      commit on main as `:dev-<sha7>` (pin it with `version: 0.1.0-dev.<sha7>`,
      `image_tag: dev-<sha7>`).
    - **What `stormo start` does with it.** It runs the image as `needletail:<tag>`. When that is
      not on the machine, it pulls the published one and tags it with that name, so no checkout
      and no build is needed.
    - **The example's pin.** The example pins `version: 0.1.0-dev.2084e89`,
      `image_tag: dev-2084e89`, a commit from before main's images were published. Either move its
      agents to a published tag, or build that one from a checkout of the engine, which is still
      how to run an unpublished commit:
      `docker buildx build -f deploy/needletail/Dockerfile --build-arg VERSION=0.1.0-dev.2084e89 -t needletail:dev-2084e89 --load .`
      A later commit's build, tagged `dev-<sha>` with the agents' tags moved to it, works the same.
      A local build always wins over the published image.
  - **Hermes** (`engine.kind: hermes`): the image `nousresearch/hermes-agent`, pinned by
    `image_tag` (for example `version: 0.21.5`, `image_tag: v2026.9.24`); its settings are
    `engine/hermes/config.yaml`. Choose it for what needletail does not run yet: pairing, spoken (voice)
    replies, Hermes' other chat commands (`/model`, `/btw`, …), streaming replies, plugins. (Needletail
    runs Telegram, Slack slash commands — `/new`, `/agent-status`, `/memory`, `/jobs`, `/stop`, `/trust`,
    `/help`, named by `engine/needletail/config.yaml`'s `slack.commands` — approvals and voice-note
    transcription; docs/needletail.md §4.9, §4.14.) To move an agent, change its
    `engine:` block and move what it keeps under `engine/<kind>/` (needletail's `timezone:` is
    Hermes' `timezone:`); its skills, SOUL, schedules and Slack channel stay as they are.

## Tests

The engine's suite (`cd stormo && go test ./...`) runs on `examples/minimal` only, so it passes
without any real instance (Hermes' tests use `pkg/engine/hermes/hermestest`: a copy of the example
with its agents laid over on Hermes). An instance checks its own agents two ways, pick either:

- **Black box, any language.** `stormo inspect <agent> [--target aws|local]` prints everything the
  engine computes for an agent as JSON: the manifest as it runs, container env, file and skill
  hashes, the parsed engine config, the task definition and policy. Assert on it with whatever
  the instance already uses (`jq`, a shell script, a test runner).
- **Go tests against the engine's packages.** Make the instance a Go module that points at the
  vendored engine, and import `github.com/camfinc/stormo/pkg/...` from `tests/*_test.go`
  (`go test ./tests/` from the instance):

  ```
  module github.com/acme/swarm
  go 1.26.2
  require github.com/camfinc/stormo v0.0.0
  replace github.com/camfinc/stormo => ./stormo
  ```

Worth having in every instance: a pinned-names test, one test per agent with scripts or unusual
config, and checks over every agent (cron delivery, approval timeouts).

## Vendoring the engine

The instance pins the engine; the engine never points at an instance. Pick one:

| | how | update | fits |
|---|---|---|---|
| **submodule** (recommended) | `git submodule add https://github.com/camfinc/stormo.git stormo`, then `cd stormo && go build -o bin/stormo ./cmd/stormo` | `git -C stormo pull && git add stormo` | editing engine and instance together |
| sibling checkout | build once, then `stormo --instance ~/acme …` or run it inside the instance | `git -C ~/stormo pull` and rebuild | one engine, several instances |
| release binary | `stormo` from a release (once published), pinned by version | install the new release | CI and servers that never edit the engine |

The agents' sidecars run the engine's own image, `stormo-sidecar:<engine version>`. A source
build makes it from `docker/sidecar.Dockerfile` the first time `stormo start` needs it (and on
every start from a checkout with uncommitted changes); a release pulls
`ghcr.io/camfinc/stormo-sidecar:<version>`. Locally the instance's files are mounted into it;
for ECS, `docker/instance.Dockerfile` adds them as one layer per agent.

Each engine version, engine pin and capability template revision is a new image, so a local
`stormo start` or `restart` ends by removing the ones nothing needs any more
(`stormo images prune [--dry-run]` does only that). It keeps what any container uses, running or
stopped, what any agent of the instance pins, this engine's sidecar and each capability's current
image, and the two newest of each kind. Another instance on the same machine can lose an older
image it pins but is not running: its next start pulls it again, or for an unpublished commit it
is built again as above. The engine's Dockerfiles keep Go's caches in BuildKit cache mounts, so a
new engine version adds little more than its binary to Docker's build cache.

## Starting a new instance

```sh
stormo new instance ~/acme --name "Acme Swarm"           # stormo.yaml, the group unit, .gitignore, git init
stormo new instance ~/demo --name "Demo" --template example   # the Acme example under the new name
```

The example's agents run needletail. Pin them to a published image or build theirs first (see
"Engines" above), or switch an agent to Hermes before starting it.

The macOS app does the same from File › New Instance…, in `~/Library/Application Support/Stormo/Instances/`
by default. By hand, from a checkout of the engine:

```sh
cp -R stormo/examples/minimal ~/acme && cd ~/acme && git init
$EDITOR stormo.yaml units/ agents/        # your org, units and first agent
git submodule add https://github.com/camfinc/stormo.git stormo
(cd stormo && go build -o bin/stormo ./cmd/stormo)
stormo/bin/stormo check && stormo/bin/stormo secrets init   # then fill secrets.local.yaml (gitignored)
```

Add `dist/`, `.swarm/`, `workdir/` and `secrets.local.yaml` to the instance's `.gitignore`
before the first build.
