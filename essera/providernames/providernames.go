// Package providernames keeps a managed gateway's providers unnamed in what it answers the
// people it serves: an error a provider returns names neither it nor its cloud, only "the
// model provider". Model ids ("anthropic.claude-…", "openai.gpt-…") are lowercase and stay as
// they are, since callers use them.
package providernames

import (
	"regexp"

	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/QuantumNous/new-api/relaykit/types"
)

const neutral = "the model provider"

var names = regexp.MustCompile(`\b(?:Amazon Bedrock|AWS Bedrock|Bedrock|AWS|OpenAI|Anthropic)\b`)

// Text is s with every provider name replaced.
func Text(s string) string {
	return names.ReplaceAllString(s, neutral)
}

// Scrub removes the provider names from the error's message, wherever its format keeps it,
// on a managed gateway; elsewhere it leaves the error as it is.
func Scrub(err *types.NewAPIError) {
	if err == nil || !settings.Managed() {
		return
	}
	err.SetMessage(Text(err.Error()))
	switch relayed := err.RelayError.(type) {
	case types.OpenAIError:
		relayed.Message = Text(relayed.Message)
		err.RelayError = relayed
	case types.ClaudeError:
		relayed.Message = Text(relayed.Message)
		err.RelayError = relayed
	}
}
