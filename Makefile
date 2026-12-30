.PHONY: setup-test-tools setup-web test test-contracts test-go test-go-pure test-web test-e2e check check-backend check-web audit-web build build-web build-linux

setup-test-tools:
	uv sync --frozen

setup-web:
	npm ci --prefix web --ignore-scripts

test: test-contracts test-go test-web

test-contracts:
	uv run --frozen python -m unittest discover -s tests -v

# Daily development check only. The full test-go and test-go-pure targets
# below remain independent and include the large snapshot fixture.
.PHONY: test-go-core
test-go-core:
	@test -x /usr/bin/gpg || { echo 'The synthetic recovery drill requires /usr/bin/gpg.' >&2; exit 1; }
	GOMAXPROCS=2 GOTOOLCHAIN=local GOPROXY=off HOMEBOX_TEST_ARCHIVE_CLI=1 HOMEBOX_TEST_SCHEMA33_DIR= \
		go -C server test -mod=readonly -race -p=1 -parallel=1 -count=1 -timeout=5m \
		-run '^Test(HTTPLogin|AuthError|LocationHTTP|LocationContentsHTTP|LocationSummaryHTTP|Inventory|HoldingsHTTP|BarcodeSearch|UnitIdentifiersHTTP|UnitLookupHTTP|MediaContent|MediaRecoveryStatusHTTP|MediaUpload|MediaUpgrade|MigrateCheck|LegacyMigration|ChecksumChanges|AllPendingMigrations|DatabaseOnlySnapshot|VerifyMediaRequires|VerifyArchive|DrillMember|Snapshot|Archive|CopyArchive|StageArchive)' \
		./cmd/homebox ./internal/httpapi ./internal/store

# Keep package processes separate and partition Store cases without disabling
# in-package parallelism; run the large fixture in its own bounded race phase.
test-go:
	@set -eu; all="$$(go -C server list ./...)"; printf '%s\n' "$$all" | grep -qx 'homebox/internal/store'; packages="$$(printf '%s\n' "$$all" | grep -vx 'homebox/internal/store')"; test -n "$$packages"; go -C server test -race -p=1 -count=1 -timeout=20m $$packages
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^TestA' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^Test[B-F]' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^Test[G-L]' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^TestM' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^Test[N-R]' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^TestS' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m -run '^(Test[^A-S]|Test$$|Example|Fuzz)' ./internal/store
	HOMEBOX_SYNC_SCALE_DEFER=0 go -C server test -race -p=1 -count=1 -timeout=20m -run '^TestCreateSyncSnapshotScaleFiveThousandItemsFifteenThousandMedia$$' ./internal/store

test-go-pure:
	HOMEBOX_SYNC_SCALE_DEFER=0 CGO_ENABLED=0 go -C server test -count=1 -timeout=20m ./...

test-web:
	npm --prefix web test

test-e2e: build-web
	npm --prefix web run test:e2e

check: check-backend check-web

check-backend: test-contracts test-go
	go -C server vet ./...
	go -C server mod verify

check-web: test-web
	npm --prefix web run api:check
	npm --prefix web run lint
	npm --prefix web run test:fixtures
	npm --prefix web run test:build
	npm --prefix web run build

audit-web:
	npm --prefix web audit --omit=dev --audit-level=low
	npm --prefix web audit --audit-level=high

build-web:
	npm --prefix web run build

build:
	mkdir -p bin
	CGO_ENABLED=0 go -C server build -trimpath -o ../bin/homebox ./cmd/homebox

build-linux:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C server build -trimpath -o ../bin/homebox-linux-amd64 ./cmd/homebox
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go -C server build -trimpath -o ../bin/homebox-linux-arm64 ./cmd/homebox
