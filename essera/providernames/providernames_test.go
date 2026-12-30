package providernames

import (
	"errors"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
)

func TestAProvidersNameIsReplaced(t *testing.T) {
	for given, want := range map[string]string{
		"AWS Bedrock: Bedrock is unable to process your request.":       "the model provider: the model provider is unable to process your request.",
		"Amazon Bedrock throttled the request":                          "the model provider throttled the request",
		"OpenAI asks for /v1/responses; Anthropic rejected temperature": "the model provider asks for /v1/responses; the model provider rejected temperature",
		"Amazon Nova Lite is not available":                             "Amazon Nova Lite is not available",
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

func TestAProvidersModelIdIsItsPublicNameAndAnAWSResourceNameIsNot(t *testing.T) {
	snapshot.Activate(snapshot.NewView(1, snapshottest.WithBedrockKeys(snapshottest.Sample())))
	t.Cleanup(func() { snapshot.Activate(nil) })

	for given, want := range map[string]string{
		"model anthropic.claude-sonnet not found": "model claude-sonnet not found",
		"us.anthropic.claude-sonnet is throttled": "claude-sonnet is throttled",
		"Invocation of model ID anthropic.claude-sonnet with on-demand throughput isn't supported. Retry with an inference profile.": "Invocation of model ID claude-sonnet with on-demand throughput isn't supported. Retry with an inference profile.",
		"arn:aws:bedrock:us-east-1:212626318832:inference-profile/us.anthropic.claude-sonnet is not authorized":                      "the model is not authorized",
		"claude-sonnet and gpt-4o stay": "claude-sonnet and gpt-4o stay",
	} {
		assert.Equal(t, want, Text(given), given)
	}
}

func TestAzureIsNamedNeitherByNameNorByItsLinks(t *testing.T) {
	shown := Text(`Azure OpenAI Service: quota exceeded at https://essera-foundry.openai.azure.com/openai/deployments/gpt-5.4, see https://aka.ms/oai/quotaincrease or Microsoft Azure support.`)
	assert.Equal(t, "the model provider: quota exceeded at the model provider, see the model provider or the model provider support.", shown)
	assert.NotContains(t, Text("reached essera-foundry.services.ai.azure.com"), "azure")
}
