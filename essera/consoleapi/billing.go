package consoleapi

import (
	"context"
	"net/http"
	"time"
)

// FundsStep is a share of the cycle's funds reached, at which the customer was warned.
type FundsStep struct {
	ThresholdPercent int       `json:"threshold_percent"`
	ReachedAt        time.Time `json:"reached_at"`
}

// CustomerWallet is the customer's prepaid funds; a cycle begins with each payment.
type CustomerWallet struct {
	Currency       string      `json:"currency"`
	Balance        string      `json:"balance"`
	Overdraft      string      `json:"overdraft"`
	Available      string      `json:"available"`
	CycleTotal     string      `json:"cycle_total"`
	CycleStartedAt *time.Time  `json:"cycle_started_at"`
	UsedPercent    int         `json:"used_percent"`
	UsedUp         bool        `json:"used_up"`
	Steps          []FundsStep `json:"steps"`
}

// Billing is how the customer pays: Arrangement is "prepaid", "partner" (its partner pays) or
// "limit" (a monthly limit and nothing paid in). Wallet is nil before the first payment.
type Billing struct {
	Arrangement         string          `json:"arrangement"`
	Wallet              *CustomerWallet `json:"wallet"`
	PaymentReference    *string         `json:"payment_reference"`
	PaymentInstructions string          `json:"payment_instructions"`
	WarnedEmail         *string         `json:"warned_email"`
	WebhooksAvailable   bool            `json:"webhooks_available"`
}

// BillingEntry is money put into the funds (positive) or taken out of them other than by usage.
type BillingEntry struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Amount    string    `json:"amount"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

// WebhookDelivery is the latest message to the customer's webhook.
type WebhookDelivery struct {
	ThresholdPercent int        `json:"threshold_percent"`
	CreatedAt        time.Time  `json:"created_at"`
	DeliveredAt      *time.Time `json:"delivered_at"`
	Attempts         int        `json:"attempts"`
	Failure          *string    `json:"failure"`
}

// FundsWebhook is where the customer's own system is told about its funds; URL is nil without one.
type FundsWebhook struct {
	URL       *string          `json:"url"`
	UpdatedAt *time.Time       `json:"updated_at"`
	Latest    *WebhookDelivery `json:"latest"`
}

// FundsWebhookSet is the webhook after a change; SigningKey is set only when it is new.
type FundsWebhookSet struct {
	URL        string  `json:"url"`
	SigningKey *string `json:"signing_key"`
}

func GetBilling(ctx context.Context, adminID string) (*Billing, error) {
	var billing Billing
	return &billing, call(ctx, http.MethodGet, adminID, "/billing", nil, nil, &billing)
}

func GetBillingEntries(ctx context.Context, adminID string, page, pageSize int) (*Page[BillingEntry], error) {
	var entries Page[BillingEntry]
	return &entries, call(ctx, http.MethodGet, adminID, "/billing/entries", paging(page, pageSize), nil, &entries)
}

func GetFundsWebhook(ctx context.Context, adminID string) (*FundsWebhook, error) {
	var webhook FundsWebhook
	return &webhook, call(ctx, http.MethodGet, adminID, "/funds-webhook", nil, nil, &webhook)
}

func SetFundsWebhook(ctx context.Context, adminID, address string) (*FundsWebhookSet, error) {
	var set FundsWebhookSet
	return &set, call(ctx, http.MethodPut, adminID, "/funds-webhook", nil, map[string]string{"url": address}, &set)
}

func RenewFundsWebhookKey(ctx context.Context, adminID string) (*FundsWebhookSet, error) {
	var set FundsWebhookSet
	return &set, call(ctx, http.MethodPost, adminID, "/funds-webhook/signing-key", nil, nil, &set)
}

func RemoveFundsWebhook(ctx context.Context, adminID string) error {
	return call(ctx, http.MethodDelete, adminID, "/funds-webhook", nil, nil, nil)
}
