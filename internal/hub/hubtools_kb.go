package hub

import "github.com/kinginu/mado/internal/chat"

// knowledgeTools is the extension point for the knowledge tools (pages and maps,
// DESIGN §33): the kb tracks fill kbTools. It is offered to chats of both backends
// when the session's scope allows knowledge (not none or unrecorded); c.Scope carries
// the restricted maps and path prefixes the tools must honour, c.S the session and
// its owner. Return nil while there is nothing to offer.
func (h *Hub) knowledgeTools(c toolCtx) chat.ToolSet {
	return h.kbTools(c)
}
