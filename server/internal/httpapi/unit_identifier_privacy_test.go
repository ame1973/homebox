package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestUnitIdentifiersHTTPUsesPrivateBodyInsteadOfQuery(t *testing.T) {
	_, handler, cookie, csrf := domainHTTPFixture(t)
	const path = "/api/v1/search/unit-identifiers"
	const body = `{"value":"PRIVATE-SERIAL-001","limit":1}`
	old := respond(handler, domainRequest(http.MethodGet, path+"?value=PRIVATE-SERIAL-001", "", cookie, csrf, "", ""))
	if old.Code != http.StatusMethodNotAllowed || old.Header().Get("Allow") != http.MethodPost {
		t.Errorf("sensitive identifier remained accepted in a GET URL: %d", old.Code)
	}
	response := respond(handler, domainRequest(http.MethodPost, path, body, cookie, csrf, "private-lookup-key", ""))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "PRIVATE-SERIAL-001") {
		t.Errorf("private POST lookup failed or echoed its input: %d", response.Code)
	}
	response = respond(handler, domainRequest(http.MethodPost, path+"?value=PRIVATE-SERIAL-001", body, cookie, csrf, "private-lookup-key", ""))
	if response.Code != http.StatusBadRequest || strings.Contains(response.Body.String(), "PRIVATE-SERIAL-001") {
		t.Errorf("POST accepted or echoed a sensitive URL query: %d", response.Code)
	}
	invalid := `{"value":"PRIVATE-SERIAL-001","unexpected":"PRIVATE-CURSOR-002"}`
	response = respond(handler, domainRequest(http.MethodPost, path, invalid, cookie, csrf, "private-lookup-key", ""))
	expectError(t, response, http.StatusUnprocessableEntity, "VALIDATION_ERROR")
	if strings.Contains(response.Body.String(), "PRIVATE-SERIAL-001") || strings.Contains(response.Body.String(), "PRIVATE-CURSOR-002") {
		t.Fatal("validation error exposed sensitive body fields")
	}
}
