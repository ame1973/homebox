package store

import (
	"context"
	"database/sql"
)

// RecoveryArchiveReport exposes counts only after the entire check and cleanup.
type RecoveryArchiveReport struct {
	SnapshotMediaReport
	Inventory RecoveryInventory `json:"inventory"`
}

// RecoveryInventory counts rows, not quantities, money or historical totals.
type RecoveryInventory struct {
	Locations       int64 `json:"live_locations"`
	Items           int64 `json:"items"`
	Units           int64 `json:"units"`
	NonzeroStock    int64 `json:"nonzero_stock_rows"`
	ZeroStock       int64 `json:"zero_stock_rows"`
	LocationEvents  int64 `json:"location_events"`
	InventoryEvents int64 `json:"inventory_events"`
	Assets          int64 `json:"asset_profiles"`
	UsageEvents     int64 `json:"usage_events"`
	CostEvents      int64 `json:"cost_events"`
	Disposals       int64 `json:"active_disposals"`
}

// Read the actual recovered records and compare them with their versioned
// projections in the same query-only transaction as media verification.
func checkRecoveryInventory(ctx context.Context, tx *sql.Tx) (RecoveryInventory, error) {
	locations, err := verifySyncLocationCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	items, err := verifySyncItemCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	units, err := verifySyncUnitCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	stock, err := verifySyncStockCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	locationEvents, err := verifySyncLocationEventCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	inventoryEvents, err := verifySyncInventoryEventCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	assets, err := verifySyncAssetCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	disposals, err := verifySyncDisposalCoverage(ctx, tx)
	if err != nil {
		return RecoveryInventory{}, err
	}
	return RecoveryInventory{
		Locations: locations.Live, Items: items, Units: units,
		NonzeroStock: stock.Nonzero, ZeroStock: stock.Zero,
		LocationEvents: locationEvents, InventoryEvents: inventoryEvents,
		Assets: assets.Profiles, UsageEvents: assets.Usage, CostEvents: assets.Costs, Disposals: disposals.Active,
	}, nil
}
