//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/ezavgorodniy/weather-api/api"
)

// specificationRouter matches requests to operations in api/openapi.yaml. It is built once
// because parsing the specification is the slow part.
var specificationRouter = sync.OnceValues(func() (routers.Router, error) {
	document, err := openapi3.NewLoader().LoadFromData([]byte(api.Specification()))
	if err != nil {
		return nil, err
	}
	if err := document.Validate(context.Background()); err != nil {
		return nil, err
	}
	// The servers list names localhost:8080; the suite runs elsewhere, so match any host.
	document.Servers = nil
	return gorillamux.NewRouter(document)
})

// assertMatchesSpecification fails the test when a response to a specified operation has a
// status, content type, or body the specification does not declare. Requests outside the
// specification, such as /metrics or a wrong method, are not checked.
func assertMatchesSpecification(
	t *testing.T, request *http.Request, response *http.Response, body []byte,
) {
	t.Helper()
	router, err := specificationRouter()
	if err != nil {
		t.Fatalf("load specification: %v", err)
	}

	route, pathParameters, err := router.FindRoute(request)
	if errors.Is(err, routers.ErrPathNotFound) || errors.Is(err, routers.ErrMethodNotAllowed) {
		return
	}
	if err != nil {
		t.Fatalf("match %s %s to the specification: %v", request.Method, request.URL, err)
	}

	err = openapi3filter.ValidateResponse(request.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request:    request,
			PathParams: pathParameters,
			Route:      route,
		},
		Status: response.StatusCode,
		Header: response.Header,
		Body:   io.NopCloser(bytes.NewReader(body)),
		Options: &openapi3filter.Options{
			// Fail on a status code the operation does not declare.
			IncludeResponseStatus: true,
		},
	})
	if err != nil {
		t.Errorf("%s %s: response %d does not match the specification: %v",
			request.Method, request.URL.Path, response.StatusCode, err)
	}
}
