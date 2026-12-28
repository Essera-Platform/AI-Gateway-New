// Package limits checks partners', customers', credentials' and end users' monthly request,
// token and spend limits (M05-C03) against what the Console published they used this month
// (usage.totals), plus the requests, tokens and estimated spend this Gateway counted since. The
// Console is the only place that rates usage: its figure replaces the Gateway's estimate of a
// request (essera/rating) once it covers the request's usage event.
package limits

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/model"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Subject is one level whose usage counts against its own limits.
type Subject struct {
	Scope  string // partner, customer, credential, end_user
	ID     string
	Limits snapshot.Entitlements
	// Prepaid: it also spends from its wallet, and is refused for "funds" once that is empty.
	Prepaid bool
}

// spends is whether a request of the subject takes from a spend limit or a wallet.
func (s Subject) spends() bool { return s.Prepaid || s.Limits.MonthlySpendLimit != nil }

// Month is the calendar month in the platform's timezone, as the Console counts it.
func Month(view *snapshot.View, now time.Time) string {
	return now.In(view.Location()).Format("2006-01")
}

// Used is the requests and tokens a subject used this month.
type Used struct {
	Requests int64
	Tokens   int64
}

// Exceeded names the first limit a subject has already reached: "requests", "tokens",
// "spend", or "funds" for the wallet of a prepaid subject; "" when none is. Spend is the
// Console's figure and the estimates it does not cover yet; holds are Authorize's to weigh.
func Exceeded(subjects []Subject, month, currency string) (string, error) {
	var watermark *time.Time
	for _, subject := range subjects {
		limits := subject.Limits
		if subject.Prepaid {
			wallet, err := walletOf(model.DB, subject, currency, time.Now())
			if err != nil {
				return "", err
			}
			if !wallet.funds.Sub(wallet.spent()).IsPositive() {
				return "funds", nil
			}
		}
		if limits.MonthlyRequestQuota == nil && limits.MonthlyTokenQuota == nil && limits.MonthlySpendLimit == nil {
			continue
		}
		if watermark == nil {
			published, err := monthWatermark(month)
			if err != nil {
				return "", err
			}
			watermark = &published
		}
		used, err := usedSince(subject, month, *watermark)
		if err != nil {
			return "", err
		}
		switch {
		case limits.MonthlyRequestQuota != nil && used.Requests >= *limits.MonthlyRequestQuota:
			return "requests", nil
		case limits.MonthlyTokenQuota != nil && used.Tokens >= *limits.MonthlyTokenQuota:
			return "tokens", nil
		}
		if limits.MonthlySpendLimit == nil {
			continue
		}
		taken, err := spendTaken(model.DB, subject, month, currency, time.Now())
		if err != nil {
			return "", err
		}
		if taken.spent().GreaterThanOrEqual(*limits.MonthlySpendLimit) {
			return "spend", nil
		}
	}
	return "", nil
}

// SentMargin is how much earlier than the Console's as_of a usage event must have been sent for
// the Console's totals to be taken to hold it: room for the two clocks to differ. The Console's
// as_of means that every usage event the Gateway sent before it is in the totals (it advances
// only once the usage queue was seen drained with nothing in flight, and stands still while
// ingest fails or the dead-letter queue holds anything). So an estimate counts until its event
// was sent before as_of less this margin; one never sent counts on.
const SentMargin = 10 * time.Second

// HoldFor is how long a hold counts once nothing keeps it: the node that admitted the request
// renews it every KeepEvery while the request runs (usage), so only a crashed node's hold ever
// expires. TaskHoldFor is the same for a task that runs on after its submission is answered.
const (
	HoldFor     = 10 * time.Minute
	KeepEvery   = time.Minute
	TaskHoldFor = 12 * time.Hour
)

var unpublished sync.Map // month → true once logged

// monthWatermark is the newest as_of the Console published for the month. A subject the
// Console did not list then had used nothing; zero when no totals arrived for the month yet,
// and the Gateway enforces with its own counts until they do.
func monthWatermark(month string) (time.Time, error) {
	var newest records.ConsoleTotal
	if err := model.DB.Where("month = ?", month).Order("as_of DESC").Limit(1).Find(&newest).Error; err != nil {
		return time.Time{}, err
	}
	if newest.AsOf.IsZero() {
		if _, logged := unpublished.LoadOrStore(month, true); !logged {
			common.SysLog(common.LogText("essera: no usage totals from the Console for %s yet; limits use this Gateway's own counts", month))
		}
		return time.Time{}, nil
	}
	return newest.AsOf.UTC(), nil
}

