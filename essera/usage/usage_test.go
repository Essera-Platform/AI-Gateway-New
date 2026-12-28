package usage_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/essera/auth"
	"github.com/QuantumNous/new-api/essera/limits"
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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type served struct {
	context *gin.Context
	info    *relaycommon.RelayInfo
	request *policy.Request
}

func serve(t *testing.T, endUser string) served {
	t.Helper()
	recordstest.UseDatabase(t, &model.Channel{})
	tag := "essera/openai"
	channel := model.Channel{Tag: &tag, Name: "OpenAI", Key: "ref", Models: "gpt-4o", Group: "essera"}
	require.NoError(t, model.DB.Create(&channel).Error)

	view := snapshottest.View()
	credential := view.APIKey(snapshottest.AdminKeyID)
	customer := view.Customer(credential.CustomerID)
	caller := &auth.Caller{CredentialRef: snapshottest.AdminKeyID, Credential: credential, Customer: customer, Partner: view.Partner(customer.PartnerID),
		Person: view.Person(credential.PersonID), View: view}
	request, denial := policy.Evaluate(caller, endUser, "US", time.Now())
	require.Nil(t, denial)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("X-Essera-Correlation-Id", "corr-1")
	c.Set(usage.ContextKey, request)
	require.Nil(t, usage.Reserve(c, nil), "the relay reserves the request before its first attempt")
	c.Set(common.RequestIdKey, "req-1")
	c.Set(common.UpstreamRequestIdKey, "chatcmpl-9")
	common.SetContextKey(c, constant.ContextKeyConsumeLog, &model.RecordConsumeLogParams{PromptTokens: 1_000_000, CompletionTokens: 500_000})
	info := &relaycommon.RelayInfo{
		StartTime:       time.Now().Add(-1500 * time.Millisecond),
		OriginModelName: "gpt-4o",
		RelayMode:       relayconstant.RelayModeChatCompletions,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channel.Id},
	}
	return served{c, info, request}
}

func queued(t *testing.T) []usage.Event {
	t.Helper()
	var rows []records.OutboxEvent
	require.NoError(t, model.DB.Order("id").Find(&rows).Error)
	events := make([]usage.Event, 0, len(rows))
	for _, row := range rows {
		var event usage.Event
		require.NoError(t, common.UnmarshalJsonStr(row.Body, &event))
		events = append(events, event)
	}
	return events
}

func TestAServedRequestIsReportedAndCounted(t *testing.T) {
	s := serve(t, "user-1")

	usage.Finished(s.context, s.info, nil)

	events := queued(t)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, "gw-req-1", event.EventID)
	assert.Equal(t, snapshottest.CustomerID, event.CustomerID)
	assert.Equal(t, snapshottest.PartnerID, *event.TenantID)
	assert.Equal(t, "user-1", *event.EndUserID)
	assert.Equal(t, snapshottest.AdminKeyID, event.CredentialRef)
	assert.Equal(t, "openai", event.Provider, "the Console's provider key, not the channel")
	assert.Equal(t, "gpt-4o", event.Model)
	assert.Equal(t, "text", event.Modality)
	assert.Equal(t, int64(1_000_000), event.InputUnits)
	assert.Equal(t, int64(500_000), event.OutputUnits)
	assert.Equal(t, "succeeded", event.Status)
	assert.Equal(t, "chatcmpl-9", *event.ProviderRef)
	assert.Equal(t, "corr-1", *event.CorrelationID)
	assert.Equal(t, int64(7), event.ConfigurationVersion)
	assert.GreaterOrEqual(t, event.LatencyMs, int64(1500))
	assert.Equal(t, http.StatusOK, event.HTTPStatus)

	requests, tokens := counted(t, "customer", snapshottest.CustomerID)
	assert.Equal(t, int64(1), requests, "reserved when the policy admitted it")
	assert.Equal(t, int64(1_500_000), tokens)
}

