// Package limits checks partners', customers', credentials' and end users' monthly request,
// token and spend limits (M05-C03) against what the Console published they used this month
// (usage.totals), plus the requests, tokens and estimated spend this Gateway counted since. The
// Console is the only place that rates usage: its figure replaces the Gateway's estimate
// (essera/rating) as soon as it covers the same seconds.
package limits

import (
	"errors"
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
	// Prepaid: the spend limit is the funds paid in, so reaching it reads "funds".
	Prepaid bool
}

// Month is the calendar month in the platform's timezone, as the Console counts it.
func Month(view *snapshot.View, now time.Time) string {
	return now.In(view.Location()).Format("2006-01")
}

// Used is what a subject used this month: the Console's totals and, for requests and tokens,
// what this Gateway counted from their as_of on.
type Used struct {
	Requests int64
	Tokens   int64
	Spend    map[string]decimal.Decimal
}

// Exceeded names the first limit a subject has already reached: "requests", "tokens",
// "spend", or "funds" for the spend limit of a prepaid subject; "" when none is.
func Exceeded(subjects []Subject, month, currency string) (string, error) {
	var watermark *time.Time
	for _, subject := range subjects {
		limits := subject.Limits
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
		used, err := usedSince(subject, month, *watermark, currency)
		if err != nil {
			return "", err
		}
		switch {
		case limits.MonthlyRequestQuota != nil && used.Requests >= *limits.MonthlyRequestQuota:
			return "requests", nil
		case limits.MonthlyTokenQuota != nil && used.Tokens >= *limits.MonthlyTokenQuota:
			return "tokens", nil
		case limits.MonthlySpendLimit != nil && used.Spend[currency].GreaterThanOrEqual(*limits.MonthlySpendLimit):
			if subject.Prepaid {
				return "funds", nil
			}
			return "spend", nil
		}
	}
	return "", nil
}

// SpendLag is how long before the Console's as_of this Gateway's own estimates still count
// towards spend. A request's usage event takes a moment to reach the Console, so a request
// that ended just before as_of may be in neither the Console's figure nor, without this, the
// Gateway's. For these seconds a request may count twice, which errs towards refusing; it is
// never missed.
const SpendLag = 10 * time.Second

// HoldFor is how long a hold counts when nothing releases it: longer than any request runs.
const HoldFor = 30 * time.Minute

var unpublished sync.Map // month → true once logged

// monthWatermark is the newest as_of the Console published for the month. A subject the
// Console did not list then had used nothing; zero when no totals arrived for the month yet,
// and the Gateway enforces with zero spend and its own counts until they do.
func monthWatermark(month string) (time.Time, error) {
	var newest records.ConsoleTotal
	if err := model.DB.Where("month = ?", month).Order("as_of DESC").Limit(1).Find(&newest).Error; err != nil {
		return time.Time{}, err
	}
	if newest.AsOf.IsZero() {
		if _, logged := unpublished.LoadOrStore(month, true); !logged {
			common.SysLog(common.LogText("essera: no usage totals from the Console for %s yet; limits use zero spend and this Gateway's own counts", month))
		}
		return time.Time{}, nil
	}
	return newest.AsOf.UTC(), nil
}

func usedSince(subject Subject, month string, watermark time.Time, currency string) (Used, error) {
	used := Used{Spend: map[string]decimal.Decimal{}}
	var total records.ConsoleTotal
	err := model.DB.Where("scope = ? AND subject = ? AND month = ?", subject.Scope, subject.ID, month).First(&total).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
	case err != nil:
		return used, err
	default:
		used.Requests, used.Tokens, watermark = total.Requests, total.Tokens, total.AsOf.UTC()
		var spend map[string]string
		if err := common.UnmarshalJsonStr(total.Spend, &spend); err != nil {
			return used, err
		}
		for currency, amount := range spend {
			value, err := decimal.NewFromString(amount)
			if err != nil {
				return used, err
			}
			used.Spend[currency] = value
		}
	}
	var local struct{ Requests, Tokens int64 }
	err = model.DB.Model(&records.LocalUse{}).
		Select("COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(tokens), 0) AS tokens").
		Where("scope = ? AND subject = ? AND month = ? AND at >= ?", subject.Scope, subject.ID, month, watermark).
		Scan(&local).Error
	if err != nil {
		return used, err
	}
	used.Requests += local.Requests
	used.Tokens += local.Tokens
	if currency == "" {
		return used, nil
	}
	var spendMicros int64
	err = model.DB.Model(&records.LocalUse{}).
		Select("COALESCE(SUM(spend_micros), 0)").
		Where("scope = ? AND subject = ? AND month = ? AND at >= ?", subject.Scope, subject.ID, month, watermark.Add(-SpendLag)).
		Scan(&spendMicros).Error
	used.Spend[currency] = used.Spend[currency].Add(decimal.New(spendMicros, -6))
	return used, err
}

