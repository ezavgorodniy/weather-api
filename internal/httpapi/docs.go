package httpapi

import (
	"net/http"

	"github.com/ezavgorodniy/weather-api/api"
)

// documentationPage renders Swagger UI for /openapi.yaml. The assets are pinned to one
// swagger-ui-dist release and carry Subresource Integrity hashes, so the browser refuses them
// if the CDN serves anything else.
const documentationPage = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Weather API documentation</title>
  <link rel="stylesheet"
    href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui.css"
    integrity="sha384-z/AtSaOHGn5MJ5auAHXUypohywlIWLBZo1jeGmhdpVIbCnFhxAH92cwdV41oyINc"
    crossorigin="anonymous">
</head>
<body>
  <div id="swagger-ui"></div>
  <script
    src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui-bundle.js"
    integrity="sha384-fUpRgC19yPykTqzdrUbdAg8NTiu16NEKf9U12J+IJWCg8/1mEI8f2+PEIz60Wyd+"
    crossorigin="anonymous"></script>
  <script>
    window.onload = function () {
      SwaggerUIBundle({url: "/openapi.yaml", dom_id: "#swagger-ui"});
    };
  </script>
</body>
</html>
`

// serveSpecification serves the OpenAPI document the server is generated from.
func serveSpecification(responseWriter http.ResponseWriter, _ *http.Request) {
	responseWriter.Header().Set("Content-Type", "application/yaml")
	_, _ = responseWriter.Write([]byte(api.Specification()))
}

// serveDocumentation serves the Swagger UI page.
func serveDocumentation(responseWriter http.ResponseWriter, _ *http.Request) {
	responseWriter.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = responseWriter.Write([]byte(documentationPage))
}
