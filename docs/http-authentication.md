# HTTP Authentication and Transport

**Development status:** all seven authentication API routes, their transport/security checks, the React account/location/taxonomy/catalog-metadata/owned-maintenance workflows, [seven location HTTP operations](locations.md), [eight category/tag HTTP operations](taxonomy.md), [six catalog item operations](catalog.md), [fourteen owned catalog operations](catalog-links.md), [thirteen Unit/Stock operations](holdings.md), [seven purchase operations](purchases.md) and [eleven Asset financial operations](assets.md) are implemented. All thirteen stateless holding adapters, seven purchase adapters and eleven Asset financial adapters preserve original contexts/proofs, independent ETags and reviewed interpretations without replay; responsive physical and purchase screens use this boundary for every implemented writer. Dedicated Asset profile/history/lifecycle screens are available; media review/assisted-creation flows, privileged reauthentication consumers, offline PWA and production deployment remain incomplete. These commands document verified server capabilities, not Docker deployment or physical-device acceptance.

## Start locally

Use [Docker Compose](container.md) for deployment. The direct commands below are for local development and diagnostics, not a production installation.

Build the real frontend and binary, explicitly migrate the private database, then issue a bootstrap file while the server is stopped:

```sh
make setup-web build-web build
./bin/homebox db migrate --database ./data/homebox.sqlite
./bin/homebox auth bootstrap --database ./data/homebox.sqlite --output ./data/bootstrap.token
./bin/homebox serve --database ./data/homebox.sqlite --web-dir ./web/dist
```

Startup prints `listening`, `public_origin`, `version`, and `build_id`, never credentials. Open exactly the printed origin; `localhost` and `127.0.0.1` are different browser origins. The default is `http://127.0.0.1:8080`. Authentication over HTTP is limited to an actual loopback socket peer and a configured loopback IP or `localhost`, without proxy trust. Only this development mode omits the cookie's Secure attribute. Forged forwarding headers do not turn a LAN client into a loopback client.

On `SIGTERM` or interrupt, the server stops admitting requests and allows ten seconds for graceful HTTP shutdown. If that deadline expires it closes active connections, then still waits for all previously admitted handlers to return before closing SQLite. A handler stuck in an uninterruptible operation can extend that final wait; configure process-supervisor timeouts accordingly. A client disconnected during a write must reconcile its original request key rather than assume that cancellation rolled back a commit.

On the home page (`/`), choose **首次使用？設定管理員** for first-time provisioning (`/setup`) or **登入** to sign in (`/login`). These links do not check whether an account exists. The server still requires a valid one-time setup token and refuses a second setup. After changing the temporary password, sign in again, choose **位置**, and create the first room or box. Use `/settings/account` for password change or logout. These routes have the same capabilities on phone, tablet, and desktop. Read the bootstrap token only through a trusted private channel; never put it in a URL, shell history, issue, screenshot, or log. Its 30-minute expiry and no-overwrite delivery behavior are described in [Security](security.md). Setup creates the account but never pretends to sign it in.

## Direct HTTPS

Supply a certificate chain and private key, both in PEM format. The certificate must cover the browser hostname/IP and be trusted by the client. The example paths and internal DNS name below must be replaced with operator-provisioned values:

```sh
./bin/homebox serve --database ./data/homebox.sqlite --web-dir ./web/dist \
  --listen 127.0.0.1:8443 \
  --public-origin https://homebox.example.internal:8443 \
  --tls-cert /private/homebox/fullchain.pem --tls-key /private/homebox/key.pem
```

The listener supports TLS 1.2 or later. Both TLS flags are required together. For a non-loopback listener, an explicit `--public-origin` is mandatory; plaintext without an explicitly trusted proxy is refused. An HTTPS origin without either TLS certificates or explicit proxy trust is also refused. The origin is an absolute `https://host[:port]` with no credentials, path/trailing slash, query, or fragment. Use ASCII/punycode DNS names.

At startup, `serve` checks the first certificate in the chain against the server clock and the host in `--public-origin` (not its port or the bind address). Use a matching DNS subject alternative name (SAN) for a hostname or an IP SAN for an IP address. A Common Name alone is insufficient. Without an explicit origin, the certificate must cover the actual loopback listener IP. An expired, not-yet-valid or mismatched leaf stops startup before opening the database or serving requests.

