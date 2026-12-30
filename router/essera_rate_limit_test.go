// Essera's test of the real routes: neither reloading pages nor showing API keys uses up the
// attempts to sign in.
package router

import (
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReloadingPagesNeverLocksSignInOut(t *testing.T) {
	enabled, number := common.CriticalRateLimitEnable, common.CriticalRateLimitNum
	global := common.GlobalApiRateLimitEnable
	t.Cleanup(func() {
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum = enabled, number
		common.GlobalApiRateLimitEnable = global
	})
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum = true, 3
	common.GlobalApiRateLimitEnable = false
	person, _, guest := managedGateway(t)

	for range 10 {
		require.NotEqual(t, http.StatusTooManyRequests,
			guest.call(http.MethodPost, "/api/user/auth/refresh", "").Code)
		require.NotEqual(t, http.StatusTooManyRequests,
			person.call(http.MethodPost, "/api/essera/categories", `{}`).Code)
		require.NotEqual(t, http.StatusTooManyRequests,
			person.call(http.MethodPost, "/api/token/1/key", "").Code)
	}
	signIn := func() int { return guest.call(http.MethodPost, "/api/essera/sign-in", `{}`).Code }
	for range 300 {
		require.NotEqual(t, http.StatusTooManyRequests, signIn())
	}
	assert.Equal(t, http.StatusTooManyRequests, signIn(), "signing in itself stays limited")
}
