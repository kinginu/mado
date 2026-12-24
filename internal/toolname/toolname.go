// Package toolname holds the name of every tool mado offers a model, so a rename
// touches one place. The descriptions are in internal/prompts under the same names;
// ui/toolnames.js mirrors this list for the web UI.
package toolname

// General tools (internal/tools).
const (
	WebSearch     = "web_search"
	FetchURL      = "fetch_url"
	GenerateImage = "generate_image"
)

// The hub tools of chats and code sessions (DESIGN §35.1): a few general verbs over
// pages, maps, records, work items and the inbox.
const (
	Search      = "search"
	Read        = "read"
	RecordWrite = "record_write"
	RecordQuery = "record_query"
	PageWrite   = "page_write"
	MapWrite    = "map_write"
	Guide       = "guide"
	// Propose is the hub tools' proposal (a record type, a map change, a session) and,
	// with its own definition, the concierge's plan; no session gets both.
	Propose = "propose"
)

// The concierge's own tool besides propose.
const Inspect = "inspect"

// The digest job's tool, kept for workers that predate the hub's tool list.
const ProposeTask = "propose_task"

// Old names: the relay maps a call of one of them to the tools above (tool_alias.go),
// for sessions that still hold the earlier list. Not offered any more.
const (
	KBOutline         = "kb_outline"
	KBMap             = "kb_map"
	KBRead            = "kb_read"
	KBSearch          = "kb_search"
	KBPageCreate      = "kb_page_create"
	KBPatch           = "kb_patch"
	KBItem            = "kb_item"
	KBPropose         = "kb_propose"
	KBMore            = "kb_more"
	KBGuide           = "kb_guide"
	KBStatus          = "kb_status"
	KBVerify          = "kb_verify"
	KBCorrect         = "kb_correct"
	WorkItems         = "work_items"
	WorkItem          = "work_item"
	WorkSave          = "work_save"
	AttemptUpdate     = "attempt_update"
	SessionStart      = "session_start"
	SessionStatus     = "session_status"
	RecordTypes       = "record_types"
	RecordAdd         = "record_add"
	RecordUpdate      = "record_update"
	RecordDelete      = "record_delete"
	ProposeRecordType = "propose_record_type"
	SearchInbox       = "search_inbox"
	GetItem           = "get_item"
	ListTasks         = "list_tasks"
	CreateTask        = "create_task"
	UpdateTask        = "update_task"
	ListMachines      = "list_machines"
	ListProjects      = "list_projects"
	InspectDir        = "inspect_dir"
	ListProfiles      = "list_profiles"
)

// Tools of light chat.
const (
	SiteLogins   = "site_logins"
	SiteLogin    = "site_login"
	DemoApproval = "demo_approval"
)

// The browser tools of chats (DESIGN §36.7). Each merged tool names its concrete
// action in its input (look mode, act do); the worker, the gate and the log see that.
const (
	BrowserOpen    = "browser_open"
	BrowserLook    = "browser_look"
	BrowserAct     = "browser_act"
	BrowserFiles   = "browser_files"
	BrowserHandoff = "browser_handoff"
)

// Approve is Claude Code's permission prompt tool on the mado MCP server.
const Approve = "approve"

// Decide is the auto-mode classifier's forced tool.
const Decide = "decide"

// AlertVerdict is the inbox alert judge's forced tool.
const AlertVerdict = "alert_verdict"
