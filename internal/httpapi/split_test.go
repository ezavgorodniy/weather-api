package httpapi

import (
	"net/http"
	"testing"
)

func TestPathFiltersSplitOneRouter(t *testing.T) {
	router := testRouter(&fakeWeatherLooker{})
	public := ExceptPaths(router, OperationalPaths())
	admin := OnlyPaths(router, OperationalPaths())

	testCases := []struct {
		path            string
		wantPublicFound bool
	}{
		{"/metrics", false},
		{"/livez", false},
		{"/health", false},
		{"/ready", false},
		{"/weather/London", true},
		{"/swagger/", true},
	}
	for _, testCase := range testCases {
		publicFound := serve(public, http.MethodGet, testCase.path).Code != http.StatusNotFound
		adminFound := serve(admin, http.MethodGet, testCase.path).Code != http.StatusNotFound
		if publicFound != testCase.wantPublicFound || adminFound == testCase.wantPublicFound {
			t.Errorf("%s: public found = %v, admin found = %v; want exactly one listener, public %v",
				testCase.path, publicFound, adminFound, testCase.wantPublicFound)
		}
	}
}
