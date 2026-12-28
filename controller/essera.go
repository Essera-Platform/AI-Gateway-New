// Essera fork: connects new-api's channel test to the Console's connection tests (M02-C07),
// and new-api's sign-in and token handlers to the Console's people and keys; serves the API's
// OpenAPI document.
package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/essera/apidocs"
	"github.com/QuantumNous/new-api/essera/bootstrap"
	"github.com/QuantumNous/new-api/essera/bridge"
	"github.com/QuantumNous/new-api/essera/identity"
	"github.com/QuantumNous/new-api/essera/keys"
	"github.com/QuantumNous/new-api/essera/metering"
	"github.com/QuantumNous/new-api/essera/policy"
	"github.com/QuantumNous/new-api/essera/probes"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
)

// esseraSignInCookie holds the opaque id of a sign-in between two steps. The Cognito session it
// stands for stays on the server, so the page never holds anything it could replay.
const esseraSignInCookie = "essera_sign_in"

type esseraSignInRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	Code        string `json:"code"`
	NewPassword string `json:"new_password"`
}

// EsseraSignIn starts the sign-in of a person on a managed gateway: their email, and their
// password unless the gateway signs in with emailed codes.
func EsseraSignIn(c *gin.Context) {
	var request esseraSignInRequest
	if !settings.Managed() || common.DecodeJson(c.Request.Body, &request) != nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "message": "Not found"})
		return
	}
	outcome, err := identity.Start(c.Request.Context(), request.Email, request.Password, c.ClientIP(), time.Now())
	writeEsseraSignIn(c, outcome, err)
}

// EsseraSignInContinue answers the step the sign-in waits for: the emailed code, or the new
// password a first sign-in needs.
func EsseraSignInContinue(c *gin.Context) {
	var request esseraSignInRequest
	if !settings.Managed() || common.DecodeJson(c.Request.Body, &request) != nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "message": "Not found"})
		return
	}
	flow, _ := c.Cookie(esseraSignInCookie)
	response := request.Code
	if request.NewPassword != "" {
		response = request.NewPassword
	}
	outcome, err := identity.Continue(c.Request.Context(), flow, response, c.ClientIP(), time.Now())
	writeEsseraSignIn(c, outcome, err)
}

func writeEsseraSignIn(c *gin.Context, outcome *identity.Outcome, err error) {
	setAuthNoStore(c)
	if err != nil {
		setEsseraSignInCookie(c, "", -1)
		status, err := esseraSignInRefusal(err)
		c.JSON(status, gin.H{"success": false, "message": err.Error()})
		return
	}
	if outcome.User == nil {
		setEsseraSignInCookie(c, outcome.Flow, int(identity.FlowTTL/time.Second))
		c.JSON(http.StatusOK, gin.H{"success": outcome.Problem == "", "message": outcome.Problem, "data": gin.H{"next": outcome.Next, "expires_in": int(identity.FlowTTL / time.Second)}})
		return
	}
	setEsseraSignInCookie(c, "", -1)
	c.Set("login_method", identity.LoginMethod)
	if esseraLoginRefused(c, outcome.User) {
		return
	}
	// A person's second factors are Cognito's; new-api's login challenge is not asked.
	bundle, err := service.CreateLoginSessionAtAuthVersion(outcome.User.Id, outcome.User.AuthVersion, identity.LoginMethod, c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		writeAuthSessionError(c, err)
		return
	}
	if err := identity.Bind(bundle.Session.SID, outcome.User.Id, outcome.Sub, outcome.RefreshToken); err != nil {
		_, _ = model.RevokeUserSession(outcome.User.Id, bundle.Session.SID, "essera_sign_in_failed")
		writeAuthSessionError(c, err)
		return
	}
	currentUser, err := model.GetSelfUserById(outcome.User.Id)
	if err != nil {
		writeAuthSessionError(c, err)
		return
	}
	writeLoginResponse(c, currentUser, bundle)
}