// usedSince is the subject's requests and tokens: the Console's totals and what this Gateway
// counted from their as_of on.
func usedSince(subject Subject, month string, watermark time.Time) (Used, error) {
	var used Used
	var total records.ConsoleTotal
	err := model.DB.Where("scope = ? AND subject = ? AND month = ?", subject.Scope, subject.ID, month).First(&total).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
	case err != nil:
		return used, err
	default:
		used.Requests, used.Tokens, watermark = total.Requests, total.Tokens, total.AsOf.UTC()
	}
	var local struct{ Requests, Tokens int64 }
	err = model.DB.Model(&records.LocalUse{}).
		Select("COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(tokens), 0) AS tokens").
		Where("scope = ? AND subject = ? AND month = ? AND at >= ?", subject.Scope, subject.ID, month, watermark).
		Scan(&local).Error
	used.Requests += local.Requests
	used.Tokens += local.Tokens
	return used, err
}

// taken is what a subject's spend limit has taken: the Console's figure, the estimates it does
// not cover yet, and the holds of requests in flight.
type taken struct {
	console   decimal.Decimal
	estimated decimal.Decimal
	held      decimal.Decimal
}

func (t taken) spent() decimal.Decimal { return t.console.Add(t.estimated) }

func (t taken) all() decimal.Decimal { return t.spent().Add(t.held) }

// spendTakenQuery reads all three in one statement, so it sees one moment: a request settled
// (hold gone, estimate written) or covered by new totals (estimate gone, figure raised) between
// separate reads would otherwise count nowhere. An estimate is covered by its own month's
// totals.
const spendTakenQuery = `
SELECT 'console' AS kind, t.spend AS spend, 0 AS micros FROM essera_console_totals t
	WHERE t.scope = @scope AND t.subject = @subject AND t.month = @month
UNION ALL
SELECT 'held', NULL, COALESCE(SUM(h.amount_micros), 0) FROM essera_spend_holds h
	WHERE h.scope = @scope AND h.subject = @subject AND h.month = @month AND h.expires_at > @now
UNION ALL
SELECT 'estimated', NULL, COALESCE(SUM(e.spend_micros), 0) FROM essera_spend_estimates e
	LEFT JOIN essera_console_totals t ON t.scope = e.scope AND t.subject = e.subject AND t.month = e.month
	WHERE e.scope = @scope AND e.subject = @subject AND e.month = @month
	AND (e.sent_at IS NULL OR e.sent_at >= COALESCE(
		CASE WHEN t.scope IS NULL
			THEN (SELECT MAX(m.covers_sent_before) FROM essera_console_totals m WHERE m.month = e.month)
			ELSE t.covers_sent_before END,
		@never))`

// spendTaken is what the subject's monthly spend limit has taken in `month`.
func spendTaken(db *gorm.DB, subject Subject, month, currency string, now time.Time) (taken, error) {
	var rows []struct {
		Kind   string
		Spend  *string
		Micros int64
	}
	err := db.Raw(spendTakenQuery, map[string]any{
		"scope": subject.Scope, "subject": subject.ID, "month": month,
		"now": now.UTC(), "never": time.Time{},
	}).Scan(&rows).Error
	if err != nil {
		return taken{}, err
	}
	var result taken
	for _, row := range rows {
		switch row.Kind {
		case "held":
			result.held = decimal.New(row.Micros, -6)
		case "estimated":
			result.estimated = decimal.New(row.Micros, -6)
		case "console":
			if row.Spend == nil {
				continue
			}
			var spend map[string]string
			if err := common.UnmarshalJsonStr(*row.Spend, &spend); err != nil {
				return result, err
			}
			amount, ok := spend[currency]
			if !ok {
				continue
			}
			value, err := decimal.NewFromString(amount)
			if err != nil {
				return result, err
			}
			result.console = result.console.Add(value)
		}
	}
	return result, nil
}

// wallet is what a prepaid subject has to spend and what has been taken from it.
type wallet struct {
	taken
	funds decimal.Decimal // credited and the overdraft
}

// ErrWalletUnknown is a prepaid subject whose wallet the Console has not published in the
// account's currency: nothing says it has money, so its requests are refused until it has.
var ErrWalletUnknown = errors.New("no wallet was published for a prepaid account")

