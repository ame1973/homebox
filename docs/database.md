# Database Operations

HomeBox currently provides a tested database-management CLI. The HTTP application, PWA, full encrypted media-backup workflow, and Docker release validation are not yet complete. Do not mistake a successful database migration for a production deployment.

## Build and initialize

Run from the repository root on Linux with Go 1.26.2:

```sh
make build
./bin/homebox version
./bin/homebox db migrate --database ./data/homebox.sqlite
./bin/homebox db check --database ./data/homebox.sqlite
```

`migrate` is an explicit operator action. Normal store startup and `check` refuse a missing, outdated, unrecognized, or newer database; they never initialize or upgrade it silently. Commands emit JSON on stdout and return a nonzero exit status on failure. Use `--help` on a command for its flags.

The default command timeout is two minutes. Set a larger positive timeout when measured data size requires it:

```sh
./bin/homebox db migrate --database ./data/homebox.sqlite --timeout 10m
```

## Storage and ownership

- The data directory must be private: mode `0700`; database, WAL, shared-memory, lock, and snapshot files must not grant group/other access. New files use `0600`.
- Existing permissive directories/files are rejected rather than silently changing ownership or permissions. Verify the intended path and correct its permissions as the operator before retrying.
- Use a local POSIX filesystem. The Linux preflight rejects known SMB/CIFS/NFS filesystem types. This does not replace verification of the actual Docker storage mounts.
- A process-lifetime lock allows one HomeBox owner per database. Stop the owning process before using these offline maintenance commands. Do not bypass this lock with another SQLite writer.
- The database uses WAL, `synchronous=FULL`, a 5-second busy timeout, foreign keys and recursive triggers on every connection. Write transactions begin immediately, before reads that validate a mutation.
- Mandatory domain source timestamps, approved search/FTS materialization, current/outbox publication, reply/audit insertion and active-session activity updates must affect exactly one actual row. A nil driver error or stale insert identity cannot prove publication after a skipped write. Failure withholds the whole result and rolls back source/counters/publication/receipts, including no-op acknowledgements, reads and original-key replay. Revalidate the session after its activity write, and again after any cross-resource final checks before COMMIT, so revocation, mandatory password change, epoch changes or expiry cannot turn a stale authorization snapshot into success. Cache deletion for a retained tombstone may legitimately affect zero rows; it is not a missing required insert. Purchase header creation/correction additionally compares intended final fields/counters and exact stored immutable context before freezing success, including no-op context; ignored or rewritten storage cannot acknowledge a different decision.
- Database paths are treated as literal filesystem paths, not user-provided SQLite DSNs. Database and lock-file symlinks are rejected.

Do not store the database in the public web directory, a network share, or a container's ephemeral writable layer. Keep private data out of Git.

## Forward migrations and rollback behavior

Migration files are immutable once applied. The runner records their original SHA-256 values and filenames in a transactional checksum ledger. A modified checksum, missing history entry, unexpected gap, or newer schema blocks startup. Compatible changes must be new sequential migration files, never edits to an applied file.

Migration 0003 adds private authentication metadata. It revokes reference sessions without idle-expiry history, marks existing accounts for password change, and enforces a single administrator. More than one legacy administrator causes the whole upgrade to roll back; resolve the intended account ownership explicitly rather than deleting accounts automatically. The [HTTP authentication workflow](http-authentication.md) is implemented. Migration 0004 binds new session/bootstrap credentials to the dataset epoch and invalidates older unbound credentials; rotating the epoch then invalidates existing credentials as well.

Migration 0007 adds location descriptions/logical-deletion metadata, independent current projections with commit-time revision integrity, and immutable mutation audit. Its backfill covers existing locations and movements, preserving source IDs, revisions, and quantity counts. See [Location Rules](locations.md) for the implemented service/HTTP/browser workflows and remaining contents/QR/sync limits.

Migration 0008 adds indexed category-parent/tag-membership lookups and current category/tag/item-tag projections, preserving existing counters and canonical composite identities. It seeds item/search counters but does not copy unverified legacy search-cache text into published projections. [Categories and Tags](taxonomy.md) describes the implemented transaction/publication, HTTP, typed-adapter and reviewed settings workflows alongside real catalog classification/Tag assignment; complete sync remains separate.

Migration 0009 adds owner/stable-ID lookup indexes and independent barcode/alias/attribute current projections. Missing counters begin at one; retained counters, existing current payload bytes/timestamps and frozen changes remain unchanged. Historical raw/normalized barcode text is not silently repaired or revalidated as a new write. UTF-8, field/identity bounds and safe counters are validated inside the same migration transaction before checksum publication; an invalid row rolls back every pending migration/index/backfill/ledger write. See [Catalog Links and Tag Membership](catalog-links.md) for the distinction between retained reads and new-write validation. A normal root upgrade preserves the dataset epoch; explicit reference adoption still rotates it as documented below.

Migration 0010 adds the Unit owner/stable-ID index and independent Unit/canonical-pair Stock current projections, preserving retained counters, current bytes/timestamps, frozen history and zero balances. Unit nullable serial/location text remains exact, and Stock measurement comes from its real Item without rescaling quantities. Go validates source, tracking, actual Item/holding authority, safe quantities/measurement and canonical counter identities after SQL inside the migration transaction. Missing source is not recreated from a retained counter; malformed or unsafe source rolls back all pending DDL/index/backfill/checksum writes. See [Individual Units and Quantity Stock](holdings.md) for implemented Unit/Stock services, all twelve HTTP operations, stateless typed adapters and responsive reviewed physical screens versus the separate Asset financial HTTP API and reviewed lifecycle-browser workflows and unfinished public physical-history reads.

Migration 0011 adds exact server-side movement note/reason and a deferred association to immutable mutation audit, plus audit notes for no-op receipts. It protects all inventory history from update/deletion while preserving old values, raw keys, counters, current/frozen bytes and dataset epoch. It neither guesses legacy timestamps nor publishes old/unverified events. The real private quantity service uses fresh movement identities, original Item proofs and principal/epoch receipts; both transfer legs, Item/location/Stock/event projections, immutable context and response commit atomically. New movement rows leave the old globally unique raw caller-key column null. See [Individual Units and Quantity Stock](holdings.md) for implemented Go/HTTP/SDK/reviewed physical operations versus separate Asset financial HTTP and reviewed lifecycle-browser workflows and unfinished public physical-history reads.

