package api

import (
	"strings"
	"testing"
)

func TestSpecificationIsTheEmbeddedDocument(t *testing.T) {
	specification := Specification()
	for _, want := range []string{"openapi: 3.0.3", "/weather/{location}:", "operationId: getHealth"} {
		if !strings.Contains(specification, want) {
			t.Errorf("specification does not contain %q", want)
		}
	}
}
