// Package usage reports every request a customer's credential had served to the Console, as
// the usage.recorded event of the Console's contract (F8, ADR-010), through an outbox so a
// queue outage loses nothing. The same moment counts its tokens for the monthly limits and in
// the telemetry. It measures; it never prices: the Console rates every event.
package usage

import (
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/essera/configsync"
	"github.com/QuantumNous/new-api/essera/limits"
	"github.com/QuantumNous/new-api/essera/metering"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/rating"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/stats"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ContextKey holds the *policy.Request of an authenticated Essera request.
const ContextKey = "essera_request"

// SkipContextKey marks a request that must not be reported, such as a connection test.
const SkipContextKey = "essera_skip_usage"

// ProviderNotCalledKey marks a request the adaptor ended without calling the provider, such as
// a Realtime session refused before it sent any audio: like a request that reached no channel,
// it is not reported and gives its reservation back.
const ProviderNotCalledKey = "essera_provider_not_called"

// Event is usage.recorded, with the optional fields the Console stores in the record's payload.
type Event struct {
	EventID              string    `json:"event_id"`
	TS                   time.Time `json:"ts"`
	TenantID             *string   `json:"tenant_id,omitempty"`
	CustomerID           string    `json:"customer_id"`
	EndUserID            *string   `json:"end_user_id,omitempty"`
	CredentialRef        string    `json:"credential_ref,omitempty"` // none in the playground
	RequestID            string    `json:"request_id"`
	Provider             string    `json:"provider"`
	Model                string    `json:"model"`
	Modality             string    `json:"modality"`
	InputUnits           int64     `json:"input_units"`
	CacheReadUnits       int64     `json:"cache_read_units"`
	CacheWriteUnits      int64     `json:"cache_write_units"`
	CacheWrite1hUnits    int64     `json:"cache_write_1h_units"`
	OutputUnits          int64     `json:"output_units"`
	GeneratedUnits       int64     `json:"generated_units"`
	InputImageUnits      int64     `json:"input_image_units"`
	SpeechInputUnits     int64     `json:"speech_input_units"`
	SpeechOutputUnits    int64     `json:"speech_output_units"`
	InputTextUnits       int64     `json:"input_text_units,omitempty"`
	InputVideoSeconds    int64     `json:"input_video_seconds,omitempty"`
	InputAudioSeconds    int64     `json:"input_audio_seconds,omitempty"`
	Status               string    `json:"status"`
	ProviderRef          *string   `json:"provider_ref,omitempty"`
	CorrelationID        *string   `json:"correlation_id,omitempty"`
	ConfigurationVersion int64     `json:"configuration_version"`
	LatencyMs            int64     `json:"latency_ms"`
	FirstTokenMs         *int64    `json:"first_token_ms,omitempty"`
	HTTPStatus           int       `json:"http_status"`
	ErrorCategory        *string   `json:"error_category,omitempty"`
	Retries              int       `json:"retries"`
}

// Finished reports a relayed request once its outcome is final. A request that never reached
// a provider is counted as refused, not reported. Its usage event is queued, what it used is
// counted and its hold released in one transaction, so it counts in one place at every moment;
// if counting fails, the event is queued alone.
func Finished(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	value, ok := c.Get(ContextKey)
	if !ok || c.GetBool(SkipContextKey) {
		return
	}
	request := value.(*policy.Request)
	stopKeeping(request)
	now := time.Now()
	requestID := c.GetString(common.RequestIdKey)
	if c.GetBool(ProviderNotCalledKey) {
		release(request)
		dropHold(requestID, request)
		return
	}
	if info == nil || info.ChannelMeta == nil || info.ChannelId == 0 {
		if apiErr == nil || (apiErr.GetErrorCode() != types.ErrorCode("essera_quota_exceeded") && apiErr.GetErrorCode() != types.ErrorCode("essera_funds_exhausted")) {
			stats.Denial(now, "model", statusOf(apiErr))
		}
		release(request)
		dropHold(requestID, request)
		return
	}
	if apiErr == nil && textRequest(info) && !c.GetBool(sentKey) {
		common.SysError(common.LogText("essera: a %T reached a provider on %s without passing the hold", info.Request, c.Request.URL.Path))
	}
	event := build(c, request, info, apiErr, now)
	stats.Request(now, event.Provider, event.Model, event.Status, event.HTTPStatus, time.Duration(event.LatencyMs)*time.Millisecond, event.Retries)
	if apiErr == nil && c.GetBool(taskAcceptedKey) {
		request.Held = false // the task runs on: TaskEnded settles its hold
		return               // reported when the task ends
	}
	if apiErr != nil {
		stats.ProviderError(now, event.Provider, event.Model, event.HTTPStatus, apiErr.Error())
	}
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		queued, err := enqueue(tx, event)
		if err != nil {
			return err
		}
		if queued {
			if err := limits.Count(tx, request.Subjects, request.Month, now, event.tokens(), event.EventID, estimate(request, event)); err != nil {
				return err
			}
		} else {
			common.SysError(common.LogText("essera: usage event %s is already queued; counted once", event.EventID))
		}
		if !request.Held {
			return nil
		}
		return limits.ReleaseHold(tx, requestID)
	})
	if err == nil {
		request.Held = false
		return
	}
	// The event is what the Console bills: it is written even when counting fails. The hold
	// then stands for what the request came to until it lapses.
	common.SysError(common.LogText("essera: ALERT counting usage event %s of %s failed, its spend is held until the hold lapses: %s", event.EventID, request.Caller.CredentialRef, err.Error()))
	if _, err := enqueue(model.DB, event); err != nil {
		common.SysError(common.LogText("essera: ALERT usage event %s of %s is lost: %s", event.EventID, request.Caller.CredentialRef, err.Error()))
	}
}

