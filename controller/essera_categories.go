package controller

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/essera/consoleapi"
	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

var categoryRefusals = map[int]string{
	http.StatusForbidden:           "Only an admin can do this.",
	http.StatusNotFound:            "This spend category or key was not found.",
	http.StatusConflict:            "A spend category with this name already exists, or the key already has a category.",
	http.StatusBadRequest:          "Give the category a name of up to 60 characters and one of the colours.",
	http.StatusUnprocessableEntity: "This spend category does not exist or is archived.",
}

func writeCategoryError(c *gin.Context, err error) {
	var refused *consoleapi.Refused
	if !errors.As(err, &refused) {
		writeConsoleError(c, err)
		return
	}
	message, ok := categoryRefusals[refused.Status]
	if !ok {
		message = "The Console refused this request."
	}
	common.ApiErrorStatus(c, refused.Status, common.NewMessage(message))
}

// EsseraCategories lists the spend categories of the person's customer, archived included.
func EsseraCategories(c *gin.Context) {
	person, handled := esseraPagePerson(c)
	if !handled {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Spend categories belong to the people of a Console customer."))
		return
	}
	if person == nil {
		return
	}
	categories, err := consoleapi.GetCategories(c.Request.Context(), person.ID)
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	if categories == nil {
		categories = []consoleapi.Category{}
	}
	common.ApiSuccess(c, gin.H{"categories": categories})
}

type categoryRequest struct {
	Name  *string `json:"name"`
	Color *string `json:"color"`
}

// change is the request checked as the Console checks it, so a mistake is answered here.
func (r categoryRequest) change(creating bool) (consoleapi.CategoryChange, bool) {
	var change consoleapi.CategoryChange
	if r.Name != nil {
		name := strings.TrimSpace(*r.Name)
		if name == "" || utf8.RuneCountInString(name) > 60 {
			return change, false
		}
		change.Name = &name
	}
	if r.Color != nil {
		color, ok := consoleapi.CategoryColor(*r.Color)
		if !ok {
			return change, false
		}
		change.Color = &color
	}
	if creating && (change.Name == nil || change.Color == nil) {
		return change, false
	}
	return change, change.Name != nil || change.Color != nil
}

func bindCategory(c *gin.Context, creating bool) (consoleapi.CategoryChange, bool) {
	var request categoryRequest
	if err := common.DecodeJson(c.Request.Body, &request); err == nil {
		if change, ok := request.change(creating); ok {
			return change, true
		}
	}
	common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage(categoryRefusals[http.StatusBadRequest]))
	return consoleapi.CategoryChange{}, false
}

func EsseraAddCategory(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	change, ok := bindCategory(c, true)
	if !ok {
		return
	}
	added, err := consoleapi.AddCategory(c.Request.Context(), admin.ID, change)
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"success": true, "message": "", "data": added})
}

func EsseraChangeCategory(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	change, ok := bindCategory(c, false)
	if !ok {
		return
	}
	changed, err := consoleapi.ChangeCategory(c.Request.Context(), admin.ID, c.Param("id"), change)
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	common.ApiSuccess(c, changed)
}

func EsseraArchiveCategory(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	action := c.Param("action")
	if action != "archive" && action != "restore" {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Not found"))
		return
	}
	changed, err := consoleapi.ArchiveCategory(c.Request.Context(), admin.ID, c.Param("id"), action == "restore")
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	common.ApiSuccess(c, changed)
}

// EsseraCustomerKeys lists every active key of the admin's customer with its category, so the
// keys made before the categories can be given one.
func EsseraCustomerKeys(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	customerKeys, err := consoleapi.GetCustomerKeys(c.Request.Context(), admin.ID)
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	if customerKeys == nil {
		customerKeys = []consoleapi.CustomerKey{}
	}
	common.ApiSuccess(c, customerKeys)
}

// EsseraAssignKeyCategory gives a key without a category its category; the Console allows it once.
func EsseraAssignKeyCategory(c *gin.Context) {
	admin, ok := esseraAdmin(c)
	if !ok {
		return
	}
	var request struct {
		CategoryID string `json:"category_id"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || strings.TrimSpace(request.CategoryID) == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Choose a spend category."))
		return
	}
	keyID := c.Param("key_id")
	if err := consoleapi.AssignKeyCategory(c.Request.Context(), admin.ID, keyID, request.CategoryID); err != nil {
		writeCategoryError(c, err)
		return
	}
	model.DB.Model(&records.Key{}).Where("key_id = ? AND category_id IS NULL", keyID).Update("category_id", request.CategoryID)
	common.ApiSuccess(c, gin.H{"key_id": keyID, "category_id": request.CategoryID})
}

type categorySpend struct {
	TS         int64   `json:"ts"`
	CategoryID *string `json:"category_id"`
	Requests   int64   `json:"requests"`
	Tokens     int64   `json:"tokens"`
	Quota      int     `json:"quota"`
}

// EsseraCategorySpend is the dashboard's spend by category, by hour or day: the customer's for
// an admin, the person's own for a user.
func EsseraCategorySpend(c *gin.Context) {
	person, handled := esseraPagePerson(c)
	if !handled {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Spend categories belong to the people of a Console customer."))
		return
	}
	if person == nil {
		return
	}
	bucket := "hour"
	if granularity := c.Query("default_time"); granularity == "day" || granularity == "week" {
		bucket = "day"
	}
	series, err := consoleapi.GetCategorySeries(c.Request.Context(), person.ID, bucket, consoleWindow(c))
	if err != nil {
		writeCategoryError(c, err)
		return
	}
	currency := customerCurrency(person)
	rows := make([]categorySpend, 0, len(series.Rows))
	for _, row := range series.Rows {
		rows = append(rows, categorySpend{
			TS: row.TS.Unix(), CategoryID: row.CategoryID, Requests: row.Requests, Tokens: row.Tokens(),
			Quota: quotaOf(spendIn(row.Spend, currency)),
		})
	}
	common.ApiSuccess(c, gin.H{"bucket": series.Bucket, "rows": rows, "truncated": series.Truncated})
}
