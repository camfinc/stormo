# Tables

Agents keep two kinds of structured data, and each lives in exactly one place:

- **An agent's internal data** stays with the agent: its scripts' SQLite databases and files under
  its state directory (agent.yaml `state:`), and the runtime's own state. Nobody else reads it, not
  even people; it works with the core down. It is saved by the naps, and each day's copy is kept
  for 30 days past nap pruning ([State keeps](#state-keeps)).
- **Shared tables** live in the core. An agent declares each one in its agent.yaml; the core creates
  it, migrates it when the definition changes, and lets other agents and people reach it as the
  table's `access` says. A table belongs here when someone besides its agent reads or writes it.

What an agent needs to decide its next step (what it already saw, what it already sent) belongs
in its internal data: a core that is down then delays what the agent shares, never what it decides.
Tables are for records (orders, leads, metrics, findings), not for an agent's to-do list.

## Declaring a table

```yaml
# agents/atlas/agent.yaml
tables:
  leads:
    description: Companies worth a call, with what we know of them.
    columns:
      email: {type: text, required: true}
      company: text
      score: number
      last_contact: time
      notes: {type: text, description: what was said, was: comments}
      extra: json
    key: [email]
    indexes: [[score], [last_contact]]
    access: {unit: write, group: read, people: read}
```

- **Names**: lowercase words joined by single underscores (at most 48 characters). The core keeps
  the table as `<agent>__<name>` in `tables.db`; agents and people call it `<agent>.<name>`
  (`atlas.leads`), and an agent may call its own just `leads`.
- **Column types**: `text`, `integer`, `number`, `bool`, `time` (RFC 3339 or a date; kept as Unix
  milliseconds, read back as RFC 3339), `json` (any JSON value). `required: true` refuses a new
  row without it. A leading `_` is the core's: every row has `_id`, `_created`, `_at` (last
  write), `_by` (the agent, or `person:<token name>`) and `_untrusted`.
- **key**: the columns that identify a row (up to 4; not json). A put with an existing key updates
  that row, changing only the columns it names. Without a key every put adds a row (or updates the
  one its `_id` names).
- **access**: who reaches the table besides its agent, each `none` (default), `read` or `write`:
  - `unit`: the agents of the table's unit;
  - `group`: every agent of the swarm (the unit always reaches at least as far);
  - `people`: persons holding a token: the owner's app, the CLI, personal tokens. Linked devices
    never reach tables.

  There is no grant to one agent of another unit: across units, a table is shared with `group`, as
  the shared documents are.
- **untrusted: true**: the rows hold input from outside the swarm (a client's messages, a web
  page), whoever writes them, so reading any row marks the reader's run ([Marks](#marks)). Scripts
  write without a run's mark, so a table a script fills from outside text should say so.
- Bounds: 32 tables per agent, 64 columns, 8 indexes, 500 000 rows per table, 64 KiB per value.

`stormo check` validates the definitions with the rest of agent.yaml.

## How the core keeps tables up to date

The core reads every agent's agent.yaml at boot, before every table call, and every minute,
and brings each table to its definition:

| change | what happens |
|---|---|
| new table | created, with its indexes |
| new column | added (existing rows have no value) |
| `was: <old>` on a column or a table | renamed, values and rows kept |
| a column's type | every value converted (`"7"` to 7, 3.0 to 3, …); refused if one does not fit |
| key or indexes | rebuilt; a key that rows share, or that some rows lack, is refused |
| a column removed | hidden; its values stay, and declaring it again brings them back (checked against the type) |
| a table removed | retired: hidden, rows kept until the owner runs `stormo tables drop` |

A change that is refused leaves the table on its last applied definition (writes keep working
with it), except what needs no migration: `access`, `untrusted` and the description apply at once,
so narrowing who reaches a table never waits on a type that does not fit. The error shows in `table_list`, `stormo tables` and the app, and the core tries again
when the definition changes or at its next boot. A change that rewrites values, the key, a name
or drops a table is preceded by a snapshot. An agent.yaml that does not load changes nothing;
only a definition read in full retires a table.

## Agents defining their tables

An agent proposes a table, a change to one, or its removal with `table_define`, giving the whole
definition and a reason. The proposal waits for a person (`stormo tables proposals`, the app's
Tables page). It says what it changes and whether it **widens** access (lets more agents or people
in). Accepting writes the definition into the agent's agent.yaml by a merge patch (comments and
order stay) and the core migrates the table at once; the agent hears the decision as a core notice.
Rejecting leaves everything as it was. A newer proposal for the same table supersedes an open one.