Migration 0012 rebuilds inventory-event storage to preserve the original nullable Unit ID as immutable historical identity rather than a live Unit FK. This permits guarded deletion of an unbacked Unit without deleting/nulling its own creation/movement history. Every source field, exact note/reason/raw key/audit association, item/location/audit FK, raw-key uniqueness, index, immutability trigger and current/frozen byte is retained; purchase/asset/ownership FKs remain restrictive. Preflight rejects invalid old live references before the change, and any migration/ledger failure rolls the whole rebuild back. It does not infer financial disposal, relax Unit service guards, republish old history or rotate a certified-root epoch. [Individual Units and Quantity Stock](holdings.md) describes the working Go/HTTP/SDK/foreground physical workflows, separate Asset financial HTTP/reviewed browser workflows and remaining public physical-history gates.

Migration 0013 adds independent retained Purchase/Line materialization, stable owner lookup indexes and immutable allocation/header retention. It preserves exact source amounts/counts/text, existing counters/current/frozen bytes and certified-root epoch; invalid UTF-8/bounds/financial instant/actual owner authority/unsafe counters roll back the complete pending migration/checksum transaction. New private nullable Line creation/audit columns stay null for legacy rows, not guessed from header dates; projection timestamps describe materialization only. The deferred audit association is nonunique so one atomic command can own several independent allocations. Private loaders and final-source publication are implemented.

Migration 0014 adds immutable, indexed header-correction context tied to the real mutation event through a deferred FK and to the retained Purchase through a restrictive owner FK. Each actual correction preserves its exact original/resulting resource and supplied partial intent, including no-ops, without changing the public resource or offline payload. Legacy headers receive no invented correction/timestamp/audit association. Existing source, counters, current/frozen bytes and epoch remain unchanged; a late checksum failure rolls back the whole table/index/trigger upgrade and retains the independently verified private snapshot. The Go `Purchases` service creates headers, corrects descriptive source and appends unbacked allocations with original Purchase and Item proofs; supported new-money currency policy is distinct from permissive bounded retained representation. Complete actual-source global/Item-associated/Line collections are also implemented, with real owner/counter/lookahead checks and independently scoped signed live continuations. Reads never republish source, restore missing counters, infer totals or enable full sync. Purchase HTTP handlers now expose those seven services under the existing protected boundary with strict inputs, original dual proofs, independent ETags and verified TLS/socket contract checks. All seven stateless browser adapters are also implemented with original whole Purchase/Item context, exact nullable/money/date inputs, independent ETags and private actual-SDK/Go browser checks; they never turn frozen replies into current authority. Complete bracketed source/form/foreground-command models consume those APIs without inventing financial totals, physical receipt or current state from frozen replies. Responsive reviewed purchase screens now consume that state without hidden database writes, implicit physical receipt or frozen-reply installation. Compatible purchase-basis Asset allocation now also participates in the real Line producer's atomic financial authority/current/outbox publication; audited Purchase allocation correction has a separate reviewed browser workflow, while receipt/media remain unfinished. See [Purchases and Financial Allocations](purchases.md).

Migration 0015 rebuilds Asset profiles/usage/cost/disposal as one FK-enabled parent/child group, retaining every old field/raw key/creation spelling, actual Unit/profile references and certified-root epoch. It removes only the incorrect lexical service/retirement comparison; exact Go instant/UTF/bounds/owner/counter validation runs after SQL before the checksum transaction commits. Nullable correction/audit provenance stays unknown for old rows, with real deferred self/audit FKs and nonunique audit indexes for future producers. Posted usage/cost/disposal and profile identity/retention are guarded. Source-only independent current materialization preserves existing counters/current/frozen bytes and counter-only identities without new receipts/history/FTS. Statement/Go validation/late checksum failures roll the entire group/indices/triggers/ledger back, retaining the verified original snapshot. Private loaders/final-source publication are implemented; the separate private Go `Assets` service now provides authorized Asset/disposal detail and complete exact current-posted cost summaries from actual source in one transaction. These reads do not publish or repair history, create profiles, relax new-money policy, or by themselves establish financial/lifecycle write or purchase-integration authority. Protected Asset HTTP operations and matching purchase-basis allocation integration are implemented separately. See [Assets, Usage and Cost Accounting](assets.md).

Migration 0016 adds indexed immutable Asset profile change context with the exact nullable before-resource, resulting resource and complete original request/proofs, including opt-in and value-equal decisions. The real profile owner and actual mutation event have restrictive/deferred references, and JSON context remains private, not an offline payload. Existing source/current/frozen bytes/counters/epoch receive no invented old context. Any DDL/ledger failure rolls back the entire audit addition and retains the independently verified original snapshot. `Assets.PutProfile` now binds original Unit, Item and explicit nullable Asset proofs, validates complete financial source, applies finite policy only to new monetary interpretation and commits profile/Item publication, exact context, audit and original reply together. It never changes Unit state, silently posts a purchase or overrides the manual/purchase exclusion. See [Assets, Usage and Cost Accounting](assets.md).

Migration 0017 adds an immutable allocation-correction journal with actual Purchase/Line/replacement references, a deferred audit FK, independently stored revision-one entries and an indexed owner/continuation lookup. It preserves every existing source/current/frozen byte, counter and certified-root epoch without inventing old decisions. Exact private before/after/input/Purchase/Item context supports the real `Purchases.CorrectLine/PageLineCorrections` services. Void retains the old raw Line but publishes its independent tombstone; replacement posts a new independent Line. Actual current acquisition/filter/search reads validate correction source and proposed old/new Asset histories, never treating corrupt/missing context as an active original. All affected financial/search/projection/audit/response scopes commit atomically, and ignored required timestamp/FTS writes fail closed. Source quantities/Unit placement/status/movements never change. Verified pre-migration snapshots and all-pending DDL/checksum rollback remain mandatory. The protected correction HTTP operations and reviewed Purchase correction screens delegate to these services. See [Audited Financial Corrections](financial-corrections.md).

