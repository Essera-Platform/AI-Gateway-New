package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/essera/settings"
	"github.com/QuantumNous/new-api/essera/snapshot"
	"github.com/gin-gonic/gin"
)

// EsseraPublicNames keeps a provider's model ids out of what a managed gateway answers on its
// relay routes (RouteTag "relay"), whatever the provider or new-api put in a body or a stream:
// each becomes the model's public name (snapshot.PublicName). Bodies change length, so none is
// sent with the Content-Length it was given. Other routes, the operators' pages among them,
// are left as they are.
func EsseraPublicNames() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !settings.Managed() {
			c.Next()
			return
		}
		if view := snapshot.Current(); view != nil {
			c.Writer = &publicNamesWriter{ResponseWriter: c.Writer, names: view.PublicNames(), context: c}
		}
		c.Next()
	}
}

type publicNamesWriter struct {
	gin.ResponseWriter
	names   *strings.Replacer
	context *gin.Context
}

func (w *publicNamesWriter) relay() bool {
	return w.context.GetString(RouteTagKey) == "relay"
}

func (w *publicNamesWriter) WriteHeader(status int) {
	if w.relay() {
		w.Header().Del("Content-Length")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *publicNamesWriter) WriteHeaderNow() {
	if w.relay() {
		w.Header().Del("Content-Length")
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *publicNamesWriter) Write(data []byte) (int, error) {
	if !w.relay() {
		return w.ResponseWriter.Write(data)
	}
	if _, err := w.WriteString(string(data)); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (w *publicNamesWriter) WriteString(s string) (int, error) {
	if !w.relay() {
		return w.ResponseWriter.WriteString(s)
	}
	if !w.Written() {
		w.Header().Del("Content-Length")
	}
	if _, err := w.ResponseWriter.WriteString(w.names.Replace(s)); err != nil {
		return 0, err
	}
	return len(s), nil
}

var _ http.Flusher = (*publicNamesWriter)(nil)
