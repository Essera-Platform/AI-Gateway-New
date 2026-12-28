package limits_test

import (
	"fmt"
	"net/http"
	"strings"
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
	"gorm.io/gorm"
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
	publishRead(t, at, at, subjects)
}

// publishRead delivers one read at another moment than its as_of.
func publishRead(t *testing.T, at, readAt time.Time, subjects string) {
	t.Helper()
	body := fmt.Sprintf(`{"environment": "test", "month": %q, "timezone": "UTC", "as_of": %q, "read_at": %q, "subjects": [%s]}`,
		month, at.Format(time.RFC3339Nano), readAt.Format(time.RFC3339Nano), subjects)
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

// wallet is a customer's usage of the month with its wallet, as usage.totals lists it.
func wallet(monthSpend, credited, spent, overdraft string) string {
	return fmt.Sprintf(`{"scope": "customer", "id": "c-1", "requests": 1, "tokens": 10, "spend": {"USD": %q},
		"wallet": {"currency": "USD", "credited": %q, "spent": %q, "overdraft": %q}}`, monthSpend, credited, spent, overdraft)
}

func prepaid() []limits.Subject {
	return []limits.Subject{{Scope: "customer", ID: "c-1", Prepaid: true}}
}

func TestAPrepaidAccountIsRefusedForItsFundsWith402(t *testing.T) {
	setup(t)
	publish(t, asOf, wallet("9.00", "135.50", "135.49", "0"))
	assert.Empty(t, exceeded(t, prepaid()), "0.01 left, whatever it spent this month")
	publish(t, asOf.Add(time.Minute), wallet("9.01", "135.50", "135.50", "0"))
	assert.Equal(t, "funds", exceeded(t, prepaid()))
	publish(t, asOf.Add(2*time.Minute), wallet("9.01", "135.50", "135.50", "5"))
	assert.Empty(t, exceeded(t, prepaid()), "it may overdraw 5")

	status, code, message := limits.Refusal("funds")
	assert.Equal(t, http.StatusPaymentRequired, status, "client libraries retry a 429 on their own")
	assert.Equal(t, "essera_funds_exhausted", code)
	assert.Equal(t, "This account's prepaid funds are used up. Top up to continue.", message)

	status, code, message = limits.Refusal("spend")
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, "essera_quota_exceeded", code)
	assert.Equal(t, "This account has reached its monthly spend limit.", message)
}

func TestAPrepaidAccountWithNoPublishedWalletIsNotServed(t *testing.T) {
	setup(t)
	_, err := limits.Exceeded(prepaid(), month, "USD")
	require.ErrorIs(t, err, limits.ErrWalletUnknown)

	publish(t, asOf, wallet("0", "100", "0", "0"))
	assert.Empty(t, exceeded(t, prepaid()))
	_, err = limits.Exceeded(prepaid(), month, "EUR")
	require.ErrorIs(t, err, limits.ErrWalletUnknown, "a wallet in another currency funds nothing")
	_, _, err = limits.Authorize(prepaid(), month, "EUR", "req", decimal.NewFromInt(1), asOf, time.Minute)
	require.ErrorIs(t, err, limits.ErrWalletUnknown)
	assert.Zero(t, held(t))
}

func TestAPrepaidAccountsMonthlyLimitStillApplies(t *testing.T) {
	setup(t)
	both := prepaid()
	both[0].Limits.MonthlySpendLimit = ptr(decimal.RequireFromString("10"))
	publish(t, asOf, wallet("10", "100", "10", "0"))
	assert.Equal(t, "spend", exceeded(t, both), "90 is left in the wallet, nothing of the month's limit")
	publish(t, asOf.Add(time.Minute), wallet("4", "100", "98", "0"))
	remaining, limited, err := limits.Remaining(both[0], month, "USD", asOf)
	require.NoError(t, err)
	assert.True(t, limited)
	assert.Equal(t, "2", remaining.String(), "the wallet's 2, not the limit's 6")
}

