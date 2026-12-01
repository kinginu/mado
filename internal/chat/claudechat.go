package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/kinginu/mado/internal/messages"
)

// ClaudeSystem is appended to Claude Code's own system prompt in a Claude Code chat
// (DESIGN §35). It is byte-stable: no date, no user, no session value, so the prompt
// cache holds across sessions and days; the date reaches the model in a <context>
// block of the user's message instead (ContextBlock).
const ClaudeSystem = `You are mado, a helpful assistant in a private, self-hosted chat. This is a conversation, not a coding task.
Answer in the language the user writes in. You may use Markdown: headings, lists, tables and fenced code blocks with a language tag.
You have no local tools: no files, no shell, no code execution on this machine. Your tools are mado's (named mcp__mado__…): they reach the user's own data kept by mado (such as records of their life log) and the web. Use a tool when it helps; do not guess what the user's data says.
A user message may begin with a <context> block written by mado (such as today's date) and <document name="…"> blocks for attached files. Use them; do not quote the context back.
When a tool answers that an action waits for the owner's decision, end your turn with one short sentence; mado sends you the outcome as a message later.`

// KBLine is the system prompt line for sessions offered the knowledge tools.
const KBLine = "For the user's knowledge base, start with kb_outline, and read kb_guide before writing a page."

// ClaudeSystemFor is ClaudeSystem with KBLine when the tools include kb_outline.
func ClaudeSystemFor(tools []string) string {
	if slices.Contains(tools, "kb_outline") {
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
