// Package rating estimates what a finished request costs a customer, with the rates in the
// configuration and the rules of the Console's pricing (apps/backend/app/modules/rates/pricing.py
// in the Console repository; change both together). The Console's ledger stays the record of
// what a request cost, and its published totals replace every estimate made before them: the
// Gateway estimates only so a spend limit holds in the seconds before the Console's next figure,
// which is what makes a prepaid account stop when its funds run out, not some seconds later.
//
// The selling price is the first of: one person's price inside the customer, the customer's,
// its partner's, the standard price everyone pays. Within each, a price for the model wins over
// one for the whole provider, which wins over one for every provider; a unit named wins over
// "*"; then the latest start. A cost prefers the negotiated price over the list price.
//
// ponytail: long-context prices are not applied (every token is priced at its normal unit), so
// a prompt over a model's long-context threshold is estimated low until the Console's figure
// arrives; the configured reserve covers it. Carry the thresholds in the snapshot if that matters.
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

// Billable is what the request's units come to in `currency`: each unit at the buyers' selling
// price, plus a price per request where one exists. A unit without a price adds nothing.
func Billable(rates []snapshot.Rate, providerKey, modelKey string, buyers []Buyer, at time.Time, units map[string]int64, currency string) decimal.Decimal {
	total := decimal.Zero
	add := func(unit string, quantity int64) {
		k := key{providerKey, modelKey, unit}
		selling := sellingFor(rates, k, at, buyers)
		if selling == nil || selling.Currency != currency {
			return
		}
		if price := unitPrice(selling, rates, k, at); price != nil {
			total = total.Add(decimal.NewFromInt(quantity).Mul(*price))
		}
	}
	for unit, quantity := range units {
		if quantity > 0 {
			add(unit, quantity)
		}
	}
	add("requests", 1)
	return total.Round(6)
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
