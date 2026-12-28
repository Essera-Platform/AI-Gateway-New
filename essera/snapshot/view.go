package snapshot

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/shopspring/decimal"
)

// View is one applied version with the lookups a request needs.
type View struct {
	Version  int64
	Snapshot *Snapshot

	partners    map[string]*Organization
	customers   map[string]*Organization
	apiKeys     map[string]*Credential // API keys by key id
	people      map[string]*Person
	peopleBySub map[string]*Person
	endUsers    map[endUserKey]*EndUser
	providers   map[string]*Provider
	models      map[string]*ProviderModel // provider_key/model_key
	location    *time.Location

	publicNames     *strings.Replacer
	publicNamesOnce sync.Once
}

type endUserKey struct {
	customerID string
	externalID string
}

var current atomic.Pointer[View]

// Current is the version requests are served with; nil until one is applied.
func Current() *View { return current.Load() }

// Activate makes view the version every following request is served with.
func Activate(view *View) { current.Store(view) }

// Parse decodes a snapshot document.
func Parse(data []byte) (*Snapshot, error) {
	var parsed Snapshot
	if err := common.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	if parsed.Gateway.MaintenanceStatus == "" || parsed.General.DefaultCurrency == "" {
		return nil, errors.New("the snapshot lacks its gateway or general section")
	}
	return &parsed, nil
}

// Merge returns next with every section it omits taken from previous: a version written
// before a module published its catalog leaves that catalog unchanged.
func Merge(previous, next *Snapshot) *Snapshot {
	if previous == nil {
		return next
	}
	merged := *next
	if merged.Providers == nil {
		merged.Providers = previous.Providers
	}
	if merged.Accounts == nil {
		merged.Accounts = previous.Accounts
	}
	if merged.Rates == nil {
		merged.Rates = previous.Rates
	}
	return &merged
}

// NewView indexes a snapshot.
func NewView(version int64, s *Snapshot) *View {
	view := &View{
		Version:     version,
		Snapshot:    s,
		partners:    map[string]*Organization{},
		customers:   map[string]*Organization{},
		apiKeys:     map[string]*Credential{},
		people:      map[string]*Person{},
		peopleBySub: map[string]*Person{},
		endUsers:    map[endUserKey]*EndUser{},
		providers:   map[string]*Provider{},
		models:      map[string]*ProviderModel{},
		location:    time.UTC,
	}
	if location, err := time.LoadLocation(s.General.DefaultTimezone); err == nil {
		view.location = location
	}
	if s.Accounts != nil {
		for i := range s.Accounts.Partners {
			view.partners[s.Accounts.Partners[i].ID] = &s.Accounts.Partners[i]
		}
		for i := range s.Accounts.Customers {
			view.customers[s.Accounts.Customers[i].ID] = &s.Accounts.Customers[i]
		}
		for i := range s.Accounts.Credentials {
			// A Cognito app client, which a snapshot from before the Console retired them may
			// still list, authenticates nothing.
			credential := &s.Accounts.Credentials[i]
			if credential.Kind == CredentialAPIKey && credential.KeyID != "" {
				view.apiKeys[credential.KeyID] = credential
			}
		}
		for i := range s.Accounts.People {
			person := &s.Accounts.People[i]
			view.people[person.ID] = person
			if person.Sub != nil && *person.Sub != "" {
				view.peopleBySub[*person.Sub] = person
			}
		}
		for i := range s.Accounts.EndUsers {
			user := &s.Accounts.EndUsers[i]
			view.endUsers[endUserKey{user.CustomerID, user.ExternalID}] = user
		}
	}
	if s.Providers != nil {
		for i := range s.Providers.Providers {
			provider := &s.Providers.Providers[i]
			view.providers[provider.Key] = provider
			for j := range provider.Models {
				view.models[provider.Key+"/"+provider.Models[j].Key] = &provider.Models[j]
			}
		}
	}
	return view
}

func (v *View) APIKey(keyID string) *Credential  { return v.apiKeys[keyID] }
func (v *View) Person(id string) *Person         { return v.people[id] }
func (v *View) PersonBySub(sub string) *Person   { return v.peopleBySub[sub] }
func (v *View) Customer(id string) *Organization { return v.customers[id] }
func (v *View) Provider(key string) *Provider    { return v.providers[key] }
func (v *View) Location() *time.Location         { return v.location }

func (v *View) Partner(id *string) *Organization {
	if id == nil {
		return nil
	}
	return v.partners[*id]
}

func (v *View) EndUser(customerID, externalID string) *EndUser {
	return v.endUsers[endUserKey{customerID, externalID}]
}

// Providers lists the catalog's providers in their published order.
func (v *View) Providers() []Provider {
	if v.Snapshot.Providers == nil {
		return nil
	}
	return v.Snapshot.Providers.Providers
}

// ModelServable reports whether the provider and its model are both active.
func (v *View) ModelServable(providerKey, modelKey string) bool {
	provider := v.providers[providerKey]
	model := v.models[providerKey+"/"+modelKey]
	return provider != nil && model != nil && provider.Status == StatusActive && model.Status == StatusActive
}

// Catalog is what the public landing page says about the catalog: how many models a guest can
// see in the Model Square, and how many vendors make them.
type Catalog struct {
	Models   int `json:"models"`
	Families int `json:"families"`
}

