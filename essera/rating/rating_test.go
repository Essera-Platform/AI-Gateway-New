package rating_test

import (
	"os"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/rating"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vectors is the Console's docs/handoff/event-contracts/pricing-vectors.json, copied as data:
// the Console's own test holds its pricing to the same file.
type vectors struct {
	Rates       []snapshot.Rate        `json:"rates"`
	LongContext []snapshot.LongContext `json:"long_context"`
	Cases       []struct {
		Name       string           `json:"name"`
		CustomerID string           `json:"customer_id"`
		PartnerID  *string          `json:"partner_id"`
		EndUser    *string          `json:"end_user"`
		Provider   string           `json:"provider_key"`
		Model      string           `json:"model_key"`
		At         time.Time        `json:"at"`
		Units      map[string]int64 `json:"units"`
		Currency   string           `json:"currency"`
		Billable   decimal.Decimal  `json:"billable"`
	} `json:"cases"`
}

func load(t *testing.T) (vectors, *snapshot.RatesCatalog) {
	t.Helper()
	body, err := os.ReadFile("testdata/pricing-vectors.json")
	require.NoError(t, err)
	var shared vectors
	require.NoError(t, common.Unmarshal(body, &shared))
	return shared, &snapshot.RatesCatalog{Rates: shared.Rates, LongContext: shared.LongContext}
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestEveryVectorComesToTheAmountTheConsoleBills(t *testing.T) {
	shared, catalog := load(t)
	require.GreaterOrEqual(t, len(shared.Cases), 15)
	for _, c := range shared.Cases {
		request := rating.Request{
			Provider: c.Provider, Model: c.Model, At: c.At, Currency: c.Currency,
			Buyers: rating.Buyers(c.CustomerID, text(c.PartnerID), text(c.EndUser)),
		}
		got := rating.Billable(catalog, request, c.Units)
		assert.True(t, c.Billable.Equal(got), "%s: want %s, got %s", c.Name, c.Billable, got)
	}
}

func TestTheCeilingIsNeverBelowWhatTheRequestComesTo(t *testing.T) {
	shared, catalog := load(t)
	for _, c := range shared.Cases {
		request := rating.Request{
			Provider: c.Provider, Model: c.Model, At: c.At, Currency: c.Currency,
			Buyers: rating.Buyers(c.CustomerID, text(c.PartnerID), text(c.EndUser)),
		}
		prompt := c.Units["input_tokens"] + c.Units["cache_read_tokens"] + c.Units["cache_write_tokens"] + c.Units["cache_write_1h_tokens"]
		generated := map[string]int64{"images": c.Units["images"]}
		most := rating.Ceiling(catalog, request, prompt, c.Units["output_tokens"], generated)
		assert.True(t, most.Amount.GreaterThanOrEqual(c.Billable), "%s: held %s, came to %s", c.Name, most.Amount, c.Billable)
	}
}

func TestTheCeilingTakesTheDearestPromptPriceAndTheLongPricesPastTheThreshold(t *testing.T) {
	_, catalog := load(t)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	haiku := rating.Request{
		Provider: "bedrock", Model: "anthropic.claude-haiku-5-5", At: at, Currency: "USD",
		Buyers: rating.Buyers("44444444-4444-4444-8444-444444444444", "", ""),
	}

	short := rating.Ceiling(catalog, haiku, 10_000, 1_000, nil)
	assert.Equal(t, "0.02", short.Fixed.String(), "10K prompt tokens as 1-hour cache writes, 2.00 per 1M")
	assert.Equal(t, "0.024", short.Amount.String(), "plus 1K output tokens at the negotiated 4.00 per 1M")
	assert.Equal(t, "0.000004", short.OutputPrice.String())

	long := rating.Ceiling(catalog, haiku, 150_000, 1_000, nil)
	assert.Equal(t, "0.6075", long.Amount.String(), "past 100K: 150K at 4.00 and 1K at 7.50 per 1M")
}
