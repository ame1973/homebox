package httpapi

import (
	"errors"
	"net/http"
	"net/url"

	"homebox/internal/store"
)

type unitIdentifierSearchResult struct {
	UnitID            string  `json:"unit_id"`
	ItemID            string  `json:"item_id"`
	ItemName          string  `json:"item_name"`
	ItemStatus        string  `json:"item_status"`
	UnitStatus        string  `json:"unit_status"`
	LocationID        *string `json:"location_id"`
	AssetCodeMatch    bool    `json:"asset_code_match"`
	SerialNumberMatch bool    `json:"serial_number_match"`
}

type unitIdentifierSearchPage struct {
	Data       []unitIdentifierSearchResult `json:"data"`
	NextCursor *string                      `json:"next_cursor"`
}

// Unit-identifier discovery is a live read, not physical-presence evidence.
func (a *authAPI) serveUnitIdentifierSearch(w http.ResponseWriter, r *http.Request, requestID string) bool {
	if r.URL.Path != "/api/v1/search/unit-identifiers" {
		return false
	}
	if !a.requireAdmin(w, r, requestID) {
		return true
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "The method is not supported for this route.", requestID)
		return true
	}
	if r.URL.RawPath != "" {
		unitIdentifierSearchQueryError(w, requestID)
		return true
	}
	if !requireNoBody(w, r, requestID) {
		return true
	}
	value, cursor, limit, ok := unitIdentifierSearchQuery(w, r, requestID)
	if !ok {
		return true
	}
	token, _ := sessionToken(r)
	matches, err := a.catalog.SearchUnitIdentifiers(r.Context(), token, value, cursor, limit)
	if errors.Is(err, store.ErrDomainInput) {
		unitIdentifierSearchQueryError(w, requestID)
	} else if err != nil {
		writeCatalogError(w, err, requestID)
	} else {
		// Publish only the bounded discovery fields, never unrelated Unit notes,
		// asset/serial values, complete Item details or deep location paths.
		page := unitIdentifierSearchPage{Data: make([]unitIdentifierSearchResult, 0, len(matches.Data)), NextCursor: matches.NextCursor}
		for _, match := range matches.Data {
			page.Data = append(page.Data, unitIdentifierSearchResult{
				UnitID: match.Unit.ID, ItemID: match.Item.ID, ItemName: match.Item.Name, ItemStatus: match.Item.Status,
				UnitStatus: match.Unit.Status, LocationID: match.Unit.LocationID,
				AssetCodeMatch: match.AssetCodeMatch, SerialNumberMatch: match.SerialNumberMatch,
			})
		}
		writeJSON(w, page)
	}
	return true
}

func unitIdentifierSearchQueryError(w http.ResponseWriter, requestID string) {
	writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use one exact Unit identifier and a bounded limit and cursor.", requestID)
}

func unitIdentifierSearchQuery(w http.ResponseWriter, r *http.Request, requestID string) (string, string, int, bool) {
	invalid := func() (string, string, int, bool) {
		unitIdentifierSearchQueryError(w, requestID)
		return "", "", 0, false
	}
	if len(r.URL.RawQuery) > 16<<10 {
		return invalid()
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values["value"]) != 1 || !boundedString(values.Get("value"), 1, 10000) {
		return invalid()
	}
	value := values.Get("value")
	delete(values, "value")
	cursor, limit, ok := metadataQueryValues(values, 50)
	if !ok || cursor != "" && !boundedString(cursor, 1, 2048) {
		return invalid()
	}
	return value, cursor, limit, true
}