// The Console's as_of stands still while its usage queue is stuck. A top-up must count anyway,
// and spend it read after as_of must not: the Gateway still estimates it.
func TestATopUpCountsWhileTheConsolesAsOfStandsStill(t *testing.T) {
	setup(t)
	publishRead(t, asOf, asOf, wallet("9", "10", "9", "0"))
	count(t, prepaid(), "gw-1", "1.00")
	sent(t, asOf.Add(time.Minute), "gw-1")
	assert.Equal(t, "funds", exceeded(t, prepaid()), "9.00 counted and 1.00 estimated")

	publishRead(t, asOf, asOf.Add(2*time.Minute), wallet("10", "60", "10", "0"))
	assert.Equal(t, "50.00", left(t, prepaid(), month, asOf), "60 less 9 and the 1 estimated, not less 10 and 1")

	publishRead(t, asOf, asOf.Add(time.Minute), wallet("9", "10", "9", "0"))
	assert.Equal(t, "50.00", left(t, prepaid(), month, asOf), "an event that arrives late takes no top-up back")

	publishRead(t, asOf.Add(3*time.Minute), asOf.Add(3*time.Minute), wallet("10", "60", "10", "0"))
	assert.Equal(t, "50.00", left(t, prepaid(), month, asOf), "the Console counts the estimate's event now")
}

// count is a request that finished, counted as usage.Finished counts it.
func count(t *testing.T, subjects []limits.Subject, eventID, spend string) {
	t.Helper()
	require.NoError(t, limits.Count(model.DB, subjects, month, asOf, 10, eventID, decimal.RequireFromString(spend)))
}

func sent(t *testing.T, at time.Time, eventIDs ...string) {
	t.Helper()
	require.NoError(t, limits.Sent(model.DB, eventIDs, at))
}

func exceeded(t *testing.T, subjects []limits.Subject) string {
	t.Helper()
	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	return exceeded
}

