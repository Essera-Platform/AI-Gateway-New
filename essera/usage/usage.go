// Package usage reports every request a customer's credential had served to the Console, as
// the usage.recorded event of the Console's contract (F8, ADR-010), through an outbox so a
// queue outage loses nothing. The same moment counts its tokens for the monthly limits and in
// the telemetry. It measures; it never prices: the Console rates every event.
package usage

import (
	"errors"
	"fmt"
	"math"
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
	"github.com/QuantumNous/new-api/essera/stats"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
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
// a provider is counted as refused, not reported.
func Finished(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	value, ok := c.Get(ContextKey)
	if !ok || c.GetBool(SkipContextKey) {
		return
	}
	request := value.(*policy.Request)
	now := time.Now()
	// After everything below: the estimate is counted before the hold goes, so the request is
	// never in neither.
	defer settle(c, request)
	if c.GetBool(ProviderNotCalledKey) {
		release(request)
		return
	}
	if info == nil || info.ChannelMeta == nil || info.ChannelId == 0 {
		if apiErr == nil || (apiErr.GetErrorCode() != types.ErrorCode("essera_quota_exceeded") && apiErr.GetErrorCode() != types.ErrorCode("essera_funds_exhausted")) {
			stats.Denial(now, "model", statusOf(apiErr))
		}
		release(request)
		return
	}
	event := build(c, request, info, apiErr, now)
	if apiErr == nil && c.GetBool(taskAcceptedKey) {
		request.Held = false // the task runs on: TaskEnded settles its hold
		stats.Request(now, event.Provider, event.Model, event.Status, event.HTTPStatus, time.Duration(event.LatencyMs)*time.Millisecond, event.Retries)
		return // reported when the task ends
	}
	stats.Request(now, event.Provider, event.Model, event.Status, event.HTTPStatus, time.Duration(event.LatencyMs)*time.Millisecond, event.Retries)
	if apiErr != nil {
		stats.ProviderError(now, event.Provider, event.Model, event.HTTPStatus, apiErr.Error())
	}
	if err := enqueue(event); err != nil {
		common.SysError(common.LogText("essera: queueing usage event %s: %s", event.EventID, err.Error()))
	}
	if err := limits.Add(request.Subjects, request.Month, now, event.tokens(), estimate(request, event)); err != nil {
		common.SysError(common.LogText("essera: counting usage of %s: %s", request.Caller.CredentialRef, err.Error()))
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
		Model:                info.OriginModelName,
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

// DefaultMaxOutput is the output a text request is held for when it names no max_tokens: no
// model the Gateway serves writes more in one answer.
// ponytail: one bound for every model; carry each model's own in the snapshot if the hold of a
// request without max_tokens proves too large for small balances.
const DefaultMaxOutput = 128_000

// promptBound turns new-api's estimate of the prompt's tokens into a bound: the estimate is a
// tokenizer's approximation, short of the provider's count by up to a fifth for some models,
// and each message carries a few tokens of framing.
func promptBound(estimated int) int64 {
	return int64(estimated) + int64(estimated)/4 + 256
}

// asking is what a request tells of its size before it is sent, enough to bound its cost.
type asking struct {
	prompt int64            // the most tokens its prompt can be
	output int64            // the most output tokens it may write
	units  map[string]int64 // the most of every other unit it is billed in
	text   bool             // a text request, whose max_tokens decides the bound
	hint   string           // how the caller could ask for less, when there is a way
	ttl    time.Duration    // how long its hold may be needed
	slice  bool             // a session: this is one stretch of it, held again as it goes on
}

const (
	// rerankChunkTokens and rerankChunksPerUnit are how AWS bills Cohere Rerank: a document,
	// with the query, in chunks of 500 tokens, a search unit for every 100 chunks.
	rerankChunkTokens   = 500
	rerankChunksPerUnit = 100
	// embeddingTaskPath is the route of a video or audio embedding task, and
	// maxTaskMediaSeconds the longest media one takes (Marengo: 4 hours).
	embeddingTaskPath   = "/v1/embeddings/tasks"
	maxTaskMediaSeconds = 4 * 60 * 60
	// SessionSliceTokens is one stretch of a Realtime session, in tokens of each kind: more
	// than Bedrock bills between two of its usage reports.
	SessionSliceTokens = 10_000
)

// sessionSlice is one stretch of a speech session: speech and text, in and out.
func sessionSlice() asking {
	return asking{
		units: map[string]int64{
			"speech_input_tokens": SessionSliceTokens, "speech_output_tokens": SessionSliceTokens,
			"input_tokens": SessionSliceTokens, "output_tokens": SessionSliceTokens,
		},
		ttl: limits.HoldFor, slice: true,
	}
}

// asked bounds every kind of request the Gateway serves:
//   - text (chat completions, responses, messages): its prompt and max_tokens of output;
//   - embeddings: its prompt, and each input as an image or a text where those are priced each;
//   - a video or audio embedding task: the seconds up to end_sec, or the longest media a task
//     takes; the media's own length is not trusted, since the file could misstate it;
//   - rerank: the search units of its documents, counting a token for every byte;
//   - image edits: the images asked for;
//   - a Realtime session: one stretch, held again by Progress as the session goes on.
//
// ok is false for a request of no kind above, which is then admitted on the spend so far.
func asked(c *gin.Context, info *relaycommon.RelayInfo) (ask asking, ok bool) {
	if info.RelayFormat == types.RelayFormatOpenAIRealtime {
		return sessionSlice(), true
	}
	ask = asking{prompt: promptBound(info.GetEstimatePromptTokens()), ttl: limits.HoldFor}
	switch request := info.Request.(type) {
	case *dto.GeneralOpenAIRequest:
		answers := int64(1)
		if request.MaxTokens != nil {
			ask.output = int64(*request.MaxTokens)
		}
		if request.MaxCompletionTokens != nil {
			ask.output = max(ask.output, int64(*request.MaxCompletionTokens))
		}
		if request.N != nil && *request.N > 1 {
			answers = int64(*request.N)
		}
		if ask.output == 0 {
			ask.output = DefaultMaxOutput
		}
		ask.output, ask.text = ask.output*answers, true
	case *dto.OpenAIResponsesRequest:
		ask.output, ask.text = DefaultMaxOutput, true
		if request.MaxOutputTokens != nil && *request.MaxOutputTokens > 0 {
			ask.output = int64(*request.MaxOutputTokens)
		}
	case *dto.ClaudeRequest:
		ask.output, ask.text = DefaultMaxOutput, true
		if request.MaxTokens != nil && *request.MaxTokens > 0 {
			ask.output = int64(*request.MaxTokens)
		}
	case *dto.EmbeddingRequest:
		inputs := request.ParseInput()
		if strings.TrimSuffix(c.Request.URL.Path, "/") == embeddingTaskPath {
			return taskAsked(c, inputs), true
		}
		var images int64
		for _, input := range inputs {
			if strings.HasPrefix(input, "data:image/") {
				images++
			}
		}
		ask.units = map[string]int64{"input_images": images, "input_texts": int64(len(inputs)) - images}
	case *dto.RerankRequest:
		chunks := int64(0)
		for _, document := range request.Documents {
			text, _ := document.(string)
			if object, isObject := document.(map[string]any); isObject {
				text, _ = object["text"].(string)
			}
			chunks += (int64(len(request.Query)+len(text)) + rerankChunkTokens - 1) / rerankChunkTokens
		}
		ask.prompt = 0
		ask.units = map[string]int64{"search_units": max(1, (chunks+rerankChunksPerUnit-1)/rerankChunksPerUnit)}
	case *dto.ImageRequest:
		images := int64(1)
		if request.N != nil && *request.N > 1 {
			images = int64(*request.N)
		}
		ask.units = map[string]int64{"images": images}
	default:
		return ask, false
	}
	return ask, true
}

// taskAsked bounds a video or audio embedding task by the seconds it may process.
func taskAsked(c *gin.Context, inputs []string) asking {
	var options struct {
		StartSec *float64 `json:"start_sec"`
		EndSec   *float64 `json:"end_sec"`
	}
	_ = common.UnmarshalBodyReusable(c, &options)
	ask := asking{ttl: limits.TaskHoldFor}
	end := float64(maxTaskMediaSeconds)
	if options.EndSec != nil && *options.EndSec > 0 && *options.EndSec < end {
		end = *options.EndSec
	} else {
		ask.hint = "Set end_sec to the length of the media to hold less."
	}
	if options.StartSec != nil && *options.StartSec > 0 && *options.StartSec < end {
		end -= *options.StartSec
	}
	unit := "input_video_seconds"
	if len(inputs) == 1 && strings.HasPrefix(inputs[0], "data:audio/") {
		unit = "input_audio_seconds"
	}
	ask.units = map[string]int64{unit: int64(math.Ceil(end))}
	return ask
}

// ceiling is the most what was asked can cost with any provider that may serve the model.
func ceiling(request *policy.Request, model string, ask asking, at time.Time) (most rating.Most) {
	view := request.Caller.View
	if view == nil || view.Snapshot == nil {
		return most
	}
	for _, tag := range request.AllowedModels[model] {
		provider := strings.TrimPrefix(tag, configsync.TagPrefix)
		candidate := rating.Ceiling(view.Snapshot.Rates, priced(request, provider, model, at), ask.prompt, ask.output, ask.units)
		if candidate.Amount.GreaterThan(most.Amount) {
			most = candidate
		}
	}
	return most
}

// refusal says why the hold did not fit and, where the caller could ask for less, how.
func refusal(exceeded string, most rating.Most, affordable decimal.Decimal, ask asking, currency string) (code, message string) {
	code, message = limits.Refusal(exceeded)
	what := "monthly spend limit"
	if exceeded == "funds" {
		what = "prepaid funds"
	}
	costs := fmt.Sprintf("This request may cost up to %s %s, more than is left of this account's %s.", most.Amount.StringFixed(2), currency, what)
	if ask.hint != "" {
		return code, costs + " " + ask.hint
	}
	if !ask.text || most.OutputPrice.IsZero() {
		return code, message
	}
	tokens := affordable.Sub(most.Fixed).Div(most.OutputPrice).Floor().IntPart()
	if tokens < 1 {
		return code, message
	}
	return code, fmt.Sprintf("%s Set max_tokens to %d or less to send it.", costs, tokens)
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

func enqueue(event Event) error {
	body, err := common.Marshal(event)
	if err != nil {
		return err
	}
	row := records.OutboxEvent{EventID: event.EventID, Body: string(body), CreatedAt: time.Now().UTC()}
	result := model.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("an event with this id is already queued")
	}
	return nil
}

// Reserve counts a request a customer sent to relay against the request quotas, before its
// first attempt; past a quota it is refused. A model listing, or a request new-api refuses
// before relay, never reaches here and is not counted.
func Reserve(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	value, ok := c.Get(ContextKey)
	if !ok {
		return nil
	}
	request := value.(*policy.Request)
	if request.Reserved {
		return nil
	}
	at := time.Now()
	exceeded, err := limits.Reserve(request.Subjects, request.Month, at)
	if err != nil {
		common.SysError(common.LogText("essera: reserving a request of %s: %s", request.Caller.CredentialRef, err.Error()))
		return types.NewErrorWithStatusCode(errors.New("The gateway cannot check this account's limits right now."), types.ErrorCode("essera_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	if exceeded != "" {
		stats.Denial(time.Now(), "quota", http.StatusTooManyRequests)
		code, message := limits.Refusal(exceeded)
		return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCode(code), http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	request.Reserved, request.ReservedAt = true, at
	return hold(c, request, info, at)
}

// hold keeps the most the request can cost against the caller's spend limits until it ends
// (Finished, or TaskEnded for a task), so requests in flight cannot together go past a limit or
// a prepaid account's funds.
func hold(c *gin.Context, request *policy.Request, info *relaycommon.RelayInfo, at time.Time) *types.NewAPIError {
	if info == nil {
		return nil
	}
	ask, ok := asked(c, info)
	if !ok {
		// Every kind a managed gateway serves is bounded in asked; one that is not must not pass unseen.
		common.SysError(common.LogText("essera: no hold for %s: a %T is not bounded", c.Request.URL.Path, info.Request))
		return nil
	}
	most := ceiling(request, info.OriginModelName, ask, at)
	if apiErr := authorize(c, request, most, ask, at); apiErr != nil {
		release(request)
		return apiErr
	}
	request.Held, request.HeldAmount, request.HeldAt = true, most.Amount, at
	return nil
}

// authorize holds `most` for the request, or says why it cannot.
func authorize(c *gin.Context, request *policy.Request, most rating.Most, ask asking, at time.Time) *types.NewAPIError {
	exceeded, affordable, err := limits.Authorize(request.Subjects, request.Month, request.Currency, c.GetString(common.RequestIdKey), most.Amount, at, ask.ttl)
	if err != nil {
		common.SysError(common.LogText("essera: holding a request of %s: %s", request.Caller.CredentialRef, err.Error()))
		return types.NewErrorWithStatusCode(errors.New("The gateway cannot check this account's limits right now."), types.ErrorCode("essera_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	if exceeded != "" {
		stats.Denial(time.Now(), "quota", http.StatusTooManyRequests)
		code, message := refusal(exceeded, most, affordable, ask, request.Currency)
		return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCode(code), http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	return nil
}

// Progress is told what a session still open has measured so far. Once what it comes to is
// within a stretch of what the session holds, another stretch is held; when the account's
// spend limit or funds cannot cover one, the error to end the session with is returned.
func Progress(c *gin.Context, info *relaycommon.RelayInfo, units metering.Units) *types.NewAPIError {
	value, ok := c.Get(ContextKey)
	if !ok || info == nil {
		return nil
	}
	request := value.(*policy.Request)
	if !request.Held || request.HeldAmount.IsZero() {
		return nil
	}
	now := time.Now()
	event := Event{
		Provider: ProviderOf(info.ChannelId), Model: info.OriginModelName, Modality: modalityOf(info.RelayMode), TS: now,
		InputUnits: units.Input, OutputUnits: units.Output, SpeechInputUnits: units.SpeechInput, SpeechOutputUnits: units.SpeechOutput,
	}
	ask := sessionSlice()
	slice := ceiling(request, info.OriginModelName, ask, now)
	if estimate(request, event).Add(slice.Amount).LessThanOrEqual(request.HeldAmount) {
		if now.Sub(request.HeldAt) > limits.HoldFor/3 {
			if err := limits.KeepHold(c.GetString(common.RequestIdKey), now, ask.ttl); err == nil {
				request.HeldAt = now
			}
		}
		return nil
	}
	if apiErr := authorize(c, request, slice, ask, now); apiErr != nil {
		return apiErr
	}
	request.HeldAmount, request.HeldAt = request.HeldAmount.Add(slice.Amount), now
	return nil
}

// settle ends the request's hold once what it came to is counted, or once it is known to
// have cost nothing.
func settle(c *gin.Context, request *policy.Request) {
	if !request.Held {
		return
	}
	if err := limits.ReleaseHold(c.GetString(common.RequestIdKey)); err != nil {
		common.SysError(common.LogText("essera: releasing the hold of %s: %s", request.Caller.CredentialRef, err.Error()))
	}
	request.Held = false
}

// release gives back the reservation of a request that reached no provider: the Console has
// no record of it, so it does not count.
func release(request *policy.Request) {
	if !request.Reserved {
		return
	}
	if err := limits.Release(request.Subjects, request.Month, request.ReservedAt); err != nil {
		common.SysError(common.LogText("essera: releasing a request of %s: %s", request.Caller.CredentialRef, err.Error()))
	}
	request.Reserved = false
}
