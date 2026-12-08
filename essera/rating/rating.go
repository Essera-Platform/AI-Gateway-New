// Package rating says what a request costs a customer, with the rates in the configuration and
// the rules of the Console's pricing (apps/backend/app/modules/rates/pricing.py and
// usage/rating.py in the Console repository; change both together). The shared vectors in
// testdata/pricing-vectors.json, the Console's docs/handoff/event-contracts file, pin both.
//
// The Console's ledger stays the record of what a request cost. The Gateway prices for two
// things only: the most a request can cost, held against the account's spend limit before the
// request is sent (Ceiling), and what it came to once it ended (Billable), counted until the
// Console's next figure replaces it.
//
// The selling price is the first of: one person's price inside the customer, the customer's,
// its partner's, the standard price everyone pays. Within each, a price for the model wins over
// one for the whole provider, which wins over one for every provider; a unit named wins over
// "*"; then the latest start. A cost prefers the negotiated price over the list price. A prompt
// (input, cache reads and cache writes) over the model's long-context threshold is billed in
// the "_long" units.
package rating

import (
	"slices"
	"time"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/shopspring/decimal"
)

// Any is the provider, model or unit of a rate that covers them all.
const Any = "*"

// Buyer is whose price applies: an organization ("" for the standard price) and a person in it.
type Buyer struct {
	Organization string
	EndUser      string
}

// Buyers are whose prices apply to a customer's request, the first that has one winning.
func Buyers(customerID, partnerID, endUser string) []Buyer {
	var found []Buyer
	if endUser != "" {
		found = append(found, Buyer{customerID, endUser})
	}
	found = append(found, Buyer{customerID, ""})
	if partnerID != "" {
		found = append(found, Buyer{partnerID, ""})
	}
	return append(found, Buyer{})
}

type key struct{ provider, model, unit string }

// Request is whose request of which model is priced, when, and in which currency.
type Request struct {
	Provider string
	Model    string
	Buyers   []Buyer
	At       time.Time
	Currency string
}

// promptUnits are what a prompt is made of; together they decide the long-context prices.
var promptUnits = []string{"input_tokens", "cache_read_tokens", "cache_write_tokens", "cache_write_1h_tokens"}

const longSuffix = "_long"

// tokenUnits have a long-context price of their own.
var tokenUnits = map[string]bool{
	"input_tokens": true, "output_tokens": true, "cache_read_tokens": true,
	"cache_write_tokens": true, "cache_write_1h_tokens": true,
}

func rates(catalog *snapshot.RatesCatalog) []snapshot.Rate {
	if catalog == nil {
		return nil
	}
	return catalog.Rates
}

// longAbove is the prompt size above which the model bills its long-context prices.
func longAbove(catalog *snapshot.RatesCatalog, r Request) (int64, bool) {
	if catalog == nil {
		return 0, false
	}
	for _, model := range catalog.LongContext {
		if model.ProviderKey == r.Provider && model.ModelKey == r.Model {
			return model.Above, true
		}
	}
	return 0, false
}

// price is the request's selling price of one unit in its currency, nil when it has none.
func price(catalog *snapshot.RatesCatalog, r Request, unit string) *decimal.Decimal {
	k := key{r.Provider, r.Model, unit}
	selling := sellingFor(rates(catalog), k, r.At, r.Buyers)
	if selling == nil || selling.Currency != r.Currency {
		return nil
	}
	return unitPrice(selling, rates(catalog), k, r.At)
}

// Billable is what the units a request measured come to: each unit at its price, rounded to
// the millionth by itself as the Console rounds a charge, plus a price per request where one
// exists. A unit without a price adds nothing.
func Billable(catalog *snapshot.RatesCatalog, r Request, units map[string]int64) decimal.Decimal {
	var prompt int64
	for _, unit := range promptUnits {
		prompt += units[unit]
	}
	above, known := longAbove(catalog, r)
	long := known && prompt > above
	total := decimal.Zero
	add := func(unit string, quantity int64) {
		if quantity <= 0 {
			return
		}
		if long && tokenUnits[unit] {
			unit += longSuffix
		}
		if each := price(catalog, r, unit); each != nil {
			total = total.Add(decimal.NewFromInt(quantity).Mul(*each).RoundBank(6))
		}
	}
	for unit, quantity := range units {
		add(unit, quantity)
	}
	add("requests", 1)
	return total
}

// Most is the most a request can cost before it is sent. Amount is the whole of it; Fixed the
// part that does not depend on the output; OutputPrice the price of one output token, so the
// caller can say how many output tokens an amount affords.
type Most struct {
	Amount      decimal.Decimal
	Fixed       decimal.Decimal
	OutputPrice decimal.Decimal
}

