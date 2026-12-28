package consoleapi

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// NoCategory filters usage to the keys without a category.
const NoCategory = "none"

var colorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// CategoryColor is a category's colour as the Console keeps it, #rrggbb in lower case.
func CategoryColor(color string) (string, bool) {
	color = strings.ToLower(strings.TrimSpace(color))
	return color, colorPattern.MatchString(color)
}

// Category groups a customer's API keys for their spend: a department, an AI agent, a project.
// Keys counts its active, unexpired keys.
type Category struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Color     string    `json:"color"`
	Archived  bool      `json:"archived"`
	Keys      int       `json:"keys"`
	CreatedAt time.Time `json:"created_at"`
}

// CategoryChange is a new category, or the fields of one that change.
type CategoryChange struct {
	Name  *string `json:"name,omitempty"`
	Color *string `json:"color,omitempty"`
}

// CustomerKey is one of the customer's active keys, as its admin sees them all.
type CustomerKey struct {
	KeyID       string    `json:"key_id"`
	Name        string    `json:"name"`
	PersonID    string    `json:"person_id"`
	PersonEmail *string   `json:"person_email"`
	CategoryID  *string   `json:"category_id"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// CategoryRow is the totals of one category in one hour or day; CategoryID is nil for the
// keys without one.
type CategoryRow struct {
	TS         time.Time `json:"ts"`
	CategoryID *string   `json:"category_id"`
	Requests   int64     `json:"requests"`
	Measured
	Spend map[string]string `json:"spend"`
}

type CategorySeries struct {
	Bucket    string        `json:"bucket"`
	Rows      []CategoryRow `json:"rows"`
	Total     SeriesTotal   `json:"total"`
	Truncated bool          `json:"truncated"`
}

func GetCategories(ctx context.Context, personID string) ([]Category, error) {
	var categories struct {
		Data []Category `json:"data"`
	}
	return categories.Data, call(ctx, http.MethodGet, personID, "/categories", nil, nil, &categories)
}

func AddCategory(ctx context.Context, adminID string, category CategoryChange) (*Category, error) {
	var added Category
	return &added, call(ctx, http.MethodPost, adminID, "/categories", nil, category, &added)
}

func ChangeCategory(ctx context.Context, adminID, categoryID string, change CategoryChange) (*Category, error) {
	var changed Category
	return &changed, call(ctx, http.MethodPatch, adminID, "/categories/"+url.PathEscape(categoryID), nil, change, &changed)
}

// ArchiveCategory archives a category, or restores it when restore.
func ArchiveCategory(ctx context.Context, adminID, categoryID string, restore bool) (*Category, error) {
	action := "/archive"
	if restore {
		action = "/restore"
	}
	var changed Category
	return &changed, call(ctx, http.MethodPost, adminID, "/categories/"+url.PathEscape(categoryID)+action, nil, nil, &changed)
}

func GetCustomerKeys(ctx context.Context, adminID string) ([]CustomerKey, error) {
	var keys struct {
		Data []CustomerKey `json:"data"`
	}
	return keys.Data, call(ctx, http.MethodGet, adminID, "/keys", nil, nil, &keys)
}

// AssignKeyCategory gives a key without a category its category, once.
func AssignKeyCategory(ctx context.Context, adminID, keyID, categoryID string) error {
	return call(ctx, http.MethodPut, adminID, "/keys/"+url.PathEscape(keyID)+"/category", nil, map[string]string{"category_id": categoryID}, nil)
}

func GetCategorySeries(ctx context.Context, personID, bucket string, window Window) (*CategorySeries, error) {
	var series CategorySeries
	return &series, call(ctx, http.MethodGet, personID, "/usage/categories", window.values(url.Values{"bucket": {bucket}}), nil, &series)
}