This check does not validate the trust chain or monitor expiry while running. Verify trust from the intended clients, monitor expiration and restart after renewal. For proxy-only TLS, the proxy operator is responsible for these checks.

Keep private keys outside `web/dist` and Git. Direct HTTPS requires a single-link private key owned by the serving UID with exactly `0400` or `0600` permissions. The certificate chain and key must each be a nonempty regular PEM file no larger than 1 MiB. A stable renewal symlink outside the frontend can point to a compliant private target outside the frontend. Finish rotating both files before restarting; startup never changes their ownership or permissions. Certificate issuance, renewal, trusted internal DNS, firewall restrictions, and Docker deployment are operator responsibilities and remain separate acceptance gates. Do not disable browser/certificate verification to claim trusted HTTPS. A VPN alone does not provide the secure context needed by camera/PWA APIs.

## HTTPS reverse proxy

A trusted HTTPS proxy can terminate TLS while forwarding to a private HTTP listener:

```sh
./bin/homebox serve --database ./data/homebox.sqlite --web-dir ./web/dist \
  --listen 127.0.0.1:8080 --public-origin https://homebox.example.internal \
  --trusted-proxy 127.0.0.1/32
```

`--trusted-proxy` accepts an IP prefix and can be repeated. Use the narrowest actual proxy addresses, preferably `/32` or `/128`; wildcard `/0` trust is rejected. Do not trust an entire LAN, container network, VPN, or every caller just to make a request pass.

The proxy must:

- Serve the exact configured HTTPS origin with a client-trusted certificate.
- Preserve the original `Host` including a nondefault public port, and pass the browser's `Origin` unchanged.
- Overwrite client-supplied `X-Forwarded-Proto` with the single value `https`; never pass a list or untrusted value through.
- Rebuild a trustworthy `X-Forwarded-For` chain, rather than treating the caller's leftmost claim as authoritative.
- Restrict backend connectivity to the configured proxy through binding/firewall rules. Other local users must not be treated as untrusted while sharing a trusted loopback proxy address.
- Keep credential bodies, Cookie/Set-Cookie, CSRF, and reauthentication headers out of request/diagnostic logs.

Only a trusted socket peer can establish forwarded HTTPS or rate-limit identity. Client selection walks the chain from right to left until the nearest untrusted hop; the leftmost value is not blindly used. The chain is bounded to eight hops and 1 KiB. Without a forwarded client chain, requests share the proxy's rate budget. `X-Forwarded-Host` and `Forwarded` never override the configured origin. HSTS is emitted for actual TLS or verified trusted-proxy HTTPS, not an arbitrary incoming header.

These are verified application-side rules; no particular proxy or host configuration or real certificate environment is claimed tested here.

## Authentication workflow

All paths below are relative to `/api/v1`. Every response is `Cache-Control: no-store`. No CORS access is enabled.

| Route | Required context | Successful result |
| --- | --- | --- |
| `POST /auth/setup` | Exact Origin and private one-time bootstrap token | Administrator metadata, `must_change_password=true`; no session cookie |
| `POST /auth/login` | Exact Origin and correct username/password | Administrator metadata and a fresh opaque session cookie |
| `GET /auth/me` | Active session cookie | Current administrator metadata |
| `GET /auth/csrf` | Active session cookie | Session-bound request token; keep only in memory |
| `POST /auth/password` | Origin, cookie, CSRF, supported version, idempotency key, old/new password | Frozen acknowledgement, all sessions revoked, cookie expired |
| `POST /auth/reauth` | Completed password change plus the write headers and a fresh username/password proof | Short-lived, single-use reauthentication capability |
| `POST /auth/logout` | Origin, cookie, CSRF, supported version, idempotency key; no body | Frozen acknowledgement and expired cookie |

