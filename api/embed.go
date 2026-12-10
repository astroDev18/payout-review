// Package api embeds the partner-facing OpenAPI contract, served at /openapi.yaml.
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
