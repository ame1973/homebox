package store

import (
	"context"
	"database/sql"
	"errors"
)

// UnitIdentifierMatch reports the actual exact-source evidence and its current
// owner/location context. It is not a mutation proof or a current-stock claim.
type UnitIdentifierMatch struct {
	Item              Item       `json:"item"`
	Unit              Unit       `json:"unit"`
	LocationPath      []Location `json:"location_path"`
	AssetCodeMatch    bool       `json:"asset_code_match"`
	SerialNumberMatch bool       `json:"serial_number_match"`
}

type UnitIdentifierMatches = metadataList[UnitIdentifierMatch]

// UnitIdentifierSummary contains only discovery fields, not full source records
// or a mutation proof. A disposed Unit's location can be last-known.
type UnitIdentifierSummary struct {
	UnitID            string  `json:"unit_id"`
	ItemID            string  `json:"item_id"`
	ItemName          string  `json:"item_name"`
	ItemStatus        string  `json:"item_status"`
	UnitStatus        string  `json:"unit_status"`
	LocationID        *string `json:"location_id"`
	AssetCodeMatch    bool    `json:"asset_code_match"`
	SerialNumberMatch bool    `json:"serial_number_match"`
}

type UnitIdentifierSummaries = metadataList[UnitIdentifierSummary]

// SearchUnitIdentifiers reads a live page of exact retained asset-code or serial
// matches. A shared serial can identify several Units; one Unit matching both is
// returned once. It does not implement merged search or authorize a mutation.
func (catalog *Catalog) SearchUnitIdentifiers(ctx context.Context, token, value, cursor string, limit int) (UnitIdentifierMatches, error) {
	return searchUnitIdentifiers(ctx, catalog, token, value, cursor, limit, func(ctx context.Context, tx *sql.Tx, unit Unit, asset, serial bool) (UnitIdentifierMatch, error) {
		item, locations, err := loadUnitSearchContext(ctx, tx, unit)
		if err != nil {
			return UnitIdentifierMatch{}, err
		}
		return UnitIdentifierMatch{Item: item, Unit: unit, LocationPath: locations, AssetCodeMatch: asset, SerialNumberMatch: serial}, nil
	})
}

// SearchUnitIdentifierSummaries uses the same source, validation and cursor as
// SearchUnitIdentifiers without retaining full Items, Units or Location paths.
func (catalog *Catalog) SearchUnitIdentifierSummaries(ctx context.Context, token, value, cursor string, limit int) (UnitIdentifierSummaries, error) {
	return searchUnitIdentifiers(ctx, catalog, token, value, cursor, limit, func(ctx context.Context, tx *sql.Tx, unit Unit, asset, serial bool) (UnitIdentifierSummary, error) {
		item, _, err := loadUnitSearchOwnerPath(ctx, tx, unit)
		if err != nil {
			return UnitIdentifierSummary{}, err
		}
		return UnitIdentifierSummary{
			UnitID: unit.ID, ItemID: item.ID, ItemName: item.Name, ItemStatus: item.Status,
			UnitStatus: unit.Status, LocationID: unit.LocationID, AssetCodeMatch: asset, SerialNumberMatch: serial,
		}, nil
	})
}

func searchUnitIdentifiers[T any](ctx context.Context, catalog *Catalog, token, value, cursor string, limit int,
	project func(context.Context, *sql.Tx, Unit, bool, bool) (T, error),
) (metadataList[T], error) {
	if catalog == nil || catalog.auth == nil || !authString(value, 1, 10000) || limit < 1 || limit > 100 || len(cursor) > 2048 {
		return metadataList[T]{}, ErrDomainInput
	}
	purpose := "unit-identifier-cursor-v1:" + authDigest(value)
	return readDomainAfterActivity(ctx, catalog.auth, token, func(tx *sql.Tx) (metadataList[T], error) {
		return readMetadataPageTx(ctx, tx, catalog.auth, token, cursor, limit, purpose,
			func(ctx context.Context, tx *sql.Tx, after string, size int) (metadataPage[T], error) {
				return listUnitIdentifierMatches(ctx, tx, value, after, size, project)
			})
	})
}

// Two ordered equality scans avoid a full Unit scan and keep a dual match once.
// The initial page has no lower bound, so an empty matching ID is validated.
func unitIdentifierPageQuery(value, after string, size int) (string, []any) {
	assetQuery, serialQuery := unitSelect+" WHERE u.asset_code=?", unitSelect+" WHERE u.serial_number=? AND u.asset_code<>?"
	assetArgs, serialArgs := []any{value}, []any{value, value}
	if after != "" {
		assetQuery += " AND u.id COLLATE BINARY>?"
		serialQuery += " AND u.id COLLATE BINARY>?"
		assetArgs, serialArgs = append(assetArgs, after), append(serialArgs, after)
	}
	args := append(assetArgs, serialArgs...)
	args = append(args, size+1)
	return assetQuery + " UNION ALL " + serialQuery + " ORDER BY 1 LIMIT ?", args
}

func listUnitIdentifierMatches[T any](ctx context.Context, tx *sql.Tx, value, after string, size int,
	project func(context.Context, *sql.Tx, Unit, bool, bool) (T, error),
) (metadataPage[T], error) {
	query, args := unitIdentifierPageQuery(value, after, size)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return metadataPage[T]{}, err
	}
	page := metadataPage[T]{Data: make([]T, 0, size)}
	readErr := func() error {
		previous, lastID := after, ""
		for rows.Next() {
			unit, err := scanUnit(rows)
			if err != nil {
				return err
			}
			if previous != "" && unit.ID <= previous {
				return ErrDomainState
			}
			previous = unit.ID
			asset, serial := unit.AssetCode == value, unit.SerialNumber != nil && *unit.SerialNumber == value
			if !asset && !serial {
				return ErrDomainState
			}
			match, err := project(ctx, tx, unit, asset, serial)
			if err != nil {
				return err
			}
			if len(page.Data) == size {
				page.NextID = lastID
				break
			}
			page.Data = append(page.Data, match)
			lastID = unit.ID
		}
		return nil
	}()
	if err = errors.Join(readErr, rows.Err(), rows.Close()); err != nil {
		return metadataPage[T]{}, err
	}
	return page, nil
}
