package policy_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/auth"
	"github.com/QuantumNous/new-api/essera/limits"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/records/recordstest"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/model"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func useDatabase(t *testing.T) { recordstest.UseDatabase(t) }

// caller is the admin whose API key keyID is, as the Gateway authenticates them.
func caller(s *snapshot.Snapshot, keyID string) *auth.Caller {
	view := snapshot.NewView(7, s)
	credential := view.APIKey(keyID)
	customer := view.Customer(credential.CustomerID)
	return &auth.Caller{CredentialRef: keyID, Credential: credential, Customer: customer, Partner: view.Partner(customer.PartnerID),
		Person: view.Person(credential.PersonID), View: view}
}

func TestAServableRequestGetsItsModelsAndProviders(t *testing.T) {
	useDatabase(t)

	request, denial := policy.Evaluate(caller(snapshottest.Sample(), snapshottest.AdminKeyID), "user-1", "US", now)

	require.Nil(t, denial)
	assert.Equal(t, map[string][]string{
		"gpt-4o":        {"essera/openai"}, // allowed on openai only, though bedrock serves it too
		"claude-sonnet": {"essera/bedrock"},
	}, request.AllowedModels, "gpt-old is disabled; acme-llm is not entitled")
	assert.Equal(t, "USD", request.Currency)
	assert.Equal(t, "2026-11", request.Month)
	require.NotNil(t, request.EndUser)
	assert.Equal(t, int64(2), *request.Effective.MonthlyRequestQuota, "the end user's own limit narrows the customer's")
	assert.Len(t, request.Subjects, 4, "partner, customer, credential and end user")
}

func TestADirectCustomerWithoutRestrictionsGetsEveryServableModel(t *testing.T) {
	useDatabase(t)
	s := snapshottest.Sample()
	s.Regions = snapshot.Regions{}

	request, denial := policy.Evaluate(caller(s, snapshottest.DirectKeyID), "", "", now)

	require.Nil(t, denial)
	assert.ElementsMatch(t, []string{"essera/openai", "essera/bedrock"}, request.AllowedModels["gpt-4o"])
	assert.Contains(t, request.AllowedModels, "acme-1")
	assert.NotContains(t, request.AllowedModels, "gpt-old")
}

func TestDenials(t *testing.T) {
	useDatabase(t)
	maintenance := snapshottest.Sample()
	end := now.Add(10 * time.Minute)
	maintenance.Gateway = snapshot.GatewaySection{MaintenanceStatus: snapshot.MaintenanceActive, Message: "Back at noon.", WindowEnd: &end}
	suspendedPartner := snapshottest.Sample()
	suspendedPartner.Accounts.Partners[0].Status = "suspended"

	cases := []struct {
		name     string
		snapshot *snapshot.Snapshot
		endUser  string
		country  string
		status   int
		code     string
	}{
		{"maintenance", maintenance, "", "US", http.StatusServiceUnavailable, "essera_maintenance"},
		{"suspended partner", suspendedPartner, "", "US", http.StatusForbidden, "essera_account_inactive"},
		{"suspended end user", snapshottest.Sample(), "user-off", "US", http.StatusForbidden, "essera_account_inactive"},
		{"country outside the account", snapshottest.Sample(), "", "GB", http.StatusForbidden, "essera_country_denied"},
		{"unknown country", snapshottest.Sample(), "", "", http.StatusForbidden, "essera_country_unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, denial := policy.Evaluate(caller(tc.snapshot, snapshottest.AdminKeyID), tc.endUser, tc.country, now)
			assert.Nil(t, request)
			require.NotNil(t, denial)
			assert.Equal(t, tc.status, denial.Status)
			assert.Equal(t, tc.code, denial.Code)
		})
	}
	_, denial := policy.Evaluate(caller(maintenance, snapshottest.AdminKeyID), "", "US", now)
	assert.Equal(t, "Back at noon.", denial.Message)
	assert.Equal(t, "601", denial.Headers["Retry-After"])
}

func TestScheduledMaintenanceIsAnnouncedNotEnforced(t *testing.T) {
	useDatabase(t)
	s := snapshottest.Sample()
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	s.Gateway = snapshot.GatewaySection{MaintenanceStatus: snapshot.MaintenanceScheduled, WindowStart: &start, WindowEnd: &end}

	request, denial := policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", now)

	require.Nil(t, denial)
	assert.Equal(t, "scheduled; start=2026-11-13T13:00:00Z; end=2026-11-13T14:00:00Z", request.Headers["X-Essera-Maintenance"])
}

func TestMonthlyLimitsCountEachLevel(t *testing.T) {
	useDatabase(t)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	s := snapshottest.Sample()

	for range 2 {
		request, denial := policy.Evaluate(caller(s, snapshottest.AdminKeyID), "user-1", "US", now)
		require.Nil(t, denial)
		_, err := limits.Reserve(request.Subjects, request.Month, now)
		require.NoError(t, err)
		require.NoError(t, limits.Count(model.DB, request.Subjects, request.Month, now, 100, "", decimal.Zero))
	}
	_, denial := policy.Evaluate(caller(s, snapshottest.AdminKeyID), "user-1", "US", now)
	require.NotNil(t, denial, "the end user's two requests are used up")
	assert.Equal(t, http.StatusTooManyRequests, denial.Status)
	assert.Equal(t, "essera_quota_exceeded", denial.Code)

	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", now)
	assert.Nil(t, denial, "the customer itself still has room")

	totals := `{"environment": "test", "month": "2026-11", "timezone": "UTC", "as_of": "2026-11-13T12:00:01Z", "subjects": [
		{"scope": "customer", "id": "` + snapshottest.CustomerID + `", "requests": 2, "tokens": 200, "spend": {"USD": "50.00"}}]}`
	require.NoError(t, limits.ApplyTotals([]byte(totals)))
	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", now)
	require.NotNil(t, denial, "the Console counts 50.00 spent of the customer's 50.00")
	assert.Contains(t, denial.Message, "spend")

	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", now.AddDate(0, 1, 0))
	assert.Nil(t, denial, "a new month starts from zero")
}

