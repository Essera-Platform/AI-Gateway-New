package limits_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/essera/limits"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/records/recordstest"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/model"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const month = "2026-11"

var asOf = time.Date(2026, 11, 19, 10, 0, 0, 500_000_000, time.UTC)

func ptr[T any](v T) *T { return &v }

func customer(entitlements snapshot.Entitlements) []limits.Subject {
	return []limits.Subject{{Scope: "customer", ID: "c-1", Limits: entitlements}}
}

// publish delivers a usage.totals event as the Console sends it.
func publish(t *testing.T, at time.Time, subjects string) {
	t.Helper()
	body := fmt.Sprintf(`{"environment": "test", "month": %q, "timezone": "UTC", "as_of": %q, "subjects": [%s]}`,
		month, at.Format(time.RFC3339Nano), subjects)
	require.NoError(t, limits.ApplyTotals([]byte(body)))
}

func setup(t *testing.T) {
	t.Helper()
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	recordstest.UseDatabase(t)
}

func TestSpendIsTheConsolesFigureInTheAccountsCurrency(t *testing.T) {
	setup(t)
	limit := snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("50"))}

	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 3, "tokens": 900, "spend": {"USD": "49.999999", "EUR": "80"}}`)
	exceeded, err := limits.Exceeded(customer(limit), month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "below the limit in USD; what was billed in EUR is another currency")

	publish(t, asOf.Add(time.Minute), `{"scope": "customer", "id": "c-1", "requests": 4, "tokens": 950, "spend": {"USD": "50.000000"}}`)
	exceeded, err = limits.Exceeded(customer(limit), month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "spend", exceeded)

	publish(t, asOf.Add(2*time.Minute), `{"scope": "customer", "id": "c-1", "requests": 4, "tokens": 950, "spend": {"USD": "40.000000"}}`)
	exceeded, err = limits.Exceeded(customer(limit), month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "a re-rating that lowered the spend reopens the account")
}

// Added by Essera, 2026-12: a prepaid account's spend limit is its funds.
func TestAPrepaidAccountIsRefusedForItsFundsNotALimit(t *testing.T) {
	setup(t)
	funds := []limits.Subject{{Scope: "customer", ID: "c-1", Prepaid: true,
		Limits: snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("135.50"))}}}

	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 9, "tokens": 900, "spend": {"USD": "135.50"}}`)
	exceeded, err := limits.Exceeded(funds, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "funds", exceeded)
	code, message := limits.Refusal(exceeded)
	assert.Equal(t, "essera_funds_exhausted", code)
	assert.Equal(t, "This account's prepaid funds are used up. Top up to continue.", message)

	code, message = limits.Refusal("spend")
	assert.Equal(t, "essera_quota_exceeded", code, "an account that is not prepaid reads its limit")
	assert.Equal(t, "This account has reached its monthly spend limit.", message)
}

// Added by Essera, 2026-12: the Gateway's estimate holds a spend limit until the Console's
// figure covers the same seconds, and then gives way to it.
func TestTheGatewaysEstimateHoldsTheSpendLimitUntilTheConsolesFigureReplacesIt(t *testing.T) {
	setup(t)
	limit := snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))}
	subjects := customer(limit)

	require.NoError(t, limits.Add(subjects, month, asOf, 50_000_000, decimal.Zero))
	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "tokens alone are no spend")

	require.NoError(t, limits.Add(subjects, month, asOf, 10, decimal.RequireFromString("0.6000001")))
	later := asOf.Add(time.Minute)
	require.NoError(t, limits.Add(subjects, month, later, 10, decimal.RequireFromString("0.4")))
	exceeded, err = limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "spend", exceeded, "the estimates reach the limit before any figure from the Console")

	publish(t, later.Add(-time.Second), `{"scope": "customer", "id": "c-1", "requests": 1, "tokens": 10, "spend": {"USD": "0.2"}}`)
	exceeded, err = limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "the Console's 0.2 replaces the estimate it covers; the later 0.4 adds to it")

	publish(t, later.Add(limits.SpendLag/2), `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 20, "spend": {"USD": "0.61"}}`)
	exceeded, err = limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "spend", exceeded,
		"an estimate from the seconds before as_of still counts: its usage event may not have reached the Console")

	publish(t, later.Add(limits.SpendLag+time.Second), `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 20, "spend": {"USD": "0.61"}}`)
	exceeded, err = limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "past the lag the Console's figure stands alone")
}

func held(t *testing.T) int64 {
	t.Helper()
	var micros int64
	require.NoError(t, model.DB.Model(&records.SpendHold{}).Select("COALESCE(SUM(amount_micros), 0)").Scan(&micros).Error)
	return micros
}