Migration 0018 adds an immutable, indexed Disposal financial correction journal with actual retained original/audit references, independent revision-one entries, real next-subject revisions and a linked single-root, nonbranching predecessor chain. It does not rewrite old source, current/frozen payloads, counters or a certified epoch, or invent historical revisions, decisions, dates or audits. The private `Assets.GetDisposalRecord/CorrectDisposal/PageDisposalCorrections` methods preserve original versus explicit nullable current state across replace, void and reinstatement. Complete chain and actual owner/counter/source validation keep a damaged journal from restoring original proceeds. Validated current Disposal/summary/projection reads use the effective decision; summary proceeds remain integer zero when no current effect exists, not nullable. Financial updates advance Disposal/Asset/Item, validate complete proposed safe totals and atomically commit source/current/outbox/audit/original reply without Unit/Stock/location/movement or unchanged FTS changes. Ordinary disposal cannot recreate a retained voided record. Verified pre-migration snapshots and all-pending DDL/checksum rollback remain mandatory. The protected correction HTTP operations and stateless adapters now delegate to these services; the reviewed Disposal-finance screen is available. See [Audited Financial Corrections](financial-corrections.md).

Migration 0019 adds explicit unverified status for every retained Media row, an empty-by-default link description, stable Media/owner link indexes, and independent source-only Media/MediaLink current projections. It preserves the original storage key, metadata claims, negative sort positions, multiple legacy covers, existing counters/current and frozen bytes, counter-only identities and certified dataset epoch. Existing legacy metadata is never evidence of verified bytes, GPS removal or an existing thumbnail; newly materialized thumbnail fields are null. Go validates UTF-8 and native-NUL bounds, safe integers, digest representation, actual owners and counters after SQL and again after ledger writes, before COMMIT. Invalid source, missing required materialization, ignored checksum writes or late ledger damage roll back the whole pending transaction and retain the verified database-only snapshot. Item, Unit and Location deletion now check complete affected Media memberships, remove only the owner's links, emit independent tombstones and coalesce Media revision advances without altering sibling links, OCR or files. Authenticated Media metadata and scoped link-page HTTP reads use actual source and related counters, retaining independent Media/link revisions and signed live continuations without exposing storage keys or inventing thumbnails. A protected HTTP attachment operation independently binds the original Media and owner proofs, validates both complete memberships and atomically advances the new link, Media and owner scopes. Protected link editing binds only the original independent link proof, preserves explicit no-op receipts and coalesces actual Media/owner changes. The protected unlink operation binds that row proof, removes only its link and publishes an independent tombstone while preserving the Media and sibling links. Private image sanitization, thumbnail storage and publication groundwork are implemented, but retained metadata alone does not prove current file integrity. Public HTTP upload, global deletion, authenticated content/thumbnail streams, full sync and encrypted backup of Media bytes remain unimplemented; see [Shared Images and Media Links](media.md).

Migration 0020 prevents replacement-style inserts from silently deleting retained mutation, location, inventory, Purchase and Asset history or overwriting an existing frozen sync row. It guards each declared primary and alternate unique identity as well as explicit hidden rowids other than SQLite's `-1` before-insert sentinel. Every HomeBox connection enables recursive triggers too, so existing delete guards also reject a replacement targeting an actual hidden rowid of `-1`. Regular Purchase/Asset profile updates remain available; frozen sync rows may still be explicitly deleted for retention, but a replacement may not overwrite them. If an unsupported retained sync sequence of `-1` exists, an automatic append fails closed because the pinned SQLite runtime uses that same sentinel before assigning a sequence; stop and investigate the database instead of silently rewriting history. The migration preserves source, counters, current/frozen bytes and the certified epoch. It does not implement the retention service or complete sync. These guards are not protection against an operator with unrestricted raw SQLite access who disables connection safeguards or changes the schema; do not bypass HomeBox's process lock or write the database out of band.

Migration 0029 adds initially empty private snapshot-seal, row-proof and signer-dependency tables without assigning proofs to existing snapshots. A seal requires a ready manifest, contiguous ordinals and a stored proof for every row; SQL protects sealed rows and manifest metadata against updates and replacement, but does not authenticate the proof bytes or their source. A sealed snapshot with hidden rowid `-1` causes automatic snapshot inserts to fail closed because SQLite uses the same pre-insert sentinel. Explicitly deleting the snapshot still cascades to its proof rows, so future retention must protect the signed lifetime. The server refuses to regenerate a missing key while a snapshot signer or proof remains; first pinning cannot claim unknown proofs, and search publication and new keyed Media commands preserve the independent snapshot marker. Original-key receipt replay does not require current snapshot state. None of this makes bootstrap, retention or offline sync available. See [Offline Replica and Safe Draft Protocol](../contracts/sync.md).

Migration 0030 adds partial `(entity_id, entity_revision)` lookup indexes for retained Item changes and snapshot rows. It does not rewrite source, current or frozen payloads, proof bytes, counters or dataset epoch. A private, explicitly reauthenticated one-Item backfill checks those retained revision bounds and actual Item/Category source before publishing a missing current Item and frozen upsert in one transaction. Existing valid current bytes remain unchanged on an audited no-op, and a new upsert advances the Item's own revision. This is not a bulk backfill or enabled offline synchronization; see [Offline Replica and Safe Draft Protocol](../contracts/sync.md).

Migration 0031 adds corresponding partial revision indexes for `ai_review` changes and snapshot rows, without rewriting existing source, current or frozen bytes, counters, proofs or the dataset epoch. The private free-text decision service uses these retained bounds, actual review/Item revisions and approved search publication in one transaction. The indexes cannot prove missing history, and the protected review PATCH currently supports only free-text fields; complete legacy backfill and synchronization remain unavailable. See [AI Review Sources](ai-reviews.md).

Migration 0033 adds a non-unique binary `(sha256, id)` Media index for exact retained-digest claim discovery. It preserves duplicate claims and all source, projections, history and private files; the index itself verifies no image bytes. The completed-session page, exposed by the optional protected `GET /api/v1/media?sha256=...` filter, validates actual Media metadata and lookahead but does not establish ownership or implement image search. See [Perceptual Image Hashing](ai-image-hash.md).

Migration 0034 adds a non-unique binary index on `(serial_number, id)` for Units with a non-null serial number. It preserves leading zeros, case and shared serials. After the explicit offline migration, check an exact serial against its original Unit, Item and location path, and compare Stock quantities in base units. Retrying an earlier receipt can return the original quantity even after consumption; use the current balance for verification. The pre-migration snapshot covers the database only. Do not restart a schema-33 image against the upgraded database.

