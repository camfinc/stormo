package cli

import "strings"

// timePage is manual/time.md: every way the agent can act later or on a change, which to pick,
// how a script becomes a job's callback, when to take the initiative, and the limits. The guide
// carries the rule; this page carries the choices.
func timePage(g guide) string {
	var b strings.Builder
	b.WriteString("# Time and triggers\n\nWhat you can set up to act later or when something changes, and which to pick.\n\n")
	b.WriteString("## Which tool\n" +
		"| You need | Use |\n|---|---|\n" +
		"| Once, soon, in this conversation (5 s to 30 days) | `follow_up` (`in` or `at`; `text` is sent as it is, `prompt` gives you a turn here) |\n" +
		"| Once on a date, or later than 30 days (up to 400) | `cronjob_manage` create, schedule `once at 2027-03-13 09:00` (or `once at monday 9am`): it runs once and completes |\n" +
		"| Follow one matter until it is settled (a sale that opens, an answer you wait for, a trip to prepare) | `cronjob_manage` create, `once at <first look>` with a `goal`: each run picks its next date or closes the job |\n" +
		"| A recurring check or report | `cronjob_manage` create with `every 2h`, `weekdays at 9am` or a cron expression; one you start unasked gets `repeat` |\n" +
		"| Act only when something changed | a job with `monitor`: a script that prints the state (no timestamps); unchanged output skips the run, changed output runs it with the diff |\n" +
		"| No reasoning needed (fetch and post) | a job with `script` and `no_agent: true`: its output is delivered as it is, empty output sends nothing |\n")
	if g.Core {
		b.WriteString("| Wait for a long capability job | `cap_start`: its notice wakes you when it ends. Never poll it with a job or a follow-up |\n" +
			"| Someone else should act | `msg_send` to them; who covers what: `agent_list` (their roles) |\n")
	}
	if g.Luau {
		b.WriteString("| A cheap decision before a scheduled turn | a Luau `on_schedule` handler: it can answer, silence or annotate the run |\n")
	}
	b.WriteString("\n## A job that steers itself\n" +
		"- `goal` says what it is for and when it is finished; `prompt`, how to check it; `notes`, what you know now; `repeat`, the most looks " +
		"(8 unless you say, at most 24); `until`, its last date.\n" +
		"- Put the first look at the next moment something can change (the sale opening, the day an answer is due), not at a fixed distance " +
		"from the event: each run then moves the date by what it finds.\n" +
		"- One per matter. `cronjob_manage list` first; when news about it reaches you, `update` that job: `notes` (they replace the old ones: " +
		"keep what still holds), and `schedule` to look sooner. Do not add a second reminder for it.\n" +
		"- In its runs, `next_look` sets the next date and the notes, or closes the job. When it closes, its reader is told why; " +
		"`update` with a `schedule` opens it again.\n")
	b.WriteString("\n## A script as a job's callback\n" +
		"- Write it in `scripts/` (it is kept across restarts), then name it in the job: `script` (runs first; its output goes into the prompt, " +
		"or is the delivery with `no_agent`) or `monitor` (decides whether the job runs).\n" +
		"- `.sh`/`.bash` run with bash, `.py` and anything else with python3")
	if g.Luau {
		b.WriteString(", `.luau` in the Luau sandbox (no processes or secrets: the safest kind)")
	}
	b.WriteString(". A non-zero exit fails the run; the runtime offers you a recovery turn.\n" +
		"- Test it once by hand before you schedule it. Secrets come from the environment, never written into the script.\n" +
		"- One script can serve several jobs: give each job its `args` (the script's argv; a `.luau` script's `nt.args`).\n\n")
	b.WriteString("## When to take the initiative\n" +
		"- A finding with a date or a condition that changes what someone should do gets a check, owned by whoever acts on it. " +
		"Yours: set it (one-time, or a few runs) and say so in one line. Someone else's: tell them")
	if g.Core {
		b.WriteString(" (`msg_send`)")
	}
	b.WriteString(", or say in your report who should check what, and when.\n" +
		"- Before you build a watch, check it is not covered already: `cronjob_manage list`")
	if g.Core {
		b.WriteString(", and `agent_list` for what the others do")
	}
	b.WriteString(".\n" +
		"- A good job you start unasked is bounded (one-time or `repeat`), reports only what changed (`[SILENT]` otherwise) and " +
		"delivers where the person reads it. Prefer updating a job to making a near-duplicate.\n\n")
	b.WriteString("## In a scheduled run\n" +
		"- A run does not create or change jobs: if your findings call for a later check, say in the report what to check, when, and who. " +
		"A job its owner allowed to plan may set one later recheck with `schedule_recheck` (the run's prompt says so when it may); one with a `goal` plans its own next look with `next_look`.\n\n")
	b.WriteString("## When a job goes wrong\n" +
		"- A runtime note tells you once, in the conversation the job was made in (all of them in the owner's), when a job fails 3 runs " +
		"in a row, is auto-paused or holds a report: fix it (`cronjob_manage update`), pause it, or tell the person.\n\n")
	b.WriteString("## Limits\n" +
		"- 20 jobs of your own, and 100 more with a `goal` (a finished one-time job holds no slot and is removed 30 days after it ran); nothing recurs more often than " +
		"every 5 minutes; a job's prompt is at most 8 KB (long instructions go in a skill the job loads).\n" +
		"- `follow_up`: 5 seconds to 30 days ahead, 20 pending per conversation; a follow-up's own turn cannot make another (use a one-time job).\n" +
		"- A one-time job missed while you were down runs when you start, told it is late; missed by more than 7 days, it expires.\n")
	return b.String()
}
