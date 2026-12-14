package snapshot_test

import (
	"testing"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/stretchr/testify/assert"
)

func TestAPublicNameDropsWhatNamesBedrock(t *testing.T) {
	for key, name := range map[string]string{
		"anthropic.claude-fable-5":          "claude-fable-5",
		"us.anthropic.claude-fable-5":       "claude-fable-5",
		"global.anthropic.claude-opus-5":    "claude-opus-5",
		"amazon.nova-2-lite-v1:0":           "nova-2-lite-v1:0",
		"ai21.jamba-1-5-large-v1:0":         "jamba-1-5-large-v1:0",
		"openai.gpt-5.4":                    "gpt-5.4",
		"gpt-5.4":                           "gpt-5.4",
		"claude-fable-5":                    "claude-fable-5",
		"llama3.1-70b":                      "llama3.1-70b",
		"qwen3.5-plus":                      "qwen3.5-plus",
		"arn:aws:bedrock:us-east-1:1:x/y.z": "arn:aws:bedrock:us-east-1:1:x/y.z",
	} {
		assert.Equal(t, name, snapshot.PublicName(key), key)
	}
}

func TestAModelIsFoundByItsKeyOrItsPublicName(t *testing.T) {
	view := snapshot.NewView(1, snapshottest.WithBedrockKeys(snapshottest.Sample()))

	assert.Equal(t, snapshottest.BedrockClaudeKey, view.ModelKey("bedrock", "claude-sonnet"))
	assert.Equal(t, snapshottest.BedrockClaudeKey, view.ModelKey("bedrock", snapshottest.BedrockClaudeKey))
	assert.Equal(t, "gpt-4o", view.ModelKey("openai", "gpt-4o"))
	assert.Equal(t, "claude-sonnet", view.ModelKey("openai", "claude-sonnet"), "a provider without it keeps the name")
	assert.Equal(t, []string{snapshottest.BedrockClaudeKey}, view.ModelKeys("claude-sonnet"))
	assert.Equal(t, []string{"gpt-4o"}, view.ModelKeys("gpt-4o"), "one key, though two providers serve it")
	assert.Equal(t, []string{"unknown"}, view.ModelKeys("unknown"))
}

func TestPublicNamesReplaceEveryProviderKeyInAText(t *testing.T) {
	s := snapshottest.WithBedrockKeys(snapshottest.Sample())
	s.Providers.Providers[1].Models = append(s.Providers.Providers[1].Models,
		snapshot.ProviderModel{Key: "anthropic.claude-sonnet-4", Status: snapshot.StatusActive})
	names := snapshot.NewView(1, s).PublicNames()

	assert.Equal(t, `{"model":"claude-sonnet","id":"claude-sonnet-4","by":"claude-sonnet"}`,
		names.Replace(`{"model":"anthropic.claude-sonnet","id":"anthropic.claude-sonnet-4","by":"us.anthropic.claude-sonnet"}`),
		"the longest key first, and behind a geography")
	assert.Equal(t, "gpt-4o claude-sonnet", names.Replace("gpt-4o claude-sonnet"), "public names stay")
}