The migration-time partial backfills do not copy legacy search/OCR caches, fabricate mutation/outbox events, alter stock quantities or enable the full 22-entity frozen sync protocol. The private `Assets.RecordUsage` and `RecordCost` producers now append actual immutable source with real deferred audit, independent revision-one events and original Asset proofs. They validate complete proposed exact totals/references, advance only Asset/Item financial aggregates and leave legacy raw keys null; no additional migration or physical lifecycle effect is required. Protected HTTP endpoints expose these operations; purchase integration uses the separate producer described below. The private `Assets.Retire` and `Dispose` commands additionally bind original independent Asset and Unit proofs and atomically publish the actual financial/physical dependencies. They retain last placement, distinguish explicit financial dates from server-accepted physical movement time and do not repeat removal for an already disposed retained Unit. Complete exact Asset/Unit/nullable Disposal before/after and original request remain in the existing immutable owner ledger; eligible equal intent needs no new projections. Protected HTTP endpoints expose these lifecycle commands; they require no new migration, invented legacy before-image or offline payload shape change. The existing `Purchases.CreateLine` producer now separately validates actual matching purchase-basis Asset authority and complete proposed financial source, then publishes Asset/Purchase/Line/coalesced Item/approved search/current/outbox/audit/original response atomically. Zero-paid history advances its financial aggregate; unallocated/sibling spend never does. Original Item proof freezes profile interpretation, source writes require one row and final Line/profile/counters must match; manual basis, currency mismatch and unsafe totals still reject without partial success. No physical Unit/location/movement, automatic opt-in, profile decision history or additional request proof is added. The linked catalog guide describes implemented Go/HTTP row writes, complete tag-set replacement, owned signed pages and reviewed browser maintenance; the holding guide distinguishes working financial lifecycle screens from unfinished public physical-history reads.

The private `Assets.Page/PageUsage/PageCosts` services now also read actual source through authorized signed live paging, with real owner/counter/correction/lookahead checks and no publication/repair or frozen-snapshot claim. Global criteria bind resolved home timezone and exact-Unit same-purchase/civil rules; owned event collections acquire no timezone/aggregate/new-money policy. Their 15-minute/2048-byte purposes remain independent of every older collection. This requires no migration or public/offline payload change. All eleven dedicated Asset HTTP routes now delegate to these actual services behind normal Origin/session/CSRF/version/key/peer gates. Five strict 128-KiB readers preserve required null/zero intent and original Unit/Item/Asset scopes; final SQL checks after body reading reject stale proofs/revoked sessions. Resource ETags remain independent and lists/summaries have none. Verified TLS, parser fuzz and actual compiled-server/socket response-schema checks cover the HTTP boundary; all eleven stateless runtime Asset adapters additionally preserve whole original contexts/independent replies without rebase/replay or installing frozen results. Complete bracketed profile/detail/selected-history/lifecycle read models are additionally implemented without source repair or page-derived eligibility. All five exact raw form/proposal models also retain explicit nullable/zero intent, original source proofs and unconverted drafts through whole interpretation adoption without claiming ledger eligibility. All five volatile commands additionally retain complete original source/body/key snapshots, explicit nullable Disposal review context and selected correction history without introducing extra proofs or financial eligibility. The shared controller requires explicit single-flight confirmation and invalidates dependent reads without installing historical replies; potentially physical lifecycle also refreshes locations. Strict runtime/type and private actual-SDK/Go browser checks are distinct from the additional responsive Asset screen checks. Those screens use the same complete sources/raw forms/original commands, including an authoritative current-posted financial table, without new persistence, schema or eligibility logic. Reviewed Purchase allocation and Disposal-finance correction/history screens are available separately.

Before changing an existing database, the runner:

1. Validates known history, checksums, SQLite integrity, and foreign keys.
2. For legacy adoption, compares actual schema definitions with the exact supported reference, checks tree cycles/tracking modes, and requires any necessary unit mapping.
3. Checks unprivileged available space on both the database and snapshot filesystems. Each check requires at least twice the logical database size plus a configurable reserve (default 16 MiB). Reported block counts use the filesystem fragment size when present, or the transfer block size if no fragment size is reported; invalid or overflowing counts fail closed. These checks do not reserve space or necessarily account for user quotas, and available space may change before or during the upgrade.
4. Takes a consistent snapshot through SQLite's Online Backup API, including committed WAL contents. It does **not** copy the active main database file.
5. Converts the completed snapshot to a self-contained rollback-journal database, verifies integrity/FKs, computes SHA-256, and publishes a checksum marker.
6. Applies all pending migrations and checksum records in one transaction. A failure rolls back every pending migration, including preceding migrations from the same attempt.

A failed upgrade retains its verified recovery snapshot. A fresh installation has no previous database to back up. Re-running migration on an already current database is a no-op after history/integrity validation.

This transaction rollback is not a promise of arbitrary application downgrade. Once a new application has written data under a new schema, an older binary must refuse it unless compatibility is explicitly supported. A schema-incompatible recovery requires a matching verified database **and media** set, a stopped application, and the full restore procedure; never overwrite a live SQLite file or discard WAL files to force a downgrade.

## Legacy reference adoption

The supported historical inputs are the exact reference schema version 1 (v0.7) and version 2 (v0.9), with no checksum ledger. Adoption is never automatic:

```sh
./bin/homebox db migrate \
  --database ./data/homebox.sqlite \
  --allow-legacy \
  --backup-dir ./data/migration-backups
```

The actual DDL must match the known reference. Custom tables, missing indexes, cyclic location/category trees, invalid foreign keys, and unit/quantity tracking mismatches are rejected. The original data is not "repaired" by dropping or recreating it.

A legacy item with `unit_code` other than `pcs` requires explicit operator-certified precision metadata. Example `legacy-units.json`:

```json
{
  "the-existing-item-id": {
    "base_unit": "g",
    "scale_factor": 1000
  }
}
```

```sh
./bin/homebox db migrate \
  --database ./data/homebox.sqlite \
  --allow-legacy \
  --legacy-units ./legacy-units.json
```

