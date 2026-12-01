package metering

import (
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSettledReportsTheCacheApartFromInput(t *testing.T) {
	cases := []struct {
		name     string
		managed  string
		semantic string
		usage    *dto.Usage
		earlier  *Units
		want     *Units
	}{
		{
			name:     "OpenAI counts its cached prompt tokens inside the prompt",
			managed:  "true",
			semantic: "openai",
			usage: &dto.Usage{
				PromptTokens:        1000,
				CompletionTokens:    50,
				PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 600},
			},
			want: &Units{Input: 400, CacheRead: 600, Output: 50},
		},
		{
			name:     "OpenAI's 12-hour cache writes are priced apart from its 30-minute ones",
			managed:  "true",
			semantic: "openai",
			usage: &dto.Usage{
				PromptTokens:     1000,
				CompletionTokens: 10,
				PromptTokensDetails: dto.InputTokenDetails{
					CachedTokens:            100,
					CacheWriteTokens:        500,
					CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: 200, TTL12hTokens: 300},
				},
			},
			want: &Units{Input: 400, CacheRead: 100, CacheWrite: 200, CacheWrite1h: 300, Output: 10},
		},
		{
			name:     "Anthropic counts its cache reads and writes outside the prompt",
			managed:  "true",
			semantic: "anthropic",
			usage: &dto.Usage{
				PromptTokens:                100,
				CompletionTokens:            20,
				PromptTokensDetails:         dto.InputTokenDetails{CachedTokens: 600},
				ClaudeCacheCreation5mTokens: 200,
				ClaudeCacheCreation1hTokens: 300,
			},
			want: &Units{Input: 100, CacheRead: 600, CacheWrite: 200, CacheWrite1h: 300, Output: 20},
		},
		{
			name:     "Claude answered in OpenAI's format carries its whole prompt in InputTokens",
			managed:  "true",
			semantic: "anthropic",
			usage: &dto.Usage{
				PromptTokens:        16,
				InputTokens:         16831,
				CompletionTokens:    4,
				PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 16815},
			},
			want: &Units{Input: 16, CacheRead: 16815, Output: 4},
		},
		{
			name:     "units the AWS adapter recorded stand",
			managed:  "true",
			semantic: "openai",
			usage:    &dto.Usage{PromptTokens: 999, CompletionTokens: 999},
			earlier:  &Units{Input: 7, Output: 3},
			want:     &Units{Input: 7, Output: 3},
		},
		{
			name:     "a gateway the Console does not manage records nothing",
			managed:  "false",
			semantic: "openai",
			usage:    &dto.Usage{PromptTokens: 10, CompletionTokens: 5},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ESSERA_MANAGED", tc.managed)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.earlier != nil {
				Record(c, *tc.earlier)
			}

			Settled(c, tc.usage, tc.semantic)

			units, recorded := Recorded(c)
			if tc.want == nil {
				assert.False(t, recorded)
				return
			}
			require.True(t, recorded)
			assert.Equal(t, *tc.want, units)
		})
	}
}
