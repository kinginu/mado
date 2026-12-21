package prompts

// Notes mado writes into a conversation or a tool result for the model.

// RateLimitContinue is sent when a usage limit reset after a rejection that came
// mid-turn, with no message of the user's to send again.
const RateLimitContinue = "The usage limit has reset. Continue the work you were doing when the limit was hit; do not repeat finished steps."

// ToolRoundLimit answers the calls of a turn that reached its tool-round limit (the limit).
const ToolRoundLimit = "Not run: this message reached its limit of %d tool rounds. " +
	"Without calling tools, tell the user briefly what is done and what is left; they can reply to continue."

// FetchSearchPage refuses a search engine's result page in fetch_url when a search
// backend is configured; a code session searches with Claude Code's own tool.
const FetchSearchPage = "fetch_url does not read search engine result pages: they are mostly scripts and ads, " +
	"and many engines refuse automated reads. Use the web search tool for the query instead."

// Approval notes: the tool result while a card waits (approval id, the card's title),
// and the outcomes that did not run (approval id, title).
const (
	ApprovalWaiting = "approval_id: %s\nThis action has NOT run. It waits for the owner's decision on a card in mado (%s). " +
		"Do not call the tool again for it and do not try to reach the same result another way. " +
		"End your turn now with one short sentence; mado tells you the outcome when the owner decides."
	ApprovalRejected       = "Approval %s: the owner rejected %q."
	ApprovalRejectedReason = " Their reason: "
	ApprovalRejectedTail   = "\nIt did not run. Do not retry it or reach the same result another way unless the owner asks."
	ApprovalExpired        = "Approval %s: %q expired without a decision from the owner. It did not run."
	ApprovalInterrupted    = "Approval %s: the owner approved %q, but the hub stopped while it ran, so whether it took effect is unknown. " +
		"Do not run it again without asking the owner."
)

// PlanProposed is the concierge's propose result (the plan id).
const PlanProposed = "plan_id: %s\nThe plan is shown to the user as a card with Approve and Reject. Nothing has run yet. " +
	"End your turn now with one short sentence; mado sends you the outcome when the user decides."

// RecordTypeProposed is propose kind=record_type's result (the proposal id, what it proposes).
const RecordTypeProposed = "proposal_id: %s\nThe %s is shown to the user as a card with Approve and Reject. " +
	"It is not active yet: do not record with it until mado tells you the user approved it."

// The context note of a session started from the knowledge base: its lines, then
// RecordsBasis.
const (
	ContextLead    = "This conversation was started from the user's knowledge base."
	ContextPage    = "Page: %q (read page:%s before you rely on what it says)."
	ContextSection = "The user asks about the section %q of page %s (read page:%s#%s)."
	ContextFolder  = "Folder: %s (use it as the prefix for search)."
	ContextMap     = "Its map: %q (read map:%s shows it)."
)

// Outcomes of record type proposals (the type's name, its title, the error).
const (
	RecordTypeApproved       = "The user approved record type %s (%s); it is active now."
	RecordTypeDecided        = "The record type proposal %s was already decided."
	RecordTypeDecidedUnnamed = "The record type proposal was already decided."
	RecordTypeInvalid        = "The user approved record type %s, but it could not be saved: %s"
	RecordTypeRejected       = "The user rejected the record type proposal %s. It was not created."
)

// PlanRejected tells the concierge the user rejected a plan (the plan id).
const PlanRejected = "The user rejected plan %s. Nothing was run."

// ApprovalResult is an approved ask read's outcome (approval id, title, scope, tool, result).
const ApprovalResult = "Approval %s: the owner approved %q (%s). Result of %s:\n\n%s"

// Answers to Claude Code's permission prompt and question card when the user says no,
// and the auto-mode policy's denial (the rule).
const (
	UserDenied     = "The user denied this in mado."
	UserDismissed  = "The user dismissed the question in mado."
	PolicyDenied   = "mado policy denied this: %s; ask the user in your reply if it is needed"
	DaemonLost     = "mado: the connection to the worker daemon was lost during this call, so its outcome is unknown (the tool may or may not have run); check before trying again"
	HubLost        = "mado: the connection to the hub was lost during this call, so its outcome is unknown (the tool may or may not have run); check before trying again"
	DigestJobNoAsk = "mado: a digest job runs without permission prompts."
)

// Notes in fetch_url's item list of an RSS or Atom feed: why the feed was cut off
// (a short reason), and the items shown when not all fit (shown, total, the limit).
const (
	FeedCut   = "[The feed was cut off (%s); its later items are missing.]"
	FeedShown = "[%d of %d items shown, the newest; the older ones did not fit in %d characters, even without summaries.]"
)
