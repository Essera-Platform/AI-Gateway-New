// Essera fork: a request's spend hold is the output Bedrock is asked for, after every
// conversion of the relay.
package aws

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/auth"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/records/recordstest"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/essera/usage"
	"github.com/QuantumNous/new-api/model"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheHoldIsTheOutputTheConversionAsksBedrockFor(t *testing.T) {
	const haiku = "anthropic.claude-haiku-4-5-20251001-v1:0"
	const nova = "eu.amazon.nova-2-lite-v1:0"
	// The customer's gpt-4o prices stand in for the model's: the prompt bound of 256 tokens at
	// 2.40 per 1M rounds up to 615 millionths, each output token is 12.
	const prompt = int64(615)
	tests := []struct {
		name   string
		format relaytypes.RelayFormat
		model  string
		body   string
		output int64
	}{
		{"reasoning.max_tokens raises max_tokens above its budget", relaytypes.RelayFormatOpenAI, haiku,
			`{"model":"` + haiku + `","max_tokens":100,"reasoning":{"max_tokens":60000},"messages":[{"role":"user","content":"Q"}]}`, 60_001},
		{"reasoning_effort raises a max_tokens too small for thinking", relaytypes.RelayFormatOpenAI, haiku,
			`{"model":"` + haiku + `","max_tokens":500,"reasoning_effort":"high","messages":[{"role":"user","content":"Q"}]}`, 1_280},
		{"reasoning_effort without max_tokens takes Claude's default", relaytypes.RelayFormatOpenAI, haiku,
			`{"model":"` + haiku + `","reasoning_effort":"high","messages":[{"role":"user","content":"Q"}]}`, 8_192},
		{"a thinking model modifier raises max_tokens above its budget", relaytypes.RelayFormatOpenAI, haiku + "@thinking:20000",
			`{"model":"` + haiku + `@thinking:20000","max_tokens":100,"messages":[{"role":"user","content":"Q"}]}`, 20_001},
		{"Anthropic Messages with a thinking budget and no max_tokens take Claude's default", relaytypes.RelayFormatClaude, haiku,
			`{"model":"` + haiku + `","thinking":{"type":"enabled","budget_tokens":30000},"messages":[{"role":"user","content":"Q"}]}`, 8_192},
		{"chat without max_tokens takes Claude's default", relaytypes.RelayFormatOpenAI, haiku,
			`{"model":"` + haiku + `","messages":[{"role":"user","content":"Q"}]}`, 8_192},
		{"Nova 2 at high effort is sent no maxTokens: the longest answer", relaytypes.RelayFormatOpenAI, nova,
			`{"model":"` + nova + `","reasoning_effort":"high","messages":[{"role":"user","content":"Q"}]}`, usage.DefaultMaxOutput},
		{"Responses' max_output_tokens becomes Converse's maxTokens", relaytypes.RelayFormatOpenAIResponses, nova,
			`{"model":"` + nova + `","input":"Q","max_output_tokens":700}`, 700},
	}
	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recordstest.UseDatabase(t)
			server := httptest.NewServer(nil)
			defer server.Close()
			c := newAwsTestContext(httptest.NewRecorder(), context.Background())
			info := newBedrockTestInfo(server, relayconstant.RelayModeChatCompletions, test.format, test.model, false)
			view := snapshottest.View()
			credential := view.APIKey(snapshottest.AdminKeyID)
			customer := view.Customer(credential.CustomerID)
			request, denial := policy.Evaluate(&auth.Caller{CredentialRef: snapshottest.AdminKeyID, Credential: credential, Customer: customer,
				Partner: view.Partner(customer.PartnerID), View: view}, "", "US", time.Now())
			require.Nil(t, denial)
			c.Set(usage.ContextKey, request)
			c.Set(common.RequestIdKey, test.name)

			adaptor := &Adaptor{}
			var converted any
			var err error
			switch test.format {
			case relaytypes.RelayFormatClaude:
				var claude dto.ClaudeRequest
				require.NoError(t, common.Unmarshal([]byte(test.body), &claude))
				info.Request = &claude
				require.NoError(t, helper.ApplyReasoningModelSuffix(c, info, &claude))
				converted, err = adaptor.ConvertClaudeRequest(c, info, &claude)
			case relaytypes.RelayFormatOpenAIResponses:
				var responses dto.OpenAIResponsesRequest
				require.NoError(t, common.Unmarshal([]byte(test.body), &responses))
				info.Request = &responses
				converted, err = adaptor.ConvertOpenAIResponsesRequest(c, info, responses)
			default:
				var chat dto.GeneralOpenAIRequest
				require.NoError(t, common.Unmarshal([]byte(test.body), &chat))
				info.Request = &chat
				require.NoError(t, helper.ApplyReasoningModelSuffix(c, info, &chat))
				converted, err = adaptor.ConvertOpenAIRequest(c, info, &chat)
			}
			require.NoError(t, err)
			body, err := common.Marshal(converted)
			require.NoError(t, err)
			info.OriginModelName = "gpt-4o"

			require.Nil(t, usage.Sending(c, info, body), "case %d", i)
			var held int64
			require.NoError(t, model.DB.Model(&records.SpendHold{}).Where("scope = ?", "customer").Select("COALESCE(SUM(amount_micros), 0)").Scan(&held).Error)
			assert.Equal(t, prompt+test.output*12, held)
			usage.Finished(c, nil, nil)
		})
	}
}
