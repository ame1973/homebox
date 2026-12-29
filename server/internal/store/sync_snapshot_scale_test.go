package store

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// These are disposable SQL metadata claims, not 15,000 image files or a deployment benchmark.
func TestCreateSyncSnapshotScaleFiveThousandItemsFifteenThousandMedia(t *testing.T) {
	if os.Getenv("HOMEBOX_SYNC_SCALE_DEFER") == "1" {
		t.Skip("the make race target runs this case in its dedicated scale phase")
	}
	s, _, auth, token := catalogFixture(t)
	items := make([]string, 5000)
	for index := range items {
		items[index] = fmt.Sprintf("scale-item-%05d", index)
	}
	media := make([]string, 15000)
	for index := range media {
		media[index] = fmt.Sprintf("scale-media-%05d", index)
	}
	started := time.Now()
	seedSyncItemCoverage(t, s, items)
	seedSyncMediaMetadataCoverage(t, s, items[0], media)
	t.Logf("Seeded 5,000 Items, 15,000 Media claims and 15,000 links in %s", time.Since(started))
	limits := syncSnapshotBuildLimits{Page: syncPageLimits{Records: 500, PayloadBytes: 64 << 10, PageBytes: 4 << 20}, MaxRows: 40000, MaxBytes: 64 << 20}
	started = time.Now()
	signed, err := auth.createSyncSnapshot(t.Context(), token, limits)
	if err != nil {
		t.Fatal("scale snapshot creation failed", err)
	}
	t.Logf("Created and verified the frozen snapshot in %s", time.Since(started))
	var rows, pages int
	started = time.Now()
	for {
		page, err := auth.readSyncSnapshotPage(t.Context(), token, signed, limits.Page)
		if err != nil {
			t.Fatal("scale snapshot paging failed", err)
		}
		rows += len(page.Records)
		pages++
		if page.Complete {
			if page.NextCursor != "" || page.DeltaCursor == "" {
				t.Fatal("scale snapshot omitted the final delta cursor")
			}
			break
		}
		if page.NextCursor == "" || len(page.Records) == 0 {
			t.Fatal("scale snapshot continuation failed to advance")
		}
		signed = page.NextCursor
	}
	if rows != 40000 || pages != 80 || scalar[int64](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_row_proofs") != 40000 {
		t.Fatal("scale snapshot lost a row, proof or page", rows, pages)
	}
	t.Logf("Read %d frozen rows across %d pages in %s", rows, pages, time.Since(started))
}
