package middleware

import (
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionsAndChangesLeaveTheSignInAttemptsAlone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enabled, number := common.CriticalRateLimitEnable, common.CriticalRateLimitNum
	t.Cleanup(func() { common.CriticalRateLimitEnable, common.CriticalRateLimitNum = enabled, number })
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum = true, 2

	for _, redis := range []bool{true, false} {
		if redis {
			useRateLimitMiniRedis(t)
		} else {
			common.RedisEnabled = false
		}
		router := gin.New()
		require.NoError(t, router.SetTrustedProxies(nil))
		done := func(c *gin.Context) { c.Status(http.StatusNoContent) }
		person := func(id int) gin.HandlerFunc { return func(c *gin.Context) { c.Set("id", id) } }
		router.GET("/refresh", EsseraSessionRateLimit(), done)
		router.GET("/change/1", person(1), EsseraChangeRateLimit(), done)
		router.GET("/change/2", person(2), EsseraChangeRateLimit(), done)
		router.GET("/sign-in", EsseraSignInRateLimit(), done)
		router.GET("/critical", CriticalRateLimit(), done)
		ask := func(path string) int {
			return performRateLimitRequest(router, path, "192.0.2.91:12345").Code
		}

		for range esseraSessionRateLimit {
			require.Equal(t, http.StatusNoContent, ask("/refresh"))
		}
		assert.Equal(t, http.StatusTooManyRequests, ask("/refresh"))
		for range esseraChangeRateLimit {
			require.Equal(t, http.StatusNoContent, ask("/change/1"))
		}
		assert.Equal(t, http.StatusTooManyRequests, ask("/change/1"))
		assert.Equal(t, http.StatusNoContent, ask("/change/2"), "counted per person, not per address")

		for range esseraSignInRateLimit {
			require.Equal(t, http.StatusNoContent, ask("/sign-in"))
		}
		assert.Equal(t, http.StatusTooManyRequests, ask("/sign-in"), "signing in keeps its own limit")
		assert.Equal(t, http.StatusNoContent, ask("/critical"), "none of it counts here")
	}
}