func TestAScheduledWindowThatHasBegunIsMaintenance(t *testing.T) {
	useDatabase(t)
	s := snapshottest.Sample()
	start, end := now.Add(-time.Minute), now.Add(time.Hour)
	s.Gateway = snapshot.GatewaySection{MaintenanceStatus: snapshot.MaintenanceScheduled, WindowStart: &start, WindowEnd: &end}

	_, denial := policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", now)

	require.NotNil(t, denial)
	assert.Equal(t, http.StatusServiceUnavailable, denial.Status)
	assert.Equal(t, "essera_maintenance", denial.Code)
	assert.NotEmpty(t, denial.Headers["Retry-After"], "until the window ends")
}

// Added by Essera, 2026-12: a prepaid account's limit is its funds less what it spent before
// the month it was worked out for; past midnight an old one would let the funds be spent again.
func TestAPrepaidAccountWaitsForItsFundsOfTheNewMonth(t *testing.T) {
	useDatabase(t)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	s := snapshottest.Sample()
	s.General.DefaultTimezone = "Asia/Shanghai"
	prepaid := &s.Accounts.Customers[0]
	prepaid.Prepaid = true
	prepaid.Entitlements.MonthlySpendLimit = common.GetPointer(decimal.RequireFromString("20.00"))
	prepaid.FundsMonth = common.GetPointer("2026-11")
	midnight := time.Date(2026, 11, 30, 16, 0, 5, 0, time.UTC) // 2026-12-01 00:00:05 in Shanghai

	request, denial := policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight.Add(-10*time.Second))
	require.Nil(t, denial, "the funds were worked out for November")
	assert.Equal(t, "2026-11", request.Month)

	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight)
	require.NotNil(t, denial, "November's funds are not December's")
	assert.Equal(t, http.StatusServiceUnavailable, denial.Status)
	assert.Equal(t, "essera_funds_refreshing", denial.Code)
	assert.Equal(t, "This account's prepaid funds are being refreshed for the new month. Retry shortly.", denial.Message)
	assert.Equal(t, map[string]string{"Retry-After": "30"}, denial.Headers)

	prepaid.FundsMonth = nil
	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight)
	require.NotNil(t, denial, "a catalog from a Console that names no month is refused alike")
	assert.Equal(t, "essera_funds_refreshing", denial.Code)

	_, denial = policy.Evaluate(caller(s, snapshottest.DirectKeyID), "", "US", midnight)
	assert.Nil(t, denial, "an account that is not prepaid is not held up at midnight")

	prepaid.FundsMonth = common.GetPointer("2026-12")
	request, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight)
	require.Nil(t, denial, "December's funds arrived")
	assert.Equal(t, "2026-12", request.Month)

	totals := `{"environment": "test", "month": "2026-12", "timezone": "Asia/Shanghai", "as_of": "2026-11-30T16:00:04Z", "subjects": [
		{"scope": "customer", "id": "` + snapshottest.CustomerID + `", "requests": 2, "tokens": 200, "spend": {"USD": "19.99"}}]}`
	require.NoError(t, limits.ApplyTotals([]byte(totals)))
	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight)
	assert.Nil(t, denial, "within the funds")

	totals = `{"environment": "test", "month": "2026-12", "timezone": "Asia/Shanghai", "as_of": "2026-11-30T16:00:05Z", "subjects": [
		{"scope": "customer", "id": "` + snapshottest.CustomerID + `", "requests": 3, "tokens": 300, "spend": {"USD": "20.00"}}]}`
	require.NoError(t, limits.ApplyTotals([]byte(totals)))
	_, denial = policy.Evaluate(caller(s, snapshottest.AdminKeyID), "", "US", midnight)
	require.NotNil(t, denial)
	assert.Equal(t, http.StatusTooManyRequests, denial.Status)
	assert.Equal(t, "essera_funds_exhausted", denial.Code)
}

func TestAModelIsAllowedByItsPublicNameOnEveryProviderThatServesIt(t *testing.T) {
	useDatabase(t)
	s := snapshottest.WithBedrockKeys(snapshottest.Sample())
	s.Regions = snapshot.Regions{}
	s.Providers.Providers[0].Models = append(s.Providers.Providers[0].Models,
		snapshot.ProviderModel{Key: "claude-sonnet", DisplayName: "Claude Sonnet", Modality: "text", Status: snapshot.StatusActive})

	request, denial := policy.Evaluate(caller(s, snapshottest.DirectKeyID), "", "", now)

	require.Nil(t, denial)
	assert.ElementsMatch(t, []string{"essera/openai", "essera/bedrock"}, request.AllowedModels["claude-sonnet"],
		"OpenAI's own key and Bedrock's by its public name")
	assert.Equal(t, []string{"essera/bedrock"}, request.AllowedModels[snapshottest.BedrockClaudeKey], "Bedrock's key still answers")
}
