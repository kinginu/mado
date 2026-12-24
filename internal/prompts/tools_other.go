package prompts

import "strconv"

// Limits the descriptions below quote; the code that enforces them uses these.
const (
	InboxSnippetChars = 300     // search store=inbox: characters of text per match
	InboxItemBytes    = 8 << 10 // read inbox:N: bytes of text
	DirEntriesMax     = 200     // inspect what=projects per root, what=dir entries
	WebSearchResults  = 8       // web_search hits
)

// Tool descriptions of the digest job, the concierge, the vault, the approval demo and the
// web. Each must stay byte-stable.
var (
	ProposeTask      = "Propose a task for the user's todo list, derived from inbox items. The task is stored as a proposal that the user accepts or dismisses; it does nothing else."
	ConciergePropose = "Propose a plan: prepare steps (mkdir, git_init, clone, worktree) and the sessions to start. The user sees it as a card and approves or rejects it; nothing runs before that. Returns the plan id."
	SiteLogins       = "Lists the logins mado can sign the user in with in their browser, as references: ref, name, " +
		"the sites (origins) each is for and whether it has a one-time code; never usernames or passwords. " +
		"origin lists only the logins for that site."
	SiteLogin = "Signs in on the page open in the user's browser with a login from site_logins: after the user approves " +
		"it on a card, mado types the username, password and one-time code into the page; you never see them. Call it " +
		"when the page shows the site's login form. mado never submits: click the site's sign-in button yourself " +
		"afterwards. For a sign-in over several pages (username, then password, then a code), call it on each page " +
		"with the same ref: one approval covers the pages of one sign-in for about 2 minutes."
	DemoApproval = "Demonstration of mado's approval card: writes one line of text into a scratch table, " +
		"but only after the user approves it on a card. Use it when the user asks to try the approval card."
)

// Web tools.
var (
	WebSearch = "Search the web. Returns up to " + strconv.Itoa(WebSearchResults) + " results, each with a title, URL and snippet. " +
		"Use it for recent events or facts you are not sure of; read a promising page with fetch_url."
	FetchURL      = "Fetch a web page (http or https) and return its title and readable text. Long pages are truncated."
	GenerateImage = "Generate an image from a text description. The image is shown to the user directly; " +
		"do not try to describe or link it afterwards beyond a short remark."
)

// Approve is the description of Claude Code's permission prompt tool.
const Approve = "mado permission prompt: forwards the request to the user's browser."