Use the [OpenAPI contract](../contracts/openapi.yaml) for exact request and response schemas. Initial setup is not a login. Sign in after provisioning, obtain CSRF, choose a different password, then sign in again. A mandatory-change session can inspect its account/request token, change its password, or log out; it cannot access private domain data or obtain reauthentication grants. Core/domain routes that are not implemented return structured errors, never fake successful data. The [fourteen owned catalog operations](catalog-links.md), [thirteen Unit/Stock operations](holdings.md) and [seven purchase operations](purchases.md) share this boundary, with original aggregate-versus-row proofs, independent resource ETags, signed read scopes and strict per-command JSON limits. Purchase Line creation additionally requires the original Item revision in its body, separately from the Purchase If-Match; SQL rechecks both original proofs after body reading. Reviewed owned-metadata/holding browser maintenance, their stateless runtime adapters and all seven stateless purchase adapters are available. Purchase source/form/foreground-command models and responsive operating screens additionally require complete bracketed authority, explicit whole-context adoption and confirmation without replay. Login returns retain only validated implemented purchase/catalog routes, filters/cursors and optional Item identity, including mandatory password-change transitions; they discard financial drafts/commands. Asset/history/media/offline flows remain separate.

The cookie is host-only `homebox_session`, HttpOnly, SameSite=Strict, `Path=/`, and Secure on HTTPS. Its absolute expiry is set from the committed session; server-side idle/absolute/epoch/revocation checks remain authoritative. The raw credential is delivered only in Set-Cookie, not JSON or browser storage. Credential-bearing requests use JSON bodies, never URL parameters. Authentication URLs must use exact unencoded paths and have no query string.

