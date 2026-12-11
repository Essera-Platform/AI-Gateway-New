package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/essera/configsync"
	"github.com/QuantumNous/new-api/essera/probes"
	"github.com/QuantumNous/new-api/essera/records/recordstest"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/essera/stats"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTelemetryAggregatesWhatEveryNodeRecorded(t *testing.T) {
	recordstest.UseDatabase(t)
	now := time.Now()
	for range 9 {
		stats.Request(now, "openai", "gpt-4o", "succeeded", 200, 800*time.Millisecond, 0)
	}
	stats.Request(now, "openai", "gpt-4o", "timeout", 504, 30*time.Second, 2)
	stats.Request(now.Add(-3*time.Hour), "openai", "gpt-4o", "succeeded", 200, 100*time.Millisecond, 0)
	stats.Denial(now, "country", 403)
	stats.ProviderError(now, "openai", "gpt-4o", 504, "upstream timeout")
	require.NoError(t, stats.Flush())
	stats.Request(now, "openai", "gpt-4o", "succeeded", 200, 800*time.Millisecond, 0)
	require.NoError(t, stats.Flush(), "a second flush adds to the same bucket")

	telemetry, err := CurrentTelemetry(now)

	require.NoError(t, err)
	hour := telemetry.Windows["1h"]
	assert.Equal(t, int64(11), hour.Requests)
	assert.Equal(t, int64(10), hour.Succeeded)
	assert.Equal(t, int64(1), hour.Failed)
	assert.Equal(t, map[string]int64{"200": 10, "504": 1, "403": 1}, hour.HTTPStatus, "denials count in the status distribution")
	assert.Equal(t, map[string]int64{"country": 1}, hour.Denials)
	require.Len(t, hour.Providers, 1)
	provider := hour.Providers[0]
	assert.Equal(t, "openai", provider.Key)
	assert.InDelta(t, 90.9, *provider.AvailabilityPercent, 0.1)
	assert.Equal(t, int64(2), provider.Retries)
	assert.Equal(t, int64(1), provider.Timeouts)
	assert.Equal(t, int64(1000), *provider.Latency.P50, "800 ms falls in the 1000 ms bucket")
	assert.Equal(t, int64(32000), *provider.Latency.P99)
	assert.Equal(t, int64(12), telemetry.Windows["24h"].Requests, "the older request is in the day")
	require.Len(t, telemetry.RecentErrors, 1)
	assert.Equal(t, "upstream timeout", telemetry.RecentErrors[0].Message)
}

func TestARequestTheCustomerMadeMalformedIsNoFailureOfTheProvider(t *testing.T) {
	recordstest.UseDatabase(t)
	now := time.Now()
	for range 3 {
		stats.Request(now, "openai", "gpt-6-sol", "succeeded", 200, time.Second, 0)
	}
	stats.Request(now, "openai", "gpt-6-sol", "failed", 400, 100*time.Millisecond, 0)
	stats.Request(now, "openai", "gpt-6-sol", "failed", 422, 100*time.Millisecond, 0)
	stats.Request(now, "openai", "gpt-6-sol", "failed", 502, time.Second, 0)
	require.NoError(t, stats.Flush())

	telemetry, err := CurrentTelemetry(now)

	require.NoError(t, err)
	hour := telemetry.Windows["1h"]
	assert.Equal(t, int64(6), hour.Requests, "every request is still counted")
	assert.Equal(t, int64(1), hour.Failed, "only the provider's 502")
	require.Len(t, hour.Providers, 1)
	assert.InDelta(t, 75.0, *hour.Providers[0].AvailabilityPercent, 0.1, "3 of the 4 requests the provider could have served")
}

func TestStatus(t *testing.T) {
	view := snapshottest.View()
	ok := []configsync.ProviderState{{Key: "openai", Status: configsync.ProviderOK}, {Key: "old", Status: configsync.ProviderDisabled}}
	assert.Equal(t, "unavailable", status(nil, ok, nil))
	assert.Equal(t, "operational", status(view, ok, nil))
	assert.Equal(t, "degraded", status(view, append(ok, configsync.ProviderState{Key: "b", Status: configsync.ProviderAutoDisabled}), nil))
	assert.Equal(t, "degraded", status(view, ok, []configsync.ApplyError{{Version: 8}}), "a newer version failed to apply")
	assert.Equal(t, "operational", status(view, ok, []configsync.ApplyError{{Version: 6}}), "an older failure was superseded")
	view.Snapshot.Gateway.MaintenanceStatus = snapshot.MaintenanceActive
	assert.Equal(t, "maintenance", status(view, ok, nil))
}

func TestStateNamesTheActiveVersionAndNodes(t *testing.T) {
	recordstest.UseDatabase(t, &model.SystemInstance{})
	now := time.Now()
	require.NoError(t, model.DB.Create(&model.SystemInstance{NodeName: "node-a", LastSeenAt: now.Unix()}).Error)
	require.NoError(t, model.DB.Create(&model.SystemInstance{NodeName: "gone", LastSeenAt: now.Add(-time.Hour).Unix()}).Error)
	snapshot.Activate(snapshottest.View())
	t.Cleanup(func() { snapshot.Activate(nil) })

	state := CurrentState(now, 3)

	assert.Equal(t, "operational", state.Status)
	require.NotNil(t, state.ActiveConfigurationVersion)
	assert.Equal(t, int64(7), *state.ActiveConfigurationVersion)
	require.Len(t, state.Nodes, 1)
	assert.Equal(t, "node-a", state.Nodes[0].Name)
	assert.Equal(t, int64(3), state.UsageBacklog)
	assert.Equal(t, 1, state.Schema)
}

