package usage

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/essera/configsync"
	"github.com/QuantumNous/new-api/essera/limits"
	"github.com/QuantumNous/new-api/essera/metering"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/rating"
	"github.com/QuantumNous/new-api/essera/stats"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
)

// DefaultMaxOutput is the output a text request is held for when neither the request as sent
// nor the Console (the model's max_output_tokens) bounds it: no model the Gateway serves writes
// more in one answer.
const DefaultMaxOutput = 128_000

// DefaultContextWindow is the prompt a request with attachments is held for when the Console
// publishes no context_window for the model: no model the Gateway serves reads more.
const DefaultContextWindow = 1_000_000

// sentKey marks a text request whose attempt passed Sending.
const sentKey = "essera_hold_sent"

// promptBound turns new-api's estimate of the prompt's tokens into a bound: the estimate is a
// tokenizer's approximation, short of the provider's count by up to a fifth for some models,
// and each message carries a few tokens of framing.
func promptBound(estimated int) int64 {
	return int64(estimated) + int64(estimated)/4 + 256
}

// asking is what a request tells of its size before it is sent, enough to bound its cost.
type asking struct {
	prompt  int64            // the most tokens its prompt can be
	output  int64            // the most output tokens it may write, every answer together
	units   map[string]int64 // the most of every other unit it is billed in
	field   string           // the caller's field that bounds the output of one answer
	answers int64            // how many answers it asks for
	raised  bool             // sent with more output than the caller's field asked for
	hint    string           // how the caller could ask for less, when there is a way
	ttl     time.Duration    // how long its hold may be needed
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
		ttl: limits.HoldFor,
	}
}

// textRequest is a chat completion, response, message or Gemini generation: held as each
// attempt is sent (Sending), once the output it asks the provider for is known.
func textRequest(info *relaycommon.RelayInfo) bool {
	if info == nil || info.RelayFormat == types.RelayFormatOpenAIRealtime {
		return false
	}
	switch info.Request.(type) {
	case *dto.GeneralOpenAIRequest, *dto.OpenAIResponsesRequest, *dto.ClaudeRequest, *dto.GeminiChatRequest:
		return true
	}
	return false
}

// asked bounds every kind of request but text before it is sent:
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

// outputPaths are where a body sent to a provider bounds the output of one answer: OpenAI chat
// and Anthropic Messages, OpenAI chat's newer field, Responses, Bedrock Converse, Gemini.
var outputPaths = []string{
	"max_tokens", "max_completion_tokens", "max_output_tokens", "inferenceConfig.maxTokens",
	"generationConfig.maxOutputTokens", "generationConfig.max_output_tokens", "generation_config.max_output_tokens",
}

// answerPaths are where it asks for more than one answer: OpenAI's n, Gemini's candidateCount.
var answerPaths = []string{"n", "generationConfig.candidateCount", "generationConfig.candidate_count", "generation_config.candidate_count"}

// textAsked bounds a text request by the attempt about to be sent. `body` is what the provider
// receives, after every conversion: a max_tokens raised for a reasoning budget, a model suffix
// or thinking, or filled with a default, is the one held. A body that names no output is
// answered with the model's most, the Console's max_output_tokens for it or DefaultMaxOutput.
// A prompt with attachments new-api counts with a flat figure (documents, audio, video, and
// images it does not measure) is held for the model's context window.
func textAsked(info *relaycommon.RelayInfo, request *policy.Request, body []byte) asking {
	ask := asking{prompt: promptBound(info.GetEstimatePromptTokens()), ttl: limits.HoldFor}
	var asked int64
	ask.field, asked, ask.answers = callerOutput(info.Request)
	bounds := modelBoundsOf(request, info.OriginModelName)
	if unmeasuredMedia(info) {
		ask.prompt = max(ask.prompt, bounds.contextWindow)
	}
	output := asked
	if gjson.ValidBytes(body) {
		output = 0
		for _, value := range gjson.GetManyBytes(body, outputPaths...) {
			output = max(output, value.Int())
		}
		for _, value := range gjson.GetManyBytes(body, answerPaths...) {
			ask.answers = max(ask.answers, value.Int())
		}
	}
	if output <= 0 {
		output = bounds.maxOutput
	}
	if bounds.published {
		output = min(output, bounds.maxOutput)
	}
	ask.raised = asked > 0 && output > asked
	ask.output = output * ask.answers
	return ask
}

