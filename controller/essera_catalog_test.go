package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestTheWebsiteReadsTheGuestCatalogByNameOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := snapshot.Current()
	t.Cleanup(func() { snapshot.Activate(previous) })
	engine := gin.New()
	engine.GET("/api/essera/catalog", EsseraCatalog)
	read := func(origin string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/essera/catalog", nil)
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder
	}

	snapshot.Activate(nil)
	down := read("https://esseratech.com")
	assert.Equal(t, http.StatusServiceUnavailable, down.Code)
	assert.Equal(t, "no-store", down.Header().Get("Cache-Control"))

	snapshot.Activate(snapshot.NewView(4, snapshottest.WithBedrockKeys(snapshottest.Sample())))
	site := read("https://esseratech.com")
	assert.Equal(t, http.StatusOK, site.Code)
	assert.Equal(t, "https://esseratech.com", site.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, site.Header().Get("Access-Control-Allow-Credentials"), "the site never sends a visitor's cookies")
	assert.Equal(t, "public, max-age=300", site.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{"success":true,"data":[
		{"name":"Acme 1","kind":"text"},
		{"name":"Claude Sonnet","kind":"text"},
		{"name":"GPT-4o","kind":"text"}]}`, site.Body.String(),
		"the active models once each, by name: no key, provider, price or disabled model")
	assert.NotContains(t, site.Body.String(), snapshottest.BedrockClaudeKey)

	assert.Equal(t, "https://www.esseratech.com", read("https://www.esseratech.com").Header().Get("Access-Control-Allow-Origin"))
	other := read("https://elsewhere.example")
	assert.Equal(t, http.StatusOK, other.Code, "anyone may read it; only the site's pages may from a browser")
	assert.Empty(t, other.Header().Get("Access-Control-Allow-Origin"))
}
