# Private Container Candidate

This is a **development candidate**, not a 1.0 release or a validated QNAP deployment. On 2026-12-21 a local Linux amd64 image built with Node 26.15.0/npm 11.21.3 and the current lockfile passed a smoke test using a synthetic self-signed certificate, explicit database migration and bootstrap, authenticated inventory writes, and persistence across a container restart. It does not establish trusted external deployment, NAS filesystem behavior, upgrade safety, media persistence, off-host backup/restore, or physical-device acceptance. The owner has deferred QNAP and physical-device acceptance until after 1.0; those checks remain not run.

An authorized, anonymized npm audit on 2026-12-21 of the patched lockfile's dependency graph reported **no known advisories** in either production dependencies or the complete dependency tree. The earlier 2026-12-18 audit reported two critical and four moderate development-tool advisories; the lockfile now includes patched Vite, Rolldown, `cross-spawn` and `minimatch` versions. The audited copy used a generic root package identity and omitted scripts. An audit is a point-in-time check, not proof of security; a fresh authorized audit remains mandatory before release. The Node 26 container smoke used a clean tracked-source context with an anonymous root package identity and the current lockfile; it did not exercise unrelated uncommitted work or other architectures.

Local development, CI and the digest-pinned container frontend builder target Node 26.15.0/npm 11.21.3. Node 24.14.1 remains accepted in the frontend engine range during migration. The broader dependency update remains separate from this builder change.

## Boundaries and prerequisites

- Use a Linux Docker/Compose installation with local POSIX-backed storage. The target QNAP architecture, QTS version, filesystem, permissions, bind-mount semantics, and resource limits still require testing on the actual device. Do not use an SMB/NFS mount for the SQLite directory.
- Prepare a **new, dedicated, private** host data directory and a separate private TLS directory. The data directory and its parents must be accessible to the selected non-root UID/GID; the data directory must have mode `0700`. Do not point either mount at a NAS source-photo directory. Never put data, credentials, certificates or backups in the Git checkout or frontend directory.
- Provision `fullchain.pem` and `key.pem` for the exact browser origin, and a `ca.pem` trust anchor that validates that certificate. These are operator-supplied files; the private key must be readable only by its intended owner and must never be committed. The directories and files must already exist: Compose will not create missing bind-mount source paths. The application rejects a private key with unsafe hard links or a resolved path overlapping the frontend.
- Keep the actual non-root UID and GID numeric and nonzero. The service includes `--require-non-root` and refuses root user or group at startup. Offline commands also run under the configured UID/GID; do not override them with root or silently change ownership of existing data.
- The default port binding is `127.0.0.1` only. A LAN/VPN address requires an explicit `HOMEBOX_BIND_IP`, trusted HTTPS/DNS, and independent host/network firewall restrictions. Do not bind a wildcard address or rely on Docker port publishing alone as a firewall. This local smoke test did not verify a NAS or external network policy.
- Review the Docker build context before building. `.dockerignore` excludes common private and generated paths, but the allowed source directories can still contain untracked or unexpectedly named private files. Build a reviewed, clean checkout; the image otherwise contains the current working-tree source. The build downloads pinned public Go/Node builder images and locked dependencies but does not submit an npm audit report during installation; a separate authorized audit is mandatory before release. The resulting `homebox:local` tag is local and is not a reviewed or published release digest.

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

Use a certificate trusted by the intended browser and covering the origin host. A self-signed fixture in an automated test is not trusted-HTTPS deployment evidence. Review `homebox:local` before building: building this tag can replace an existing local tag. Do not publish the image or deploy it to a NAS from this candidate.

## Explicit initialization and startup

With the owning server stopped, an operator can build the candidate and initialize a **new, empty** private data directory:

```sh
docker compose build homebox
docker compose run --rm -T --no-deps homebox db migrate --database /data/homebox.sqlite
docker compose run --rm -T --no-deps homebox auth bootstrap --database /data/homebox.sqlite --output /data/bootstrap.token
docker compose up -d --no-build homebox
```

Migration is never automatic during serving. The bootstrap command refuses to overwrite an existing output file. Retrieve the token through a private trusted channel, open `/setup`, then sign in, rotate the initial password and sign in again as described in [HTTP Authentication](http-authentication.md). Do not put the token or passwords in a URL, Compose file, logs, screenshots, shell history or issue report.

The service uses a read-only root filesystem, drops Linux capabilities, sets `no-new-privileges`, and mounts TLS read-only. Its local HTTPS health check uses `ca.pem` to verify the origin hostname and the certificate before calling the loopback liveness endpoint; a healthy result does **not** verify database integrity, media integrity or backup recoverability. Certificates are read by the server at startup, so coordinate certificate renewal and a deliberate restart. The 64-MiB `/tmp` limit and process limit are initial safety bounds, not tested target-NAS capacity guarantees.

The runtime image has no shell or Node runtime. Stop the service before any offline database command; the database owner lock must not be bypassed. A failed or uncertain write still requires original-key reconciliation; restarting is not proof that a write rolled back. Read [Database Operations](database.md) before migrations or recovery.

## Upgrade and recovery limitations

For [local encrypted recovery sets](database.md#create-a-local-encrypted-recovery-set), run the matching host binary with GnuPG against private offline inputs. The minimal runtime image does not include GnuPG. Do not mount a recovery key into the serving container.

This candidate does not provide a verified, consistent database-and-media backup or restore. Before relying on real data or upgrading, establish an encrypted off-host backup and a tested isolated restoration procedure that covers every authoritative data type. A database-only pre-migration snapshot is **not** a complete backup. Retain the prior image and only roll back a container when the existing database schema is compatible; otherwise a verified matching database-and-media restore is required. No such upgrade or restore is claimed here.

## Repeating the local smoke test

The build-context exclusions can also be checked with synthetic files only:

```sh
.venv/bin/python -I tests/container_context.py
```

This check verifies a sample of allowed source and excluded secret/media/generated names; it cannot prove that every private file in an allowed source directory is excluded.

Build a uniquely tagged local image from a clean, reviewed context, then run:

```sh
.venv/bin/python -I tests/container_smoke.py UNIQUE_LOCAL_IMAGE_TAG
```

The test creates a random Compose project and private temporary directories with synthetic data and a short-lived test certificate. It binds HTTPS to loopback, stops its own container, and removes its own project network and temporary files. It does not push an image or test an actual NAS. The test's `docker compose down` is scoped to the random project and does not request volume deletion. Inspect the test and local Docker configuration before running it; Docker privileges are security-sensitive.
