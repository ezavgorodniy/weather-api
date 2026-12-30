package httpapi

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"net/http"

	"github.com/ezavgorodniy/weather-api/api"
)

//go:embed templates/swagger-ui.html.tmpl
var templateFiles embed.FS

//go:embed static/swagger-initializer.js
var swaggerInitializer string

// swaggerUIFiles is the vendored swagger-ui-dist release; scripts/vendor-swagger-ui.sh
// replaces it. Serving it from the binary keeps the documentation free of any third party.
//
//go:embed static/swagger-ui
var swaggerUIFiles embed.FS

// swaggerUIVersion is the vendored release, also recorded in static/swagger-ui/VERSION. It is
// part of the asset URLs, so a new release gets new URLs and the assets can be cached forever.
const swaggerUIVersion = "5.36.0"

// assetCacheControl lets browsers keep the versioned assets without asking again.
const assetCacheControl = "public, max-age=31536000, immutable"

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
	// AssetBaseURL is where this service serves the vendored release.
	AssetBaseURL string
	// StylesheetIntegrity and ScriptIntegrity are Subresource Integrity hashes of the two
	// assets, printed by scripts/vendor-swagger-ui.sh. The tests check them against the
	// embedded files, and the browser refuses an asset that does not match.
	StylesheetIntegrity string
	ScriptIntegrity     string
}

// documentationPage describes the Swagger UI release the page loads.
func documentationPage() swaggerUIPage {
	return swaggerUIPage{
		Title:               "Weather API documentation",
		SpecificationURL:    pathSpecification,
		InitializerURL:      pathInitializer,
		AssetBaseURL:        pathAssets,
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

// newSwaggerUIAssetHandler serves the vendored Swagger UI files under their versioned path.
func newSwaggerUIAssetHandler() http.Handler {
	// The directory is embedded at build time, so Sub cannot fail at run time.
	assets, _ := fs.Sub(swaggerUIFiles, "static/swagger-ui")
	fileServer := http.StripPrefix(pathAssets+"/", http.FileServerFS(assets))
	return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
		responseWriter.Header().Set("Cache-Control", assetCacheControl)
		fileServer.ServeHTTP(responseWriter, request)
	})
}