func TestTheUnitsTheProviderBilledAreReportedApart(t *testing.T) {
	s := serve(t, "")
	metering.Record(s.context, metering.Units{Input: 10, CacheRead: 1000, CacheWrite: 20, CacheWrite1h: 30, Output: 5, InputImages: 2})

	usage.Finished(s.context, s.info, nil)

	events := queued(t)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, [6]int64{10, 1000, 20, 30, 5, 2},
		[6]int64{event.InputUnits, event.CacheReadUnits, event.CacheWriteUnits, event.CacheWrite1hUnits, event.OutputUnits, event.InputImageUnits},
		"the provider's own counts, not the settled prompt tokens")
	_, tokens := counted(t, "customer", snapshottest.CustomerID)
	assert.Equal(t, int64(1065), tokens, "the token limit counts cached tokens too")
}

func TestSpeechTokensAreReportedApartFromText(t *testing.T) {
	s := serve(t, "")
	metering.Record(s.context, metering.Units{Input: 351, Output: 32, SpeechInput: 264, SpeechOutput: 33})

	usage.Finished(s.context, s.info, nil)

	events := queued(t)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, [4]int64{351, 32, 264, 33}, [4]int64{event.InputUnits, event.OutputUnits, event.SpeechInputUnits, event.SpeechOutputUnits})
	_, tokens := counted(t, "customer", snapshottest.CustomerID)
	assert.Equal(t, int64(680), tokens, "the token limit counts speech tokens too")
}

func TestTheGatewayPricesNothing(t *testing.T) {
	s := serve(t, "user-1") // the snapshot carries rates for this model

	usage.Finished(s.context, s.info, nil)

	var rows []records.OutboxEvent
	require.NoError(t, model.DB.Find(&rows).Error)
	require.Len(t, rows, 1)
	var body map[string]any
	require.NoError(t, common.UnmarshalJsonStr(rows[0].Body, &body))
	for _, claim := range []string{"cost_rate_version", "selling_rate_version", "rate_versions"} {
		assert.NotContains(t, body, claim, "the Console rates every request; the event only measures it")
	}
	exceeded, err := limits.Exceeded(s.request.Subjects, s.request.Month, "USD")
	require.NoError(t, err)
	assert.Empty(t, exceeded, "1.5M tokens served, yet no spend until the Console publishes one")
}

// counted is what the Gateway itself counted for a subject this month, before any totals.
func counted(t *testing.T, scope, subject string) (requests, tokens int64) {
	t.Helper()
	var rows []records.LocalUse
	require.NoError(t, model.DB.Where("scope = ? AND subject = ?", scope, subject).Find(&rows).Error)
	for _, row := range rows {
		requests += row.Requests
		tokens += row.Tokens
	}
	return requests, tokens
}

func TestAFailedRequestIsReportedAndCountedAsTheConsoleCountsIt(t *testing.T) {
	s := serve(t, "")
	failure := types.NewErrorWithStatusCode(assert.AnError, types.ErrorCodeBadResponseStatusCode, http.StatusTooManyRequests)

	usage.Finished(s.context, s.info, failure)

	events := queued(t)
	require.Len(t, events, 1)
	assert.Equal(t, "rate_limited", events[0].Status)
	assert.Equal(t, http.StatusTooManyRequests, events[0].HTTPStatus)
	assert.Nil(t, events[0].EndUserID)
	requests, tokens := counted(t, "customer", snapshottest.CustomerID)
	assert.Equal(t, int64(1), requests, "every request counts, as in the Console")
	assert.Equal(t, int64(1_500_000), tokens, "the tokens it reported count too")
}

func TestARequestThatReachedNoProviderIsNotReported(t *testing.T) {
	s := serve(t, "")
	s.info.ChannelMeta = nil

	usage.Finished(s.context, s.info, types.NewError(assert.AnError, types.ErrorCodeGetChannelFailed))

	assert.Empty(t, queued(t))
}

