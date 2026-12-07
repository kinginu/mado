package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/toolname"
)

// ClaudeSystem is appended to Claude Code's own system prompt in a Claude Code chat
// (DESIGN §35); the date reaches the model in a <context> block (ContextBlock).
const ClaudeSystem = prompts.ClaudeChat

// KBLine is the system prompt line for sessions offered the knowledge tools.
const KBLine = prompts.KBLine

// ClaudeSystemFor is ClaudeSystem with KBLine when the tools include kb_outline.
func ClaudeSystemFor(tools []string) string {
	if slices.Contains(tools, toolname.Read) {
		return ClaudeSystem + "\n" + KBLine
	}
	return ClaudeSystem
}

// ContextBlock is the text block mado puts before a user's message in a Claude Code
// chat: the parts that change between days, which must stay out of the system prompt.
func ContextBlock(lines ...string) messages.Block {
	return messages.Block{Type: "text", Text: "<context>\n" + strings.Join(lines, "\n") + "\n</context>"}
}

// ExpandFile turns an attachment into content blocks for a model as the chat runner
// does (DESIGN §17.4): text documents as <document> blocks, PDFs as text unless the
// model reads them natively, images as image blocks when the model sees them.
func ExpandFile(ctx context.Context, m Model, at *Attachment) ([]messages.Block, int, error) {
	var r Runner // its PDF text cache starts empty
	return r.expand(ctx, m, at)
}