func TestTrafficAnswersTheAskedWindow(t *testing.T) {
	recordstest.UseDatabase(t)
	now := time.Now()
	stats.Request(now, "openai", "gpt-4o", "succeeded", 200, 800*time.Millisecond, 1)
	stats.Request(now.Add(-3*time.Hour), "openai", "gpt-4o", "failed", 502, 100*time.Millisecond, 0)
	require.NoError(t, stats.Flush())

	ask := func(query string) (int, map[string]any) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/traffic"+query, nil)
		traffic(c)
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}

	code, body := ask("?window=1h")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "1h", body["window"])
	hour := body["traffic"].(map[string]any)
	assert.EqualValues(t, 1, hour["requests"])
	assert.Equal(t, map[string]any{"200": float64(1)}, hour["http_status"])
	provider := hour["providers"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 1, provider["retries"])

	code, body = ask("")
	require.Equal(t, http.StatusOK, code)
	assert.EqualValues(t, 2, body["traffic"].(map[string]any)["requests"], "a day by default")

	code, _ = ask("?window=30d")
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestTheStateCarriesTheTasksLimitsOnECS(t *testing.T) {
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Limits": {"CPU": 0.5, "Memory": 1024}}`))
	}))
	t.Cleanup(metadata.Close)
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", metadata.URL)
	limitsOnce, limits = sync.Once{}, taskLimits{}
	t.Cleanup(func() { limitsOnce, limits = sync.Once{}, taskLimits{} })
	recordstest.UseDatabase(t, &model.SystemInstance{})

	state := CurrentState(time.Now(), 0)

	require.NotNil(t, state.MemoryLimitMiB)
	assert.Equal(t, 1024.0, *state.MemoryLimitMiB)
	assert.Equal(t, 0.5, *state.CPULimitVCPU)
}

func TestAProbeIsRunOnlyForTheConsole(t *testing.T) {
	t.Setenv("ESSERA_MANAGED", "true")
	engine := gin.New()
	RegisterRoutes(engine)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, Prefix+"/probes", strings.NewReader(`{}`)))
	assert.Equal(t, http.StatusUnauthorized, recorder.Code, "without the Console's signed identity")

	recordstest.UseDatabase(t, &model.Channel{})
	tag := "essera/bedrock"
	require.NoError(t, model.DB.Create(&model.Channel{Name: "bedrock", Key: "k", Tag: &tag}).Error)
	var probed string
	probes.RunChannel = func(_ context.Context, channel *model.Channel, request probes.Request) probes.Result {
		probed = channel.Name + " " + request.Model + " " + request.Modality
		return probes.Result{Succeeded: true, HTTPStatus: http.StatusOK, InputTokens: 1}
	}
	t.Cleanup(func() { probes.RunChannel = nil })
	ask := func(body string) (int, map[string]any) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/probes", strings.NewReader(body))
		runProbe(c)
		var answer map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
		return recorder.Code, answer
	}

	code, answer := ask(`{"provider":"bedrock","model":"titan","modality":"embedding"}`)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, true, answer["succeeded"])
	assert.Equal(t, "bedrock titan embedding", probed)

	code, _ = ask(`{"provider":"bedrock","model":"nova-reel","modality":"video"}`)
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestProviderModelsListWhatTheProviderOffersOurKey(t *testing.T) {
	recordstest.UseDatabase(t, &model.Channel{})
	tag := "essera/anthropic"
	require.NoError(t, model.DB.Create(&model.Channel{Name: "Anthropic", Key: "k", Tag: &tag}).Error)
	ListChannelModels = func(channel *model.Channel) ([]string, error) {
		require.Equal(t, "Anthropic", channel.Name)
		return []string{"claude-opus-5-5", "claude-sonnet-5-5"}, nil
	}
	t.Cleanup(func() { ListChannelModels = nil })
	ask := func(key string) (int, map[string]any) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Params = gin.Params{{Key: "key", Value: key}}
		c.Request = httptest.NewRequest(http.MethodGet, "/providers/"+key+"/models", nil)
		providerModels(c)
		var answer map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
		return recorder.Code, answer
	}

	code, answer := ask("anthropic")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, []any{"claude-opus-5-5", "claude-sonnet-5-5"}, answer["models"])

	code, _ = ask("openai")
	assert.Equal(t, http.StatusNotFound, code, "no channel for a provider the Gateway does not have")

	ListChannelModels = func(*model.Channel) ([]string, error) { return nil, errors.New("401 from the provider") }
	code, answer = ask("anthropic")
	assert.Equal(t, http.StatusBadGateway, code)
	assert.NotContains(t, answer["message"], "401", "the provider's own error stays in the Gateway's log")
}

func TestAConnectionTestAsksAnActiveTextModel(t *testing.T) {
	sample := snapshottest.Sample()
	bedrock := &sample.Providers.Providers[1]
	bedrock.Models = append([]snapshot.ProviderModel{
		{Key: "amazon.nova-2-sonic-v1:0", Modality: "audio", Status: snapshot.StatusActive},
		{Key: "amazon.titan-embed-text-v2:0", Modality: "embedding", Status: snapshot.StatusActive},
		{Key: "amazon.nova-old", Modality: "text", Status: snapshot.StatusDisabled},
	}, bedrock.Models...)
	bedrock.Models = append(bedrock.Models, snapshot.ProviderModel{Key: "amazon.nova-micro-v1:0", Modality: "text", Status: snapshot.StatusActive})
	view := snapshot.NewView(7, sample)

	assert.Equal(t, "amazon.nova-micro-v1:0", ConnectionTestModel(view, "bedrock"), "Amazon's own, no Marketplace agreement")
	assert.Equal(t, "gpt-4o", ConnectionTestModel(view, "openai"))
	assert.Empty(t, ConnectionTestModel(view, "unknown"))
	assert.Empty(t, ConnectionTestModel(nil, "openai"))
}