// Ceiling is the most a request can cost: its prompt of at most `prompt` tokens at the dearest
// price a prompt token can have (which part is read from or written to the cache is not known
// yet), `output` tokens at the output price, the generated units asked for, and the price per
// request. Where the model has long-context prices and the prompt may pass the threshold, the
// dearer of the two sets of prices counts. Rounded up to the millionth.
func Ceiling(catalog *snapshot.RatesCatalog, r Request, prompt, output int64, generated map[string]int64) Most {
	variants := []string{""}
	if above, known := longAbove(catalog, r); known && prompt > above {
		variants = append(variants, longSuffix)
	}
	var promptPrice, outputPrice decimal.Decimal
	for _, suffix := range variants {
		for _, unit := range promptUnits {
			if each := price(catalog, r, unit+suffix); each != nil {
				promptPrice = decimal.Max(promptPrice, *each)
			}
		}
		if each := price(catalog, r, "output_tokens"+suffix); each != nil {
			outputPrice = decimal.Max(outputPrice, *each)
		}
	}
	fixed := decimal.NewFromInt(prompt).Mul(promptPrice)
	for unit, quantity := range generated {
		if each := price(catalog, r, unit); each != nil && quantity > 0 {
			fixed = fixed.Add(decimal.NewFromInt(quantity).Mul(*each))
		}
	}
	if each := price(catalog, r, "requests"); each != nil {
		fixed = fixed.Add(*each)
	}
	fixed = fixed.RoundCeil(6)
	return Most{
		Amount:      fixed.Add(decimal.NewFromInt(output).Mul(outputPrice)).RoundCeil(6),
		Fixed:       fixed,
		OutputPrice: outputPrice,
	}
}

func covers(rate snapshot.Rate, k key) bool {
	return (rate.ProviderKey == k.provider || rate.ProviderKey == Any) &&
		(rate.ModelKey == k.model || rate.ModelKey == Any) &&
		(rate.Unit == k.unit || rate.Unit == Any)
}

func applies(rate snapshot.Rate, at time.Time) bool {
	return !rate.EffectiveFrom.After(at) && (rate.EffectiveTo == nil || rate.EffectiveTo.After(at))
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// moreSpecific orders a model before a whole provider before every provider, a unit named
// before "*", then the latest start.
func moreSpecific(a, b snapshot.Rate) bool {
	for _, named := range [][2]bool{
		{a.ModelKey != Any, b.ModelKey != Any},
		{a.ProviderKey != Any, b.ProviderKey != Any},
		{a.Unit != Any, b.Unit != Any},
	} {
		if named[0] != named[1] {
			return named[0]
		}
	}
	return a.EffectiveFrom.After(b.EffectiveFrom)
}

func sellingFor(rates []snapshot.Rate, k key, at time.Time, buyers []Buyer) *snapshot.Rate {
	for _, buyer := range buyers {
		var best *snapshot.Rate
		for i := range rates {
			rate := rates[i]
			if rate.Kind != "selling" || !applies(rate, at) || !covers(rate, k) {
				continue
			}
			if text(rate.OrganizationID) != buyer.Organization || text(rate.EndUser) != buyer.EndUser {
				continue
			}
			if best == nil || moreSpecific(rate, *best) {
				best = &rates[i]
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// costFor is the provider's cost in force: negotiated before list, then the latest start.
func costFor(rates []snapshot.Rate, k key, at time.Time, costType string) *snapshot.Rate {
	var rows []snapshot.Rate
	for _, rate := range rates {
		exact := rate.ProviderKey == k.provider && rate.ModelKey == k.model && rate.Unit == k.unit
		typeMatches := costType == "" || text(rate.CostType) == costType
		if rate.Kind == "cost" && exact && applies(rate, at) && typeMatches {
			rows = append(rows, rate)
		}
	}
	slices.SortStableFunc(rows, func(a, b snapshot.Rate) int {
		aNegotiated, bNegotiated := text(a.CostType) == "negotiated", text(b.CostType) == "negotiated"
		if aNegotiated != bNegotiated {
			if aNegotiated {
				return -1
			}
			return 1
		}
		return b.EffectiveFrom.Compare(a.EffectiveFrom)
	})
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

func each(amount decimal.Decimal, perQuantity int64) decimal.Decimal {
	return amount.Div(decimal.NewFromInt(perQuantity))
}

// unitPrice is the selling price for one unit, exactly, or nil when what it is a percent of has
// no price.
func unitPrice(selling *snapshot.Rate, rates []snapshot.Rate, k key, at time.Time) *decimal.Decimal {
	if selling.Method == "fixed" || selling.Method == "custom" {
		if selling.Amount == nil {
			return nil
		}
		price := each(*selling.Amount, selling.PerQuantity)
		return &price
	}
	if selling.Percent == nil {
		return nil
	}
	var base *decimal.Decimal
	if selling.Method == "adjust" {
		standard := sellingFor(rates, k, at, []Buyer{{}})
		if standard != nil && standard.Method != "adjust" {
			base = unitPrice(standard, rates, k, at)
		}
	} else {
		costType := ""
		if selling.Method == "discount" {
			costType = "list"
		}
		if cost := costFor(rates, k, at, costType); cost != nil && cost.Amount != nil {
			paid := each(*cost.Amount, cost.PerQuantity)
			base = &paid
		}
	}
	if base == nil {
		return nil
	}
	hundred := decimal.NewFromInt(100)
	factor := decimal.NewFromInt(1).Add(selling.Percent.Div(hundred))
	if selling.Method == "discount" {
		factor = decimal.NewFromInt(1).Sub(selling.Percent.Div(hundred))
	}
	price := base.Mul(factor)
	return &price
}
