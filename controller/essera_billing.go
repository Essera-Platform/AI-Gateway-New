package controller

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/consoleapi"
	"github.com/QuantumNous/new-api/essera/identity"
	"github.com/gin-gonic/gin"
)

const (
	// esseraConfirmCookie holds the opaque id of a confirmation between its two steps.
	esseraConfirmCookie = "essera_confirm"
	esseraConfirmPath   = "/api/essera/confirm"
	// esseraConfirmCode tells the page to ask the person to prove themselves, then try again.
	esseraConfirmCode = "ESSERA_CONFIRM_SIGN_IN"
)

var billingRefusals = map[int]string{
	http.StatusForbidden:           "Only an admin can do this.",
	http.StatusNotFound:            "There is no webhook to change.",
	http.StatusConflict:            "Webhooks are not available for this account.",
	http.StatusBadRequest:          "Enter an https address on the public internet.",
	http.StatusUnprocessableEntity: "Enter an https address on the public internet.",
}

func writeBillingError(c *gin.Context, err error) {
	var refused *consoleapi.Refused
	if !errors.As(err, &refused) {
		writeConsoleError(c, err)
		return
	}
	message, ok := billingRefusals[refused.Status]
	if !ok {
		message = "The Console refused this request."
	}
	common.ApiErrorStatus(c, refused.Status, common.NewMessage(message))
}

// writeBillingReadError answers for a page that only reads: whatever but the reader's own rights
// stopped the Console is no fault of theirs, so the page says the data is unavailable.
func writeBillingReadError(c *gin.Context, err error) {
	var refused *consoleapi.Refused
	if errors.As(err, &refused) && refused.Status != http.StatusForbidden {
		err = consoleapi.ErrUnavailable
	}
	writeConsoleError(c, err)
}

// EsseraBilling is the customer's funds and how to top them up, for its admin.
func EsseraBilling(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	billing, err := consoleapi.GetBilling(c.Request.Context(), admin.ID)
	if err != nil {
		writeBillingReadError(c, err)
		return
	}
	common.ApiSuccess(c, billing)
}

func EsseraBillingEntries(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	paging := common.GetPageQuery(c)
	entries, err := consoleapi.GetBillingEntries(c.Request.Context(), admin.ID, paging.GetPage(), paging.GetPageSize())
	if err != nil {
		writeBillingReadError(c, err)
		return
	}
	paging.SetTotal(entries.Total)
	paging.SetItems(entries.Data)
	common.ApiSuccess(c, paging)
}

func EsseraFundsWebhook(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	webhook, err := consoleapi.GetFundsWebhook(c.Request.Context(), admin.ID)
	if err != nil {
		writeBillingReadError(c, err)
		return
	}
	common.ApiSuccess(c, webhook)
}

// esseraConfirmedAdmin is the admin who proved themselves lately enough to change the
// customer's billing; anyone else is refused, the admin with the code the page confirms on.
func esseraConfirmedAdmin(c *gin.Context) (adminID string, ok bool) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return "", false
	}
	confirmed, err := identity.Confirmed(c.GetString("session_id"), c.GetInt("id"), time.Now())
	if err != nil {
		common.ApiError(c, err)
		return "", false
	}
	if !confirmed {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Confirm it is you to change billing settings."), gin.H{"code": esseraConfirmCode})
		return "", false
	}
	return admin.ID, true
}

func EsseraSetFundsWebhook(c *gin.Context) {
	adminID, ok := esseraConfirmedAdmin(c)
	if !ok {
		return
	}
	var request struct {
		URL string `json:"url"`
	}
	address := ""
	if common.DecodeJson(c.Request.Body, &request) == nil {
		address = strings.TrimSpace(request.URL)
	}
	if !strings.HasPrefix(address, "https://") || len(address) > 500 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage(billingRefusals[http.StatusBadRequest]))
		return
	}
	set, err := consoleapi.SetFundsWebhook(c.Request.Context(), adminID, address)
	if err != nil {
		writeBillingError(c, err)
		return
	}
	common.ApiSuccess(c, set)
}

func EsseraRenewFundsWebhookKey(c *gin.Context) {
	adminID, ok := esseraConfirmedAdmin(c)
	if !ok {
		return
	}
	set, err := consoleapi.RenewFundsWebhookKey(c.Request.Context(), adminID)
	if err != nil {
		writeBillingError(c, err)
		return
	}
	common.ApiSuccess(c, set)
}

func EsseraRemoveFundsWebhook(c *gin.Context) {
	adminID, ok := esseraConfirmedAdmin(c)
	if !ok {
		return
	}
	if err := consoleapi.RemoveFundsWebhook(c.Request.Context(), adminID); err != nil {
		writeBillingError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"removed": true})
}

// EsseraConfirm asks the signed-in person to prove themselves again: a code to their own email,
// or their password. The email is the session's person's, never the request's.
func EsseraConfirm(c *gin.Context) {
	person, handled := esseraPagePerson(c)
	if handled && person == nil {
		return
	}
	if !handled || c.GetString("session_id") == "" {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("This account cannot sign in to the Essera gateway."))
		return
	}
	var request struct {
		Password string `json:"password"`
	}
	_ = common.DecodeJson(c.Request.Body, &request)
	outcome, err := identity.Start(c.Request.Context(), person.Email, request.Password, c.ClientIP(), time.Now())
	writeEsseraConfirm(c, outcome, err)
}

func EsseraConfirmContinue(c *gin.Context) {
	var request struct {
		Code string `json:"code"`
	}
	_ = common.DecodeJson(c.Request.Body, &request)
	flow, _ := c.Cookie(esseraConfirmCookie)
	outcome, err := identity.Continue(c.Request.Context(), flow, request.Code, c.ClientIP(), time.Now())
	writeEsseraConfirm(c, outcome, err)
}

func writeEsseraConfirm(c *gin.Context, outcome *identity.Outcome, err error) {
	setAuthNoStore(c)
	if err == nil && outcome.User == nil {
		if outcome.Next == identity.NextCode {
			setEsseraStepCookie(c, esseraConfirmCookie, esseraConfirmPath, outcome.Flow, int(identity.FlowTTL/time.Second))
			common.ApiSuccess(c, gin.H{"next": outcome.Next, "expires_in": int(identity.FlowTTL / time.Second)})
			return
		}
		err = identity.ErrSignInFailed // a person already signed in has no first password to set
	}
	if err == nil {
		err = identity.Confirm(c.Request.Context(), c.GetString("session_id"), c.GetInt("id"), outcome, time.Now())
	}
	setEsseraStepCookie(c, esseraConfirmCookie, esseraConfirmPath, "", -1)
	if err != nil {
		status, answer := esseraSignInRefusal(err)
		// Not 401: the session itself stands, and the page must not take it for ended.
		if status == http.StatusUnauthorized {
			status = http.StatusBadRequest
		}
		common.ApiErrorStatus(c, status, common.NewMessage(answer.Error()))
		return
	}
	common.ApiSuccess(c, gin.H{"confirmed": true})
}