// callerOutput is the caller's field that bounds the output of one answer, what it asked for
// there (0 for nothing), and how many answers it asked for.
func callerOutput(request dto.Request) (field string, asked, answers int64) {
	field, answers = "max_tokens", 1
	positive := func(value *uint) int64 {
		if value == nil {
			return 0
		}
		return int64(*value)
	}
	switch request := request.(type) {
	case *dto.GeneralOpenAIRequest:
		asked = positive(request.MaxTokens)
		if completion := positive(request.MaxCompletionTokens); completion > 0 {
			field, asked = "max_completion_tokens", completion
		}
		if request.N != nil && *request.N > 1 {
			answers = int64(*request.N)
		}
	case *dto.OpenAIResponsesRequest:
		field, asked = "max_output_tokens", positive(request.MaxOutputTokens)
	case *dto.ClaudeRequest:
		asked = positive(request.MaxTokens)
	case *dto.GeminiChatRequest:
		field, asked = "generationConfig.maxOutputTokens", positive(request.GenerationConfig.MaxOutputTokens)
		if count := request.GenerationConfig.CandidateCount; count != nil && *count > 1 {
			answers = int64(*count)
		}
	}
	return field, asked, answers
}

// unmeasuredMedia is whether the prompt carries a document, audio, video or an image whose size
// new-api did not read: each is in its estimate as a flat figure, no bound at all.
func unmeasuredMedia(info *relaycommon.RelayInfo) bool {
	if info.Request == nil {
		return false
	}
	meta := info.Request.GetTokenCountMeta()
	if meta == nil {
		return false
	}
	imagesMeasured := constant.GetMediaToken && (info.IsStream || constant.GetMediaTokenNotStream)
	for _, file := range meta.Files {
		if file.FileType != types.FileTypeImage || !imagesMeasured {
			return true
		}
	}
	return false
}

// modelBounds are the most output one answer of a model can have and the most prompt it reads,
// with any provider that may serve it. published is true when the Console gave the output for
// every one of them.
type modelBounds struct {
	maxOutput     int64
	contextWindow int64
	published     bool
}

func modelBoundsOf(request *policy.Request, modelKey string) modelBounds {
	bounds := modelBounds{maxOutput: DefaultMaxOutput, contextWindow: DefaultContextWindow}
	view := request.Caller.View
	tags := request.AllowedModels[modelKey]
	if view == nil || view.Snapshot == nil || view.Snapshot.Providers == nil || len(tags) == 0 {
		return bounds
	}
	var output, window int64
	outputs, windows := 0, 0
	for _, tag := range tags {
		providerKey := strings.TrimPrefix(tag, configsync.TagPrefix)
		for _, provider := range view.Snapshot.Providers.Providers {
			if provider.Key != providerKey {
				continue
			}
			for _, served := range provider.Models {
				if served.Key != modelKey {
					continue
				}
				if served.MaxOutputTokens != nil && *served.MaxOutputTokens > 0 {
					output, outputs = max(output, *served.MaxOutputTokens), outputs+1
				}
				if served.ContextWindow != nil && *served.ContextWindow > 0 {
					window, windows = max(window, *served.ContextWindow), windows+1
				}
			}
		}
	}
	if outputs == len(tags) {
		bounds.maxOutput, bounds.published = output, true
	}
	if windows == len(tags) {
		bounds.contextWindow = window
	}
	return bounds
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
// `affordable` is what the request could cost in all.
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
	if most.Amount.IsZero() {
		return code, message
	}
	// An output raised past the caller's field, for a reasoning budget, would be raised again.
	if ask.field == "" || ask.raised || most.OutputPrice.IsZero() {
		return code, costs
	}
	tokens := affordable.Sub(most.Fixed).Div(most.OutputPrice).Floor().IntPart() / max(ask.answers, 1)
	if tokens < 1 {
		return code, costs
	}
	return code, fmt.Sprintf("%s Set %s to %d or less to send it.", costs, ask.field, tokens)
}

