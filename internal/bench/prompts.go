package bench

import "fmt"

// The built-in system prompts. They are short on purpose and say the same thing in every mode
// about the answer, so that a difference between modes comes from the tools and not from the
// instructions. Each is recorded in the results, so a run can be reproduced.
const (
	plainSystemPrompt = `Answer the user's question. Call the tools you are given whenever you need data you do not have. When you have what you need, reply in plain text with the facts the question asks for, and call no tool in that reply.`

	// codeSystemPrompt takes the script language.
	codeSystemPrompt = `Answer the user's question. You have three tools: search finds functions, describe shows their definitions, and execute runs one short %s script that calls them and returns only the value you return. When you have what you need, reply in plain text with the facts the question asks for, and call no tool in that reply.`
)

// DefaultSystemPrompt returns the built-in system prompt of a mode.
func DefaultSystemPrompt(m Mode) string {
	lang, isCode := m.Language()
	if !isCode {
		return plainSystemPrompt
	}
	return fmt.Sprintf(codeSystemPrompt, lang)
}
