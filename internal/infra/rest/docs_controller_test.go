package rest_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDocsController_ServesTheSpecAndSwaggerUI(t *testing.T) {
	t.Parallel()
	handler := newHandler(&bytes.Buffer{}, &fakeRouter{})

	spec := serve(t, handler, http.MethodGet, "/openapi.yaml", "")
	assert.Equal(t, "application/yaml", spec.Header().Get("Content-Type"))
	assert.Contains(t, spec.Body.String(), `swagger: "2.0"`)

	page := serve(t, handler, http.MethodGet, "/docs", "")
	assert.Contains(t, page.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, page.Body.String(), `url: "/openapi.yaml"`)
}
