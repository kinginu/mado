# Model-facing text

Every text a model reads from mado is defined in this package or generated from here:
system prompts, tool descriptions, guides and the notes mado writes into conversations
and tool results. Edit wording here; the code elsewhere only refers to these names.

* **One source per rule.** A rule two prompts share is a function or constant in
  `rules.go` and is included, not restated (`Untrusted` is the rule for third-party text).
* **Numbers come from the code.** A limit a prompt quotes is a constant here that the
  validator or the code enforcing it uses too (the table below names them).
* **Each rule carries its reason** in a short clause, so it can be judged and trimmed.
* **Byte stability.** Tool descriptions and system prompts are cached by the model
  providers; they hold no date, user or session value. Dates go in turn-scoped notes
  (`DateLine` in a `<context>` block). `TestDumpModelTexts` in `internal/hub` writes all
  tool definitions and system prompts to `$MADO_PROMPT_DUMP` for a before/after diff.

**Generated elsewhere.** `guide`'s page topics other than workflow and records are excerpts
of `docs/page-vocabulary.md` (embedded by `internal/kb`, cut by `internal/kb/tools_guide.go`,
which also holds the one-line topic summaries); the page types' descriptions and hints come
from `internal/kb/types/*.toml` and the record types' from `internal/records/builtin/*.toml`.

