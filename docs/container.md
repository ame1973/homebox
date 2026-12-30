# Docker deployment

Docker is the deployment model for HomeBox. Use the same Compose service on a development machine or another compatible host. The host operating system and vendor are not the acceptance criteria: Docker must run the Linux image for the selected architecture and provide the required mounts, permissions and network isolation.

| Host setting | Container path | Required access |
| --- | --- | --- |
| `HOMEBOX_DATA_DIR` | `/data` | Persistent, writable by the service UID. Holds `homebox.sqlite`, its sidecars and private application data. |
| `HOMEBOX_TLS_DIR` | `/tls` | Read-only. Supply `fullchain.pem`, `key.pem` and `ca.pem` before starting. |

The image supplies `/web`. Keep photos, recovery keys and backups out of the web root. HomeBox manages private media under `/data/homebox.sqlite.media` alongside the database. Preserve the entire data mount; no separate source-photo mount is required. Uploads are disabled by default.

To enable the [private upload API](media.md#private-photo-upload), set `HOMEBOX_MEDIA_UPLOADS=true` in the Compose environment and recreate the service. Use only a private local data mount supporting Linux anonymous staging (`O_TMPFILE`), hard links, advisory locking and durable sync. The service opens the database-bound media store and starts audited recovery before reporting readiness. If opening the store fails, do not replace ownership markers or remove files to force startup. Check the mount, UID and backup first. Set `HOMEBOX_MEDIA_UPLOADS=false` and recreate to disable intake and the worker without deleting stored photos or disabling verified reads. Review pending stages before backup. For the two confirmation steps and how to handle an interrupted request, see [Save a photo](media.md#save-a-photo).

## Validation status

This is a **development candidate**, not a 1.0 release. On 2026-12-21 a local Linux amd64 image built with Node 26.15.0/npm 11.21.3 and the current lockfile passed a smoke test using a synthetic self-signed certificate, explicit database migration and bootstrap, authenticated inventory writes, and persistence across a container restart. It does not establish trusted external deployment, other mount configurations, upgrade safety, media persistence, off-host backup/restore, or physical-device acceptance. Physical-device checks are deferred.

An authorized, anonymized npm audit on 2026-12-21 of the patched lockfile's dependency graph reported **no known advisories** in either production dependencies or the complete dependency tree. The earlier 2026-12-18 audit reported two critical and four moderate development-tool advisories; the lockfile now includes patched Vite, Rolldown, `cross-spawn` and `minimatch` versions. The audited copy used a generic root package identity and omitted scripts. An audit is a point-in-time check, not proof of security; a fresh authorized audit remains mandatory before release. The Node 26 container smoke used a clean tracked-source context with an anonymous root package identity and the current lockfile; it did not exercise unrelated uncommitted work or other architectures.

Local development, CI and the digest-pinned container frontend builder target Node 26.15.0/npm 11.21.3. Node 24.14.1 remains accepted in the frontend engine range during migration. The broader dependency update remains separate from this builder change.

## Boundaries and prerequisites

- Use Docker with Compose and a local POSIX-backed data mount. Verify numeric ownership, mode bits, locking and durable writes from inside the Linux container. On virtualized engines, check the filesystem actually presented to the container rather than assuming host paths have identical semantics. Do not use an SMB/NFS mount for the SQLite directory.
- Prepare a **new, dedicated, private** host data directory and a separate private TLS directory. The data directory and its parents must be accessible to the selected non-root UID/GID; the data directory must have mode `0700`. Do not point either mount at a source photo directory. Never put data, credentials, certificates or backups in the Git checkout or frontend directory.
- Provision `fullchain.pem` and `key.pem` for the exact browser origin, and a `ca.pem` trust anchor that validates that certificate. These are operator-supplied files; the private key must be readable only by its intended owner and must never be committed. The directories and files must already exist: Compose will not create missing bind-mount source paths. The application rejects a private key with unsafe hard links or a resolved path overlapping the frontend. Inside the container, the key target must belong to `HOMEBOX_UID` and have exactly `0400` or `0600` permissions. Both PEM files must be nonempty regular files, each at most 1 MiB. If a certificate manager supplies a group-readable key, provision a separate owner-only deployment copy through a trusted process; do not relax permissions or run HomeBox as root.
- Keep the actual non-root UID and GID numeric and nonzero. The service includes `--require-non-root` and refuses root user or group at startup. Offline commands also run under the configured UID/GID; do not override them with root or silently change ownership of existing data.
- The default port binding is `127.0.0.1` only. A LAN/VPN address requires an explicit `HOMEBOX_BIND_IP`, trusted HTTPS/DNS, and independent host/network firewall restrictions. Do not bind a wildcard address or rely on Docker port publishing alone as a firewall. This local smoke test did not verify external network policy.
- Review the Docker build context before building. `.dockerignore` excludes common private and generated paths, but the allowed source directories can still contain untracked or unexpectedly named private files. Build a reviewed, clean checkout; the image otherwise contains the current working-tree source. The build downloads pinned public Go/Node builder images and locked dependencies but does not submit an npm audit report during installation; a separate authorized audit is mandatory before release. The resulting `homebox:local` tag is local and is not a reviewed or published release digest.

## Build with local dependencies

The default Compose build fetches locked packages. To build the same Dockerfile without network access from build steps, use BuildKit with a dedicated `offline-deps` named context. Both pinned builder images must be available to the builder. `--network=none` applies to `RUN`, not registry metadata resolution or base-image pulls. Enforce any required network isolation separately.

Prepare `BUNDLE` as a **new private directory outside the checkout**. Use trusted caches populated only for this revision's lockfiles and the builder's OS and architecture. On an approved connected preparation machine you can use a disposable clean checkout, a fresh `GOMODCACHE` for `go mod download` in `server/`, and a fresh `--cache` for `npm ci --ignore-scripts --engine-strict --no-audit --no-fund` in `web/`. Check the lockfiles remain unchanged. Supply only:

- `BUNDLE/go/`: the module proxy tree from the dedicated Go cache's `cache/download/` (module paths with `@v` metadata, `.mod` and `.zip` files).
- `BUNDLE/npm/_cacache/content-v2/`: the locked package content from the dedicated npm cache, including required platform packages. This layout was tested with npm 11.21.3; it is not a stable interchange format.

Review both directories. Never send a personal cache, unrelated packages, credentials, configuration, logs or the whole working tree as the named context. The primary `.dockerignore` is not a filter for this separate input. From a reviewed clean checkout, set `BUNDLE` to its absolute path and `IMAGE` to an unused local tag:

```sh
docker build --pull=false --network=none --build-arg OFFLINE=1 \
  --build-context "offline-deps=${BUNDLE:?}" -t "${IMAGE:?}" .
.venv/bin/python -I tests/container_context.py --offline
.venv/bin/python -I tests/container_smoke.py --photo "$IMAGE"
```

The dependency steps run `npm ci` in offline mode and use a local Go file proxy with module verification. Both compilation steps disable networking even in the default build. The context test checks exclusions and requires each builder to reject empty dependency directories. For actual use, select the tested image in an isolated Compose project without rebuilding; a normal `docker compose build` does not use this bundle.

On 2026-12-29 the Linux amd64 multi-stage build passed with pinned Node 26.15.0 and Go 1.26.2, local locked inputs and Docker Engine 29.5.3. The resulting image passed the [encrypted recovery drill](#rehearse-encrypted-recovery-in-docker) and a separate schema-34 replacement and rollback with `--photo` against a compatible host-built development image. This does not verify connected package downloads, other architectures, release image provenance or off-host recovery.

## Local configuration

Set these variables in a private shell after preparing the directories and trusted certificate. The values below are placeholders, not actual credentials. The public origin must match the browser address and certificate, without a path or trailing slash. Do not save secrets in a Compose environment file or shell history.

```sh
export HOMEBOX_UID="$(id -u)"
export HOMEBOX_GID="$(id -g)"
export HOMEBOX_DATA_DIR="/absolute/path/to/private/new-data"
export HOMEBOX_TLS_DIR="/absolute/path/to/private/tls"
export HOMEBOX_PUBLIC_ORIGIN="https://127.0.0.1:8443"
# Optional: HOMEBOX_BIND_IP defaults to 127.0.0.1; HOMEBOX_PORT defaults to 8443.
docker compose config -q
```

`serve` refuses to start if the leaf in `fullchain.pem` is outside its validity period or its subject alternative names do not cover the host in `HOMEBOX_PUBLIC_ORIGIN`. Check the host clock and provision the correct DNS or IP certificate before restarting. The startup check does not establish CA trust; verify the certificate in the intended browser as well. A self-signed fixture in an automated test is not trusted-HTTPS deployment evidence. Review `homebox:local` before building: building this tag can replace an existing local tag. Do not publish this candidate image or rely on it for production data.

## Explicit initialization and startup

With the owning server stopped, an operator can build the candidate and initialize a **new, empty** private data directory:

```sh
docker compose build homebox
docker compose run --rm -T --no-deps homebox db migrate --database /data/homebox.sqlite
docker compose run --rm -T --no-deps homebox auth bootstrap --database /data/homebox.sqlite --output /data/bootstrap.token
docker compose up -d --no-build homebox
```

Migration is never automatic during serving. The bootstrap command refuses to overwrite an existing output file. Retrieve the token through a private trusted channel, open `/setup`, then sign in, rotate the initial password and sign in again as described in [HTTP Authentication](http-authentication.md). Do not put the token or passwords in a URL, Compose file, logs, screenshots, shell history or issue report.

The service uses a read-only root filesystem, drops Linux capabilities, sets `no-new-privileges`, and mounts TLS read-only. Its local HTTPS health check uses `ca.pem` to verify the origin hostname and the certificate before calling the loopback liveness endpoint; a healthy result does **not** verify database integrity, media integrity or backup recoverability. Certificates are read by the server at startup, so coordinate certificate renewal and a deliberate restart. The 64-MiB `/tmp` limit and process limit are initial safety bounds, not capacity guarantees.

The runtime image has no shell or Node runtime. Stop the service before any offline database command; the database owner lock must not be bypassed. A failed or uncertain write still requires original-key reconciliation; restarting is not proof that a write rolled back. Read [Database Operations](database.md) before migrations or recovery.

## Recover the administrator account

For a forgotten password on an existing installation, use the trusted operator host, the same Compose project, the same reviewed local image and the existing private mounts. Verify the database path and service UID first. This operation replaces the administrator password and revokes all sessions. It does not restore data. Do not run bootstrap or migration for this purpose.

Stop all service instances using this database. Choose an unused output name in the private data directory. Run each step separately and check its result before continuing:

```sh
docker compose stop homebox
docker compose run --rm -T --no-deps --pull never homebox auth reset-password --database /data/homebox.sqlite --output /data/owner-reset.txt --confirm RESET_PASSWORD
docker compose up -d --no-build --pull never --no-deps homebox
```

Never bypass the database lock. If the command fails or its outcome is unclear, check for a private delivery file before retrying: the change may have committed even if reporting failed. Do not overwrite an existing file. The password is delivered in the service user's `0600` file `owner-reset.txt` under `HOMEBOX_DATA_DIR`, not in command output. Retrieve it privately, sign in over trusted HTTPS, change it immediately and sign in again. The temporary password has no automatic expiry. Remove only the obsolete delivery file after confirming access. See [offline owner recovery](security.md#offline-owner-recovery).

## Upgrade and recovery limitations

For [local encrypted recovery sets](database.md#create-a-local-encrypted-recovery-set), run the matching host binary with GnuPG against private offline inputs. The minimal runtime image does not include GnuPG. Do not mount a recovery key into the serving container.

Before relying on real data or upgrading, establish an encrypted off-host backup and a tested isolated restoration procedure covering every authoritative data type. A database-only pre-migration snapshot is **not** a complete backup. Neither the local packaging command nor the disposable drill below establishes production recovery.

### Rehearse an offline schema 33 to 34 upgrade

On a development host with the local Go toolchain, cached modules, Docker Compose and a reviewed local schema-34 image, run from the repository root:

```sh
.venv/bin/python -I tests/container_smoke.py --shell --upgrade LOCAL_IMAGE
```

This inventory-only drill creates a synthetic account, nested locations, a serialized Unit and a 1,500 g Stock receipt using current Go test code on the first 33 checksummed migrations. It copies a consistent database into a fresh private bind mount. It never accepts an existing database or starts a historical service image.

The service must refuse the old schema. The drill runs `db migrate` offline, checks the original database identity, verifies the pre-migration database snapshot and runs `db check`. Over loopback HTTPS it signs in, checks the original location hierarchy, exact serial, asset code and balance, then consumes 125 g. After restart a fresh login must find the same Unit and 1,375 g. The snapshot must still hold the original inventory. `--shell` also checks the paired web build.

This is not a downgrade procedure or proof of an upgrade from a released image. It does not exercise media migration or replace the independent encrypted backup and restore requirement. Do not run an older image against the migrated database.

### Rehearse same-schema image replacement

Use two reviewed local Linux images, previous first, on a disposable test host. Do not supply a data directory, production credentials or a live Compose project. The test creates its own fixtures. Run from the repository root:

```sh
.venv/bin/python -I tests/container_smoke.py PREVIOUS_LOCAL_IMAGE CANDIDATE_LOCAL_IMAGE
.venv/bin/python -I tests/container_smoke.py --shell --upload PREVIOUS_LOCAL_IMAGE CANDIDATE_LOCAL_IMAGE
```

For the second command, both images must support `HOMEBOX_MEDIA_UPLOADS=true` and the same storage layout. The drill enables uploads only in its temporary project. The previous image uploads a synthetic 64 × 48 PNG and attaches it to the quantity Item. The candidate verifies it, moves the Unit, then uploads a different 2 × 3 PNG and attaches it to the Unit's parent Item. Each upload must start unlinked. After switching back, a fresh login must see both original identities, digests, byte lengths, revisions and distinct Item links. The verifier checks the private response headers and rejects anonymous and cross-origin reads. This uses the HTTPS API, not the single-image `--browser --upload` workflow or the offline `--photo` fixture.

The test resolves both images to distinct local IDs. It initializes only the previous image's test installation, writes nested inventory and restarts. On each switch it checks that the incoming image respects the running owner's lock, stops the owner, requires a successful offline `db check` with unchanged schema, and recreates the service without pulling or building. It verifies the actual image ID, health, runtime restrictions and fresh login. A separate synthetic ledger tests rejection of a newer schema. **Never edit migration records in real data.**

The two-image drill uses the authenticated HTTPS API. The previous image places a serialized Unit in the child box and registers the same leading-zero UPC-A on its Item and on a separate quantity Item. The candidate must first find the original Unit and both barcode-to-Item pairs. It then moves the Unit into the parent room using the Unit's own revision and transfers 500 of 1,500 g using the quantity Item revision. Before and after switching back, the drill checks the complete moved Unit (including its incremented revision, unchanged asset code and exact serial), both independent barcode identities and the 1,000 g / 500 g balances. The previous image must also read the candidate's updated quantity Item revision.

On 2026-12-30 a local Linux amd64 schema-34 pair passed both the inventory-only and `--shell --photo` variants with pinned multi-stage images. The latter also verified the synthetic PNG, Item link and 91 public resources. This is an image-only rollback: it preserves candidate writes rather than restoring the old database contents.

On 2026-12-28 the local amd64 drill passed on schema 34 between two development images. The candidate used Node 26.15.0/npm 11.21.3 and Go 1.27.5 compiled from clean tracked source with cached dependencies, then packaged in a scratch runtime. The standard multi-stage Dockerfile build with networking disabled could not download uncached Go modules. The drill does not certify that build, a released image pair, a migration between schemas, or rollback of every feature.

For an operator decision, record the previous and candidate image identities, review schema **and** application/data compatibility in both directions, and validate the exact pair on isolated data before any cutover. Keep writers stopped for offline checks. Never run `db migrate` just to make an image-only rollback pass. If a check fails, a migration was applied, or compatibility is uncertain, keep the installation offline and preserve its current state. Reconcile any writes since the backup before an approved recovery using a verified matching database and media set. Do not force an older binary onto a newer database.

## Repeating the local smoke test

The build-context exclusions can also be checked with synthetic files only:

```sh
.venv/bin/python -I tests/container_context.py
```

This check verifies a sample of allowed source and excluded secret/media/generated names; it cannot prove that every private file in an allowed source directory is excluded.

To verify the deployed frontend as well as the API, put `--shell` first. Use images that support the current public shell format and authenticated system version endpoint:

```sh
.venv/bin/python -I tests/container_smoke.py --shell --photo UNIQUE_LOCAL_IMAGE_TAG
```

After restart and each replacement the test compares the authenticated build ID with the public descriptor, worker configuration and HTML. A separate cookie-free HTTPS client checks `/`, `/login`, `/scan` and the fixture Item's holdings route, rejects redirects and verifies each listed public resource's MIME type, length, SHA-256 and cache policy. It expects `404` for internal build metadata and `401` for anonymous system version requests. It reads the worker's generated JSON, not executable code.

On 2026-12-29 the local Linux amd64 multi-stage candidate served all 90 listed resources during encrypted recovery and during a separate schema-34 photo replacement and rollback. This verifies HTTPS delivery against the fixture CA, not browser rendering, service worker installation, offline operation, external trust or release authenticity.

For a browser check, use a clean checkout matching the image. Install the locked frontend dependencies and Playwright Chromium with the Node version in `.node-version`. Put that Node on `PATH`. Use one local image only:

```sh
.venv/bin/python -I tests/container_smoke.py --browser --photo UNIQUE_LOCAL_IMAGE_TAG
.venv/bin/python -I tests/container_smoke.py --shell --browser --recovery /absolute/path/to/homebox UNIQUE_LOCAL_IMAGE_TAG
.venv/bin/python -I tests/container_smoke.py --shell --browser --upload UNIQUE_LOCAL_IMAGE_TAG
.venv/bin/python -I tests/container_smoke.py --shell --browser --upload --recovery /absolute/path/to/homebox UNIQUE_LOCAL_IMAGE_TAG
```

Use `--browser --upload` for a [reviewed single-photo save](media.md#save-a-photo) instead of the offline `--photo` fixture. This sets `HOMEBOX_MEDIA_UPLOADS=true` only inside the disposable project. The drill requires an empty Media list, opens **拍攝或選擇照片** from Item holdings via **照片關聯**, selects a generated PNG, cancels the first review without writing, then confirms one upload and one separate link with distinct keys. It checks the linked image immediately. An independent HTTPS client verifies the server-assigned identity, link, revisions, length and digest. The upload drill also checks a known decoded pixel before and after recreation or recovery. No camera, real file or external service is needed.

Adding `--recovery` to `--browser --upload` requires a matching trusted host CLI and GnuPG. Before backup, authenticated API calls also link the uploaded image to the individual Unit and its box, using separate owner and Media revisions. The restored inventory must include one original reference, one private thumbnail reference and three distinct links. The drill compares the full Media membership and each owner's link list before backup, after fresh login and on subsequent restarts. It checks that the Unit's parent Item has no inherited link. Chromium previews the original through the quantity Item; the Unit and Location checks use HTTPS API reads. The checkpoint is verified again after the writable drill. On 2026-12-30 both upload variants passed with the local Linux amd64 multi-stage image, including fresh authenticated previews after restart. The encrypted copy stayed on the same machine; this does not verify off-host recovery or independent key custody.

`--browser` starts with a fresh installation. A phone-sized Chromium opens `/` over HTTPS and follows **首次使用？設定管理員** to `/setup`. The anonymous home page must show both account links without issuing a session cookie or calling any API other than `GET /api/v1/health/live`. The browser creates the sole administrator, signs in and completes the mandatory password change. The disposable bootstrap token goes to the setup process through standard input, not arguments or environment variables. The check requires no session after setup, a Secure, HttpOnly, SameSite=Strict session cookie at first login, HTTP 403 on inventory before rotation and no session plus HTTP 401 afterward. Chromium signs in again with the new password, creates a room, then adds a box under it. The check cancels the first child review and requires exactly two confirmed location writes with distinct keys: no parent proof for the room and the reviewed room revision for the box.

In that same browser, the administrator follows the [blank Item shortcut](locations.md#add-an-item-without-opening-the-catalog-list) on the box detail page, reviews and creates one quantity Item (kg, base unit g, scale 1,000), follows the receipt link, selects the box and explicitly confirms 1,500 g. The drill checks the displayed balance, distinct request keys, Item revision and exact receipt body. An independent HTTPS client verifies both locations and their relationship, the Item's measurement settings and the balance. Without `--browser`, account, location, Item and receipt setup use the API directly.

With `--browser` and either `--photo` or `--recovery` **without** `--upload`, the service restarts with the synthetic PNG still unlinked. A fresh phone-sized Chromium signs in, opens the Item's holdings and follows **照片關聯 → 關聯既有照片 → 瀏覽既有照片**. Selecting the record must not fetch image bytes. Only **查看照片** loads the original. The drill checks the digest and decoded dimensions, cancels the first review without writing, then reviews the Item and photo identities, both revisions and empty memberships. Confirmation must send exactly one attachment with the displayed request key and reviewed proofs. Independent HTTPS reads check the new revision-one link and a single revision increase on both the Item and photo. Without `--browser`, the photo drill still creates the link directly by API.

After the initial Stock balance survives restart, another phone-sized Chromium signs in at `/items`, creates a separate individually tracked Item and follows **新增個體**. It selects the box from a blank location field, enters a synthetic serial with leading zeros and confirms the reviewed placement. The drill checks the Item revision, request key and exact Unit body. A separate HTTPS read requires a single stored Unit with the expected serial and location before recreation or recovery.

The fast browser setup and independent checks share the normal rate budget. If the verifier receives HTTP 429 on a GET, it can wait once per browser drill for a valid `Retry-After` of 1–60 seconds and repeat that read. A second throttle or invalid delay fails the drill. The verifier does not retry writes.

After recreation or [encrypted recovery](#rehearse-encrypted-recovery-in-docker), a fresh phone-sized Chromium opens the protected holdings link, signs in, reviews and confirms a single 500 g transfer. An independent API read checks both balances and the Item revision.

After a container restart, a fresh desktop Chromium opens `/items` and signs in without using a saved holdings URL. A search with no matches must remove the previous holdings link. An uppercase fragment of the Item name must then return the same Item ID and the independently verified post-transfer revision. The catalog must not fetch inventory until the user opens the Stock link. The drill checks a single Item-scoped inventory read, 1,000 g in the box and 500 g in the room, with no further inventory writes.

With `--photo`, `--upload` or `--recovery`, both Stock browsers also follow **照片關聯** from the Item's holdings and explicitly preview the linked synthetic image. The test checks the original response digest, `no-store`, 64 × 48 pixel decoding, preview removal after logout in another tab and HTTP 401 on a new content request. Without `--upload` the PNG is seeded offline in a private disposable data directory; attaching it is not an upload test.

The verifier compares the full Unit record with the one saved before recreation or recovery. A fresh desktop Chromium signs in at `/scan`, chooses **用個體代碼或序號查詢** and submits the complete serial in a single lookup body. It must find exactly one serial match and open the same Unit, showing the original asset code, serial and box.

The next desktop session checks a shared product barcode. Before recreation or recovery the verifier registers the same leading-zero UPC-A on both Items through the authenticated API, retaining their independent barcode IDs. After restart, entering the code and selecting UPC-A on `/scan` must show both original Item and barcode pairs without reading inventory. Choosing the quantity Item must open its holdings without carrying the code in the destination URL or history state. One scoped inventory read must show 1,000 g in the box and 500 g in the room.

From the room row, consuming 501 g must fail before review without sending a write, even though the child box contains more stock. The administrator then reviews and confirms 125 g. The drill checks the source, Item revision, request key and body of the single consumption. Independent HTTPS reads before and after another restart require exactly one Item revision advance, 375 g in the room and an unchanged 1,000 g in the box. Only the room's Stock revision advances. A fresh desktop browser opens `/` after this restart, checks the same anonymous home page, follows **登入** and uses **掃描與條碼** in the navigation bar to repeat the barcode lookup and check both balances without writing. These are manual lookups, not optical scans. The separate two-image rollback test still uses API-driven Stock, not the browser lookup journeys.

Before consumption the browser also generates a room QR label. The verifier decodes the rendered SVG with the application's ZXing package. Like the camera fallback, it can try two additional orientations of the same pixels on a recognition failure. The first decoded value must match the exact same-origin room URL; a mismatch fails the drill. Only that URL is retained in memory across the restart. After the fresh barcode lookup, the administrator chooses QR on **掃描與條碼**. An external URL must offer no destination. Entering the original room URL must not trigger a product search or open the room until the administrator follows the link. The room contents must show 375 g and the child box's 1,000 g in subtree scope, then only 375 g in direct scope. This checks the label against current data, not physical scanning or an independent decoder.

Allow about an extra minute for this drill. The desktop sessions and the independent verifier share a peer limit. Running them back to back reached HTTP 429 during the balance check, so the first barcode login starts no earlier than 61 seconds after the post-transfer restart checks. This does not raise the limit or retry any browser operation.

On 2026-12-30 photo recreation, local encrypted recovery and inventory-only browser drills passed on the local Linux amd64 multi-stage candidate. Each temporary Chromium process accepts the self-signed fixture via an exception for that generated public key only. The Python HTTPS client separately verifies the certificate. No system trust store is changed. This is not evidence of external certificate trust, physical device behavior or offline PWA installation.

Build a uniquely tagged local image from a clean, reviewed context, then run:

```sh
.venv/bin/python -I tests/container_smoke.py UNIQUE_LOCAL_IMAGE_TAG
```

The single-image test restarts the service, then stops it, runs an offline `db check` and recreates the container from the same image. It verifies the new container ID, requires a fresh login after clearing the test client's cookies, and checks the Item revision, nested locations and stock. For both single- and two-image tests, the engine must report exactly the intended writable `/data` and read-only `/tls` bind mounts, apart from the optional `/tmp` tmpfs entry. The host database must remain the same single-link, service-owned `0600` regular file (device and inode). Use the local Docker engine with direct host paths for this test; a VM that translates bind source names may need independent mount verification.

On 2026-12-29 both drills passed on the development machine with Docker Engine 29.5.3, Compose 5.1.4 and Linux amd64. The candidate used clean `ecf3369` sources built offline with Go 1.27.5 and Node 26.15.0, then packaged in the scratch runtime. This did not test the standard multi-stage build, external trust, cross-schema rollback, private photo persistence or off-host recovery.

### Check offline owner recovery

```sh
.venv/bin/python -I tests/container_smoke.py --shell --owner-reset UNIQUE_LOCAL_IMAGE_TAG
```

This single-image drill creates a disposable installation with the same synthetic PNG as `--photo`. It verifies refusal while the server owns the database, then stops the service and runs the offline reset in Compose. Over HTTPS the old session must fail, and the temporary login cannot read inventory, photo bytes or membership before rotation. Fresh login and another restart must preserve the 1,500 g balance, Item revision, link and exact PNG. This checks the HTTPS API, not browser operation or encrypted archive recovery. Do not supply existing data or a password.

### Check a private photo across recreation

With a local image that supports authenticated original reads, opt into the photo fixture:

```sh
.venv/bin/python -I tests/container_smoke.py --photo UNIQUE_LOCAL_IMAGE_TAG
```

The test mounts a new disposable private data directory at `/data`. It seeds one synthetic PNG and its metadata offline, then creates an Item link through authenticated HTTPS. It checks anonymous rejection, cross-origin rejection, link identity, revisions, full image bytes, digest and private response headers. It repeats authorized reads after restart and after recreation with fresh login. The fixture requires a local bind mount exposing the same database device and inode to the host and container. Never generate or replace ownership markers in an existing installation. This is a test of retained content, not an upload or a procedure for importing photos.

On 2026-12-29 the single-image photo drill passed on the same development engine using the `ecf3369` runtime described above. The separate two-image rollback drill ran without the photo fixture. Neither test proves recovery on another host or automatic rebinding after moving a database.

The test creates a random Compose project and private temporary directories with synthetic data and a short-lived test certificate. It binds HTTPS to loopback, stops its own container, and removes its own project network and temporary files. It does not push an image or test other hosts. The test's `docker compose down` is scoped to the random project and does not request volume deletion. Inspect the test and local Docker configuration before running it; Docker privileges are security-sensitive.

### Rehearse encrypted recovery in Docker

Use a separate disposable Compose project, a matching local image and offline CLI, and a private loopback HTTPS origin. Do not reuse a live project, origin, data directory, browser profile or TLS directory. Follow the [writable drill prerequisites](database.md#prepare-a-writable-recovery-drill) including the empty private `.homebox-recovery` workspace, 64 MiB database limit, space checks and separately trusted ciphertext digest. With GnuPG on the maintenance host, run as the same non-root UID used by Compose:

```sh
./bin/homebox db prepare-drill --docker --archive "$ARCHIVE" --sha256 "$EXPECTED_SHA256" \
  --key-file "$KEY_FILE" --scratch "$STAGE" --confirm PREPARE_WRITABLE_DRILL --timeout 10m
```

1. Require success, `archive_verified`, `unencrypted_copy_staged`, `writable_drill_prepared` and `docker_media_binding` all true. Check the reported inventory and media counts. Recheck the read-only checkpoint with `db verify-media` as in [Database Operations](database.md). Both copies are sensitive plaintext.
2. In a clean shell, use the [local configuration](#local-configuration) with a unique unused project name, a free loopback port and matching trusted origin. Set `HOMEBOX_DATA_DIR` to the absolute **`$STAGE/recovered/drill`** directory only. Never mount its parent, the key, archive, source installation or checkpoint. Check the resolved configuration and exact local image before starting. The mount must expose the same database device and inode at `/data/homebox.sqlite`. A healthy server alone cannot prove this.
3. Run the following with `DRILL_PROJECT` set to that unused name. Stop on any error. Require the expected schema, integrity `ok`, foreign keys enabled and WAL mode. Do **not** migrate or bootstrap the restored database.

```sh
docker compose -p "$DRILL_PROJECT" config -q
docker compose -p "$DRILL_PROJECT" run --rm -T --no-deps --pull never homebox db check --database /data/homebox.sqlite
docker compose -p "$DRILL_PROJECT" up -d --no-build --pull never homebox
```

4. Verify actual mounts, non-root identity and health. Sign in afresh, compare locations, balances and linked photos including the actual bytes, make a reviewed test movement, restart and check again. Stop the drill project and repeat `db verify-media` on the untouched checkpoint. If any check fails, isolate the workspace; never replace markers or bypass storage checks. Do not merge test writes into live data.

For an automated synthetic run with a trusted matching CLI and local image:

```sh
.venv/bin/python -I tests/container_smoke.py --recovery /absolute/path/to/homebox UNIQUE_LOCAL_IMAGE_TAG
```

The test stops its own fixture, snapshots it, encrypts the snapshot and referenced PNG, copies the ciphertext with `db copy-archive` and moves the stopped source aside. It uses the original digest, checks rejection of the pre-backup session on the same test origin, signs in again and verifies the Item link, exact PNG, stock transfer and restart. On 2026-12-29 this passed on local Linux amd64 using offline host-built binaries and the unchanged `ecf3369` frontend in a scratch image. This is not a standard multi-stage build, an upload, independent key custody, off-host recovery or a production cutover.
