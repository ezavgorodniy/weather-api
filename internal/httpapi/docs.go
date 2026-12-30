package httpapi

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"

	"github.com/ezavgorodniy/weather-api/api"
)

//go:embed templates/swagger-ui.html.tmpl
var templateFiles embed.FS

//go:embed static/swagger-initializer.js
var swaggerInitializer string

// swaggerUITemplate renders the documentation page. Parsing at initialization with
// template.Must is the exception the Go standard allows under "Don't Panic": a malformed
// embedded template is a build defect, and the tests render it.
var swaggerUITemplate = template.Must(
	template.ParseFS(templateFiles, "templates/swagger-ui.html.tmpl"))

// swaggerUIPage is the data for swaggerUITemplate. html/template escapes each value for where
// it appears: the URLs as attribute and JavaScript values, the title as HTML text.
type swaggerUIPage struct {
	Title            string
	SpecificationURL string
	InitializerURL   string
	// AssetBaseURL is one pinned swagger-ui-dist release on the CDN.
	AssetBaseURL string
	// StylesheetIntegrity and ScriptIntegrity are Subresource Integrity hashes of the two
	// assets, so the browser refuses them if the CDN serves anything else. Update them with
	// the release in AssetBaseURL.
	StylesheetIntegrity string
	ScriptIntegrity     string
}

// documentationPage describes the Swagger UI release the page loads.
func documentationPage() swaggerUIPage {
	return swaggerUIPage{
		Title:               "Weather API documentation",
		SpecificationURL:    pathSpecification,
		InitializerURL:      pathInitializer,
		AssetBaseURL:        "https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0",
		StylesheetIntegrity: "sha384-z/AtSaOHGn5MJ5auAHXUypohywlIWLBZo1jeGmhdpVIbCnFhxAH92cwdV41oyINc",
		ScriptIntegrity:     "sha384-fUpRgC19yPykTqzdrUbdAg8NTiu16NEKf9U12J+IJWCg8/1mEI8f2+PEIz60Wyd+",
	}
}

// documentationHandler serves a rendered HTML page.
type documentationHandler struct {
	template           *template.Template
	page               swaggerUIPage
	writeResponseError errorWriter
}

var _ http.Handler = (*documentationHandler)(nil)

// ServeHTTP renders into a buffer first, so a template error becomes a 500 rather than a
// truncated page.
func (handler *documentationHandler) ServeHTTP(
	responseWriter http.ResponseWriter, request *http.Request,
) {
	var rendered bytes.Buffer
	if err := handler.template.Execute(&rendered, handler.page); err != nil {
		handler.writeResponseError(responseWriter, request, err)
		return
	}
	responseWriter.Header().Set("Content-Type", "text/html; charset=utf-8")
	responseWriter.Header().Set("Content-Security-Policy", documentationContentSecurityPolicy)
	_, _ = rendered.WriteTo(responseWriter)
}

// serveSwaggerInitializer serves the script that starts Swagger UI.
func serveSwaggerInitializer(responseWriter http.ResponseWriter, _ *http.Request) {
	responseWriter.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = responseWriter.Write([]byte(swaggerInitializer))
}

// serveSpecification serves the OpenAPI document the server is generated from.
func serveSpecification(responseWriter http.ResponseWriter, _ *http.Request) {
	responseWriter.Header().Set("Content-Type", "application/yaml")
	_, _ = responseWriter.Write([]byte(api.Specification()))
}