// walletQuery reads the wallet, the holds and the estimates it does not cover in one statement,
// as spendTakenQuery does. A wallet knows no months: it takes those of every month.
const walletQuery = `
SELECT 'wallet' AS kind, w.currency AS currency, w.credited AS credited, w.overdraft AS overdraft, w.spent AS spent, 0 AS micros
	FROM essera_wallets w WHERE w.scope = @scope AND w.subject = @subject
UNION ALL
SELECT 'held', NULL, NULL, NULL, NULL, COALESCE(SUM(h.amount_micros), 0) FROM essera_spend_holds h
	WHERE h.scope = @scope AND h.subject = @subject AND h.expires_at > @now
UNION ALL
SELECT 'estimated', NULL, NULL, NULL, NULL, COALESCE(SUM(e.spend_micros), 0) FROM essera_spend_estimates e
	JOIN essera_wallets w ON w.scope = e.scope AND w.subject = e.subject
	WHERE e.scope = @scope AND e.subject = @subject AND (e.sent_at IS NULL OR e.sent_at >= w.covers_sent_before)`

func walletOf(db *gorm.DB, subject Subject, currency string, now time.Time) (wallet, error) {
	var rows []struct {
		Kind      string
		Currency  string
		Credited  string
		Overdraft string
		Spent     string
		Micros    int64
	}
	err := db.Raw(walletQuery, map[string]any{"scope": subject.Scope, "subject": subject.ID, "now": now.UTC()}).Scan(&rows).Error
	if err != nil {
		return wallet{}, err
	}
	var result wallet
	known := false
	for _, row := range rows {
		switch row.Kind {
		case "held":
			result.held = decimal.New(row.Micros, -6)
		case "estimated":
			result.estimated = decimal.New(row.Micros, -6)
		case "wallet":
			if row.Currency != currency {
				continue
			}
			known = true
			for _, part := range []struct {
				text string
				into *decimal.Decimal
			}{{row.Credited, &result.funds}, {row.Overdraft, &result.funds}, {row.Spent, &result.console}} {
				value, err := decimal.NewFromString(part.text)
				if err != nil {
					return wallet{}, err
				}
				*part.into = part.into.Add(value)
			}
		}
	}
	if !known {
		return wallet{}, fmt.Errorf("%w: %s %s in %s", ErrWalletUnknown, subject.Scope, subject.ID, currency)
	}
	return result, nil
}

// left is what the subject may still spend, all it holds taken off, and which of its spend
// limit ("spend") and its wallet ("funds") leaves the least.
func left(db *gorm.DB, subject Subject, month, currency string, now time.Time) (least decimal.Decimal, by string, err error) {
	if subject.Limits.MonthlySpendLimit != nil {
		taken, err := spendTaken(db, subject, month, currency, now)
		if err != nil {
			return decimal.Zero, "", err
		}
		least, by = subject.Limits.MonthlySpendLimit.Sub(taken.all()), "spend"
	}
	if subject.Prepaid {
		wallet, err := walletOf(db, subject, currency, now)
		if err != nil {
			return decimal.Zero, "", err
		}
		if remaining := wallet.funds.Sub(wallet.all()); by == "" || remaining.LessThanOrEqual(least) {
			least, by = remaining, "funds"
		}
	}
	return least, by, nil
}

// Remaining is what the subject may still spend, its wallet included; ok is false when nothing
// limits it.
func Remaining(subject Subject, month, currency string, now time.Time) (remaining decimal.Decimal, ok bool, err error) {
	if !subject.spends() {
		return decimal.Zero, false, nil
	}
	remaining, _, err = left(model.DB, subject, month, currency, now)
	return decimal.Max(remaining, decimal.Zero), err == nil, err
}

// Reserve counts the request against every subject before it is served, so concurrent
// requests cannot all pass the last unit of a request quota. Past a quota the request is not
// counted and "requests" is returned.
func Reserve(subjects []Subject, month string, at time.Time) (string, error) {
	var reserved []Subject
	var watermark *time.Time
	for _, subject := range subjects {
		if err := count(model.DB, subject, month, at, "requests", 1); err != nil {
			return "", errors.Join(err, Release(reserved, month, at))
		}
		reserved = append(reserved, subject)
		quota := subject.Limits.MonthlyRequestQuota
		if quota == nil {
			continue
		}
		if watermark == nil {
			published, err := monthWatermark(month)
			if err != nil {
				return "", errors.Join(err, Release(reserved, month, at))
			}
			watermark = &published
		}
		used, err := usedSince(subject, month, *watermark)
		if err != nil {
			return "", errors.Join(err, Release(reserved, month, at))
		}
		if used.Requests > *quota {
			return "requests", Release(reserved, month, at)
		}
	}
	return "", nil
}

