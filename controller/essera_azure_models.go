package controller

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"golang.org/x/sync/errgroup"
)

const (
	azureProbes       = 16
	azureProbeTimeout = 10 * time.Second
)

// fetchAzureDeployedModelIDs lists the models deployed on an Azure resource. An API key cannot
// list deployments and /openai/v1/models names everything Azure sells, so each of those names is
// asked for with a request that has no input: Azure answers DeploymentNotFound when nothing is
// deployed under the name and rejects the request, at no cost, when something is. A deployment
// named differently from its model is not found.
func fetchAzureDeployedModelIDs(channel *model.Channel, baseURL string) ([]string, error) {
	key, _, apiErr := channel.GetNextEnabledKey()
	if apiErr != nil {
		return nil, fmt.Errorf("failed to get channel key: %w", apiErr)
	}
	key = strings.TrimSpace(key)
	resource := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/anthropic")
	claude := channel.Type == constant.ChannelTypeAnthropic

	headers := http.Header{"Api-Key": {key}}
	body, err := getFetchModelsResponseBody(http.MethodGet, resource+"/openai/v1/models", channel, headers)
	if err != nil {
		return nil, sanitizeFetchModelsError(err, key)
	}
	names, err := parseOpenAIModelIDs(body)
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		return strings.HasPrefix(name, "claude-") != claude
	})

	probeURL := resource + "/openai/v1/chat/completions"
	if claude {
		probeURL = resource + "/anthropic/v1/messages"
		headers = GetClaudeAuthHeader(key)
	}
	setting := channel.GetSetting()
	shared, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
	if err != nil {
		return nil, sanitizeFetchModelsError(err, key)
	}
	client := *shared
	client.Timeout = azureProbeTimeout

	deployed := make([]bool, len(names))
	var probes errgroup.Group
	probes.SetLimit(azureProbes)
	for i, name := range names {
		probes.Go(func() (err error) {
			deployed[i], err = azureDeployed(&client, probeURL, headers, name)
			return err
		})
	}
	if err := probes.Wait(); err != nil {
		return nil, sanitizeFetchModelsError(err, key)
	}
	found := make([]string, 0, len(names))
	for i, name := range names {
		if deployed[i] {
			found = append(found, name)
		}
	}
	return found, nil
}

// azureDeployed is an error on any answer that does not settle the question, so that a refused
// key or a busy resource never reads as "nothing is deployed".
func azureDeployed(client *http.Client, probeURL string, headers http.Header, name string) (bool, error) {
	body, err := common.Marshal(map[string]string{"model": name})
	if err != nil {
		return false, err
	}
	request, err := http.NewRequest(http.MethodPost, probeURL, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	request.Header = headers.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return false, err
	}
	switch response.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return true, nil
	case http.StatusNotFound:
		if bytes.Contains(answer, []byte("DeploymentNotFound")) {
			return false, nil
		}
	}
	return false, fmt.Errorf("status code: %d", response.StatusCode)
}
