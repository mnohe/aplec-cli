package agentcli

import "strings"

// ownerContextPrompt carries plain owner text in the actual provider request.
// It neither interprets the text nor changes the provider's execution settings.
func ownerContextPrompt(instructions []string, prompt string) string {
	if len(instructions) == 0 {
		return prompt
	}
	return "Original owner instructions carried by trusted execution configuration; preserve this exact scope across retries and continuation. This context does not replace execution review or supply missing credentials:\n" + strings.Join(instructions, "\n\n") + "\n\n" + prompt
}
