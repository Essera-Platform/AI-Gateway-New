package bridge

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/essera/configsync"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/model"
)

// TestResult is how one provider answered the Gateway's test request.
type TestResult struct {
	Succeeded bool
	Latency   time.Duration
	Message   string
}

// RunChannelTest calls a provider through its channel with a minimal chat request of the
// service user to testModel; the controller package sets it (new-api's channel test lives there).
var RunChannelTest func(ctx context.Context, channel *model.Channel, testModel string) TestResult

// TestProvider calls the provider the Console names with its configured key (M02-C07).
func TestProvider(ctx context.Context, providerKey string) TestResult {
	var channel model.Channel
	if err := model.DB.Where("tag = ?", configsync.TagPrefix+providerKey).First(&channel).Error; err != nil {
		return TestResult{Message: "The Gateway has no such provider; its configuration may not have arrived yet."}
	}
	if RunChannelTest == nil {
		return TestResult{Message: "The Gateway cannot run tests."}
	}
	testCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return RunChannelTest(testCtx, &channel, ConnectionTestModel(snapshot.Current(), providerKey))
}

// ConnectionTestModel is the model a connection test sends its chat request to: an active text
// model of the provider, Amazon's own first on Bedrock, since they need no Marketplace
// agreement. new-api would take the channel's first model, which may take no chat request
// (a speech or embedding model). Empty when the provider has no active text model.
func ConnectionTestModel(view *snapshot.View, providerKey string) string {
	if view == nil || view.Snapshot == nil || view.Snapshot.Providers == nil {
		return ""
	}
	for _, provider := range view.Snapshot.Providers.Providers {
		if provider.Key != providerKey {
			continue
		}
		chosen := ""
		for _, m := range provider.Models {
			if m.Status != snapshot.StatusActive || m.Modality != "text" {
				continue
			}
			if strings.HasPrefix(m.Key, "amazon.") {
				return m.Key
			}
			if chosen == "" {
				chosen = m.Key
			}
		}
		return chosen
	}
	return ""
}

// ListChannelModels asks a provider which models its key may call, through the channel's own
// key; the controller package sets it (new-api's upstream model list lives there).
var ListChannelModels func(channel *model.Channel) ([]string, error)

// ProviderModels lists the models the provider the Console names offers our key, for the
// Console's model sync of a provider it cannot read itself (OpenAI, Anthropic). ok is false
// when the Gateway has no such provider.
func ProviderModels(providerKey string) (models []string, ok bool, err error) {
	var channel model.Channel
	if err := model.DB.Where("tag = ?", configsync.TagPrefix+providerKey).First(&channel).Error; err != nil {
		return nil, false, nil
	}
	if ListChannelModels == nil {
		return nil, true, errors.New("the Gateway cannot list a provider's models")
	}
	models, err = ListChannelModels(&channel)
	return models, true, err
}