// esseraSignInRefusal is the status and the sentence a failed sign-in step is answered with.
func esseraSignInRefusal(err error) (int, error) {
	switch {
	case errors.Is(err, identity.ErrThrottled):
		return http.StatusTooManyRequests, err
	case errors.Is(err, identity.ErrUnavailable):
		return http.StatusServiceUnavailable, err
	case errors.Is(err, identity.ErrStepExpired), errors.Is(err, identity.ErrSignInFailed):
		return http.StatusUnauthorized, err
	}
	common.SysError(common.LogText("essera: sign-in: %s", err.Error()))
	return http.StatusServiceUnavailable, identity.ErrUnavailable
}

func setEsseraSignInCookie(c *gin.Context, value string, maxAge int) {
	setEsseraStepCookie(c, esseraSignInCookie, "/api/essera/sign-in", value, maxAge)
}

func setEsseraStepCookie(c *gin.Context, name, path, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   common.SessionCookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
}

// esseraRefreshRefused renews the Cognito sign-in behind a refreshed session and ends the
// user's sessions when it is over.
func esseraRefreshRefused(c *gin.Context, sessionID string, userID int) bool {
	err := identity.Refresh(c.Request.Context(), sessionID, userID, time.Now())
	if err == nil {
		return false
	}
	if errors.Is(err, identity.ErrSessionEnded) {
		service.ClearRefreshCookie(c)
		writeAuthSessionError(c, service.ErrLoginSessionRevoked)
		return true
	}
	writeAuthSessionError(c, err)
	return true
}

// esseraLoginRefused applies who may start a session on a managed gateway, whatever the path
// that authenticated them, and answers as a wrong password does when they may not.
func esseraLoginRefused(c *gin.Context, user *model.User) bool {
	allowed, err := identity.LoginAllowed(user.Id, user.Role, loginMethodFromContext(c))
	if err != nil {
		writeSecurityOperationError(c, err)
		return true
	}
	if !allowed {
		common.SysLog(common.LogText("essera: %s sign-in refused for user %d from %s", loginMethodFromContext(c), user.Id, c.ClientIP()))
		common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
		return true
	}
	return false
}

// esseraSelfEditRefused refuses, on a managed gateway, anyone's interface language (the gateway
// is English only) and a person's change of their username or a Gateway password: the username
// is their email from the Console, and they sign in through Cognito only. Their sidebar and
// display name stay theirs to change.
func esseraSelfEditRefused(c *gin.Context, requestData map[string]any, passwordRequested bool) bool {
	if !settings.Managed() {
		return false
	}
	if _, setsLanguage := requestData["language"]; setsLanguage {
		// A managed gateway is English only, so nobody keeps another interface language.
		message := "This endpoint is not available on the Essera gateway."
		c.JSON(http.StatusNotFound, gin.H{"success": false, "message": message, "error": gin.H{"code": "essera_not_available", "message": message}})
		return true
	}
	username, renaming := requestData["username"].(string)
	if !passwordRequested && (!renaming || username == "" || username == c.GetString("username")) {
		return false
	}
	person, err := identity.IsPerson(c.GetInt("id"))
	if err != nil {
		common.ApiError(c, err)
		return true
	}
	if !person {
		return false
	}
	c.JSON(http.StatusConflict, gin.H{"success": false, "message": "This is managed in the Essera Operations Console."})
	return true
}

// esseraPersonModels answers a person's own model list on a managed gateway with the models
// relay lets them call (policy.Available); nothing while they are not active. handled is false
// for an operator, whose list stays new-api's.
func esseraPersonModels(c *gin.Context) (handled bool) {
	if !settings.Managed() {
		return false
	}
	userID := c.GetInt("id")
	isPerson, err := identity.IsPerson(userID)
	if err != nil {
		common.ApiError(c, err)
		return true
	}
	if !isPerson {
		return false
	}
	models := esseraAvailableModels(userID)
	if modality := c.Query("modality"); modality != "" {
		models = esseraModelsOfModality(models, modality)
	}
	common.ApiSuccess(c, models)
	return true
}