## The agents' tools

Over the core's MCP server (`mcp_core_<name>` in the agent):

| tool | does |
|---|---|
| `table_list` | the tables the agent reaches (its own and the ones shared with it), with columns, key, its level, rows, last write; and its proposals |
| `table_rows` | rows by `where`, `order` (`["-score"]`), `columns`, `limit` (≤ 500), `offset` |
| `table_count` | a count, or counts by up to 4 columns (`by`) |
| `table_put` | add or update up to 200 rows |
| `table_delete` | rows by `ids` or by `where` |
| `table_define` | propose a definition or a removal |

`where` is `{"column": value}` (equal; `null`: no value) or `{"column": {"gt"|"gte"|"lt"|"lte"|"eq"|"ne": v,
"in": [..], "contains": "text", "like": "pat%", "null": true}}`; conditions are joined with AND,
and `_id`, `_at`, `_created` and `_by` work too. A table an agent cannot reach is reported as
unknown. Scripts call the same tools over `/mcp` with the agent's core key; Luau tools with the
`core:table_*` capabilities.

## Marks

A row written by a run that holds untrusted input keeps that run's mark (`_untrusted`), as a
message on the bus does; an unmarked update keeps a mark the row had. Reading marked rows, or any
row of an `untrusted` table, marks the reader's run. The core gives marked rows only to a runtime
that says it applies those marks (the call's `_meta.row_marks`); another runtime gets the
unmarked rows and a `withheld` count. A plain count carries no words and never marks; counts by
group show values, so groups over marked rows mark too. A marked run may read and put rows; it
deletes rows or proposes a table only with a person.

## People

`stormo tables` (and the app's Tables page) shows the tables whose `people` access is read or
write, with their rows, and the agents' proposals:

```
stormo tables                                   # tables and open proposals
stormo tables rows atlas.leads --where '{"score": {"gte": 5}}' --order -score --limit 20
stormo tables count atlas.leads --by company
echo '[{"email": "ann@example.com", "score": 7}]' | stormo tables put atlas.leads
stormo tables delete atlas.leads --ids 4,9
stormo tables accept 12 --note "fine"           # or reject
stormo tables retired | stormo tables drop atlas.old_leads
```

The routes are in [api.md](api.md) (`/api/tables`).

## Backups

`tables.db` sits beside core.db (`.swarm/core/tables.db`, 0600) and is snapshotted with
`VACUUM INTO` into `.swarm/core/backups/tables/`: every hour (the last 48, then the last of each
day for 30 days), before a change that rewrites rows (the last 20) and on demand
(`stormo tables backup`, kept until removed). Restoring needs the core stopped:

```
stormo core down
stormo tables backups
stormo tables restore tables-20260131T090000Z-hourly.db                 # the whole file
stormo tables restore tables-20260131T090000Z-hourly.db --only atlas.leads,nova   # some tables' rows
stormo core up
```

The current file is kept as a `pre-restore` snapshot first. Snapshots stay on the core's machine;
copying them elsewhere is the instance's call.

## State keeps

Naps go once the dream folds them, keeping the newest 3, so before a prune deletes anything the
newest nap of each day leaves a keep (`<agent>/keeps/<YYYYMMDD>.json` in the nap store): that nap's
state files only, never learning material or raw sessions. Bodies stay while a keep names them;
a keep goes after 30 days. An agent's state can hold personal data (a contacts database, per-person
decision logs), so a row the agent deletes stays in the keeps for up to 30 more days: weigh that
when an agent's data must be forgotten sooner. Unchanged files are stored once across keeps.

```
stormo state keeps atlas
stormo state export atlas 2026-01-31 --out ~/restore-atlas   # the files at their home paths
```

Put back what is needed into the agent's home with the agent stopped.

## Files

`tables.db` is a persisted format. Its own tables (`stormo_tables`: the applied definitions;
`stormo_table_proposals`) move forward by `PRAGMA user_version`, like core.db. An agent's table is
`<agent>__<name>` with `_id INTEGER PRIMARY KEY, _created, _at, _by, _untrusted` before the
declared columns, which carry no SQLite type: the core checks every value against the definition.
Code: `pkg/manifest/tables.go` (definitions), `pkg/core/tables*.go` (store, migrations, tools,
routes, CLI, snapshots), `pkg/loop/keeps.go` (state keeps).
