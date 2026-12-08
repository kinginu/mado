package prompts

// Descriptions of the hub tools of chats and code sessions (DESIGN §35.1). Each says
// what the tool is for and when to prefer it over its neighbour; grammar and examples
// are guide topics. Each must stay byte-stable.
const (
	Search = "Find things by words across the user's pages, records (work items and attempts included), inbox and " +
		"map items, or in one store. Returns handles (page:ID#SECTION, record:N, inbox:N, item:ID) with titles and " +
		"snippets; open one with read. Prefer record_query for exact filters, dates and totals. [ask] hits show the " +
		"handle and title only."
	Read = "Open a handle: outline (the user's maps; start here for the knowledge base), map:ID or map:ID/ITEM (a " +
		"subtree with each node's page#section and version), page:ID or page:ID#SECTION (the reader view; every section " +
		"carries v=N, the version page_write needs), record:N (a work item comes with its attempts), inbox:N, " +
		"session:ID (its state and attempt summary), more:H (the rest of a long result, with the cursor its marker " +
		"gives). [ask] content needs the owner's approval: the read becomes a request and mado tells you the outcome."
	RecordWrite = "Add, change or delete records: the user's life log (record a fact once, when the user tells " +
		"it) and work items (type work: issues, tasks, investigations, designs; the state of work lives there, so update " +
		"the same item as it moves on). type attempt writes this session's own attempt summary. Fields per type: guide " +
		"topic=record-types; work and attempts: topic=work. Errors name the field to fix."
	RecordQuery = "List records with exact filters (types, dates, project, field values in where) or aggregate a " +
		"field per day, week or month. Query instead of relying on the conversation; past conversations are chat_digest " +
		"records. type work lists work items, by default of this session's project (project * for all). For words " +
		"across everything prefer search."
	PageWrite = "Write a page. op=create from its type's skeleton (guide topic=type:NAME); op=patch edits sections " +
		"(all or nothing), quoting the v=N read showed: a stale version answers with the current text to redo the " +
		"edit on; op=header sets title, properties (状態, 期間…), basis; op=verify records that an observed " +
		"section still holds; op=correct overturns what a section said, keeping history and flagging pages that cite " +
		"it (a wording fix is a patch). Call guide topic=workflow before the first write."
	MapWrite = "Change map items and node status: op=create or update an item (the concept maps place and pages " +
		"describe), op=link a page section to the item it describes, op=status of a node on a project map, only after " +
		"a result or a milestone you saw, never a guess. Find items with search store=items; structure changes of a " +
		"map go through propose."
	Propose = "Ask the owner for what needs their card: kind=record_type (a new type, or a change to one of the " +
		"user's own; guide topic=define-record-type), kind=map (structure changes; topic=map-changes), kind=session " +
		"(start a chat or code session on a work item, with its own attempt; topic=work). Nothing happens before the " +
		"owner approves; mado tells you the outcome."
	Guide = "How to write pages, records and work items, and what exists now: the workflow, page types and " +
		"skeletons, the 要点 rule, links, math, figures, basis, checker problems, record-types (the user's types, " +
		"fields and the time now), work. No topic lists the topics. Call it before writing."
	Inspect = "Look at the user's machines before proposing: what=machines (online machines, their roots, Claude " +
		"Code version, live sessions), projects (top-level directories of each root of a machine, newest first), dir " +
		"(one directory: entries, README start, git state, languages), profiles (the profiles a session can use and " +
		"the one used last)."
)

// GuideWork is guide topic=work: work items, attempts and starting sessions.
const GuideWork = `Work items and attempts.
A work item is a record of type work (kind issue, task, investigation or design; status planned, active, waiting, done, merged, closed, or proposed for one the owner has not accepted yet). Its state lives in the record, not in a chat: read it (read record:N) and update the same item as work moves on (record_write op=update type=work id=N data={...}; keys replace, null removes). A waiting item says what it waits for in blocker. mado stamps the date and the session. A new item takes this session's project; project "" puts it in the inbox (tasks without a project). record_query type=work lists items; where={"kind":"task","status":["planned","active"]} narrows them.
An attempt is one session's try at an item. record_write type=attempt data={approach, status (ongoing or inconclusive), goal, outcome, verified: [{statement, evidence}], inferred: [...], changed: [{old, new, evidence, correction}], dead_ends, next_step, artifacts} writes this session's own summary (keys replace); a session without an attempt opens one by adding item and approach. Put under verified only what you checked, with the command, log, measurement or link, because a later session trusts it; the rest goes under inferred. Adopting or dropping is the person's decision.
propose kind=session {session_kind chat|code, item, approach, brief, machine?, cwd?, profile?, model?} asks the owner to start a session on an item; machine and directory default to the project's. The brief is the new session's whole first message (at most 4000 bytes): Goal / Why it matters / Known facts with basis / Out of scope / Tools and sources / Return (what you did, what you measured with links, what you only inferred, what remains open). You get the session and attempt ids in mado's note; read session:ID for progress, since the session does not report back.
`

// GuideDefineRecordType is guide topic=define-record-type: propose kind=record_type's grammar.
const GuideDefineRecordType = `propose kind=record_type definition={...} proposes a new record type when the user wants to track something no type covers, or a change of one of the user's own types. It is not usable before mado tells you it was approved.
definition: {name (a-z0-9_), title, icon?, description?, fields: [{key, label?, type: number|integer|text|bool|enum|date|time|duration|list|object, unit?, required?, values? (enum), min?, max?, of? (list of scalars), fields? (list of objects, object), description?}], views?: {columns?, chart?: {fields, agg}}, summary? (a template like "{systolic}/{diastolic} mmHg[ · {note}]")}.
`

// GuideMapChanges is guide topic=map-changes: propose kind=map's grammar.
const GuideMapChanges = `propose kind=map {map, changes, reason} proposes structure changes to a map; the owner approves them on a card and nothing changes before.
changes: [{op: insert|move|remove|group|reorder|link|unlink, item, parent?, at?, new?: {id, ja, en}, group?: plain|alternatives|sequence|tradeoff|parts, axis_ja?, trait_ja?, expect?, subtree?, order?, to?, ja?}].
`

// GuidePeople is guide topic=people: person records and meeting pages.
const GuidePeople = `People are records of type person (name, reading, organisation, title, contacts, met, tags, notes); find one with record_query type=person q=NAME before adding, so a person is recorded once.
A meeting is a page of type meeting (概要, 話した内容, 次にやること, 出典) under the People folder. Its header dl names 日付 (YYYY-MM-DD), 場所 and 参加者, each person a link <a href="record:N">name</a>: the person's record then lists the meeting, so link people rather than only naming them.
Both start with the access label ask: they are about other people.
`