// geographyPrefixes name a Bedrock inference profile's geography, not the model's vendor.
var geographyPrefixes = []string{"eu.", "us.", "us-gov.", "apac.", "jp.", "au.", "ca.", "global."}

// ModelSet lists each model once across providers. Two providers' models are the same model
// when they share a public name (PublicName), or a display name under keys of their own ("claude-fable-5" at
// Anthropic, "anthropic.claude-fable-5" on Bedrock, both "Claude Fable 5"). Names compare
// without case, hyphens or spacing: "GPT 5.4" on Bedrock is OpenAI's "GPT-5.4".
type ModelSet struct {
	keys  map[string]bool
	names map[string]bool
}

func NewModelSet() *ModelSet {
	return &ModelSet{keys: map[string]bool{}, names: map[string]bool{}}
}

// Add reports whether the model is new to the set, and adds it.
func (s *ModelSet) Add(model ProviderModel) bool {
	name := strings.Join(strings.FieldsFunc(strings.ToLower(model.DisplayName), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.'
	}), " ")
	key := PublicName(model.Key)
	if s.keys[key] || (name != "" && s.names[name]) {
		return false
	}
	s.keys[key] = true
	if name != "" {
		s.names[name] = true
	}
	return true
}

// Catalog counts the distinct active models of the active providers and their families. A
// family is the vendor a Bedrock model id starts with ("anthropic" in
// "eu.anthropic.claude-sonnet-4-6"); a key without one counts as its provider's.
func (v *View) Catalog() Catalog {
	models := NewModelSet()
	count := 0
	families := map[string]struct{}{}
	for _, provider := range v.Providers() {
		if provider.Status != StatusActive {
			continue
		}
		for _, model := range provider.Models {
			if model.Status != StatusActive {
				continue
			}
			if models.Add(model) {
				count++
			}
			family := provider.Key
			id := model.Key
			for _, prefix := range geographyPrefixes {
				if rest, ok := strings.CutPrefix(id, prefix); ok {
					id = rest
					break
				}
			}
			if vendor, _, ok := strings.Cut(id, "."); ok && vendor != "" {
				family = vendor
			}
			families[family] = struct{}{}
		}
	}
	return Catalog{Models: count, Families: len(families)}
}

// Narrow applies a child's own restrictions to its parent's: a list keeps only what both
// allow, a limit takes the lower value, anything else the child sets replaces the parent's.
// The Console guarantees a child never widens its parent; intersecting keeps that true even
// for a stale or inconsistent version.
func Narrow(parent Entitlements, own Entitlements) Entitlements {
	result := parent
	result.Countries = narrowList(parent.Countries, own.Countries)
	result.Providers = narrowList(parent.Providers, own.Providers)
	result.Models = narrowList(parent.Models, own.Models)
	result.MonthlyRequestQuota = lowerInt(parent.MonthlyRequestQuota, own.MonthlyRequestQuota)
	result.MonthlyTokenQuota = lowerInt(parent.MonthlyTokenQuota, own.MonthlyTokenQuota)
	result.MonthlySpendLimit = lowerDecimal(parent.MonthlySpendLimit, own.MonthlySpendLimit)
	if own.Currency != nil {
		result.Currency = own.Currency
	}
	if own.BillingCycle != nil {
		result.BillingCycle = own.BillingCycle
	}
	return result
}

func narrowList(parent, own []string) []string {
	if own == nil {
		return parent
	}
	if parent == nil {
		return own
	}
	kept := make([]string, 0, len(own))
	for _, value := range own {
		if slices.Contains(parent, value) {
			kept = append(kept, value)
		}
	}
	return kept
}

func lowerInt(parent, own *int64) *int64 {
	if own == nil {
		return parent
	}
	if parent == nil || *own < *parent {
		return own
	}
	return parent
}

func lowerDecimal(parent, own *decimal.Decimal) *decimal.Decimal {
	if own == nil {
		return parent
	}
	if parent == nil || own.LessThan(*parent) {
		return own
	}
	return parent
}

// Currency is the currency of the entitlements' spend limit.
func (v *View) Currency(e Entitlements) string {
	if e.Currency != nil && *e.Currency != "" {
		return *e.Currency
	}
	return v.Snapshot.General.DefaultCurrency
}

// CountryAllowed applies the platform's blocked and approved lists and then the account's
// own list. country is an ISO 3166-1 alpha-2 code, or "" when unknown.
func (v *View) CountryAllowed(e Entitlements, country string) (allowed bool, reason string) {
	country = strings.ToUpper(strings.TrimSpace(country))
	regions := v.Snapshot.Regions
	listed := len(regions.ApprovedCountries) > 0 || e.Countries != nil
	if country == "" || country == "XX" || country == "T1" {
		if listed || len(regions.BlockedCountries) > 0 {
			return false, "essera_country_unknown"
		}
		return true, ""
	}
	if slices.Contains(regions.BlockedCountries, country) {
		return false, "essera_country_denied"
	}
	if len(regions.ApprovedCountries) > 0 && !slices.Contains(regions.ApprovedCountries, country) {
		return false, "essera_country_denied"
	}
	if e.Countries != nil && !slices.Contains(e.Countries, country) {
		return false, "essera_country_denied"
	}
	return true, ""
}