// Reserve counts the request against every subject before it is served, so concurrent
// requests cannot all pass the last unit of a request quota. Past a quota the request is not
// counted and "requests" is returned.
func Reserve(subjects []Subject, month string, at time.Time) (string, error) {
	var reserved []Subject
	var watermark *time.Time
	for _, subject := range subjects {
		if err := count(subject, month, at, "requests", 1); err != nil {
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
		used, err := usedSince(subject, month, *watermark, "")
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

// Add counts the tokens of a request that finished at `at`, whatever its outcome, as the
// Console counts every request, and what essera/rating estimates it costs in the account's
// currency, so a spend limit holds until the Console's next figure replaces the estimate.
func Add(subjects []Subject, month string, at time.Time, tokens int64, spend decimal.Decimal) error {
	micros := spend.Shift(6).Ceil().IntPart()
	for _, subject := range subjects {
		if tokens != 0 {
			if err := count(subject, month, at, "tokens", tokens); err != nil {
				return err
			}
		}
		if micros > 0 {
			if err := count(subject, month, at, "spend_micros", micros); err != nil {
				return err
			}
		}
	}
	return nil
}

// second is the bucket a moment counts in. A bucket counts only when it starts at or after the
// Console's as_of, so the second as_of falls in is left to the Console: a request in it may be
// counted late, never twice.
func second(at time.Time) time.Time {
	return at.UTC().Truncate(time.Second)
}

func count(subject Subject, month string, at time.Time, column string, amount int64) error {
	row := records.LocalUse{Scope: subject.Scope, Subject: subject.ID, Month: month, At: second(at)}
	switch column {
	case "requests":
		row.Requests = amount
	case "tokens":
		row.Tokens = amount
	default:
		row.SpendMicros = amount
	}
	return model.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "scope"}, {Name: "subject"}, {Name: "month"}, {Name: "at"}},
		DoUpdates: clause.Assignments(map[string]any{column: gorm.Expr("essera_local_use."+column+" + ?", amount)}),
	}).Create(&row).Error
}

// Authorize holds `amount`, the most the request can cost, against every subject with a spend
// limit, before the request is sent. The hold is written first and the limit checked after, so
// of two requests racing for the last of a limit at most one passes, on any node. Past a limit
// nothing stays held: the limit is named ("funds" for a prepaid subject, else "spend") with
// what that subject could still afford.
func Authorize(subjects []Subject, month, currency, requestID string, amount decimal.Decimal, now time.Time) (exceeded string, affordable decimal.Decimal, err error) {
	micros := amount.Shift(6).Ceil().IntPart()
	var limited []Subject
	for _, subject := range subjects {
		if subject.Limits.MonthlySpendLimit != nil {
			limited = append(limited, subject)
		}
	}
	if micros <= 0 || len(limited) == 0 {
		return "", decimal.Zero, nil
	}
	holds := make([]records.SpendHold, 0, len(limited))
	for _, subject := range limited {
		holds = append(holds, records.SpendHold{
			RequestID: requestID, Scope: subject.Scope, Subject: subject.ID, Month: month,
			AmountMicros: micros, ExpiresAt: now.Add(HoldFor),
		})
	}
	if err := model.DB.Create(&holds).Error; err != nil {
		return "", decimal.Zero, err
	}
	watermark, err := monthWatermark(month)
	if err != nil {
		return "", decimal.Zero, errors.Join(err, ReleaseHold(requestID))
	}
	for _, subject := range limited {
		used, err := usedSince(subject, month, watermark, currency)
		if err != nil {
			return "", decimal.Zero, errors.Join(err, ReleaseHold(requestID))
		}
		var heldMicros int64
		err = model.DB.Model(&records.SpendHold{}).
			Select("COALESCE(SUM(amount_micros), 0)").
			Where("scope = ? AND subject = ? AND month = ? AND expires_at > ?", subject.Scope, subject.ID, month, now).
			Scan(&heldMicros).Error
		if err != nil {
			return "", decimal.Zero, errors.Join(err, ReleaseHold(requestID))
		}
		taken := used.Spend[currency].Add(decimal.New(heldMicros, -6))
		if taken.GreaterThan(*subject.Limits.MonthlySpendLimit) {
			exceeded = "spend"
			if subject.Prepaid {
				exceeded = "funds"
			}
			affordable = decimal.Max(subject.Limits.MonthlySpendLimit.Sub(taken).Add(amount), decimal.Zero)
			return exceeded, affordable, ReleaseHold(requestID)
		}
	}
	return "", decimal.Zero, nil
}

// ReleaseHold ends the request's hold: it ended, and what it came to is counted, or it was
// never sent.
func ReleaseHold(requestID string) error {
	return model.DB.Where("request_id = ?", requestID).Delete(&records.SpendHold{}).Error
}

// Refusal is the code and message a request past `exceeded` is refused with.
func Refusal(exceeded string) (code, message string) {
	if exceeded == "funds" {
		return "essera_funds_exhausted", "This account's prepaid funds are used up. Top up to continue."
	}
	return "essera_quota_exceeded", "This account has reached its monthly " + exceeded + " limit."
}
