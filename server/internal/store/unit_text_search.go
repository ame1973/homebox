package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// UnitTextMatch contains actual live source, not a mutation proof or a search
// coverage certificate. LocationPath is root-to-leaf and empty when unlocated.
type UnitTextMatch struct {
	Item         Item       `json:"item"`
	Unit         Unit       `json:"unit"`
	LocationPath []Location `json:"location_path"`
}

type UnitTextMatches = metadataList[UnitTextMatch]

// SearchUnitText searches actual approved Unit-scoped text by a normalized literal
// substring. Item-wide fields and only this Unit's identifiers, notes and Purchase
// evidence are included. It is a live private service, not the public merged search
// endpoint, a frozen snapshot, a complete index certificate or a write proof.
func (catalog *Catalog) SearchUnitText(ctx context.Context, token, query, cursor string, limit int) (UnitTextMatches, error) {
	if catalog == nil || catalog.auth == nil || limit < 1 || limit > 100 || len(cursor) > 2048 {
		return UnitTextMatches{}, ErrDomainInput
	}
	filters, _, _, err := normalizeItemFilters(ItemFilters{Query: query})
	if err != nil || filters.Query == "" {
		return UnitTextMatches{}, ErrDomainInput
	}
	purpose := "unit-approved-text-cursor-v1:" + authDigest(filters.Query)
	return readDomainAfterActivity(ctx, catalog.auth, token, func(tx *sql.Tx) (UnitTextMatches, error) {
		return readMetadataPageTx(ctx, tx, catalog.auth, token, cursor, limit, purpose,
			func(ctx context.Context, tx *sql.Tx, after string, size int) (metadataPage[UnitTextMatch], error) {
				return listUnitTextMatches(ctx, tx, filters.Query, after, size)
			})
	})
}

func listUnitTextMatches(ctx context.Context, tx *sql.Tx, query, after string, limit int) (metadataPage[UnitTextMatch], error) {
	statement := unitSelect
	var args []any
	if after != "" {
		statement += " WHERE u.id COLLATE BINARY>?"
		args = append(args, after)
	}
	statement += " ORDER BY u.id COLLATE BINARY"
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return metadataPage[UnitTextMatch]{}, err
	}
	page := metadataPage[UnitTextMatch]{Data: make([]UnitTextMatch, 0, limit)}
	readErr := func() error {
		previous := after
		for rows.Next() {
			unit, err := scanUnit(rows)
			if err != nil {
				return err
			}
			if previous != "" && unit.ID <= previous {
				return ErrDomainState
			}
			previous = unit.ID
			text, err := readUnitApprovedSearch(ctx, tx, unit.ID)
			if err != nil {
				return err
			}
			if !strings.Contains(strings.ToLower(text), query) {
				continue
			}
			item, locations, err := loadUnitSearchContext(ctx, tx, unit)
			if err != nil {
				return err
			}
			if len(page.Data) == limit {
				page.NextID = page.Data[limit-1].Unit.ID
				break
			}
			page.Data = append(page.Data, UnitTextMatch{Item: item, Unit: unit, LocationPath: locations})
		}
		return nil
	}()
	if err = errors.Join(readErr, rows.Err(), rows.Close()); err != nil {
		return metadataPage[UnitTextMatch]{}, err
	}
	return page, nil
}

// loadUnitSearchOwnerPath validates the actual owner and every location ancestor,
// including for a matching lookahead. It does not retain full Location resources.
func loadUnitSearchOwnerPath(ctx context.Context, tx *sql.Tx, unit Unit) (Item, []string, error) {
	item, err := loadItem(ctx, tx, unit.ItemID)
	if errors.Is(err, ErrNotFound) {
		return Item{}, nil, ErrDomainState
	}
	if err != nil {
		return Item{}, nil, err
	}
	var ids []string
	if unit.LocationID != nil {
		ids, err = holdingLocationPath(ctx, tx, *unit.LocationID, false)
		if errors.Is(err, ErrNotFound) {
			return Item{}, nil, ErrDomainState
		}
		if err != nil {
			return Item{}, nil, err
		}
	}
	return item, ids, nil
}

// loadUnitSearchContext materializes the validated root-to-leaf path for full
// source consumers. An unlocated Unit has an explicit empty path.
func loadUnitSearchContext(ctx context.Context, tx *sql.Tx, unit Unit) (Item, []Location, error) {
	item, ids, err := loadUnitSearchOwnerPath(ctx, tx, unit)
	if err != nil {
		return Item{}, nil, err
	}
	locations := make([]Location, 0, len(ids))
	for index := len(ids) - 1; index >= 0; index-- {
		location, err := loadLocation(ctx, tx, ids[index])
		if errors.Is(err, ErrNotFound) {
			return Item{}, nil, ErrDomainState
		}
		if err != nil {
			return Item{}, nil, err
		}
		locations = append(locations, location)
	}
	return item, locations, nil
}

// Recompute approved source and verify any present materialized projection;
// never trust the FTS cache or silently repair a missing/invalid current row.
func readUnitApprovedSearch(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	identity := projectionPair("unit", id)
	current, present, err := readSyncBackfillCurrent(ctx, tx, "search_doc", identity)
	if err != nil {
		return "", err
	}
	if present {
		if err = validateSearchProjectionSource(ctx, tx, identity, current.revision, []byte(current.payload)); err != nil {
			return "", err
		}
		var source searchData
		if err = json.Unmarshal([]byte(current.payload), &source); err != nil {
			return "", ErrDomainState
		}
		return source.ApprovedText, nil
	}
	text, err := readSearchProjectionText(ctx, tx, "unit", id)
	if err != nil {
		return "", err
	}
	return sourceText(text.title, text.identifiers, text.details, text.reviewed), nil
}