// Added by Essera, 2026-12: the Gateway's estimate of a request holds a spend limit until the
// Console's totals cover the request's usage event, which they do once it was sent before
// their as_of (less a margin for the clocks).
func TestAnEstimateCountsUntilTheConsolesTotalsCoverItsSentEvent(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))})

	require.NoError(t, limits.Count(model.DB, subjects, month, asOf, 50_000_000, "gw-tokens", decimal.Zero))
	assert.Empty(t, exceeded(t, subjects), "tokens alone are no spend")

	count(t, subjects, "gw-1", "0.6000001")
	count(t, subjects, "gw-2", "0.4")
	assert.Equal(t, "spend", exceeded(t, subjects), "the estimates reach the limit before any figure from the Console")

	sent(t, asOf.Add(-time.Minute), "gw-1")
	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 1, "tokens": 10, "spend": {"USD": "0.2"}}`)
	assert.Empty(t, exceeded(t, subjects), "the Console's 0.2 replaces the estimate of the event it holds; the unsent 0.4 adds to it")

	sent(t, asOf.Add(-limits.SentMargin/2), "gw-2")
	publish(t, asOf.Add(time.Second), `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 20, "spend": {"USD": "0.61"}}`)
	assert.Equal(t, "spend", exceeded(t, subjects),
		"an event sent within the margin before as_of may be missing from the totals: its estimate still counts")

	publish(t, asOf.Add(time.Minute), `{"scope": "customer", "id": "c-1", "requests": 2, "tokens": 20, "spend": {"USD": "0.61"}}`)
	assert.Empty(t, exceeded(t, subjects), "once the totals cover its sending, the Console's figure stands alone")
	var left int64
	require.NoError(t, model.DB.Model(&records.SpendEstimate{}).Count(&left).Error)
	assert.Zero(t, left, "estimates the totals cover are dropped")
}

func TestAnEventNeverSentKeepsItsEstimateCountingHoweverFarAheadTheConsoleIs(t *testing.T) {
	setup(t)
	subjects := customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))})
	count(t, subjects, "gw-stuck", "1.00")

	publish(t, asOf.Add(time.Hour), `{"scope": "customer", "id": "c-1", "requests": 0, "tokens": 0, "spend": {"USD": "0"}}`)
	assert.Equal(t, "spend", exceeded(t, subjects),
		"the queue refused the event, or the Gateway never sent it: the Console cannot have it, whatever its as_of")

	sent(t, asOf.Add(2*time.Hour), "gw-stuck")
	publish(t, asOf.Add(2*time.Hour+limits.SentMargin/2), `{"scope": "customer", "id": "c-1", "requests": 0, "tokens": 0, "spend": {"USD": "0"}}`)
	assert.Equal(t, "spend", exceeded(t, subjects), "sent at last, but not before as_of by the margin")

	publish(t, asOf.Add(3*time.Hour), `{"scope": "customer", "id": "c-1", "requests": 1, "tokens": 10, "spend": {"USD": "0.50"}}`)
	assert.Empty(t, exceeded(t, subjects), "the totals now hold it, rated at 0.50")
}

// settle ends a request that came to `spend` as usage.Finished does: its estimate written and
// its hold released in one transaction.
func settle(t *testing.T, subjects []limits.Subject, requestID, spend string) {
	t.Helper()
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		if err := limits.Count(tx, subjects, month, asOf, 10, "gw-"+requestID, decimal.RequireFromString(spend)); err != nil {
			return err
		}
		return limits.ReleaseHold(tx, requestID)
	}))
}

func TestARequestSettlingOrCoveredByTotalsCountsAtEveryMoment(t *testing.T) {
	setup(t)
	now := asOf.Add(time.Minute)
	var listed []string // the Console lists every customer that spent this month
	for i := range 20 {
		id := fmt.Sprintf("c-%d", i)
		listed = append(listed, fmt.Sprintf(`{"scope": "customer", "id": %q, "requests": 1, "tokens": 10, "spend": {"USD": "0.60"}}`, id))
		subjects := []limits.Subject{{Scope: "customer", ID: id, Limits: snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("1.00"))}}}
		first := fmt.Sprintf("first-%d", i)
		exceeded, _, err := limits.Authorize(subjects, month, "USD", first, decimal.RequireFromString("0.60"), now, limits.HoldFor)
		require.NoError(t, err)
		require.Empty(t, exceeded)

		var group sync.WaitGroup
		group.Go(func() { settle(t, subjects, first, "0.60") })
		group.Go(func() {
			exceeded, _, err := limits.Authorize(subjects, month, "USD", fmt.Sprintf("second-%d", i), decimal.RequireFromString("0.50"), now, limits.HoldFor)
			assert.NoError(t, err)
			assert.NotEmpty(t, exceeded, "the first request's 0.60 is held or estimated, never neither")
		})
		group.Wait()

		sent(t, now.Add(time.Duration(i)*time.Minute+time.Second), "gw-"+first)
		group.Go(func() {
			publish(t, now.Add(time.Duration(i+1)*time.Minute), strings.Join(listed, ","))
		})
		group.Go(func() {
			exceeded, _, err := limits.Authorize(subjects, month, "USD", fmt.Sprintf("third-%d", i), decimal.RequireFromString("0.50"), now, limits.HoldFor)
			assert.NoError(t, err)
			assert.NotEmpty(t, exceeded, "the first request's 0.60 is estimated or in the Console's figure, never neither")
		})
		group.Wait()
	}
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
		{Scope: "customer", ID: "c-1", Prepaid: true},
	}
	publish(t, asOf, wallet("0.50", "1.00", "0.50", "0"))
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

	settle(t, funds, "req-a", "0.10")
	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-b", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Empty(t, exceeded, "the first came to 0.10 of its 0.30: 0.40 is left")

	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-c", hold, now, limits.HoldFor)
	require.NoError(t, err)
	assert.Equal(t, "funds", exceeded)
	require.NoError(t, limits.KeepHold("req-b", now.Add(limits.HoldFor-time.Second), limits.HoldFor))
	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-c", hold, now.Add(limits.HoldFor+time.Second), limits.HoldFor)
	require.NoError(t, err)
	assert.Equal(t, "funds", exceeded, "a hold kept by its running request still counts past its first expiry")
	exceeded, _, err = limits.Authorize(funds, month, "USD", "req-c", hold, now.Add(2*limits.HoldFor), limits.HoldFor)
	require.NoError(t, err)
	assert.Empty(t, exceeded, "a hold no one keeps stops counting once it expires")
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
			assert.NoError(t, err)
			if exceeded == "" {
				passed.Add(1)
			}
		})
	}
	group.Wait()

	assert.Equal(t, int64(3), passed.Load(), "three holds of 0.30 fit in 1.00: three pass, never a fourth")
	assert.Equal(t, int64(900_000), held(t), "only the requests that passed hold anything")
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
		require.NoError(t, limits.Count(model.DB, subjects, month, at, 100, "", decimal.Zero))
	}
	publish(t, asOf, `{"scope": "customer", "id": "c-1", "requests": 3, "tokens": 700, "spend": {}}`)

	exceeded, err := limits.Exceeded(subjects, month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "3 requests and 700 tokens: what was served before as_of is in the Console's total, not counted twice")

	_, err = limits.Reserve(subjects, month, after)
	require.NoError(t, err)
	require.NoError(t, limits.Count(model.DB, subjects, month, after, 300, "", decimal.Zero))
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

func publishMonth(t *testing.T, month string, at time.Time, subjects string) {
	t.Helper()
	body := fmt.Sprintf(`{"environment": "test", "month": %q, "timezone": "UTC", "as_of": %q, "read_at": %[2]q, "subjects": [%[3]s]}`,
		month, at.Format(time.RFC3339Nano), subjects)
	require.NoError(t, limits.ApplyTotals([]byte(body)))
}

// left is what the subjects' spend limits leave for `month` at `now`.
func left(t *testing.T, subjects []limits.Subject, month string, now time.Time) string {
	t.Helper()
	exceeded, affordable, err := limits.Authorize(subjects, month, "USD", "probe", decimal.RequireFromString("1000"), now, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, exceeded)
	return affordable.StringFixed(2)
}

// A wallet knows no months: what November estimates or holds and the Console has not counted
// takes from it in December, once, while a monthly spend limit starts December from zero.
func TestAWalletTakesWhatIsSpentWhateverTheMonth(t *testing.T) {
	setup(t)
	const november, december = "2026-11", "2026-12"
	spendLimit := customer(snapshot.Entitlements{MonthlySpendLimit: ptr(decimal.RequireFromString("10.00"))})
	lastAsOf := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	straddling := time.Date(2026, 11, 30, 23, 59, 50, 0, time.UTC)
	midnight := time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC)

	require.NoError(t, limits.Count(model.DB, prepaid(), november, lastAsOf, 10, "gw-covered", decimal.RequireFromString("3.00")))
	require.NoError(t, limits.Count(model.DB, prepaid(), november, lastAsOf, 10, "gw-late", decimal.RequireFromString("2.00")))
	require.NoError(t, limits.Count(model.DB, prepaid(), november, lastAsOf, 10, "gw-unsent", decimal.RequireFromString("1.00")))
	sent(t, lastAsOf.Add(-time.Minute), "gw-covered")
	sent(t, lastAsOf.Add(30*time.Second), "gw-late")
	publishMonth(t, november, lastAsOf, wallet("3.00", "10.00", "3.00", "0"))
	assert.Equal(t, "4.00", left(t, prepaid(), november, straddling), "10.00 less 3.00 counted, 2.00 and 1.00 estimated")
	exceeded, _, err := limits.Authorize(prepaid(), november, "USD", "req-straddling", decimal.RequireFromString("0.50"), straddling, 365*24*time.Hour)
	require.NoError(t, err)
	require.Empty(t, exceeded)

	publishMonth(t, december, midnight, wallet("0.40", "10.00", "5.40", "0"))
	assert.Equal(t, "3.10", left(t, prepaid(), december, midnight), "10.00 less 5.40 counted, 1.00 never sent and 0.50 held")
	assert.Equal(t, "3.10", left(t, prepaid(), november, midnight), "the same for a request still running from November")
	assert.Equal(t, "9.60", left(t, spendLimit, december, midnight), "a monthly spend limit takes December's spend alone")

	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		if err := limits.Count(tx, prepaid(), november, midnight, 10, "gw-straddling", decimal.RequireFromString("0.45")); err != nil {
			return err
		}
		return limits.ReleaseHold(tx, "req-straddling")
	}))
	sent(t, midnight, "gw-straddling")
	assert.Equal(t, "3.15", left(t, prepaid(), december, midnight), "its 0.45 replaces its 0.50 hold")

	january := midnight.AddDate(0, 1, 0)
	publishMonth(t, "2027-01", january, wallet("0", "10.00", "5.85", "0"))
	assert.Equal(t, "3.15", left(t, prepaid(), "2027-01", january), "the event never sent still takes its 1.00")
	var kept []string
	require.NoError(t, model.DB.Model(&records.SpendEstimate{}).Pluck("event_id", &kept).Error)
	assert.Equal(t, []string{"gw-unsent"}, kept, "what the Console counted is dropped")
}