// esseraModelsOfModality keeps the models the catalog lists with the given modality, so the
// Playground, a chat, offers no embedding model it could not talk to.
func esseraModelsOfModality(models []string, modality string) []string {
	view := snapshot.Current()
	if view == nil {
		return models
	}
	of := map[string]string{}
	for _, provider := range view.Providers() {
		for _, model := range provider.Models {
			of[model.Key] = model.Modality
			of[snapshot.PublicName(model.Key)] = model.Modality
		}
	}
	kept := []string{}
	for _, model := range models {
		if of[model] == modality {
			kept = append(kept, model)
		}
	}
	return kept
}

// esseraAvailableModels are the models relay lets a person call (policy.Available) by their
// public names (snapshot.PublicName), sorted; none while they are not active or for anyone who
// is not a person.
func esseraAvailableModels(userID int) []string {
	models := []string{}
	view := snapshot.Current()
	if person, err := identity.ActivePerson(userID, view); err == nil {
		if caller, failure := identity.Caller(view, person, nil); failure == nil {
			for name := range policy.Available(caller) {
				if snapshot.PublicName(name) == name {
					models = append(models, name)
				}
			}
			slices.Sort(models)
		}
	}
	return models
}

// EsseraOpenAPI serves the OpenAPI document of the customer API to a signed-in user: the
// address people call the Gateway at, and examples with models the reader may call.
func EsseraOpenAPI(c *gin.Context) {
	address := settings.ServerAddress(system_setting.ServerAddress)
	if address == "" {
		address = "https://" + c.Request.Host
	}
	var available []string
	if settings.Managed() {
		available = esseraAvailableModels(c.GetInt("id"))
	}
	spec, err := apidocs.Spec(address, available, c.Query("lang"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Data(http.StatusOK, "application/json; charset=utf-8", spec)
}

// addEsseraKey creates a person's key on a managed gateway. The key is in this answer and
// nowhere else.
func addEsseraKey(c *gin.Context, name, categoryID string, expiredTime int64, params model.AuditFields) {
	created, err := keys.Create(c.Request.Context(), c.GetInt("id"), name, categoryID, expiredTime, time.Now())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	params["id"], params["key_id"] = created.TokenID, created.KeyID
	if created.CategoryID != nil {
		params["category_id"] = *created.CategoryID
	}
	common.SetContextKey(c, constant.ContextKeyTokenAuditSucceeded, true)
	setAuthNoStore(c)
	common.ApiSuccess(c, created)
}

func setKeyCategories(tokens []*tokenResponse) {
	ids := make([]int, 0, len(tokens))
	for _, token := range tokens {
		ids = append(ids, token.Id)
	}
	var rows []records.Key
	if len(ids) == 0 || model.DB.Select("token_id, category_id").Where("token_id IN ? AND category_id IS NOT NULL", ids).Find(&rows).Error != nil {
		return
	}
	categories := make(map[int]*string, len(rows))
	for _, row := range rows {
		categories[row.TokenID] = row.CategoryID
	}
	for _, token := range tokens {
		token.CategoryID = categories[token.Id]
	}
}

func init() {
	bridge.RunChannelTest = runEsseraChannelTest
	bridge.ListChannelModels = fetchChannelUpstreamModelIDs
	probes.RunChannel = runEsseraModelProbe
}

// runEsseraModelProbe calls one model straight through the provider's channel, as the
// connection test does, with the probe's one-token request; no customer is involved.
func runEsseraModelProbe(ctx context.Context, channel *model.Channel, request probes.Request) probes.Result {
	var user model.User
	if err := model.DB.Select("id").Where("username = ?", bootstrap.ServiceUsername).First(&user).Error; err != nil {
		return probes.Failed(0, "essera_probe_unavailable", "The Gateway's service user is missing.")
	}
	endpoint, streamed := string(constant.EndpointTypeOpenAI), true
	switch request.Modality {
	case "embedding":
		endpoint, streamed = string(constant.EndpointTypeEmbeddings), false
	case "rerank":
		endpoint, streamed = string(constant.EndpointTypeJinaRerank), false
	}
	started := time.Now()
	tested := testChannel(ctx, channel, user.Id, request.Model, endpoint, streamed)
	result := probes.Result{LatencyMs: time.Since(started).Milliseconds()}
	if tested.context != nil {
		if upstream := tested.context.GetString(common.UpstreamRequestIdKey); upstream != "" {
			result.ProviderRequestID = &upstream
		}
	}
	switch {
	case tested.newAPIError != nil:
		failed := probes.Failed(tested.newAPIError.StatusCode, string(tested.newAPIError.GetErrorCode()), tested.newAPIError.Error())
		failed.LatencyMs, failed.ProviderRequestID = result.LatencyMs, result.ProviderRequestID
		return failed
	case tested.localErr != nil:
		failed := probes.Failed(0, "essera_probe_failed", tested.localErr.Error())
		failed.LatencyMs = result.LatencyMs
		return failed
	}
	result.Succeeded, result.HTTPStatus = true, http.StatusOK
	if units, metered := metering.Recorded(tested.context); metered {
		result.InputTokens, result.OutputTokens = units.Input, units.Output
		result.GeneratedUnits, result.InputTextUnits = units.Generated, units.InputTexts
	} else if tested.usage != nil {
		result.InputTokens, result.OutputTokens = int64(tested.usage.PromptTokens), int64(tested.usage.CompletionTokens)
	}
	if info := tested.info; info != nil && streamed && info.FirstResponseTime.After(info.StartTime) {
		first := info.FirstResponseTime.Sub(info.StartTime).Milliseconds()
		result.FirstTokenMs = &first
	}
	return result
}

// runEsseraChannelTest tests a provider's channel as the Essera service user: one minimal
// request with the configured key, reporting success, latency and the provider's error.
func runEsseraChannelTest(ctx context.Context, channel *model.Channel, testModel string) bridge.TestResult {
	var user model.User
	if err := model.DB.Select("id").Where("username = ?", bootstrap.ServiceUsername).First(&user).Error; err != nil {
		return bridge.TestResult{Message: "The Gateway's service user is missing."}
	}
	started := time.Now()
	result := testChannel(ctx, channel, user.Id, testModel, "", false)
	latency := time.Since(started)
	switch {
	case result.localErr != nil:
		return bridge.TestResult{Message: result.localErr.Error()}
	case result.newAPIError != nil:
		return bridge.TestResult{Latency: latency, Message: result.newAPIError.Error()}
	}
	go channel.UpdateResponseTime(latency.Milliseconds())
	return bridge.TestResult{Succeeded: true, Latency: latency}
}

// esseraHidesProviderModels: a person on a managed gateway sees no provider's model list,
// which names the provider and its model ids; operators keep new-api's.
func esseraHidesProviderModels(c *gin.Context) bool {
	if !settings.Managed() {
		return false
	}
	person, err := identity.IsPerson(c.GetInt("id"))
	return err != nil || person
}

// esseraListedModel is the model /v1/models lists for the caller under this id's public name
// (snapshot.PublicName), so a Bedrock id finds its model as relay does.
func esseraListedModel(c *gin.Context, id string) (dto.OpenAIModels, bool) {
	id = snapshot.PublicName(id)
	groups, err := getModelListGroups(c)
	if err != nil || !slices.Contains(service.GetGroupsEnabledModels(groups.ownerGroups), id) {
		return dto.OpenAIModels{}, false
	}
	return buildOpenAIModel(id, nil), true
}
