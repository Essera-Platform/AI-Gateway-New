package bridge

import (
	"context"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/essera/configsync"
	"github.com/QuantumNous/new-api/model"
)

// TestResult is how one provider answered the Gateway's test request.
type TestResult struct {
	Succeeded bool
	Latency   time.Duration
	Message   string
}

// RunChannelTest calls a provider through its channel with a minimal request of the service
// user; the controller package sets it (new-api's channel test lives there).
var RunChannelTest func(ctx context.Context, channel *model.Channel) TestResult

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
	return RunChannelTest(testCtx, &channel)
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
