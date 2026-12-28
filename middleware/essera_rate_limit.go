// Essera fork: limits of their own for what people do all day, so that it never uses up the
// few attempts CriticalRateLimit leaves an address for signing in.
package middleware

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

const (
	esseraSessionRateLimit = 300
	esseraChangeRateLimit  = 120
)

// EsseraSessionRateLimit limits renewing and ending a session, per IP. Every page load renews
// the session, and one address may be a whole office. The refresh token is random, so a guess is
// hopeless at any rate.
func EsseraSessionRateLimit() func(c *gin.Context) {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	return rateLimitFactory(esseraSessionRateLimit, common.CriticalRateLimitDuration, "ES")
}

// EsseraChangeRateLimit limits an admin's changes to their people and categories, per person.
// Must be used after UserAuth.
func EsseraChangeRateLimit() func(c *gin.Context) {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	return userRateLimitFactory(esseraChangeRateLimit, common.CriticalRateLimitDuration, "EC")
}
