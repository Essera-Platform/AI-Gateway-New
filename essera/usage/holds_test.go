package usage_test

// Added by Essera, 2026-12: every kind of request the Gateway serves holds the most it can cost
// before it is sent.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/essera/auth"
	"github.com/QuantumNous/new-api/essera/metering"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/records/recordstest"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/essera/usage"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kinds is a customer whose model has a price for every unit a request can be billed in, each
// a round amount so the holds read plainly. The customer's spend limit is 50.00 USD.
type kinds struct {
	caller  *auth.Caller
	channel int
}

func everyKind(t *testing.T, published ...func(*snapshot.ProviderModel)) kinds {
	t.Helper()
	recordstest.UseDatabase(t, &model.Channel{})
	tag := "essera/openai"
	channel := model.Channel{Tag: &tag, Name: "OpenAI", Key: "ref", Models: "gpt-4o", Group: "essera"}
	require.NoError(t, model.DB.Create(&channel).Error)

	sample := snapshottest.Sample()
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	customer := snapshottest.CustomerID
	for unit, each := range map[string]string{
		"input_images": "0.10", "input_texts": "0.01", "search_units": "0.50", "images": "2.00",
		"input_video_seconds": "0.001", "input_audio_seconds": "0.0005",
		"speech_input_tokens": "0.0001", "speech_output_tokens": "0.0004",
	} {
		amount := decimal.RequireFromString(each)
		sample.Rates.Rates = append(sample.Rates.Rates, snapshot.Rate{
			ID: "sell-" + unit, Kind: "selling", ProviderKey: "openai", ModelKey: "gpt-4o", Unit: unit, PerQuantity: 1,
			OrganizationID: &customer, Method: "fixed", Amount: &amount, Currency: "USD", EffectiveFrom: from,
		})
	}
	for _, publish := range published {
		publish(&sample.Providers.Providers[0].Models[0]) // openai's gpt-4o
	}
	view := snapshot.NewView(7, sample)
	previous := snapshot.Current()
	snapshot.Activate(view)
	t.Cleanup(func() { snapshot.Activate(previous) })
	credential := view.APIKey(snapshottest.AdminKeyID)
	org := view.Customer(credential.CustomerID)
	return kinds{channel: channel.Id, caller: &auth.Caller{
		CredentialRef: snapshottest.AdminKeyID, Credential: credential, Customer: org, Partner: view.Partner(org.PartnerID),
		Person: view.Person(credential.PersonID), View: view,
	}}
}

// sending is a request of the customer on `path` with `body`, admitted by the policy.
func (k kinds) sending(t *testing.T, id, path, body string, request dto.Request, mode int) (*gin.Context, *relaycommon.RelayInfo) {
	t.Helper()
	admitted, denial := policy.Evaluate(k.caller, "", "US", time.Now())
	require.Nil(t, denial)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(usage.ContextKey, admitted)
	c.Set(common.RequestIdKey, id)
	info := &relaycommon.RelayInfo{
		StartTime: time.Now(), OriginModelName: "gpt-4o", RelayMode: mode, Request: request,
		ChannelMeta: &relaycommon.ChannelMeta{ChannelId: k.channel},
	}
	return c, info
}

func spentMicros(t *testing.T) int64 {
	t.Helper()
	var spent int64
	require.NoError(t, model.DB.Model(&records.SpendEstimate{}).Where("scope = ?", "customer").Select("COALESCE(SUM(spend_micros), 0)").Scan(&spent).Error)
	return spent
}

// prompt is the hold of the 256 tokens every prompt is bounded by at least, at 2.40 per 1M.
const promptFloor = int64(615)

func TestEmbeddingsHoldEachInputAsTheImageOrTextItIs(t *testing.T) {
	k := everyKind(t)
	request := &dto.EmbeddingRequest{Model: "gpt-4o", Input: []any{"a text", "data:image/png;base64,AAAA", "another text"}}
	c, info := k.sending(t, "req-embed", "/v1/embeddings", `{}`, request, relayconstant.RelayModeEmbeddings)

	require.Nil(t, usage.Reserve(c, info))
	assert.Equal(t, promptFloor+100_000+2*10_000, heldMicros(t), "one image at 0.10 and two texts at 0.01")
}

func TestRerankHoldsTheSearchUnitsItsDocumentsCanComeTo(t *testing.T) {
	k := everyKind(t)
	documents := make([]any, 0, 101)
	for range 100 {
		documents = append(documents, "short")
	}
	documents = append(documents, map[string]any{"text": "another"})
	request := &dto.RerankRequest{Model: "gpt-4o", Query: "which?", Documents: documents}
	c, info := k.sending(t, "req-rerank", "/v1/rerank", `{}`, request, relayconstant.RelayModeRerank)

	require.Nil(t, usage.Reserve(c, info))
	assert.Equal(t, int64(2*500_000), heldMicros(t), "101 documents are 101 chunks: two search units at 0.50")
}