func TestARequestHoldsTheMostItCanCostAndTheLastOfALimitGoesToOne(t *testing.T) {
	setup(t)
	funds := []limits.Subject{
		{Scope: "partner", ID: "p-1"}, // no spend limit: nothing is held against it
		{Scope: "customer", ID: "c-1", Prepaid: true, Limits: snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))}},
	}
	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 5, "tokens": 50, "spend": {"USD": "0.50"}}`)
	hold := decimal.RequireFromString("0.30")
	now := asOf.Add(time.Minute)

	exceeded, _, err := limits.Authorize(funds, month, "USD", "req-a", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Empty(t, exceeded)
	assert.Equal(t, int64(300_000), held(t), "held against the customer only")

	exceeded, affordable, err := limits.Authorize(funds, month, "USD", "req-b", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Equal(t, "funds", exceeded, "0.50 spent and 0.30 held leave 0.20")
	assert.Equal(t, "0.2", affordable.String())
	assert.Equal(t, int64(300_000), held(t), "a refused request holds nothing")

	require.NoError(t, limits.Add(funds, month, now, 100, decimal.RequireFromString("0.10")))
	require.NoError(t, limits.ReleaseHold("req-a"))
	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-b", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Empty(t, exceeded, "the first came to 0.10 of its 0.30: 0.40 is left")

	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-c", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Equal(t, "funds", exceeded)
	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-c", hold, now.Add(limits.HoldFor+time.Second), limits.HoldFor)
	require.NoError(t, err)
	assert.Empty(t, exceeded, "a hold no one released stops counting once it expires")
}

func TestRequestsRacingForTheLastOfALimitNeverPassIt(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))})
	hold := decimal.RequireFromString("0.30")
	now := asOf.Add(time.Minute)

	var group sync.WaitGroup
	var passed atomic.Int64
	for i := range 12 {
		group.Go(func() {
			exceeded, _, err := limits.Authorize(subjects, month, "USD", fmt.Sprintf("race-%d", i), hold, now, limits.HoldFor)
			if err == nil && exceeded == "" {
				passed.Add(1)
			}
		})
	}
	group.Wait()

	assert.LessOrEqual(t, passed.Load(), int64(3), "three holds of 0.30 fit in 1.00, never a fourth")
	assert.Equal(t, passed.Load()*300_000, held(t), "only the requests that passed hold anything")
}

func TestRequestsAndTokensAreTheConsolesTotalPlusWhatTheGatewayCountedSinceAsOf(t *testing.T) {
	setup(t)
	quota := snapshot.Entitlements{MonthlyRequestQuota: ptr(int64(5)), MonthlyTokenQuota: ptr(int64(1000))}
	subjects := customer(quota)

	before := asOf.Add(-10 * time.Second)
	sameSecond := asOf.Add(200 * time.Millisecond) // after as_of, but in the second it falls in
	after := asOf.Add(3 * time.Second)
	for _, at := range []time.Time{before, sameSecond} {
		_, err := limits.Reserve(subjects, month, at)
		require.NoError(t, err)
		require.NoError(t, limits.Add(subjects, month, at, 100, decimal.Zero))
	}
	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 3, "tokens": 700, "spend": {}}`)

	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "3 requests and 700 tokens: what was served before as_of is in the Console's total, not counted twice")

	_, err = limits.Reserve(subjects, month, after)
	require.NoError(t, err)
	require.NoError(t, limits.Add(subjects, month, after, 300, decimal.Zero))
	exceeded, err = limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "tokens", exceeded, "700 published plus 300 served after as_of")

	exceeded, err = limits.Reserve(subjects, month, after)
	require.NoError(t, err)
	assert.Empty(t, exceeded, "3 published, 1 after as_of, this one is the fifth")
	exceeded, err = limits.Reserve(subjects, month, after)
	require.NoError(t, err)
	assert.Equal(t, "requests", exceeded, "a sixth is refused and not counted")
}

func TestAnOlderPublicationNeverReplacesANewerOne(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlyRequestQuota: ptr(int64(10))})

	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 10, "tokens": 0, "spend": {}}`)
	publish(t, asOf.Add(-time.Minute), `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 0, "spend": {}}`)

	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "requests", exceeded)
}

func TestASubjectTheConsoleDidNotListCountsOnlyWhatFollowsTheNewestAsOf(t *testing.T) {
	setup(t)
	endUser := []limits.Subject{{Scope: "end_user", ID: "c-1/u-1", Limits: snapshot.Entitlements{MonthlyRequestQuota: ptr(int64(1))}}}

	_, err := limits.Reserve(endUser, month, asOf.Add(-time.Minute))
	require.NoError(t, err)
	exceeded, err := limits.Exceeded(endUser, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "requests", exceeded, "no totals yet: the Gateway's own count")

	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 1, "tokens": 0, "spend": {}}`)
	exceeded, err = limits.Exceeded(endUser, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "the Console listed nothing for this end user at as_of, so nothing before it counts")
}

func TestTotalsSurviveARestartAndCountsTheConsoleHasAreDropped(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("50")), MonthlyRequestQuota: ptr(int64(3))})
	_, err := limits.Reserve(subjects, month, asOf.Add(-time.Hour))
	require.NoError(t, err)
	_, err = limits.Reserve(subjects, month, asOf.Add(time.Hour))
	require.NoError(t, err)

	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 0, "spend": {"USD": "50"}}`)
	var kept []records.LocalUse
	require.NoError(t, model.DB.Find(&kept).Error)
	require.Len(t, kept, 1, "only the count after as_of is still needed")

	recordstest.Restart(t)

	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "requests", exceeded, "2 published plus 1 after as_of, read back after the restart")
	exceeded, err = limits.Exceeded(customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("50"))}), month, "USD")
	require.NoError(t, err)
	assert.Equal(t, "spend", exceeded)
}

func TestTotalsForAnotherEnvironmentAreRefused(t *testing.T) {
	setup(t)
	err := limits.ApplyTotals([]byte(`{"environment": "prod", "month": "2026-11", "as_of": "2026-11-19T10:00:00Z", "subjects": []}`))
	assert.ErrorContains(t, err, "prod")
}

func TestANewMonthDropsTheLastOnesCounts(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlyRequestQuota: ptr(int64(1))})
	_, err := limits.Reserve(subjects, "2026-10", asOf.AddDate(0, -1, 0))
	require.NoError(t, err)
	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 0, "tokens": 0, "spend": {}}`)

	var left int64
	require.NoError(t, model.DB.Model(&records.LocalUse{}).Where("month = ?", "2026-10").Count(&left).Error)
	assert.Zero(t, left)
}
