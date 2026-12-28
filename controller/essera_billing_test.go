// Essera's tests of the Billing page: only the customer's admin sees it, and changes need the
// admin to have proved themselves within 15 minutes.
package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/snapshot/snapshottest"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const billingWebhook = "/api/essera/billing/webhook"

// billingCall is a request of userID's browser session sid.
func billingCall(t *testing.T, userID int, sid, method, path, body string, cookies ...*http.Cookie) (pageResponse, []*http.Cookie) {
	t.Helper()
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("id", userID)
		c.Set("session_id", sid)
	})
	engine.GET("/api/essera/billing", EsseraBilling)
	engine.GET("/api/essera/billing/entries", EsseraBillingEntries)
	engine.GET(billingWebhook, EsseraFundsWebhook)
	engine.PUT(billingWebhook, EsseraSetFundsWebhook)
	engine.POST(billingWebhook+"/signing-key", EsseraRenewFundsWebhookKey)
	engine.DELETE(billingWebhook, EsseraRemoveFundsWebhook)
	engine.POST("/api/essera/confirm", EsseraConfirm)
	engine.POST("/api/essera/confirm/continue", EsseraConfirmContinue)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	response := pageResponse{status: recorder.Code, raw: recorder.Body.String()}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
	return response, recorder.Result().Cookies()
}

func signedInAt(t *testing.T, sid string, at time.Time) {
	t.Helper()
	require.NoError(t, model.DB.Model(&records.CognitoSession{}).Where("session_id = ?", sid).Update("signed_in_at", at.UTC()).Error)
}

func TestOnlyTheCustomersAdminSeesItsFunds(t *testing.T) {
	console, users := consolePages(t)
	console.on("GET /internal/v1/billing", http.StatusOK, `{"arrangement":"prepaid","wallet":{"currency":"USD","balance":"20.500000",
		"overdraft":"0","available":"20.500000","cycle_total":"100","cycle_started_at":"2026-12-04T15:05:00Z","used_percent":79,"used_up":false,
		"steps":[]},"payment_reference":"ESS-7KQ4MZ","payment_instructions":"Pay by bank.","warned_email":"owner@acme.example","webhooks_available":true}`)
	console.on("GET /internal/v1/billing/entries", http.StatusOK, `{"data":[{"id":"e1","kind":"top_up","amount":"100","currency":"USD",
		"created_at":"2026-12-04T15:05:00Z"}],"total":31,"page":2,"page_size":10}`)
	admin, user := users[snapshottest.AdminSub], users[snapshottest.UserSub]

	for _, path := range []string{"", "/entries", "/webhook"} {
		refused, _ := billingCall(t, user, "", http.MethodGet, "/api/essera/billing"+path, "")
		assert.Equal(t, http.StatusForbidden, refused.status, path)
	}
	assert.Zero(t, console.callCount(), "an end user's request never reaches the Console")

	shown, _ := billingCall(t, admin, "", http.MethodGet, "/api/essera/billing", "")
	require.True(t, shown.Success, shown.raw)
	assert.Equal(t, "20.500000", shown.Data["wallet"].(map[string]any)["available"])
	assert.Equal(t, snapshottest.AdminPersonID, console.lastCall(t).person)

	entries, _ := billingCall(t, admin, "", http.MethodGet, "/api/essera/billing/entries?p=2&page_size=10", "")
	require.True(t, entries.Success, entries.raw)
	assert.EqualValues(t, 31, entries.Data["total"])
	assert.Len(t, entries.Data["items"], 1)
	assert.Contains(t, console.lastCall(t).query, "page=2")
}

func TestAPageTheConsoleCannotServeSaysTheDataIsUnavailable(t *testing.T) {
	console, users := consolePages(t)
	admin := users[snapshottest.AdminSub]
	for _, path := range []string{"", "/entries", "/webhook"} {
		console.on("GET /internal/v1/billing"+path, http.StatusNotFound, `{"detail":"Not Found"}`)
		answer, _ := billingCall(t, admin, "", http.MethodGet, "/api/essera/billing"+path, "")
		assert.False(t, answer.Success, path)
		assert.Contains(t, answer.raw, "Data is temporarily unavailable", path)
	}
}

