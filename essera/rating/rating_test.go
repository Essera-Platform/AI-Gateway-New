package rating_test

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/essera/rating"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
)

func ptr[T any](v T) *T { return &v }

var since = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func rate(kind, model, unit, method string, amount, percent string, organization *string) snapshot.Rate {
	r := snapshot.Rate{
		ID: kind + model + unit + method, Kind: kind, ProviderKey: "bedrock", ModelKey: model, Unit: unit,
		PerQuantity: 1_000_000, Method: method, Currency: "USD", EffectiveFrom: since, OrganizationID: organization,
	}
	if amount != "" {
		r.Amount = ptr(decimal.RequireFromString(amount))
	}
	if percent != "" {
		r.Percent = ptr(decimal.RequireFromString(percent))
	}
	return r
}

func TestAnEstimateFollowsTheConsolesPricingRules(t *testing.T) {
	rates := []snapshot.Rate{
		rate("cost", "nova", "input_tokens", "", "0.06", "", nil),
		rate("cost", "nova", "output_tokens", "", "0.24", "", nil),
		rate("cost", "nova", "cache_read_tokens", "", "0.015", "", nil),
		rate("selling", "*", "*", "markup", "", "0", nil),                          // the standard price: at cost
		rate("selling", "nova", "*", "markup", "", "45", ptr("helios")),            // Helios pays 45% over cost
		rate("selling", "nova", "requests", "fixed", "1000000", "", ptr("helios")), // and 1 USD a request
	}
	units := map[string]int64{"input_tokens": 1_000_000, "output_tokens": 500_000, "cache_read_tokens": 2_000_000}
	at := since.Add(time.Hour)

	standard := rating.Billable(rates, "bedrock", "nova", rating.Buyers("acme", "", ""), at, units, "USD")
	assert.Equal(t, "0.21", standard.String(), "0.06 + 0.12 + 0.03 at cost; no price per request for everyone")

	helios := rating.Billable(rates, "bedrock", "nova", rating.Buyers("helios", "", "u-1"), at, units, "USD")
	assert.Equal(t, "1.3045", helios.String(), "45% over the same cost, plus 1 USD for the request")

	assert.True(t, rating.Billable(rates, "bedrock", "nova", rating.Buyers("helios", "", ""), at, units, "EUR").IsZero(),
		"a price in another currency counts nothing towards this one")
}
