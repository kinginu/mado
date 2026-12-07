package prompts

// Work items, attempts, starting sessions and the basis of statements. Facts the hub
// can stamp are stamped, not asked for.

// RecordsBasis is the one sentence about records and their basis.
const RecordsBasis = "Records are notes from earlier sessions, each with its basis and the date it was last checked. " +
	"Code and fresh measurements outrank them. If they disagree, trust the code or measurement, write a correction " +
	"with a link to your evidence, and do not edit the record silently."

// AttemptNote is told to a session that works on an attempt, once, with its first
// message (attempt number, item number, item title).
const AttemptNote = "This session is attempt %d on work item %d (%s). Before you stop, write your summary with " +
	"record_write type=attempt: what you did, what you verified with its evidence (command, log, measurement or link), what you only " +
	"inferred, and what remains open. The next session starts from that summary, not from this transcript."

// BriefTemplate is the start of a brief in the start form.
const BriefTemplate = "Goal:\nWhy it matters:\nKnown facts (with their basis):\nOut of scope:\nTools and sources:\n" +
	"Return: what you did, what you measured (with links), what you only inferred, what remains open.\n"

// BriefWorktreeLine is plain prompt text in the start form; nothing about worktrees is automated.
const BriefWorktreeLine = "Use a new git worktree and branch for this attempt."

// Notes of propose kind=session: the refusal over the daily cap (the cap) and the approval's
// outcome (item, the session and attempt ids).
const (
	SessionStartCap = "refused: this chat already asked to start %d sessions today, the limit " +
		"set by [work] starts_per_day. Continue in an existing session, or ask the owner to start one from the work item."
	SessionStartApproved = "The owner approved the session start on item %d.\n%s\n" +
		"The session does not report back by itself; read its progress with read session:ID."
)

// PatchObservedHint is added to a page_write op=patch result that changed an Observed section
// (the section ids).
const PatchObservedHint = "note: %s is Observed. If your change overturns what it said, record that with page_write op=correct " +
	"(was, now, evidence) so the history and the pages citing it see it; a wording fix needs nothing more."
