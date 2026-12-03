package providernames

import (
	"errors"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
)

func TestAProvidersNameIsReplacedAndAModelIdKept(t *testing.T) {
	for given, want := range map[string]string{
		"AWS Bedrock: Bedrock is unable to process your request.":            "the model provider: the model provider is unable to process your request.",
		"Amazon Bedrock throttled the request":                               "the model provider throttled the request",
		"OpenAI asks for /v1/responses; Anthropic rejected temperature":      "the model provider asks for /v1/responses; the model provider rejected temperature",
		"model anthropic.claude-sonnet-4-6 or openai.gpt-oss-120b not found": "model anthropic.claude-sonnet-4-6 or openai.gpt-oss-120b not found",
		"Amazon Nova Lite is not available":                                  "Amazon Nova Lite is not available",
	} {
		assert.Equal(t, want, Text(given), given)
	}
}

func TestAManagedGatewayScrubsEveryFormatOfAnErrorAndAnotherLeavesIt(t *testing.T) {
	upstream := func() *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: "AWS Bedrock: Bedrock is unable to process your request.", Code: "service_unavailable"}, http.StatusServiceUnavailable)
	}

	t.Setenv("ESSERA_MANAGED", "false")
	kept := upstream()
	Scrub(kept)
	assert.Contains(t, kept.ToOpenAIError().Message, "Bedrock", "a gateway Essera does not manage is left as it is")

	t.Setenv("ESSERA_MANAGED", "true")
	scrubbed := upstream()
	Scrub(scrubbed)
	assert.Equal(t, "the model provider: the model provider is unable to process your request.", scrubbed.ToOpenAIError().Message)
	assert.NotContains(t, scrubbed.ToClaudeError().Message, "Bedrock")

	own := types.NewError(errors.New("OpenAI asks for /v1/responses"), types.ErrorCodeBadResponse)
	Scrub(own)
	assert.Equal(t, "the model provider asks for /v1/responses", own.ToOpenAIError().Message)
	Scrub(nil)
}