This certifies that existing integer counts are already expressed in grams and display as kilograms. A stored `quantity_base` of 1500 remains 1500 and displays as 1.5 kg. The runner never multiplies existing stock automatically. If old data uses a different meaning, stop and plan an audited conversion instead of inventing a mapping. Every non-`pcs` item needs a mapping; unknown/extra IDs, nonpositive scale factors, duplicate item IDs, unknown JSON fields, and oversized files are rejected.

Adoption rotates the dataset epoch while preserving the server-instance identity. Projection backfill and HTTP sync are separate implementation gates; adoption alone does not make a legacy offline replica ready.

## Operator-requested database snapshot

Use `db snapshot` for a **local, unencrypted database-only checkpoint** before maintenance, even when no migration is pending. It is not an export, a complete backup or a restore command. It can contain password hashes, sessions, private inventory, and other sensitive data. No media files, external configuration or TLS material are copied.

1. Stop the server and any other writers. Use the database owner's account and a trusted private local data directory, outside any web root. Do not use a source-photo directory, shared mount or filesystem alias. Ensure there is room for twice the logical database size plus a reserve (default 16 MiB). Space checks do not reserve disk space.
2. Specify the existing, current database and explicitly acknowledge the scope:

   ```sh
   ./bin/homebox db snapshot --database ./data/homebox.sqlite --confirm DATABASE_ONLY
   ```

3. Require a zero exit status. Keep the returned `snapshot_path` and its adjacent `.sha256` file together in the new `migration-backups/database-only-*/` directory beside the database. The shared snapshot writer uses a `migration-*.sqlite` filename even though this operation does not run migrations. Keep the JSON result private. It reports `scope: database_only`, `encrypted: false`, `media_files_included: false`, the schema version, SHA-256, and counts of Media and pending object records. Those counts are not a file inventory or evidence that any object is present.
4. To check it again, use `db verify-snapshot --snapshot PATH` with the exact returned path. **Never serve, migrate or run `db check` against the saved file**: opening it as a live database can change its bytes. A test copy must be separate, disposable and isolated. It still contains the original authentication and dataset state; this is not a safe production cutover.

The command takes the normal exclusive owner lock and checks schema history, integrity and foreign keys. It uses SQLite's Online Backup API (including committed WAL), verifies the self-contained snapshot and checksum marker, and closes the source before reporting success. It refuses linked database files, an adjacent `.sha256` marker on the source, and linked or permissive output directories. Use `--timeout` and `--reserve-bytes` as for migration. Failed or interrupted runs may leave private files; do not rely on those outputs or delete the previous verified copy. The adjacent checksum detects accidental corruption, not malicious replacement of both files. Never move an unencrypted copy off-host.

## Verify snapshot media references

With all writers stopped, use a **trusted, closed, current-schema snapshot** with its original checksum marker and a separate, stable private directory of content-addressed objects. Use the actual snapshot path and the existing object directory, not a source photo directory, staging directory or public folder. Both inputs must remain under operator control throughout the check.

```sh
./bin/homebox db verify-media --snapshot "$SNAPSHOT" --objects "$OBJECTS" --timeout 10m
```

The command first verifies the database snapshot, including integrity, foreign keys and migration history. It checks retained Media and owner links against their counters and current projections, then hashes every referenced original and recorded thumbnail, including those of unlinked Media. It derives only `sha256-<lowercase digest>` names, never follows a legacy storage key, and rejects missing, nonregular, linked, permissive, wrong-length or mismatched objects. Use private directories (`0700`) and single-link regular object files (`0400` or `0600`), without symlinked path components. It does not create directories, run recovery, generate derivatives, change verification status or delete files.

Require a zero exit status. The JSON counts `original_references`, `thumbnail_references` and `owner_links` are references, **not** unique file counts. Zero references do not prove an empty directory. On failure no partial totals are printed. Stop if a pending upload journal, unverified historical claim, unsupported schema, invalid link or file mismatch prevents verification. Investigate using the trusted source; do not remove journal records, substitute files, or edit a saved snapshot to make it pass.

This checks the supplied files against the supplied snapshot, not storage ownership, unreferenced extras, image decoding, the authenticity of the checksum marker, or protection against concurrent modification. It does not package or encrypt anything, reset sessions, or prove an off-host backup or successful restore.

## Create a local encrypted recovery set

Run this **on a trusted Linux host**, not in the minimal server container. Use the matching HomeBox binary, a maintained `/usr/bin/gpg` (tested with GnuPG 2.4.8), and a local filesystem supporting anonymous `O_TMPFILE` and no-replace linking. No network destination is configured. This is a local packaging step, not a production restore procedure.