func TestARealtimeSessionThatNeverCalledTheProviderIsNotReportedAndGivesItsRequestBack(t *testing.T) {
	s := serve(t, "")
	s.info.RelayMode = relayconstant.RelayModeRealtime
	s.context.Set(usage.ProviderNotCalledKey, true)
	metering.Record(s.context, metering.Units{})

	usage.Finished(s.context, s.info, nil)

	assert.Empty(t, queued(t), "no succeeded request with nothing billed")
	requests, _ := counted(t, "customer", snapshottest.CustomerID)
	assert.Zero(t, requests)
}

func TestOnlyEsseraRequestsAreReported(t *testing.T) {
	s := serve(t, "")
	s.context.Set(usage.ContextKey, nil)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	usage.Finished(c, s.info, nil)

	assert.Empty(t, queued(t))
}

func TestAReplayedEventIsQueuedOnce(t *testing.T) {
	s := serve(t, "")
	usage.Finished(s.context, s.info, nil)
	usage.Finished(s.context, s.info, nil)
	assert.Len(t, queued(t), 1)
}

// Added by Essera, 2026-12: the usage event is what the Console bills, so a failure to count
// the request here never loses it.
func TestAnEventIsQueuedWhenCountingFails(t *testing.T) {
	s := serve(t, "user-1")
	require.NoError(t, model.DB.Migrator().DropTable(&records.LocalUse{}))

	usage.Finished(s.context, s.info, nil)

	events := queued(t)
	require.Len(t, events, 1)
	assert.Equal(t, "gw-req-1", events[0].EventID)
}

func TestTheLastRequestOfAQuotaGoesToOneRequestAndAnUnservedOneGivesItBack(t *testing.T) {
	s := serve(t, "user-1") // the end user's quota is 2; this request holds one
	admitted := func() *gin.Context {
		request, denial := policy.Evaluate(s.request.Caller, "user-1", "US", time.Now())
		require.Nil(t, denial)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set(usage.ContextKey, request)
		return c
	}
	second, third := admitted(), admitted() // both pass the policy while one unit is left

	require.Nil(t, usage.Reserve(second, nil))
	refused := usage.Reserve(third, nil)
	require.NotNil(t, refused, "only one of them gets the last unit")
	assert.Equal(t, http.StatusTooManyRequests, refused.StatusCode)

	usage.Finished(second, &relaycommon.RelayInfo{}, nil) // it reached no provider
	assert.Nil(t, usage.Reserve(third, nil), "the unserved request gave its unit back")
}

// Added by Essera, 2026-12: the most a request can cost is held before it is sent.
func asking(t *testing.T, s served, id string, maxTokens *uint) (*gin.Context, *relaycommon.RelayInfo) {
	t.Helper()
	request, denial := policy.Evaluate(s.request.Caller, "", "US", time.Now())
	require.Nil(t, denial)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set(usage.ContextKey, request)
	c.Set(common.RequestIdKey, id)
	info := &relaycommon.RelayInfo{
		StartTime: time.Now(), OriginModelName: "gpt-4o", RelayMode: relayconstant.RelayModeChatCompletions,
		ChannelMeta: s.info.ChannelMeta, Request: &dto.GeneralOpenAIRequest{Model: "gpt-4o", MaxTokens: maxTokens},
	}
	info.SetEstimatePromptTokens(1000)
	return c, info
}

func heldMicros(t *testing.T) int64 {
	t.Helper()
	var micros int64
	require.NoError(t, model.DB.Model(&records.SpendHold{}).Select("COALESCE(SUM(amount_micros), 0)").Scan(&micros).Error)
	return micros
}

func estimatedMicros(t *testing.T) int64 {
	t.Helper()
	var spent int64
	require.NoError(t, model.DB.Model(&records.SpendEstimate{}).Where("scope = ?", "customer").Select("COALESCE(SUM(spend_micros), 0)").Scan(&spent).Error)
	return spent
}

