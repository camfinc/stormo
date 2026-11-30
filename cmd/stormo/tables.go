package main

import (
	"github.com/camfinc/stormo/pkg/core"
	"github.com/camfinc/stormo/pkg/instance"
)

// tablesUsage is `stormo tables`' part of the usage (docs/tables.md).
const tablesUsage = `  tables [--all]                         the agents' shared tables people can reach, and the agents' table proposals (--all: decided ones too)
  tables proposals [--all]               the agents' proposed table definitions, with what each changes
  tables accept|reject <id> [--note n]   decide a proposal (accept writes it into the agent's agent.yaml; the core migrates the table)
  tables rows <agent>.<table> [--where '{"col": v}'] [--order a,-b] [--columns a,b] [--limit n] [--offset n]
  tables count <agent>.<table> [--where …] [--by a,b]
  tables put <agent>.<table>             add or update rows: a JSON array on stdin (when the table's people access is write)
  tables delete <agent>.<table> (--ids 1,2 | --where …)
  tables retired | drop <agent>.<table>  tables gone from agent.yaml (rows kept) | remove one's rows for good
  tables backups | backup                the snapshots of tables.db | take one now
  tables restore <snapshot> [--only <agent>.<table>,<agent>]   with the core stopped: the whole file, or some tables' rows
`

func tablesCmd(inst *instance.Instance, sub string, rest []string) error {
	return core.TablesCommand(inst, sub, rest, core.TablesFlags{Where: *fWhere, Order: *fOrder, Columns: *fColumns, By: *fBy, IDs: *fIDs,
		Note: *fNote, Only: *fOnly, Limit: *fLimit, Offset: *fOffset, All: *fAll}, output())
}
