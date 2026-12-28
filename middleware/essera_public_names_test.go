package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestAnAnswerOnARelayRouteNamesModelsByTheirPublicNames(t *testing.T) {
	t.Setenv("ESSERA_MANAGED", "true")
	snapshot.Activate(snapshot.NewView(1, snapshottest.WithBedrockKeys(snapshottest.Sample())))
	t.Cleanup(func() { snapshot.Activate(nil) })
	engine := gin.New()
	engine.Use(EsseraPublicNames())
	answer := func(c *gin.Context) {
		c.Header("Content-Length", "41")
		c.String(http.StatusOK, `{"model":"us.anthropic.claude-sonnet"}`+"\n\n\n")
	}
	engine.POST("/v1/chat/completions", RouteTag("relay"), answer)
	engine.GET("/api/channel/1", answer)

	relay := httptest.NewRecorder()
	engine.ServeHTTP(relay, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	assert.Equal(t, `{"model":"claude-sonnet"}`+"\n\n\n", relay.Body.String())
	assert.Empty(t, relay.Header().Get("Content-Length"), "the body is shorter than it was")

	operator := httptest.NewRecorder()
	engine.ServeHTTP(operator, httptest.NewRequest(http.MethodGet, "/api/channel/1", nil))
	assert.Contains(t, operator.Body.String(), "us.anthropic.claude-sonnet", "an operator's page keeps the provider's ids")

	t.Setenv("ESSERA_MANAGED", "false")
	unmanaged := httptest.NewRecorder()
	engine.ServeHTTP(unmanaged, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	assert.Contains(t, unmanaged.Body.String(), "us.anthropic.claude-sonnet")
}