func build(c *gin.Context, request *policy.Request, info *relaycommon.RelayInfo, apiErr *types.NewAPIError, now time.Time) Event {
	caller := request.Caller
	requestID := c.GetString(common.RequestIdKey)
	event := Event{
		EventID:              "gw-" + requestID,
		TS:                   info.StartTime.UTC(),
		CustomerID:           caller.Customer.ID,
		CredentialRef:        caller.CredentialRef,
		RequestID:            requestID,
		Provider:             ProviderOf(info.ChannelId),
		Model:                ModelKey(caller.View, info),
		Modality:             modalityOf(info.RelayMode),
		Status:               outcomeOf(apiErr),
		ConfigurationVersion: caller.View.Version,
		LatencyMs:            now.Sub(info.StartTime).Milliseconds(),
		HTTPStatus:           statusOf(apiErr),
		Retries:              info.RetryIndex,
	}
	if caller.Partner != nil {
		event.TenantID = &caller.Partner.ID
	}
	if request.EndUserID != "" {
		event.EndUserID = &request.EndUserID
	}
	if upstream := c.GetString(common.UpstreamRequestIdKey); upstream != "" {
		event.ProviderRef = &upstream
	}
	if correlation := c.GetHeader("X-Essera-Correlation-Id"); correlation != "" {
		event.CorrelationID = &correlation
	}
	if !info.FirstResponseTime.IsZero() && info.FirstResponseTime.After(info.StartTime) {
		first := info.FirstResponseTime.Sub(info.StartTime).Milliseconds()
		event.FirstTokenMs = &first
	}
	if apiErr != nil {
		category := string(apiErr.GetErrorCode())
		event.ErrorCategory = &category
	}
	units, metered := metering.Recorded(c)
	if metered {
		event.InputUnits, event.OutputUnits = units.Input, units.Output
		event.CacheReadUnits, event.CacheWriteUnits, event.CacheWrite1hUnits = units.CacheRead, units.CacheWrite, units.CacheWrite1h
		event.InputImageUnits, event.InputTextUnits = units.InputImages, units.InputTexts
		event.GeneratedUnits = units.Generated
		event.SpeechInputUnits, event.SpeechOutputUnits = units.SpeechInput, units.SpeechOutput
	} else if consumed, ok := common.GetContextKey(c, constant.ContextKeyConsumeLog); ok {
		if params, ok := consumed.(*model.RecordConsumeLogParams); ok {
			event.InputUnits = int64(params.PromptTokens)
			event.OutputUnits = int64(params.CompletionTokens)
		}
	}
	if event.Status == "succeeded" {
		measureGenerated(&event, info, metered)
	}
	return event
}

// tokens is every token of the request, cached or not, as the monthly token limit counts them.
// estimate is what the request comes to in the account's currency, as essera/rating prices it
// until the Console's figure arrives.
func estimate(request *policy.Request, event Event) decimal.Decimal {
	view := request.Caller.View
	if view == nil || view.Snapshot == nil {
		return decimal.Zero
	}
	return rating.Billable(view.Snapshot.Rates, priced(request, event.Provider, event.Model, event.TS), event.units())
}

// priced is the request as essera/rating prices it for one of the providers that may serve it.
func priced(request *policy.Request, provider, model string, at time.Time) rating.Request {
	partner := ""
	if request.Caller.Partner != nil {
		partner = request.Caller.Partner.ID
	}
	return rating.Request{
		Provider: provider, Model: model, At: at, Currency: request.Currency,
		Buyers: rating.Buyers(request.Caller.Customer.ID, partner, request.EndUserID),
	}
}

// units are what the request measured, by the Console's unit names (usage/units.py MEASURED).
func (e Event) units() map[string]int64 {
	units := map[string]int64{
		"input_tokens":          e.InputUnits,
		"cache_read_tokens":     e.CacheReadUnits,
		"cache_write_tokens":    e.CacheWriteUnits,
		"cache_write_1h_tokens": e.CacheWrite1hUnits,
		"output_tokens":         e.OutputUnits,
		"input_images":          e.InputImageUnits,
		"speech_input_tokens":   e.SpeechInputUnits,
		"speech_output_tokens":  e.SpeechOutputUnits,
		"input_texts":           e.InputTextUnits,
		"input_video_seconds":   e.InputVideoSeconds,
		"input_audio_seconds":   e.InputAudioSeconds,
	}
	if unit, ok := generatedUnit[e.Modality]; ok {
		units[unit] = e.GeneratedUnits
	}
	return units
}

