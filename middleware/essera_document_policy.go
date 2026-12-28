// Essera fork: what the web pages of a managed gateway may load and send to.
package middleware

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/gin-gonic/gin"
)

// frontendErrorCollector is where web/src/lib/observability.ts reports the pages' errors.
const frontendErrorCollector = "https://faro-collector-prod-us-east-3.grafana.net"

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// EsseraDocumentPolicy sets the Content-Security-Policy of the pages of a managed gateway, which
// show a customer its funds: scripts only of the gateway's own origin and the document's own
// inline ones, by hash; nothing may frame the pages. The policy is the document's for as long as
// it is open, whichever page it opened on, so every page has the same.
func EsseraDocumentPolicy(document []byte) gin.HandlerFunc {
	scripts := []string{"'self'"}
	for _, script := range inlineScript.FindAllSubmatch(document, -1) {
		digest := sha256.Sum256(script[1])
		scripts = append(scripts, "'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'")
	}
	policy := strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(scripts, " "),
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob: https:",
		"media-src 'self' data: blob: https:",
		"font-src 'self' data:",
		"connect-src 'self' data: blob: " + frontendErrorCollector,
		"worker-src 'self' blob:",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}, "; ")
	return func(c *gin.Context) {
		if !settings.Managed() {
			return
		}
		c.Header("Content-Security-Policy", policy)
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Header("X-Content-Type-Options", "nosniff")
	}
}