**Not here.** Input-schema field hints stay beside the code that parses the field (the
field and its hint change together). Error messages a tool returns (validation, "not
found") are data about the call, not instructions, and stay with the code that knows them.

**Guard.** `TestModelTextLivesHere` fails when an English literal of 120 bytes or more
appears in the module's Go code outside this package, unless it is on its short list of
non-model texts and schema hints. `TestIndexListsEveryText` fails when an exported name
is missing below.

Sizes are bytes with sample arguments (as of 2026-12-08).


## Rules shared by several prompts (`rules.go`)

| text | received by | bytes | note |
|---|---|---:|---|
| `ContextNote` | light chat and concierge system prompts | 117 | what a `<context>` block is |
| `Untrusted` | inbox digest, chat digest, attempt draft system prompts; the results of `search` over the inbox and `read inbox:N` | 187 | the one rule for third-party text, with its reason; in the inbox results, not in a definition, so the definitions stay short |
| `AnswerLanguage` | light chat, Claude Code chat, concierge | 42 |  |
| `Markdown` | light chat, Claude Code chat | 89 |  |
| `DateLine` | light chat, concierge and Claude Code chat: a `<context>` block of the first message of each of the owner's days | 65 | turn-scoped |

## System prompts (`chat.go`, `roles.go`, `digests.go`, `policy.go`)

| text | received by | bytes | note |
|---|---|---:|---|
| `LightChat` | the hub's chat runner (system prompt; size with three tools) | 567 | byte-stable within a session |
| `ClaudeChat` | Claude Code chat (`--append-system-prompt` via the worker) | 860 | byte-stable |
| `KBLine` | light chat and Claude Code chat when the hub tools are offered | 100 |  |
| `BrowserLine` | light chat and Claude Code chat when the browser tools are offered | 197 | page content is data |
| `ToolLines` | the tool lines of both chats' system prompts | 299 | `KBLine` and `BrowserLine` as the tools decide |
| `Concierge` | concierge session (system prompt) | 2102 |  |
| `RolesDefault` | Claude Code main model when the profile splits roles (`--append-system-prompt`) | 704 |  |
| `ImplementerDescription` | Claude Code main model (agent list, `--agents`) | 135 |  |
| `ImplementerPrompt` | implementer subagent | 264 |  |
| `ResearcherDescription` | Claude Code main model (agent list) | 180 |  |
| `ResearcherPrompt` | researcher subagent | 219 |  |
| `SimpleDescription` | Claude Code main model (agent list) | 129 |  |
| `SimplePrompt` | simple subagent | 120 |  |
| `ChatDigest` | chat digest model (system prompt) | 3314 | quotes `ChatDigestTitleMax`, `ChatDigestItemsMax`, `ChatDigestItemMax`, the validator's limits; `ChatDigestSummaryMax` and `ChatDigestKeys` are the validator's too |
| `ChatDigestRepair` | chat digest model (second user message after an invalid answer) | 185 |  |
| `AttemptDraft` | attempt draft model (system prompt) | 820 |  |
| `SessionTitle` | session title model, the digest model (system prompt) | 1081 | quotes `SessionTitleMax`; the hub cuts the answer at the stored title's 120 runes |
| `InboxDigest` | inbox digest run (system prompt; hub runner or Claude Code job) | 2280 |  |
| `InboxItemsLead` | inbox digest run (user message, before the items) | 108 |  |
| `InboxAlert` | inbox alert judge (system prompt; one call per new item of an account with an alert) | 1048 | the forced tool is `InboxAlertTool` |
| `Classifier` | auto-mode classifier (system prompt) | 1117 |  |
| `ClassifierPolicy` | auto-mode classifier (user message) | 288 |  |

## Tool descriptions (`tools_hub.go`, `tools_other.go`, `browser.go`)

The hub tools of chats and code sessions are eight general verbs (DESIGN §35.1); each
description says what the tool is for and when to prefer it over its neighbour, and
grammar lives in guide topics. The definitions with everything on are measured by
`TestToolDefinitionBudget` (`internal/hub`): at most 18 KB for a chat, 12 KB for a code
session.

| text | received by | bytes | note |
|---|---|---:|---|
| `Search` | every session with the hub tools, the concierge | 335 |  |
| `Read` | same | 528 |  |
| `RecordWrite` | chats and code sessions with the hub tools | 394 | plus the zone note |
| `RecordQuery` | same | 342 | plus the zone note |
| `PageWrite` | same | 496 |  |
| `MapWrite` | same | 335 |  |
| `Propose` | same | 355 | the concierge's `propose` is `ConciergePropose` |
| `Guide` | same | 283 |  |
| `ProposeTask` | inbox digest run | 157 |  |
| `Inspect` | concierge | 332 |  |
| `ConciergePropose` | concierge | 193 |  |
| `SiteLogins` | light chat with a vault browser | 233 |  |
| `SiteLogin` | same | 506 |  |
| `BrowserAct` | light chat and Claude Code chat with the browser switch on (`browser.go`) | 811 | click, type, fill, select, press, scroll, wait |
| `BrowserFiles` | same | 270 | downloads and uploads |
| `BrowserHandoff` | same | 242 | |
| `BrowserLook` | same | 630 | inputs and full tree, text, screenshot; ends with `BrowserUntrusted` |
| `BrowserOpen` | same | 349 | a page, back, tabs |
| `BrowserUntrusted` | the end of `BrowserLook` | 152 |  |
| `DemoApproval` | light chat and Claude Code chat with the demo on | 183 |  |
| `WebSearch` | light chat, Claude Code chat, code session | 169 | quotes `WebSearchResults` |
| `FetchURL` | same | 98 |  |
| `GenerateImage` | light chat | 151 |  |
| `Approve` | Claude Code (the permission prompt tool) | 67 |  |
| `ClassifierDecide` | auto-mode classifier (its forced tool) | 46 |  |
| `InboxAlertTool` | inbox alert judge (its forced tool) | 31 |  |

## Guides and notes the hub tools return (`kb_guide.go`, `tools_hub.go`, `work.go`)

| text | received by | bytes | note |
|---|---|---:|---|
| `KBGuideWorkflow` | guide topic=workflow | 1870 | quotes `KBResultCap`; ends with `RecordsBasis` |
| `KBGuideRecords` | guide topic=records | 751 | record tables and page lists |
| `KBGuideEmptyPage` | guide topic=type:<name> | 120 | quotes `KBSummarySentencesMax`, `KBPointsMin`, `KBPointsMax`, the checker's counts |
| `KBProblemRules` | page_write results, guide topic=problems | 8056 | size of all rules joined; each names its guide topic |
| `KBOutlineLegend` | read handle=outline, first line | 441 |  |
| `GuideWork` | guide topic=work | 1799 | work items, attempts, the session brief |
| `GuideDefineRecordType` | guide topic=define-record-type | 606 | the definition grammar |
| `GuideMapChanges` | guide topic=map-changes | 352 | the structure change grammar |
| `GuidePeople` | guide topic=people | 573 | person records and meeting pages |
| `PatchObservedHint` | page_write op=patch result that changed an Observed section | 201 |  |
| `RecordsBasis` | context note, guide topic=workflow | 271 |  |
| `AttemptNote` | context note of a session working on an attempt | 319 |  |
| `BriefTemplate` | the start form's brief, sent as the started session's first message | 184 |  |
| `BriefWorktreeLine` | same | 51 |  |

## Notes in conversations and tool results (`notes.go`, `work.go`, `browser.go`)

| text | received by | bytes | note |
|---|---|---:|---|
| `ContextLead` | context note (first message of a session started from the knowledge base) | 61 |  |
| `ContextPage` | same | 56 |  |
| `ContextSection` | same | 64 |  |
| `ContextFolder` | same | 45 |  |
| `ContextMap` | same | 35 |  |
| `RateLimitContinue` | Claude Code session resumed after a usage limit | 113 |  |
| `ToolRoundLimit` | light chat turn at its tool-round limit | 162 |  |
| `ApprovalWaiting` | tool result while an approval card waits | 279 |  |
| `ApprovalRejected` | note when the owner rejects a card | 35 |  |
| `ApprovalRejectedReason` | same | 15 |  |
| `ApprovalRejectedTail` | same | 92 |  |
| `ApprovalExpired` | note when a card expires | 74 |  |
| `ApprovalInterrupted` | note after a hub restart during an approved run | 153 |  |
| `ApprovalResult` | note with an approved ask read's result | 58 |  |
| `PlanProposed` | concierge's propose result | 190 |  |
| `PlanRejected` | concierge note | 43 |  |
| `RecordTypeProposed` | propose kind=record_type result | 165 |  |
| `RecordTypeApproved` | note | 56 |  |
| `RecordTypeDecided` | note | 48 |  |
| `RecordTypeDecidedUnnamed` | note | 45 |  |
| `RecordTypeInvalid` | note | 63 |  |
| `RecordTypeRejected` | note | 66 |  |
| `SessionStartCap` | propose kind=session refusal over `[work] starts_per_day` | 183 |  |
| `SessionStartApproved` | note after an approved session start | 135 |  |
| `UserDenied` | Claude Code, a denied permission prompt | 29 |  |
| `UserDismissed` | Claude Code, a dismissed question | 40 |  |
| `PolicyDenied` | Claude Code, the auto-mode deny rules | 71 |  |
| `RolesDeny` | Claude Code main model, the roles guard hook | 300 |  |
| `FetchSearchPage` | fetch_url of a search engine's result page while a search backend is configured | 172 |  |
| `DaemonLost` | Claude Code, a hub tool call cut off at the shim | 156 |  |
| `HubLost` | Claude Code, a hub tool call cut off at the worker | 146 |  |
| `DigestJobNoAsk` | Claude Code digest job, a permission prompt | 51 |  |
| `FeedCut` | fetch_url result of a feed read only in part | 78 | the reason is a short phrase from `internal/tools` |
| `FeedShown` | fetch_url result of a feed whose items do not all fit | 109 | quotes `fetch_max_chars` |
| `BrowserGateOwnerControl` | a browser tool while the owner has control (the worker's safety gate) | 118 |  |
| `BrowserGatePaused` | a browser tool while an approval or a sign-in runs | 125 |  |
| `BrowserGatePassword` | browser_act do fill or type into a password field | 116 |  |
| `BrowserGateOTP` | the same into a one-time code field | 107 |  |
| `BrowserGateCard` | the same into a payment card field | 109 |  |
| `BrowserGateNavigated` | an approved browser action on a changed page | 79 |  |
| `BrowserGateStaleRef` | an approved browser action on a changed element | 82 |  |
| `BrowserGateUsed` | a browser approval used twice | 64 |  |
| `BrowserGateLimit` | a browser session at its action limit | 46 |  |
| `BrowserGateNeedsApprove` | a consequential browser action without its approval | 61 |  |
| `BrowserGateBadAction` | an unknown browser action | 23 |  |
| `BrowserNewSite` | a browser tool while the tab is on a site not allowed for the chat | 236 |  |
| `BrowserNoteModal` | browser_look, a note at the top when a modal dialog covers the page | 197 |  |
| `BrowserNotePDF` | browser_look of a PDF | 165 |  |
| `BrowserPendingElsewhere` | a browser tool while another browser action waits for its card | 127 |  |
| `BrowserApprovedStale` | an approved browser action whose page changed before it ran | 147 |  |
| `BrowserHandoffAsked` | browser_handoff result | 224 |  |
| `BrowserNoCapture` | browser_look mode screenshot right after a login was filled into the page | 136 |
| `BrowserTreeCut` | browser_look of a tree past `LookCeiling` | 111 |  |
| `BrowserLookCut` | browser_look of a text past `LookCeiling`, or a long look without a handle store | 55 |  |  |
| `BrowserDownloadQuarantined` | browser_files download of a program or an archive | 182 |  |
| `SiteLoginNextStep` | site_login after the username page of an approved sign-in | 224 |  |
| `SiteLoginSubmit` | site_login after the last page of an approved sign-in | 306 |  |

## Limits quoted in texts

`KBSummarySentencesMax`, `KBPointsMin`, `KBPointsMax`, `ChatDigestTitleMax`, `ChatDigestSummaryMax`, `ChatDigestItemsMax`, `ChatDigestItemMax`, `ChatDigestKeys`, `InboxSnippetChars`, `InboxItemBytes`, `DirEntriesMax`, `WebSearchResults`, `KBResultCap`.