// generatedUnit is the unit a modality's generated output is billed in (pricing.GENERATED_UNIT).
var generatedUnit = map[string]string{"image": "images", "video": "video_seconds", "audio": "audio_minutes", "rerank": "search_units"}

func (e Event) tokens() int64 {
	return e.InputUnits + e.CacheReadUnits + e.CacheWriteUnits + e.CacheWrite1hUnits + e.OutputUnits + e.SpeechInputUnits + e.SpeechOutputUnits
}

// unknownProvider names a channel that cannot be looked up, so its event still reaches the
// Console, which requires a provider and flags the request as unpriced.
const unknownProvider = "unknown"

// ProviderOf is the Console provider key of a channel, "unknown" when it has none.
// ModelKey is the key the Console prices and reports the request's model by: the provider's own
// key, also when the request named the model by its public name (snapshot.PublicName).
func ModelKey(view *snapshot.View, info *relaycommon.RelayInfo) string {
	if view == nil {
		view = snapshot.Current()
	}
	if view == nil {
		return info.OriginModelName
	}
	return view.ModelKey(ProviderOf(info.ChannelId), info.OriginModelName)
}

func ProviderOf(channelID int) string {
	channel, err := model.CacheGetChannel(channelID)
	if err != nil {
		return unknownProvider
	}
	key := strings.TrimPrefix(channel.GetTag(), configsync.TagPrefix)
	if key == "" {
		return unknownProvider
	}
	return key
}

func modalityOf(mode int) string {
	switch mode {
	case relayconstant.RelayModeEmbeddings:
		return "embedding"
	case relayconstant.RelayModeRerank:
		return "rerank"
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		return "image"
	case relayconstant.RelayModeAudioSpeech, relayconstant.RelayModeAudioTranscription, relayconstant.RelayModeAudioTranslation, relayconstant.RelayModeRealtime:
		return "audio"
	}
	return "text"
}

// audioTokensPerMinute is how new-api measures audio: input audio for transcription and
// translation, output audio for speech, at 1000 tokens a minute of sound.
const audioTokensPerMinute = 1000

// measureGenerated turns new-api's counts into the units the Console prices.
//   - Images: the images the provider billed when the adaptor metered them, else the images
//     actually settled, not the n asked for. new-api writes one prompt token when the provider
//     reports no usage; that is no token at all.
//   - Audio: minutes of sound, rounded up, from new-api's per-minute tokens. They are not tokens,
//     so the token units are cleared. A Realtime session keeps the speech and text tokens the
//     provider billed.
//   - Rerank: the search units the adaptor metered, as they are.
func measureGenerated(event *Event, info *relaycommon.RelayInfo, metered bool) {
	if info.RelayMode == relayconstant.RelayModeRealtime {
		return
	}
	switch event.Modality {
	case "image":
		if !metered {
			event.GeneratedUnits = imagesSettled(info)
		}
		if event.InputUnits <= 1 && event.OutputUnits == 0 {
			event.InputUnits = 0
		}
	case "audio":
		measured := event.OutputUnits
		if info.RelayMode == relayconstant.RelayModeAudioTranscription || info.RelayMode == relayconstant.RelayModeAudioTranslation {
			measured = event.InputUnits
		}
		event.GeneratedUnits = (measured + audioTokensPerMinute - 1) / audioTokensPerMinute
		event.InputUnits, event.OutputUnits = 0, 0
		event.CacheReadUnits, event.CacheWriteUnits, event.CacheWrite1hUnits = 0, 0, 0
	}
}

func imagesSettled(info *relaycommon.RelayInfo) int64 {
	if info.BillingImageCount != nil {
		return int64(*info.BillingImageCount)
	}
	if request, ok := info.Request.(*dto.ImageRequest); ok && request.N != nil {
		return int64(*request.N)
	}
	return 1
}

func statusOf(apiErr *types.NewAPIError) int {
	if apiErr == nil {
		return http.StatusOK
	}
	if apiErr.StatusCode == 0 {
		return http.StatusInternalServerError
	}
	return apiErr.StatusCode
}

func outcomeOf(apiErr *types.NewAPIError) string {
	switch {
	case apiErr == nil:
		return "succeeded"
	case apiErr.StatusCode == http.StatusTooManyRequests:
		return "rate_limited"
	case apiErr.StatusCode == http.StatusGatewayTimeout || strings.Contains(strings.ToLower(string(apiErr.GetErrorCode())), "timeout"):
		return "timeout"
	}
	return "failed"
}

// enqueue writes the event to the outbox; queued is false when it already was.
func enqueue(tx *gorm.DB, event Event) (queued bool, err error) {
	body, err := common.Marshal(event)
	if err != nil {
		return false, err
	}
	row := records.OutboxEvent{EventID: event.EventID, Body: string(body), CreatedAt: time.Now().UTC()}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	return result.RowsAffected > 0, result.Error
}