func TestARequestIsHeldForTheMostItCanCostAndSettledForWhatItCameTo(t *testing.T) {
	s := serve(t, "")
	thousand := uint(1000)

	c, info := asking(t, s, "req-held", &thousand)
	require.Nil(t, usage.Reserve(c, info))
	assert.Zero(t, heldMicros(t), "a text request holds as it is sent, once its output is known")
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":1000}`)))
	// 1,506 prompt tokens at the partner's 2.40 per 1M (a fifth over the cost of 2.00), and
	// 1,000 output tokens at the customer's 12.00 per 1M.
	assert.Equal(t, int64(3_615+12_000), heldMicros(t))
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":2000}`)))
	assert.Equal(t, int64(3_615+24_000), heldMicros(t), "a retry that asks for more holds the difference")
	require.Nil(t, usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":500}`)))
	assert.Equal(t, int64(3_615+24_000), heldMicros(t), "and one that asks for less keeps what is held")

	common.SetContextKey(c, constant.ContextKeyConsumeLog, &model.RecordConsumeLogParams{PromptTokens: 1000, CompletionTokens: 200})
	usage.Finished(c, info, nil)
	assert.Zero(t, heldMicros(t), "the hold ends with the request")
	assert.Equal(t, int64(2_400+2_400), estimatedMicros(t), "what it came to: 1,000 in and 200 out")

	open, openInfo := asking(t, s, "req-open", nil)
	require.Nil(t, usage.Reserve(open, openInfo))
	require.Nil(t, usage.Sending(open, openInfo, []byte(`{"model":"gpt-4o"}`)))
	assert.Equal(t, int64(3_615+1_536_000), heldMicros(t), "no output named and none published: held for the longest answer a model writes")
	usage.Finished(open, &relaycommon.RelayInfo{}, nil) // it reached no provider
	assert.Zero(t, heldMicros(t))
}

func TestARequestThatCannotBeCoveredIsRefusedAndToldWhatWouldFit(t *testing.T) {
	s := serve(t, "")
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	publishSpend(t, s.request.Caller, "49.99")
	thousand, few := uint(1000), uint(500)

	c, info := asking(t, s, "req-big", &thousand)
	require.Nil(t, usage.Reserve(c, info))
	refused := usage.Sending(c, info, []byte(`{"model":"gpt-4o","max_tokens":1000}`))
	require.NotNil(t, refused, "0.01 of the 50.00 limit is left; the request may cost 0.015615")
	assert.Equal(t, http.StatusTooManyRequests, refused.StatusCode)
	assert.Equal(t, types.ErrorCode("essera_quota_exceeded"), refused.GetErrorCode())
	assert.Equal(t, "This request may cost up to 0.02 USD, more than is left of this account's monthly spend limit. Set max_tokens to 532 or less to send it.", refused.Error())
	assert.Zero(t, heldMicros(t))
	usage.Finished(c, info, refused)
	assert.Empty(t, queued(t), "no attempt was sent: nothing to report")
	requests, _ := counted(t, "customer", snapshottest.CustomerID)
	assert.Equal(t, int64(1), requests, "the refused request gave its count back; only serve()'s is left")

	small, smallInfo := asking(t, s, "req-small", &few)
	require.Nil(t, usage.Reserve(small, smallInfo))
	assert.Nil(t, usage.Sending(small, smallInfo, []byte(`{"model":"gpt-4o","max_tokens":500}`)), "500 output tokens fit")
}

func TestTheHintNamesTheCallersFieldForEachAnswer(t *testing.T) {
	s := serve(t, "")
	t.Setenv("ESSERA_ENVIRONMENT", "test")
	publishSpend(t, s.request.Caller, "49.99")
	thousand, two, hundred := uint(1000), 2, uint(100)

	cases := []struct {
		name    string
		request dto.Request
		body    string
		hint    string
	}{
		{"two answers share what is left", &dto.GeneralOpenAIRequest{Model: "gpt-4o", MaxTokens: &thousand, N: &two},
			`{"max_tokens":1000,"n":2}`, "Set max_tokens to 266 or less to send it."},
		{"max_completion_tokens", &dto.GeneralOpenAIRequest{Model: "gpt-4o", MaxCompletionTokens: &thousand},
			`{"max_completion_tokens":1000}`, "Set max_completion_tokens to 532 or less to send it."},
		{"responses", &dto.OpenAIResponsesRequest{Model: "gpt-4o", MaxOutputTokens: &thousand},
			`{"inferenceConfig":{"maxTokens":1000}}`, "Set max_output_tokens to 532 or less to send it."},
		{"anthropic messages", &dto.ClaudeRequest{Model: "gpt-4o", MaxTokens: &thousand},
			`{"max_tokens":1000}`, "Set max_tokens to 532 or less to send it."},
		{"no hint when reasoning raised the output past the caller's", &dto.ClaudeRequest{Model: "gpt-4o", MaxTokens: &hundred},
			`{"max_tokens":60001}`, "more than is left of this account's monthly spend limit."},
	}
	for i, tc := range cases {
		c, info := asking(t, s, fmt.Sprintf("req-hint-%d", i), nil)
		info.Request = tc.request
		require.Nil(t, usage.Reserve(c, info))
		refused := usage.Sending(c, info, []byte(tc.body))
		require.NotNil(t, refused, tc.name)
		assert.True(t, strings.HasSuffix(refused.Error(), tc.hint), "%s: %s", tc.name, refused.Error())
		usage.Finished(c, info, refused)
	}
}

func TestARunningRequestKeepsItsHold(t *testing.T) {
	s := serve(t, "")
	defer usage.KeepEvery(10 * time.Millisecond)()
	thousand := uint(1000)
	c, info := asking(t, s, "req-long", &thousand)
	require.Nil(t, usage.Reserve(c, info))
	require.Nil(t, usage.Sending(c, info, []byte(`{"max_tokens":1000}`)))
	expiry := func() time.Time {
		var hold records.SpendHold
		require.NoError(t, model.DB.Where("request_id = ?", "req-long").Limit(1).Find(&hold).Error)
		return hold.ExpiresAt
	}
	first := expiry()

	require.Eventually(t, func() bool { return expiry().After(first) }, 5*time.Second, 10*time.Millisecond,
		"however long it streams, the hold of a running request is renewed")
	usage.Finished(c, info, nil)
	assert.Zero(t, heldMicros(t))
}

// publishSpend delivers the Console's figure of what the caller's customer spent this month.
func publishSpend(t *testing.T, caller *auth.Caller, spent string) {
	t.Helper()
	now := time.Now()
	body := fmt.Sprintf(`{"environment": "test", "month": %q, "timezone": "UTC", "as_of": %q, "subjects": [
		{"scope": "customer", "id": %q, "requests": 1, "tokens": 1, "spend": {"USD": %q}}]}`,
		limits.Month(caller.View, now), now.UTC().Format(time.RFC3339Nano), caller.Customer.ID, spent)
	require.NoError(t, limits.ApplyTotals([]byte(body)))
}

func TestARequestByAPublicNameIsReportedByTheProvidersKey(t *testing.T) {
	recordstest.UseDatabase(t, &model.Channel{})
	tag := "essera/bedrock"
	channel := model.Channel{Tag: &tag, Name: "Bedrock", Key: "ref", Models: "claude-sonnet", Group: "essera"}
	require.NoError(t, model.DB.Create(&channel).Error)
	view := snapshot.NewView(7, snapshottest.WithBedrockKeys(snapshottest.Sample()))
	info := &relaycommon.RelayInfo{OriginModelName: "claude-sonnet", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id}}

	assert.Equal(t, snapshottest.BedrockClaudeKey, usage.ModelKey(view, info), "the Console prices Bedrock's key")
	info.OriginModelName = snapshottest.BedrockClaudeKey
	assert.Equal(t, snapshottest.BedrockClaudeKey, usage.ModelKey(view, info))
}
