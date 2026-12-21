// Package openapi embeds the hand-written API description, so the service
// can serve it (and Swagger UI) without reading files at run time.
package openapi

import _ "embed"

// Spec is switchyard.yaml, the OpenAPI 3.1 description of the HTTP API.
//
//go:embed switchyard.yaml
var Spec []byte