Reauthentication does not replace a session or authorize an arbitrary operation. A privileged transaction must consume the persisted session/revision/epoch-bound capability exactly once. No standalone HTTP check/consume or password-recovery endpoint exists. Owner recovery remains an [offline CLI operation](security.md#offline-owner-recovery).

## Browser form behavior

The account pages use React Hook Form/Zod and official shadcn/Radix fields/dialogs. Password-manager autocomplete is supported without copying cookie credentials into JavaScript. New-password lengths count Unicode code points, preserve whitespace/normalization, reject lone surrogates, and require matching confirmation. Secret visibility is explicit and resets on backgrounding.

Dirty in-app navigation opens a keyboard-accessible stay/clear-and-leave dialog; hard reload/close uses the browser's unsaved-change prompt. Secrets are not drafts: they clear on backgrounding, route exit, and completion. Pending actions reject duplicates and are aborted on backgrounding/offline/unmount. Abort or timeout after sending does **not** prove rollback. An uncertain result clears the previous session view and performs read-only reconciliation, never another credential mutation. If the server committed a password change but its reply was lost/malformed, the UI does not claim failure or success blindly; use the new password for an explicit fresh login.

Successful login/rotation/logout and expired/uncertain session transitions cancel and clear query/mutation state while preserving theme preferences. There is no shipped IndexedDB inventory replica or thumbnail cache yet, so this is not a claim of the later full offline-purge workflow or remote erasure of another disconnected device. Reconnection can refresh account reads but never submit a form automatically. Privileged reauthentication UI will be composed with its first real consumer; no decorative capability-minting button is exposed.

Lazy route-load failures show an explicit reload/recovery screen instead of a blank page. Phone/tablet/desktop share the routes and controls, with wrapping at 200% text size. Theme token changes avoid interpolating foreground/background pairs through unreadable intermediate contrast. Critical confirmation content appears fully opaque without a fade, so its text is readable from the first frame.

## Write protection and explicit retries

All auth POSTs require one exact configured `Origin`, even for anonymous login/setup. An absent, null, duplicate, different-scheme/host/port Origin is rejected. Host rebinding, cross-site/same-site fetch metadata, and untrusted proxy claims cannot authorize a write. Reads may omit Origin but must still match Host/transport/session and cannot present cross-origin metadata.

Protected writes additionally require:

- `X-CSRF-Token`: the token obtained for this active session, not a cookie/grant or another session's token.
- `X-HomeBox-Client-Version`: currently exactly `0.1.0` or `0.1.0-dev`; missing, duplicated, older, newer, or specification-pack versions receive `426 CLIENT_UPGRADE_REQUIRED`.
- `Idempotency-Key`: one 8–128-character key. Authentication keys bind this session, operation, and typed request; domain keys bind the administrator and dataset epoch, with operation/body/precondition binding and active completed authorization even on replay.

Do not automatically retry/resume paused writes. After a failed/uncertain response, foreground review and an explicit retry must preserve the original key/body/preconditions. A changed operation or request conflicts. Password change/logout can replay only their original acknowledgement with the original cookie and CSRF token, within the original server lifetime bounds; this does not reactivate the revoked session or fetch another token. Success clears the browser cookie and password change requires a fresh login. Reauthentication replay returns the same grant/deadline without extending expiry or resetting single use.

## Input and admission limits

Authentication JSON is unencoded `application/json` (optional UTF-8 charset), capped at 16 KiB before parsing. Field names are case-sensitive. Duplicate names, invalid UTF-8, lone escaped surrogates, malformed JSON, and trailing documents are rejected rather than silently repaired. Unknown/missing fields, nonstring/null values, and field bounds are validation errors. Password whitespace/Unicode is preserved. Logout accepts no body.

The account link can lead directly to `/settings/account` when this tab has a sign-in hint, avoiding an intermediate login-page read. The account page still checks the session on entry before showing the username or account controls. If the logout request or its CSRF check is throttled, **尚未確認登出** appears beside the logout button, not in the password form. The session may still be active. Keep the device private, wait for the indicated delay and choose **登出此裝置** again. Confirm explicitly; the page never retries on its own. A later rate limit on the login page's session check does not undo a confirmed logout.

Process-local one-minute fixed windows apply before credential work:

| Request class | Per effective peer | Global |
| --- | --- | --- |
| Setup/login/password/reauth attempts | 5/minute | 30/minute |
| Other private API requests, including account/CSRF/logout | 60/minute | 600/minute |

Successful and failed admitted attempts count alike. `429 RATE_LIMITED` includes a `Retry-After` header with 1–60 decimal seconds. A `503 SERVICE_UNAVAILABLE` may include the same header, but clients must handle its absence. A delay is guidance for an explicit retry, not permission to replay a write. The peer map is capped at 1,024 identities; full active capacity fails closed and expired identities are reclaimed. Restarts reset these in-memory limits, and fixed-window boundaries can permit bursts; they are not a public-Internet abuse service. The independent process-wide Argon2 work gate also returns `503`/Retry-After when busy rather than queuing unbounded memory work. Raw forwarding/cookie claims do not create arbitrary rate-limit identities.

Malformed/forbidden requests never issue or clear cookies. Errors contain a fresh request ID and safe code/message/details, not submitted credentials, SQL errors, or private paths. Keep the app private on LAN/VPN and do not expose host administration, the Docker socket, or HomeBox directly to the Internet.

## Verification

```sh
go -C server test -race -count=1 ./internal/httpapi ./cmd/homebox
go -C server test ./internal/httpapi -run '^$' -fuzz FuzzAuthenticationJSON -fuzztime=3s -parallel=2
go -C server test ./internal/httpapi -run '^$' -fuzz FuzzPurchasesJSON -fuzztime=3s -parallel=2
make check
make test-go-pure
```

Tests exercise actual TLS sockets with verified test certificates/cookie jars, all seven auth routes, catalog/owned metadata, thirteen Unit/Stock operations and seven Purchase/header/allocation operations, CLI TLS/proxy wiring, same-origin/CSRF/client-version/rate limits, mandatory password change, strict parsing, safe acknowledgement retries, and graceful lock release. Purchase checks include original Purchase-plus-Item proofs, body-time source/session changes, independent Line ETags and genuine original-key replay; compiled-server/socket conformance validates actual replies against executable schemas. Real-server browser tests drive the actual stateless purchase SDK and responsive operating screens through this origin, with whole original Purchase/Item contexts, exact nanosecond/amount checks, signed scopes, fresh-login original replies and explicit reconciliation after genuinely committed altered/lost responses. Purchase screen cases additionally exercise complete 205-row retained collections, all three real asset integration guards, zero-paid currency locks, whole currency/measurement adoption, safe scoped login returns and enlarged keyboard/light/dark reviews. They additionally drive setup/login/rotation/logout, dirty navigation/focus, no offline replay, 200% text, lazy-chunk recovery, and a committed mutation whose response is deliberately malformed. Each account test has its own private server/database/bootstrap/rate state; credential traces/videos/automatic failure images are disabled. These automated checks are not physical mobile, Docker deployment or external TLS/VPN acceptance or complete domain HTTP conformance.