// Release gives back the reservation made at `at` of every subject.
func Release(subjects []Subject, month string, at time.Time) error {
	for _, subject := range subjects {
		err := model.DB.Model(&records.LocalUse{}).
			Where("scope = ? AND subject = ? AND month = ? AND at = ?", subject.Scope, subject.ID, month, second(at)).
			Update("requests", gorm.Expr("requests - 1")).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// Count counts what a request that finished at `at` used, whatever its outcome, as the Console
// counts every request: its tokens, and what essera/rating estimates it costs in the account's
// currency, kept until the Console's totals cover its usage event `eventID`. Counting the same
// event again adds no spend.
func Count(tx *gorm.DB, subjects []Subject, month string, at time.Time, tokens int64, eventID string, spend decimal.Decimal) error {
	micros := spend.Shift(6).Ceil().IntPart()
	for _, subject := range subjects {
		if tokens != 0 {
			if err := count(tx, subject, month, at, "tokens", tokens); err != nil {
				return err
			}
		}
		if micros > 0 {
			if err := estimate(tx, subject, month, eventID, micros); err != nil {
				return err
			}
		}
	}
	return nil
}

func estimate(tx *gorm.DB, subject Subject, month, eventID string, micros int64) error {
	row := records.SpendEstimate{EventID: eventID, Scope: subject.Scope, Subject: subject.ID, Month: month, SpendMicros: micros}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
}

// Sent notes that the usage events were accepted by the usage queue at `at`: from then on the
// Console's totals can cover their estimates.
func Sent(tx *gorm.DB, eventIDs []string, at time.Time) error {
	if len(eventIDs) == 0 {
		return nil
	}
	return tx.Model(&records.SpendEstimate{}).Where("event_id IN ? AND sent_at IS NULL", eventIDs).Update("sent_at", at.UTC()).Error
}

// second is the bucket a moment counts in. A bucket counts only when it starts at or after the
// Console's as_of, so the second as_of falls in is left to the Console: a request in it may be
// counted late, never twice.
func second(at time.Time) time.Time {
	return at.UTC().Truncate(time.Second)
}

func count(db *gorm.DB, subject Subject, month string, at time.Time, column string, amount int64) error {
	row := records.LocalUse{Scope: subject.Scope, Subject: subject.ID, Month: month, At: second(at)}
	switch column {
	case "requests":
		row.Requests = amount
	default:
		row.Tokens = amount
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "scope"}, {Name: "subject"}, {Name: "month"}, {Name: "at"}},
		DoUpdates: clause.Assignments(map[string]any{column: gorm.Expr("essera_local_use."+column+" + ?", amount)}),
	}).Create(&row).Error
}

// Authorize holds `amount`, the most the request can cost, against every subject with a spend
// limit or a wallet, before the request is sent; called again for the same request it adds to its hold, as
// a session does for each further stretch. Each subject's limit is checked and the hold written
// under a lock on that subject, on any node, so requests racing for the last of a limit pass
// while they fit and never past it. Past a limit nothing is held: the limit is named ("funds"
// for a wallet, else "spend") with what that subject could still afford. A hold counts
// for `ttl` unless it is released or kept before.
func Authorize(subjects []Subject, month, currency, requestID string, amount decimal.Decimal, now time.Time, ttl time.Duration) (exceeded string, affordable decimal.Decimal, err error) {
	micros := amount.Shift(6).Ceil().IntPart()
	var limited []Subject
	for _, subject := range subjects {
		if subject.spends() {
			limited = append(limited, subject)
		}
	}
	if micros <= 0 || len(limited) == 0 {
		return "", decimal.Zero, nil
	}
	err = whileLocked(limited, month, func(tx *gorm.DB) error {
		for _, subject := range limited {
			remaining, by, err := left(tx, subject, month, currency, now)
			if err != nil {
				return err
			}
			if decimal.New(micros, -6).GreaterThan(remaining) {
				exceeded, affordable = by, decimal.Max(remaining, decimal.Zero)
				return nil
			}
		}
		expires := now.Add(ttl).UTC()
		holds := make([]records.SpendHold, 0, len(limited))
		for _, subject := range limited {
			holds = append(holds, records.SpendHold{
				RequestID: requestID, Scope: subject.Scope, Subject: subject.ID, Month: month,
				AmountMicros: micros, Currency: currency, ExpiresAt: expires,
			})
		}
		return tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "request_id"}, {Name: "scope"}},
			DoUpdates: clause.Assignments(map[string]any{
				"amount_micros": gorm.Expr("essera_spend_holds.amount_micros + ?", micros),
				"expires_at":    expires,
			}),
		}).Create(&holds).Error
	})
	if err != nil {
		return "", decimal.Zero, err
	}
	return exceeded, affordable, nil
}

