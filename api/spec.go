// Package api holds the OpenAPI specification, the source of truth for the HTTP API. The
// server interface in internal/httpapi/openapi is generated from it.
package api

import _ "embed"

//go:embed openapi.yaml
var specification string

// Specification returns the OpenAPI document as YAML.
func Specification() string {
	return specification
}