1. Stop all writers and keep them stopped from snapshot creation through packaging. Create a fresh [database checkpoint](#operator-requested-database-snapshot) and identify its matching [private objects directory](#verify-snapshot-media-references). With no Media records, use a dedicated empty `0700` directory. Never point the command at source originals. Do not use an untrusted snapshot or treat the marker as proof of its origin.
2. Provision a **separate random key** using a trusted secret generator: exactly 32 cryptographically random bytes encoded as 64 hex digits, optionally followed by one LF. Preserve the exact case: GnuPG uses the hex text as its passphrase. Store it as an owner-only, single-link regular file (`0400` or `0600`) in a separate `0700` directory. Keep it outside source, snapshot, object, public, backup and Git trees. Keep an independent protected copy of the key; losing it loses access. The CLI validates format and permissions, not entropy. Never supply the secret itself on the command line.
3. Allow room beside the snapshot for the database, distinct referenced objects, tar headers, manifest and encryption overhead. Set `SNAPSHOT`, `OBJECTS` and `KEY_FILE` to **paths only**. Acknowledge that the set includes sensitive authentication data and private media:

   ```sh
   ./bin/homebox db archive --snapshot "$SNAPSHOT" --objects "$OBJECTS" \
     --key-file "$KEY_FILE" --confirm ENCRYPT_PRIVATE_DATA --timeout 10m
   ```

4. Require a zero exit status and `stream_round_trip: true`. The returned `archive_path` is the snapshot name plus `.tar.gpg`. Record `archive_sha256` (the ciphertext checksum) in a trusted record **independent of the archive storage** before transferring anything. The command never replaces an existing output. A late filesystem or reporting error can leave a file even on failure; preserve previous verified copies and investigate rather than relying on that file. The input database snapshot remains sensitive and **unencrypted**. Do not transfer that input or the key with the encrypted file.

The command runs the snapshot/media checks and streams a tar directly into GnuPG symmetric encryption. The key travels on a dedicated descriptor, not in the tar or subprocess arguments. Before publishing the private ciphertext, it decrypts it into a SHA-256 calculation and compares the entire stream with the one supplied to the encryptor. No separate plaintext tar is written. This detects a failed local readback, not future corruption or replacement of an off-host copy.

Format 1 contains `db/homebox.sqlite`, its regenerated `db/homebox.sqlite.sha256`, distinct `objects/sha256-<digest>` files for every recorded original and thumbnail, and `manifest.json`. The manifest identifies the packaging version/build, schema, server instance, dataset epoch and UTC packaging time, with sizes and SHA-256 values for the database and objects. It is not a directory dump. Unreferenced files, staging and storage-owner markers, external settings, TLS material and key files are excluded. Manage deployment configuration and secrets separately.

Do not directly extract a received archive into a live data directory or reuse restored sessions. This command neither transfers a copy off-host nor performs a restore.

## Copy an encrypted archive for handoff

Use `db copy-archive` on a trusted Linux host to prepare one ciphertext file for transport or to copy a returned file into private local storage. Set `ARCHIVE` to the absolute path of the `.tar.gpg` file and `EXPECTED_SHA256` to the original `archive_sha256` recorded independently after successful `db archive` creation. **Never supply a checksum calculated from an untrusted file.** This keyless operation checks byte equality, not whether an arbitrary input is encrypted or recoverable.

Set `DESTINATION` to the absolute path of a new, empty, owner-only `0700` directory outside the checkout, public frontend, source data and key directories. Use stable, canonical paths without symlinks or concurrent writers. The input must be a single-link regular file owned by the operator, mode `0400` or `0600`, at most 64 GiB. The destination needs local locking, `O_TMPFILE`, no-replace linking, file and directory sync, and free space of at least twice the file size plus 16 MiB. Confirm the intended volume is mounted first; an ordinary directory on the source disk is not independent storage.

```sh
./bin/homebox db copy-archive --archive "$ARCHIVE" --sha256 "$EXPECTED_SHA256" \
  --destination "$DESTINATION" --confirm COPY_CIPHERTEXT --timeout 10m
```

The command checks the source before copying, syncs and hashes the full temporary copy, then publishes `recovery.tar.gpg` with mode `0600` without replacing an existing name. It does not open the decryption key, copy neighboring files or contact another host. Require a zero exit status, `copy_verified: true` and the expected `archive_sha256`. A late sync or reporting failure can leave a named file: preserve it, investigate, and use a new directory for any retry. Keep the previous verified backup.

Transfer only `recovery.tar.gpg` through an approved channel to independent storage. Keep the trusted digest and key separately. Retrieve a fresh copy from that storage and follow the verification and isolated drill below. A local readback is not evidence of off-host delivery, retention, independent key custody or successful recovery.

## Verify a returned encrypted recovery set

Use a trusted host and the matching binary. Copy the encrypted file to a private local directory as an owner-only, single-link `0400` or `0600` file. Set `ARCHIVE` to that copy and `EXPECTED_SHA256` to the **original, separately protected** `archive_sha256`. Never compute the expected value from a received file or trust a checksum delivered alongside it. If there is no trusted record, do not run this procedure on an unknown archive. Use the separate original `KEY_FILE` as above.

Prepare a disposable, private, encrypted local workspace, outside any served tree, repository, running database or real photo source. Set `SCRATCH` to a newly created, empty, owner-only `0700` directory named `.homebox-recovery` inside that workspace. No symlinks, other users or concurrent writers. For older scripts, update the scratch path only. Never move or rename existing checkpoints or managed media. The archive format is unchanged. Allow at least four times the ciphertext size plus 16 MiB, additional filesystem overhead and enough free inodes. Scratch requires `O_TMPFILE` and local locking.

```sh
./bin/homebox db verify-archive --archive "$ARCHIVE" --sha256 "$EXPECTED_SHA256" \
  --key-file "$KEY_FILE" --scratch "$SCRATCH" --confirm VERIFY_PRIVATE_DATA --timeout 10m
```

The command hashes an anonymous copy before decryption. Only after GnuPG succeeds does it stage the SQLite database, marker and objects as private files. It checks integrity, foreign keys, migration history, media references and hashes. It reconstructs the canonical format 1 stream from these files and compares its digest with the entire decrypted stream, including the manifest, names, order and end marker. Repacked archives are not supported. Verification limits: 64 GiB ciphertext, plaintext no larger than the ciphertext (uncompressed format), 65,536 distinct media objects and 16 MiB manifest. Do not rely on larger sets without a separately tested recovery path.

Verification also reads the recovered inventory in the same read-only transaction as the media check. It compares current projections with their source records, including Item revisions and approved search data, Unit placement, location paths, exact Stock balances, location and inventory events, asset profiles, usage, costs and disposals. A missing or contradictory projection can fail verification even with a correct file checksum. Packaging still permits capturing such a checkpoint; keep earlier verified sets and investigate the source rather than editing a backup.

Require exit status zero and `archive_verified: true`. Compare `original_references`, `thumbnail_references`, `owner_links` and the `inventory` object against independent expectations. The latter reports `live_locations`, `items` (including archived), `units` (including disposed), `nonzero_stock_rows`, `zero_stock_rows`, `location_events`, `inventory_events`, `asset_profiles`, `usage_events`, `cost_events` and `active_disposals`. These are row counts, not totals across different measurement units or currencies. They cannot prove that all historical events were recorded.

Temporary files **contain private data** and are removed on normal completion, not securely erased. An interruption, replacement or cleanup failure may leave sensitive files. Keep the workspace private and inspect it before disposal. Never start a server against scratch.

For an additional **access reset rehearsal**, append `--rehearse-access` to the verification command above. Only after full verification does it load the database from the same decrypted stream into private SQLite memory. The database member must be at most 64 MiB for this option; allow memory for multiple copies, SQLite and verification overhead, and protect swap and crash dumps. A failed rehearsal fails the command without a success report. The default verification does not run this step.

Require `access_reset_rehearsed: true` in addition to the normal checks. In the disposable copy only, one transaction rotates the dataset epoch, preserves the server identity, revokes outstanding sessions, removes bootstrap and reauthentication capabilities, records a drill event and rechecks inventory, integrity and foreign keys. The copy and its audit event are discarded. No credentials, epoch or session identifiers are printed. The command does not log in, rebuild epoch-bound sync history or validate offline replication. Never replay an old command against a new epoch: its old receipt may no longer apply.

Neither mode changes the archive or live sessions, performs an external transfer, rebinds media ownership or produces a usable restored installation. Do not use this drill as a production cutover.

## Stage an isolated recovery checkpoint

On a trusted Linux host, first run the verification above and check the expected counts. For a retained **unencrypted** copy, use a different, empty `0700` directory named `.homebox-recovery` in a dedicated disposable local workspace on encrypted storage. Set `STAGE` to that directory. The same path, key separation, locking and space rules apply. Do not use a source photo directory, an existing application directory, a repository or a shared mount. Keep concurrent writers out. Protect swap, dumps and logs. Both the archived and access-reset database members must fit the 64 MiB limit; allow memory for several copies. The filesystem must support atomic no-replace directory rename.

```sh
./bin/homebox db stage-archive --archive "$ARCHIVE" --sha256 "$EXPECTED_SHA256" \
  --key-file "$KEY_FILE" --scratch "$STAGE" --confirm STAGE_UNENCRYPTED_COPY --timeout 10m
```

This repeats complete verification and always resets access in an isolated database copy. It retains the new epoch, revoked sessions and `recovery_access_drill` audit event, not the original database checksum. Password hashes, server secrets and private data remain sensitive. It writes a fresh checksum marker and the referenced objects, not storage owner markers or deployment secrets. It checks the saved database, inventory and media again before publishing `recovered` without replacing any destination. The command never targets a running database.

Require exit status zero, `archive_verified: true`, `unencrypted_copy_staged: true` and matching counts. Recheck the retained files independently:

```sh
./bin/homebox db verify-media --snapshot "$STAGE/recovered/homebox.sqlite" \
  --objects "$STAGE/recovered/objects" --timeout 10m
```

This is a private read-only checkpoint for inspection, **not** an active storage layout. Do not serve it, remove the marker, copy it over a running database, or replay old requests. There is no production cutover or rollback in this command. Keep the verified ciphertext, separate key and original digest. On error, interruption or lost output, quarantine the entire workspace. Private temporary files, a `.partial-*` directory or even the published directory may remain if a final sync or reporting step failed. Never assume cleanup or retry in place; investigate and use a fresh workspace.

## Prepare a writable recovery drill

Use `db prepare-drill` **instead of** `db stage-archive` when a separate writable copy is needed for a rehearsal. It starts from the original verified encrypted archive and separately trusted digest, never an existing plaintext tree. Use a new private disposable `.homebox-recovery` directory as `STAGE`, with the same restrictions and 64 MiB database limit as staging. Allow at least six times the encrypted file size plus 16 MiB, inode and filesystem overhead and room for later writes. Both outputs are **unencrypted**. Use an isolated, trusted, single-user host, not a live installation; do not connect other clients or workers. Restored passwords and secrets reflect the checkpoint, not changes made since.

```sh
./bin/homebox db prepare-drill --archive "$ARCHIVE" --sha256 "$EXPECTED_SHA256" \
  --key-file "$KEY_FILE" --scratch "$STAGE" --confirm PREPARE_WRITABLE_DRILL --timeout 10m
```

Require zero exit status, `writable_drill_prepared: true` and the normal staging checks above before continuing. On failure, quarantine the whole workspace as for staging. The operation publishes both copies together without replacing an existing directory:

- `recovered/homebox.sqlite` and `recovered/objects` are the read-only checkpoint to recheck with `db verify-media`.
- `recovered/drill/homebox.sqlite` is the **only** writable database. Its `.media` sibling has independent files and fresh owner markers bound to the new database device, inode and exact absolute path (the host path by default). Do not move the directory, change the mount path, remove markers, or mix either copy with another installation.

For a [Docker drill](container.md#rehearse-encrypted-recovery-in-docker), add `--docker` **when preparing the new workspace**. It binds the new media to `/data/homebox.sqlite` instead of the host path and reports `docker_media_binding: true`. It does not write to the host's `/data`, change existing markers or relax runtime checks. Use the linked container procedure instead of the host-only check that follows. Preparing for the wrong path requires a fresh workspace and the original verified archive.

```sh
DRILL_DB="$STAGE/recovered/drill/homebox.sqlite"
./bin/homebox db check --database "$DRILL_DB"
```

Check integrity, foreign keys and WAL mode. The preparation command does not start a service. For local synthetic development only, use the normal non-root `serve` command with `--database "$DRILL_DB"`, a separate trusted web build and `--listen 127.0.0.1:0`. Keep the entire workspace outside all web roots. Use a fresh browser profile without previous cookies or drafts. Sign in again, check actual inventory, make a reviewed test movement and check it again after stopping and restarting the test service. Never replay pre-restore commands. Stop the service and recheck the untouched checkpoint before securely disposing of the isolated workspace. This is not a production cutover, a sync-history rebuild or a procedure for merging test writes back into live data.

## Synthetic recovery drill

For a reproducible **synthetic** write drill on a development host with the Go dependencies cached and GnuPG installed, run from the repository root:

```sh
HOMEBOX_TEST_ARCHIVE_CLI=1 GOPROXY=off GOMAXPROCS=2 go -C server test -mod=readonly -p 1 -parallel 1 -count=1 -timeout=120s -run '^TestVerifyArchiveMediaCLI$' ./internal/store
```

This test builds the host CLI, encrypts a disposable inventory with generated images and lets the source fixture expire. It checks that the source snapshot and objects are absent before verifying the local encrypted copy. It checks the recovered database against the original digest, rehearses access reset and confirms rejection of a previously valid session, reauthentication grant, Stock cursor and private delta cursor.

In a new disposable `.homebox-recovery` tree the test initializes fresh storage ownership for that database, without copying owner markers. It restores only digest-named objects from the verified synthetic archive. Before and after Stock transfer, Unit movement and reopening, it checks authenticated Item, Unit and Location links, the unlinked image and the decoded originals and thumbnails. It checks the drill audit, placement and balances, rejects repackaging with missing objects, then packages and verifies the recovered data alone. It also runs `db prepare-drill`, checks the writable database using `db check`, repeats the authenticated inventory and media checks on that exact copy and verifies that the checkpoint digest and objects are unchanged. This test does not exercise HTTP image delivery, a real backup or a separate host.

### Browser recovery drill

Use a Linux development host with the same prerequisites, the locked Node toolchain and dependencies, and the project's Chromium installed. From `web/`:

```sh
npm run build
HOMEBOX_TEST_ARCHIVE_CLI=1 GOPROXY=off GOMAXPROCS=2 npm run test:e2e -- tests/e2e/recovery-drill.spec.ts tests/e2e/photo-preview.spec.ts tests/e2e/qr-label-ui.spec.ts --grep 'prepared drill|encrypted photo recovery|encrypted QR recovery' --workers=1 --project=phone --project=desktop --reporter=list
```

Without the opt-in the recovery tests are skipped. Each uses its own temporary database, credentials, GnuPG home and key. After stopping the source, the fixture runs `db snapshot`, `db archive`, `db prepare-drill` and `db check`, then starts the writable copy on the same loopback origin. Each case rechecks the read-only checkpoint separately with `db verify-media`.

The QR case saves a synthetic [Unit label](holdings.md) in memory before backup. After recovery, the previous session cannot read the Unit, and the label URL requires fresh login. Chromium feeds the original SVG to the fallback scanner via a synthetic camera stream. Check the restored placement, confirm one move, restart and scan the same label again. The Unit and Item IDs must remain unchanged, the Unit revision must advance once and the new location must match the independent API read. This tests the same origin, not a changed hostname, physical camera or independent decoder.

The inventory-only case requires the old session to fail, a new epoch on fresh login and the same server identity. In the browser it reviews and confirms a Unit move and Stock transfer, logs out, restarts the drill service and signs in again to check both balances and placement without extra writes.

The photo case starts with one synthetic PNG in a disposable private data directory and attaches it through authenticated HTTP to an Item, a Unit and a Location. Two same-name Items share a leading-zero UPC-A. The browser records their distinct barcode-to-Item associations before backup. The drill copies the ciphertext locally and moves the stopped fixture out of its original path before preparing the writable copy. The old session must fail for barcode search, content and link discovery.

After fresh login and again after service restart, search for the exact UPC-A and compare both Item IDs and their independent barcode IDs, not just the names or result order. The browser drill checks that the other Item still has no photos, then opens the intended Item's photos from its barcode result. It also checks the Unit and Location directly. For all three links it verifies the original link ID, compares the full response digest with the pre-backup image and decodes the displayed PNG. The checkpoint must still report one original, three links and no thumbnails. This exercises neither upload nor off-host transfer, real key custody or production recovery.

## Private migration snapshots

A successful existing-database migration returns `backup_path` and `backup_sha256`. By default the files are placed in `migration-backups/` beside the database:

```text
migration-<random>.sqlite
migration-<random>.sqlite.sha256
```

Verify a snapshot without modifying it:

```sh
./bin/homebox db verify-snapshot --snapshot ./data/migration-backups/migration-EXAMPLE.sqlite
```

Use the actual returned filename, not the example name. Verification checks the stored SHA-256, SQLite integrity, foreign keys, and self-contained journal mode. Missing/tampered markers or changed bytes fail verification.

**These are sensitive local recovery snapshots, not full disaster-recovery backups.** They can contain credential hashes, contain no media archive, and are not encrypted. Keep them inside the private data volume; do not expose them through HTTP or copy them to an unprotected destination. Full user-exportable/off-host backups must use the encrypted backup-set workflow when it is implemented. Never delete the only verified recovery copy automatically.

## Database filesystem storage observation

The protected, bodyless `GET /api/v1/system/storage` and its stateless browser adapter expose a completed-session observation of the logical file lengths of the owned database and its existing SQLite WAL, shared-memory and rollback-journal sidecars, together with the total and unprivileged-available space reported by the database filesystem. They reject queries, request bodies and content encoding. Successful responses are `no-store`, have no ETag, contain no paths, and preserve unmeasured Media and backup sizes as explicit `null`; zero is not used for an unknown scope. The Store validates the database identity and private regular-file metadata, bounds arithmetic to JavaScript-safe integers, and revalidates the session before returning. Metadata calls do not open another descriptor on the active database inode; opening and closing one could release SQLite's process-scoped POSIX locks.

These observations are not allocated disk blocks, a space reservation, a filesystem-integrity check, or an account quota measurement. File and filesystem values can change during or immediately after the read; identity checks do not eliminate all same-UID filesystem races. Media and backup directories are not scanned and can reside on different filesystems, so the endpoint is not a complete storage inventory. Request failures return no partial observation. After signing in, open **Server storage** from **Settings** to inspect this observation; a failed or offline read hides the previous values, and the screen never alters files.

## Architecture builds and tests

For a bounded daily backend check, run `make test-go-core` from the repository root on a Linux development host with a local race-capable Go toolchain, cached modules and `/usr/bin/gpg`. The target runs selected login, location, inventory, identifier, media and recovery tests, including the [synthetic recovery drill](#synthetic-recovery-drill). It uses disposable data, disables Go module downloads through the proxy, runs one package at a time with one parallel test slot and sets a five-minute test timeout per package. It does not use a live database or an operator's backup.

The daily check also exercises the schema 33 → 34 inventory upgrade, rejection of missing or changed migration checksums and newer schemas, rollback of pending migrations, and preservation of shared links during legacy Media upgrades. It covers the migration, snapshot and private media verification CLI boundaries. It clears `HOMEBOX_TEST_SCHEMA33_DIR` for this run so the upgrade case cannot export a fixture outside its test directory. Use the separate [Compose drill](container.md) to test the container upgrade.

This focused check excludes the 5,000-Item / 15,000-Media snapshot fixture. It is not a substitute for the full checks below, browser tests, Docker drills or off-host recovery verification.

```sh
make check
make test-go-pure
make build-linux
```

`build-linux` produces CGO-free Linux amd64 and arm64 executables under `bin/`. Cross-compilation proves that the source builds for those architectures; it does not prove that a particular Docker host, image, CPU, or mounted filesystem has passed runtime acceptance.
