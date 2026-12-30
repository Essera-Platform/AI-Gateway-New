package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/stretchr/testify/require"
)

// azureStandIn sells four models; statuses holds the answer to a request without input, 404
// DeploymentNotFound for the rest.
func azureStandIn(t *testing.T, statuses map[string]int) string {
	t.Helper()
	service.InitHttpClient()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := "api-key"
		if r.URL.Path == "/anthropic/v1/messages" {
			header = "x-api-key"
		}
		if r.Header.Get(header) != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/openai/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-mini"},{"id":"gpt-4.1"},{"id":"claude-opus-5"},{"id":"claude-haiku-4-5"}]}`))
		case "/openai/v1/chat/completions", "/anthropic/v1/messages":
			var asked map[string]any
			if json.NewDecoder(r.Body).Decode(&asked) != nil || len(asked) != 1 {
				w.WriteHeader(http.StatusOK) // a probe that carries input would be billed
				return
			}
			if status, ok := statuses[asked["model"].(string)]; ok {
				w.WriteHeader(status)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"DeploymentNotFound"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestAzureListsOnlyDeployedModels(t *testing.T) {
	base := azureStandIn(t, map[string]int{"gpt-5-mini": 400, "claude-opus-5": 400})

	openai, err := fetchAzureDeployedModelIDs(&model.Channel{Type: constant.ChannelTypeAzure, Key: "test-key"}, base)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5-mini"}, openai)

	claude, err := fetchAzureDeployedModelIDs(&model.Channel{Type: constant.ChannelTypeAnthropic, Key: "test-key"}, base+"/anthropic")
	require.NoError(t, err)
	require.Equal(t, []string{"claude-opus-5"}, claude)
}

func TestAzureUnsettledAnswerIsNotAnEmptyList(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 404} {
		base := azureStandIn(t, map[string]int{"gpt-5-mini": 400, "gpt-4.1": status})
		_, err := fetchAzureDeployedModelIDs(&model.Channel{Type: constant.ChannelTypeAzure, Key: "test-key"}, base)
		require.ErrorContains(t, err, "status code", status)
	}
	_, err := fetchAzureDeployedModelIDs(&model.Channel{Type: constant.ChannelTypeAzure, Key: "refused"}, azureStandIn(t, nil))
	require.ErrorContains(t, err, "401")
}