func TestAnImageEditHoldsTheImagesAskedFor(t *testing.T) {
	k := everyKind(t)
	two := uint(2)
	request := &dto.ImageRequest{Model: "gpt-4o", Prompt: "a fox", N: &two}
	c, info := k.sending(t, "req-image", "/v1/images/edits", `{}`, request, relayconstant.RelayModeImagesEdits)

	require.Nil(t, usage.Reserve(c, info))
	assert.Equal(t, promptFloor+2*2_000_000, heldMicros(t), "two images at 2.00")
}

func TestAVideoTaskIsHeldForItsSecondsUntilItEndsThenSettled(t *testing.T) {
	k := everyKind(t)
	video := &dto.EmbeddingRequest{Model: "gpt-4o", Input: "data:video/mp4;base64,AAAA"}

	whole, wholeInfo := k.sending(t, "req-whole", "/v1/embeddings/tasks", `{"model":"gpt-4o"}`, video, relayconstant.RelayModeEmbeddings)
	require.Nil(t, usage.Reserve(whole, wholeInfo))
	assert.Equal(t, int64(14_400*1_000), heldMicros(t), "no end_sec: the four hours a task can take, at 0.001 a second")
	usage.Finished(whole, &relaycommon.RelayInfo{}, nil) // it reached no provider
	require.Zero(t, heldMicros(t))

	c, info := k.sending(t, "req-clip", "/v1/embeddings/tasks", `{"model":"gpt-4o","start_sec":10,"end_sec":40.5}`, video, relayconstant.RelayModeEmbeddings)
	require.Nil(t, usage.Reserve(c, info))
	assert.Equal(t, int64(31*1_000), heldMicros(t), "from 10 to 40.5 seconds: 31 at most")

	pending, _, ok := usage.TaskAccepted(c, info)
	require.True(t, ok)
	usage.Finished(c, info, nil)
	assert.Equal(t, int64(31*1_000), heldMicros(t), "the submission is answered; the task runs on and its hold stays")
	assert.Zero(t, spentMicros(t))

	outcome := usage.TaskOutcome{FinishedAt: time.Now(), Modality: "video", Seconds: 12}
	require.NoError(t, usage.TaskEnded(pending, outcome))
	assert.Zero(t, heldMicros(t), "the task ended")
	assert.Equal(t, int64(12*1_000), spentMicros(t), "it processed 12 seconds")
	require.NoError(t, usage.TaskEnded(pending, outcome))
	assert.Equal(t, int64(12*1_000), spentMicros(t), "reported again, it counts once")
}

func TestATaskThatCannotBeCoveredIsToldToNameItsLength(t *testing.T) {
	k := everyKind(t)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	publishSpend(t, k.caller, "40.00")
	video := &dto.EmbeddingRequest{Model: "gpt-4o", Input: "data:video/mp4;base64,AAAA"}

	c, info := k.sending(t, "req-long", "/v1/embeddings/tasks", `{"model":"gpt-4o"}`, video, relayconstant.RelayModeEmbeddings)
	refused := usage.Reserve(c, info)
	require.NotNil(t, refused, "10.00 of the limit is left; four hours may cost 14.40")
	assert.Equal(t, "This request may cost up to 14.40 USD, more than is left of this account's monthly spend limit. Set end_sec to the length of the media to hold less.", refused.Error())

	short, shortInfo := k.sending(t, "req-short", "/v1/embeddings/tasks", `{"model":"gpt-4o","end_sec":600}`, video, relayconstant.RelayModeEmbeddings)
	assert.Nil(t, usage.Reserve(short, shortInfo))
}

func TestASpeechSessionHoldsAStretchAtATimeAndEndsWhenNoMoreCanBeHeld(t *testing.T) {
	k := everyKind(t)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	c, info := k.sending(t, "req-voice", "/v1/realtime", ``, nil, relayconstant.RelayModeRealtime)
	info.RelayFormat = types.RelayFormatOpenAIRealtime

	// A stretch is 10,000 tokens of each kind: speech in at 0.0001, speech out at 0.0004, text
	// in at 2.40 and out at 12.00 per 1M.
	const stretch = int64(1_000_000 + 4_000_000 + 24_000 + 120_000)
	require.Nil(t, usage.Reserve(c, info))
	assert.Equal(t, stretch, heldMicros(t))

	require.Nil(t, usage.Progress(c, info, metering.Units{SpeechInput: 100, SpeechOutput: 100}))
	assert.Equal(t, 2*stretch, heldMicros(t), "a stretch is always held ahead of what the session has come to")
	require.Nil(t, usage.Progress(c, info, metering.Units{SpeechInput: 200, SpeechOutput: 200}))
	assert.Equal(t, 2*stretch, heldMicros(t), "still a stretch ahead: nothing more is held")

	publishSpend(t, k.caller, "39.00")
	ended := usage.Progress(c, info, metering.Units{SpeechInput: 20_000, SpeechOutput: 12_000})
	require.NotNil(t, ended, "6.80 so far, 10.29 held and 39.00 spent: another stretch does not fit in 50.00")
	assert.Equal(t, http.StatusTooManyRequests, ended.StatusCode)
	assert.Equal(t, types.ErrorCode("essera_quota_exceeded"), ended.GetErrorCode())

	metering.Record(c, metering.Units{SpeechInput: 20_000, SpeechOutput: 12_000})
	usage.Finished(c, info, ended)
	assert.Zero(t, heldMicros(t), "the session ended")
	assert.Equal(t, int64(2_000_000+4_800_000), spentMicros(t), "what it came to is counted")
}

