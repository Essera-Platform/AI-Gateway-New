// Essera fork: limits of their own for signing in and for what people do all day, so that none
// of it uses up the few attempts CriticalRateLimit leaves an address.
package middleware

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

const (
	esseraSignInRateLimit  = 300
	esseraSessionRateLimit = 300
	esseraChangeRateLimit  = 120
)

// EsseraSignInRateLimit limits sign-in steps, two to a sign-in, per IP, which may be a whole
// office. What stops guessing is identity.throttle, which also counts them per email.
func EsseraSignInRateLimit() func(c *gin.Context) {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	return rateLimitFactory(esseraSignInRateLimit, common.CriticalRateLimitDuration, "EI")
}

// EsseraSessionRateLimit limits renewing and ending a session, per IP. Every page load renews
// the session, and one address may be a whole office. The refresh token is random, so a guess is
// hopeless at any rate.
func EsseraSessionRateLimit() func(c *gin.Context) {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	return rateLimitFactory(esseraSessionRateLimit, common.CriticalRateLimitDuration, "ES")
}

// EsseraChangeRateLimit limits, per person, an admin's changes to their people and
// categories, and showing one's API keys.
// Must be used after UserAuth.
func EsseraChangeRateLimit() func(c *gin.Context) {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	return userRateLimitFactory(esseraChangeRateLimit, common.CriticalRateLimitDuration, "EC")
}
