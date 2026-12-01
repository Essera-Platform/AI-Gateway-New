// Package metering holds what a provider reported it billed for the request being relayed, in
// the units the Console prices, from the provider's own usage. The relay records it once a
// response is read; essera/usage reports it.
package metering

import (
	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
)

const contextKey = "essera_metered_units"

// Units of one request. Input is the input neither read from nor written to the prompt cache;
// CacheWrite is written with the 5-minute TTL, CacheWrite1h with the 1-hour TTL; Output includes
// reasoning; InputImages are images embedded, which the provider prices per image; InputTexts
// are texts embedded by a model the provider prices per text request (Marengo). Generated is
// what the provider billed in the unit of the model's kind other than tokens: images made, or
// rerank search units. A speech model bills its speech apart from its text: SpeechInput and
// SpeechOutput are speech tokens, Input and Output its text tokens.
type Units struct {
	Input        int64
	CacheRead    int64
	CacheWrite   int64
	CacheWrite1h int64
	Output       int64
	InputImages  int64
	Generated    int64
	SpeechInput  int64
	SpeechOutput int64
	InputTexts   int64
}

// FromUsage reads a settled usage. Under Anthropic's semantic the prompt tokens exclude the cache
// reads and writes; under OpenAI's they include them. Responses usage carries its cache counts in
// the input details. A cache write without a TTL breakdown was written with the default 5-minute
// TTL. OpenAI's writes kept 12 hours count as the long-lived writes (CacheWrite1h), its 30-minute
// ones as the short-lived (CacheWrite), each priced apart.
func FromUsage(usage *dto.Usage) Units {
	if usage == nil {
		return Units{}
	}
	positive := func(n int) int64 { return int64(max(n, 0)) }
	details := []dto.InputTokenDetails{usage.PromptTokensDetails}
	if usage.InputTokensDetails != nil {
		details = append(details, *usage.InputTokensDetails)
	}
	oneHour := positive(usage.ClaudeCacheCreation1hTokens)
	read, written := int64(0), positive(usage.ClaudeCacheCreation5mTokens)+oneHour
	for _, detail := range details {
		read = max(read, positive(detail.CachedTokens))
		written = max(written, positive(detail.CacheCreationTokensTotal()))
		if detail.CacheWriteTokensDetails != nil {
			oneHour = max(oneHour, positive(detail.CacheWriteTokensDetails.TTL12hTokens))
		}
	}
	oneHour = min(oneHour, written)
	prompt := max(positive(usage.PromptTokens), positive(usage.InputTokens))
	input := max(prompt-read-written, 0)
	// Anthropic's prompt tokens exclude the cache. The usage new-api rebuilds from Claude's for an
	// OpenAI-format answer still carries the whole prompt, cache included, in InputTokens, so only
	// PromptTokens is read as the uncached input when it is there.
	if usage.UsageSemantic == dto.BillingUsageSemanticAnthropic && usage.PromptTokens > 0 {
		input = positive(usage.PromptTokens)
	}
	return Units{
		Input:        input,
		CacheRead:    read,
		CacheWrite:   written - oneHour,
		CacheWrite1h: oneHour,
		Output:       max(positive(usage.CompletionTokens), positive(usage.OutputTokens)),
	}
}

// Settled records the units of a request whose adapter measured none itself (OpenAI, Anthropic
// and every adapter other than AWS) from the usage the provider settled, so its cache reads and
// writes reach the Console apart from its input. Units the AWS adapter recorded stand. semantic
// is "anthropic" when the prompt tokens exclude the cache, as Anthropic counts them.
func Settled(c *gin.Context, usage *dto.Usage, semantic string) {
	if usage == nil || !settings.Managed() {
		return
	}
	if _, recorded := Recorded(c); recorded {
		return
	}
	settled := *usage
	settled.UsageSemantic = semantic
	Record(c, FromUsage(&settled))
}

// Record keeps the units of the attempt that answered.
func Record(c *gin.Context, units Units) {
	c.Set(contextKey, units)
}

// Forget drops what an earlier attempt recorded, before another attempt is sent.
func Forget(c *gin.Context) {
	c.Set(contextKey, nil)
}

func Recorded(c *gin.Context) (Units, bool) {
	value, ok := c.Get(contextKey)
	if !ok {
		return Units{}, false
	}
	units, ok := value.(Units)
	return units, ok
}