func TestAFundedCustomerAskingNoOutputIsHeldForWhatTheModelCanWrite(t *testing.T) {
	maxOutput := func(model *snapshot.ProviderModel) { model.MaxOutputTokens = common.GetPointer(int64(16_384)) }
	chat := &dto.GeneralOpenAIRequest{Model: "gpt-4o"}

	k := everyKind(t)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	publishSpend(t, k.caller, "49.00")
	c, info := k.sending(t, "req-unknown", "/v1/chat/completions", `{}`, chat, relayconstant.RelayModeChatCompletions)
	require.Nil(t, usage.Reserve(c, info))
	assert.NotNil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o"}`)),
		"1.00 is left; without the model's most output from the Console, 128,000 tokens at 12.00 per 1M are held")

	k = everyKind(t, maxOutput)
	publishSpend(t, k.caller, "49.00")
	c, info = k.sending(t, "req-cheap", "/v1/chat/completions", `{}`, chat, relayconstant.RelayModeChatCompletions)
	require.Nil(t, usage.Reserve(c, info))
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o"}`)), "16,384 output tokens fit in what is left")
	assert.Equal(t, promptFloor+16_384*12, heldMicros(t))

	c, info = k.sending(t, "req-small", "/v1/chat/completions", `{}`, chat, relayconstant.RelayModeChatCompletions)
	require.Nil(t, usage.Reserve(c, info))
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":500}`)))
	assert.Equal(t, 2*promptFloor+(16_384+500)*12, heldMicros(t), "an output named below the model's most is held as named")
}

// Added by Essera, 2026-12: an output the caller names above the model's published most is
// what a provider that honours it bills, so it is held, not cut to the published figure.
func TestAnOutputNamedAboveThePublishedMostIsHeldAsNamed(t *testing.T) {
	maxOutput := func(model *snapshot.ProviderModel) { model.MaxOutputTokens = common.GetPointer(int64(16_384)) }
	chat := &dto.GeneralOpenAIRequest{Model: "gpt-4o", MaxTokens: common.GetPointer(uint(100_000))}

	k := everyKind(t, maxOutput)
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	c, info := k.sending(t, "req-huge", "/v1/chat/completions", `{}`, chat, relayconstant.RelayModeChatCompletions)
	require.Nil(t, usage.Reserve(c, info))
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":100000}`)))
	assert.Equal(t, promptFloor+100_000*12, heldMicros(t))

	k = everyKind(t, maxOutput)
	publishSpend(t, k.caller, "49.00")
	c, info = k.sending(t, "req-huge-2", "/v1/chat/completions", `{}`, chat, relayconstant.RelayModeChatCompletions)
	require.Nil(t, usage.Reserve(c, info))
	refused := usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":100000}`))
	require.NotNil(t, refused, "1.20 of output does not fit in what is left, though 16,384 tokens would")
	assert.Equal(t, http.StatusTooManyRequests, refused.StatusCode)
	assert.Contains(t, refused.Error(), "Set max_tokens to")
}

func TestAPromptWithMediaCountedFlatIsHeldForTheContextWindow(t *testing.T) {
	document := dto.Message{Role: "user", Content: []any{
		map[string]any{"type": "text", "text": "Summarise"},
		map[string]any{"type": "file", "file": map[string]any{"filename": "a.pdf", "file_data": "data:application/pdf;base64,JVBERi0="}},
	}}
	image := dto.Message{Role: "user", Content: []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
	}}
	const output = int64(1_000 * 12)
	held := func(k kinds, id string, message dto.Message, stream bool) int64 {
		request := &dto.GeneralOpenAIRequest{Model: "gpt-4o", Messages: []dto.Message{message}}
		c, info := k.sending(t, id, "/v1/chat/completions", `{}`, request, relayconstant.RelayModeChatCompletions)
		info.IsStream = stream
		before := heldMicros(t)
		require.Nil(t, usage.Reserve(c, info))
		require.Nil(t, usage.Sending(c, info, []byte(`{"max_tokens":1000}`)))
		return heldMicros(t) - before
	}

	k := everyKind(t)
	assert.Equal(t, int64(2_400_000)+output, held(k, "req-pdf", document, false),
		"a document is a flat figure in the estimate: the prompt is held for a million tokens, the most any model reads")

	k = everyKind(t, func(model *snapshot.ProviderModel) { model.ContextWindow = common.GetPointer(int64(128_000)) })
	assert.Equal(t, int64(307_200)+output, held(k, "req-pdf-window", document, false), "or for the model's context window")
	assert.Equal(t, int64(307_200)+output, held(k, "req-image", image, false), "an image new-api does not measure counts flat too")

	previous := constant.GetMediaToken
	constant.GetMediaToken = true
	t.Cleanup(func() { constant.GetMediaToken = previous })
	assert.Equal(t, promptFloor+output, held(k, "req-image-measured", image, true), "a streamed image is measured: the estimate bounds it")
}
