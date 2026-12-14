// Package providernames keeps a managed gateway's providers unnamed in what it answers the
// people it serves: an error a provider returns names neither it nor its cloud, only "the
// model provider"; a provider's model id ("us.anthropic.claude-…") is its public name
// (snapshot.PublicName) and an AWS resource name is "the model".
package providernames

import (
	"regexp"

	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/relaykit/types"
)

const neutral = "the model provider"

var (
	names = regexp.MustCompile(`\b(?:Amazon Bedrock|AWS Bedrock|Bedrock|AWS|OpenAI|Anthropic)\b`)
	arns  = regexp.MustCompile(`arn:aws[a-z-]*:[^\s"',]+`)
)

// Text is s with every provider name, provider model id and AWS resource name replaced.
func Text(s string) string {
	s = arns.ReplaceAllString(s, "the model")
	if view := snapshot.Current(); view != nil {
		s = view.PublicNames().Replace(s)
	}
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
