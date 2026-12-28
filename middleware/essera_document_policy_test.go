package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestThePagesOfAManagedGatewayRunOnlyItsOwnScripts(t *testing.T) {
	document := []byte(`<script>boot()</script><script defer src="https://elsewhere.example/a.js"></script>`)
	policyOf := func() string {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		EsseraDocumentPolicy(document)(c)
		return recorder.Header().Get("Content-Security-Policy")
	}
	t.Setenv("ESSERA_MANAGED", "true")
	policy := policyOf()
	assert.Contains(t, policy, "script-src 'self' 'sha256-MeZS89WlF0u+o0hCvHTBt4q1WHU+U+sJKgbdRUc36mY=';")
	assert.NotContains(t, policy, "elsewhere.example")
	assert.Contains(t, policy, "frame-ancestors 'none'")

	t.Setenv("ESSERA_MANAGED", "false")
	assert.Empty(t, policyOf(), "new-api's own pages are left as they are")
}
