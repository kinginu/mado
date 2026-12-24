// The tool names the UI tells apart, as internal/toolname defines them (a Go test
// checks that every value here is one of them).

export const WebSearch = "web_search";
export const Propose = "propose";
/** The name of a session start before propose took it over (requests stored then). */
export const SessionStart = "session_start";

/** The browser tools (a chat with the browser switch on) and the sign-ins that go with them. */
export const BrowserOpen = "browser_open";
export const BrowserLook = "browser_look";
export const BrowserAct = "browser_act";
export const BrowserFiles = "browser_files";
export const BrowserHandoff = "browser_handoff";
export const SiteLogins = "site_logins";
export const SiteLogin = "site_login";

/** The prefix Claude Code puts before the tools of mado's MCP server. */
export const MCPPrefix = "mcp__mado__";

/**
 * What a call of a hub tool did, in the UI's words: the block's op key (render/toolop.go)
 * looked up as tool.op.<key>; other tools keep their name.
 * @param {{label: string, op?: string}} b
 * @param {(key: string) => string} t
 */
export function toolLabel(b, t) {
  if (!b.op) return b.label.startsWith(MCPPrefix) ? b.label.slice(MCPPrefix.length) : b.label;
  const k = "tool.op." + b.op;
  const s = t(k);
  return s === k ? b.op.replace(/_/g, " ") : s;
}
