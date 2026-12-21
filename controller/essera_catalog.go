package controller

import (
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/gin-gonic/gin"
)

type esseraCatalogModel struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// EsseraCatalog lists the models a guest sees in the Model Square, by name and kind only, for
// Essera's public website. Its page reads it from a sandboxed frame whose origin is "null", so
// any page may read it: it holds nothing a guest cannot already see, and no cookie is accepted.
func EsseraCatalog(c *gin.Context) {
	c.Header("Access-Control-Allow-Origin", "*")
	view := snapshot.Current()
	if view == nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "message": "The model list is not available yet."})
		return
	}
	models := []esseraCatalogModel{}
	listed := snapshot.NewModelSet()
	for _, provider := range view.Providers() {
		if provider.Status != snapshot.StatusActive {
			continue
		}
		for _, model := range provider.Models {
			if model.Status != snapshot.StatusActive || !listed.Add(model) {
				continue
			}
			name := strings.TrimSpace(model.DisplayName)
			if name == "" {
				name = snapshot.PublicName(model.Key)
			}
			models = append(models, esseraCatalogModel{Name: name, Kind: model.Modality})
		}
	}
	slices.SortFunc(models, func(a, b esseraCatalogModel) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	c.Header("Cache-Control", "public, max-age=300")
	c.JSON(http.StatusOK, gin.H{"success": true, "data": models})
}