func TestABillingChangeNeedsAFreshProofOfIdentity(t *testing.T) {
	console, users := consolePages(t)
	console.on("PUT /internal/v1/funds-webhook", http.StatusOK, `{"url":"https://hooks.acme.example/","signing_key":"whsec_1"}`)
	console.on("POST /internal/v1/funds-webhook/signing-key", http.StatusOK, `{"url":"https://hooks.acme.example/","signing_key":"whsec_2"}`)
	console.on("DELETE /internal/v1/funds-webhook", http.StatusNoContent, "")
	signedIn := signInWithCode(t, "owner@acme.example")
	require.True(t, signedIn.Success, signedIn.recorder.Body.String())
	sid, admin := signedIn.Data.Session.SID, users[snapshottest.AdminSub]
	const set = `{"url":"https://hooks.acme.example/"}`

	fresh, _ := billingCall(t, admin, sid, http.MethodPut, billingWebhook, set)
	require.True(t, fresh.Success, "just signed in: %s", fresh.raw)
	assert.Equal(t, "whsec_1", fresh.Data["signing_key"])

	signedInAt(t, sid, time.Now().Add(-16*time.Minute))
	calls := console.callCount()
	for _, change := range []struct{ method, path string }{
		{http.MethodPut, billingWebhook}, {http.MethodPost, billingWebhook + "/signing-key"}, {http.MethodDelete, billingWebhook},
	} {
		stale, _ := billingCall(t, admin, sid, change.method, change.path, set)
		assert.Equal(t, http.StatusForbidden, stale.status, change.path)
		assert.Contains(t, stale.raw, esseraConfirmCode)
		without, _ := billingCall(t, admin, "", change.method, change.path, set)
		assert.Contains(t, without.raw, esseraConfirmCode, "a request without a browser session")
	}
	assert.Equal(t, calls, console.callCount(), "nothing was changed")

	asked, cookies := billingCall(t, admin, sid, http.MethodPost, "/api/essera/confirm", `{}`)
	require.Equal(t, "code", asked.Data["next"], asked.raw)
	wrong, _ := billingCall(t, admin, sid, http.MethodPost, "/api/essera/confirm/continue", `{"code":"000000"}`, cookies...)
	assert.Equal(t, http.StatusBadRequest, wrong.status, "not 401: the session stands")
	stale, _ := billingCall(t, admin, sid, http.MethodPut, billingWebhook, set)
	assert.Contains(t, stale.raw, esseraConfirmCode)

	before := storedRefreshToken(t, sid)
	_, cookies = billingCall(t, admin, sid, http.MethodPost, "/api/essera/confirm", `{}`)
	right, _ := billingCall(t, admin, sid, http.MethodPost, "/api/essera/confirm/continue", `{"code":"`+goodCode+`"}`, cookies...)
	require.True(t, right.Success, right.raw)
	assert.NotContains(t, right.raw, "access_token", "it opens no new session")
	assert.NotEqual(t, before, storedRefreshToken(t, sid), "the session goes on with the new Cognito sign-in")
	renewed, _ := billingCall(t, admin, sid, http.MethodPost, billingWebhook+"/signing-key", "")
	assert.Equal(t, "whsec_2", renewed.Data["signing_key"], renewed.raw)
	removed, _ := billingCall(t, admin, sid, http.MethodDelete, billingWebhook, "")
	assert.True(t, removed.Success, removed.raw)
}

func TestAnotherPersonsCodeConfirmsNothing(t *testing.T) {
	_, users := consolePages(t)
	owner := signInWithCode(t, "owner@acme.example")
	sid := owner.Data.Session.SID
	signedInAt(t, sid, time.Now().Add(-time.Hour))
	other := call(t, "/api/essera/sign-in", `{"email":"user-1@acme.example"}`)
	flow := *other.cookie(esseraSignInCookie)
	flow.Name = esseraConfirmCookie

	refused, _ := billingCall(t, users[snapshottest.AdminSub], sid, http.MethodPost, "/api/essera/confirm/continue", `{"code":"`+goodCode+`"}`, &flow)

	assert.Equal(t, http.StatusBadRequest, refused.status, refused.raw)
	stale, _ := billingCall(t, users[snapshottest.AdminSub], sid, http.MethodPut, billingWebhook, `{"url":"https://hooks.acme.example/"}`)
	assert.Contains(t, stale.raw, esseraConfirmCode)
}

func TestAWebhookAddressMustBeHTTPS(t *testing.T) {
	console, users := consolePages(t)
	sid := signInWithCode(t, "owner@acme.example").Data.Session.SID
	calls := console.callCount()
	for _, body := range []string{`{}`, `{"url":"http://hooks.acme.example/"}`, `{"url":"javascript:alert(1)"}`, `nonsense`} {
		refused, _ := billingCall(t, users[snapshottest.AdminSub], sid, http.MethodPut, billingWebhook, body)
		assert.Equal(t, http.StatusBadRequest, refused.status, body)
	}
	assert.Equal(t, calls, console.callCount())
}
