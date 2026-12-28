package usage

import (
	"errors"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/limits"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/rating"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// A customer's asynchronous task is one request to the Console: its submission counts against
// the request quotas like any request, and its one usage event is written when it ends, with
// the units the provider processed.

const taskAcceptedKey = "essera_task_accepted"

// TaskOwner is whose task it is: only they read it.
type TaskOwner struct {
	CustomerID string
	EndUserID  string
}

// TaskAccepted takes over the report of a submission the provider accepted: it returns the
// request's usage event as it stands, to be completed when the task ends, and Finished then
// writes none. ok is false for a request with no Console customer.
func TaskAccepted(c *gin.Context, info *relaycommon.RelayInfo) (event string, owner TaskOwner, ok bool) {
	value, found := c.Get(ContextKey)
	if !found || c.GetBool(SkipContextKey) {
		return "", TaskOwner{}, false
	}
	request := value.(*policy.Request)
	body, err := common.Marshal(build(c, request, info, nil, time.Now()))
	if err != nil {
		return "", TaskOwner{}, false
	}
	c.Set(taskAcceptedKey, true)
	return string(body), TaskOwner{CustomerID: request.Caller.Customer.ID, EndUserID: request.EndUserID}, true
}

// TaskOutcome is how a task ended.
type TaskOutcome struct {
	FinishedAt time.Time
	Modality   string // video or audio
	Seconds    int64  // of media the provider processed; none when it failed
	Failed     bool
}

// TaskEnded queues the usage event of a task that ended: the seconds of video or audio it
// processed, or failed with no units; in the same transaction its hold is settled. Queuing it
// again is a no-op.
func TaskEnded(pending string, outcome TaskOutcome) error {
	var event Event
	if err := common.UnmarshalJsonStr(pending, &event); err != nil {
		return err
	}
	event.LatencyMs = max(outcome.FinishedAt.Sub(event.TS).Milliseconds(), 0)
	event.InputUnits, event.OutputUnits = 0, 0
	switch {
	case outcome.Failed:
		category := "task_failed"
		event.Status, event.HTTPStatus, event.ErrorCategory = "failed", http.StatusBadGateway, &category
	case outcome.Modality == "video":
		event.InputVideoSeconds = outcome.Seconds
	case outcome.Modality == "audio":
		event.InputAudioSeconds = outcome.Seconds
	default:
		return errors.New("a task's modality must be video or audio")
	}
	spend, err := taskSpend(event)
	if err != nil {
		return err
	}
	return model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := enqueue(tx, event); err != nil {
			return err
		}
		return limits.SettleHold(tx, event.RequestID, event.EventID, spend)
	})
}

// taskSpend is what the task came to, in the currency of the hold its submission made: counted
// against the spend limits it was held for until the Console's figure replaces it. Zero when it
// holds nothing.
func taskSpend(event Event) (decimal.Decimal, error) {
	currency, held, err := limits.HeldCurrency(event.RequestID)
	if err != nil || !held {
		return decimal.Zero, err
	}
	view := snapshot.Current()
	if view == nil || view.Snapshot == nil {
		return decimal.Zero, nil
	}
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	return rating.Billable(view.Snapshot.Rates, rating.Request{
		Provider: event.Provider, Model: event.Model, At: event.TS, Currency: currency,
		Buyers: rating.Buyers(event.CustomerID, text(event.TenantID), text(event.EndUserID)),
	}, event.units()), nil
}