// Reserve counts a request a customer sent to relay against the request quotas, before its
// first attempt; past a quota it is refused. A request of every kind but text also holds the
// most it can cost here; text holds as it is sent (Sending). A model listing, or a request
// new-api refuses before relay, never reaches here and is not counted.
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
		return unavailable()
	}
	if exceeded != "" {
		stats.Denial(time.Now(), "quota", http.StatusTooManyRequests)
		code, message := limits.Refusal(exceeded)
		return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCode(code), http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	request.Reserved, request.ReservedAt = true, at
	if info == nil || textRequest(info) {
		return nil
	}
	ask, ok := asked(c, info)
	if !ok {
		// Every kind a managed gateway serves is bounded; one that is not must not pass unseen.
		common.SysError(common.LogText("essera: no hold for %s: a %T is not bounded", c.Request.URL.Path, info.Request))
		return nil
	}
	if apiErr := holdUpTo(c, request, ceiling(request, info.OriginModelName, ask, at), ask, at); apiErr != nil {
		release(request)
		return apiErr
	}
	return nil
}

// Sending holds the most a text request can cost, as the attempt about to be sent asks for it,
// with `body` the request as the provider receives it (nil when it is not JSON). A retry that
// asks for more holds the difference. Past a limit the attempt is not sent: the error is
// returned, and a request no attempt was sent for is not reported.
func Sending(c *gin.Context, info *relaycommon.RelayInfo, body []byte) *types.NewAPIError {
	value, ok := c.Get(ContextKey)
	if !ok || !textRequest(info) {
		return nil
	}
	request, ok := value.(*policy.Request)
	if !ok || request == nil {
		return nil
	}
	c.Set(sentKey, true)
	now := time.Now()
	ask := textAsked(info, request, body)
	apiErr := holdUpTo(c, request, ceiling(request, info.OriginModelName, ask, now), ask, now)
	if apiErr != nil && !request.Held {
		c.Set(ProviderNotCalledKey, true)
	}
	return apiErr
}

// holdUpTo makes the request's hold `most`, holding what it holds less, or says why it cannot.
func holdUpTo(c *gin.Context, request *policy.Request, most rating.Most, ask asking, now time.Time) *types.NewAPIError {
	more := most.Amount.Sub(request.HeldAmount)
	if !more.IsPositive() {
		return nil
	}
	requestID := c.GetString(common.RequestIdKey)
	exceeded, affordable, err := limits.Authorize(request.Subjects, request.Month, request.Currency, requestID, more, now, ask.ttl)
	if err != nil {
		common.SysError(common.LogText("essera: holding a request of %s: %s", request.Caller.CredentialRef, err.Error()))
		return unavailable()
	}
	if exceeded != "" {
		stats.Denial(time.Now(), "quota", http.StatusTooManyRequests)
		code, message := refusal(exceeded, most, affordable.Add(request.HeldAmount), ask, request.Currency)
		return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCode(code), http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	if request.StopKeeping == nil && limits.Limited(request.Subjects) {
		keepHolding(c, request, requestID, ask.ttl)
	}
	request.Held, request.HeldAmount = true, most.Amount
	return nil
}

func unavailable() *types.NewAPIError {
	return types.NewErrorWithStatusCode(errors.New("The gateway cannot check this account's limits right now."), types.ErrorCode("essera_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
}

// keepEvery is how often a running request renews its hold.
var keepEvery = limits.KeepEvery

// keepHolding renews the request's hold while it runs, however long it streams or waits, until
// it ends (Finished) or its client is gone; a node that crashes stops renewing, and its holds
// expire.
func keepHolding(c *gin.Context, request *policy.Request, requestID string, ttl time.Duration) {
	done := make(chan struct{})
	request.StopKeeping = sync.OnceFunc(func() { close(done) })
	var gone <-chan struct{}
	if c.Request != nil {
		gone = c.Request.Context().Done()
	}
	every := keepEvery
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-gone:
				return
			case now := <-ticker.C:
				if err := limits.KeepHold(requestID, now, ttl); err != nil {
					common.SysError(common.LogText("essera: renewing the hold of %s: %s", requestID, err.Error()))
				}
			}
		}
	}()
}

func stopKeeping(request *policy.Request) {
	if request.StopKeeping != nil {
		request.StopKeeping()
	}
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
		return nil
	}
	slice.Amount = request.HeldAmount.Add(slice.Amount)
	return holdUpTo(c, request, slice, ask, now)
}

// dropHold ends the hold of a request that cost nothing: it reached no provider.
func dropHold(requestID string, request *policy.Request) {
	if !request.Held {
		return
	}
	if err := limits.ReleaseHold(model.DB, requestID); err != nil {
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