// Limited is whether any subject has a spend limit or a wallet, so that a request of theirs holds anything.
func Limited(subjects []Subject) bool {
	return slices.ContainsFunc(subjects, Subject.spends)
}

// singleNode stands in for the PostgreSQL locks on a database only one node uses.
var singleNode sync.Mutex

// whileLocked runs fn in a transaction that holds the lock of every subject's spend limit for
// the month, and of its wallet, which is every month's. PostgreSQL's advisory locks are taken in one order, so two transactions never wait
// on each other; each statement after them sees what the transactions before committed.
func whileLocked(subjects []Subject, month string, fn func(tx *gorm.DB) error) error {
	postgres := model.DB.Dialector.Name() == "postgres"
	if !postgres {
		singleNode.Lock()
		defer singleNode.Unlock()
	}
	return model.DB.Transaction(func(tx *gorm.DB) error {
		if postgres {
			keys := make([]string, 0, len(subjects))
			for _, subject := range subjects {
				keys = append(keys, "essera-spend/"+subject.Scope+"/"+subject.ID+"/"+month)
				if subject.Prepaid {
					keys = append(keys, "essera-wallet/"+subject.Scope+"/"+subject.ID)
				}
			}
			slices.Sort(keys)
			for _, key := range keys {
				if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", key).Error; err != nil {
					return err
				}
			}
		}
		return fn(tx)
	})
}

// KeepHold keeps the request's hold counting until `now` plus `ttl`: the request still runs.
func KeepHold(requestID string, now time.Time, ttl time.Duration) error {
	until := now.Add(ttl).UTC()
	return model.DB.Model(&records.SpendHold{}).Where("request_id = ? AND expires_at < ?", requestID, until).Update("expires_at", until).Error
}

// ReleaseHold ends the request's hold: it ended, and what it came to is counted in the same
// transaction, or it was never sent.
func ReleaseHold(tx *gorm.DB, requestID string) error {
	return tx.Where("request_id = ?", requestID).Delete(&records.SpendHold{}).Error
}

// HeldCurrency is the currency the request's hold is in; ok is false when it holds nothing.
func HeldCurrency(requestID string) (currency string, ok bool, err error) {
	var hold records.SpendHold
	err = model.DB.Where("request_id = ?", requestID).Limit(1).Find(&hold).Error
	return hold.Currency, hold.RequestID != "", err
}

// SettleHold ends the hold of a request that ended away from the node that admitted it, such
// as a task, in the transaction tx that queues its usage event `eventID`: what it came to is
// estimated against every subject that held for it, and the hold is released, together.
// Settling again finds no hold and counts nothing.
func SettleHold(tx *gorm.DB, requestID, eventID string, spend decimal.Decimal) error {
	var holds []records.SpendHold
	if err := tx.Where("request_id = ?", requestID).Find(&holds).Error; err != nil {
		return err
	}
	micros := spend.Shift(6).Ceil().IntPart()
	for _, hold := range holds {
		if micros <= 0 {
			break
		}
		if err := estimate(tx, Subject{Scope: hold.Scope, ID: hold.Subject}, hold.Month, eventID, micros); err != nil {
			return err
		}
	}
	return ReleaseHold(tx, requestID)
}

// Refusal is the status, code and message a request past `exceeded` is refused with. Funds used
// up are 402: client libraries retry a 429 on their own, and no retry brings money.
func Refusal(exceeded string) (status int, code, message string) {
	if exceeded == "funds" {
		return http.StatusPaymentRequired, "essera_funds_exhausted", "This account's prepaid funds are used up. Top up to continue."
	}
	return http.StatusTooManyRequests, "essera_quota_exceeded", "This account has reached its monthly " + exceeded + " limit."
}
