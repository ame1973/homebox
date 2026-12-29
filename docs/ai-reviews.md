# AI Review Sources

The [HomeBox domain language](../CONTEXT.md) distinguishes review candidates,
effective review values and curated Item fields.

HomeBox separates machine-produced candidate text from published text. The
current Go Store includes a completed-session, read-only `Reviews.Page` service
for retained `ai_review_entries`. Protected, bodyless `GET /api/v1/ai/reviews`
exposes those live pages with `Cache-Control: no-store` and no list ETag. The
request accepts one each of `state`, `item_id`, `limit` and `cursor`; unknown,
duplicate, malformed or over-16-KiB query strings are rejected. The session is
checked again after body reading inside the Store transaction. Protected
`PATCH /api/v1/ai/reviews/{id}` delegates explicit decisions to `Reviews.Decide`
for retained `keyword`, `specification`, `title`, `brand`, `model`, `category` and
`tag` candidates. The browser decision workflow, optional worker, candidate
producer, rebuild scheduling, model inventory and complete legacy backfill remain
unfinished. The [AI job status diagnostic](ai-jobs.md) has an independent
protected HTTP read and browser adapter, not a worker or candidate producer. The
stateless browser `fetchReviewPage` adapter makes one caller-cancellable network
request, validates complete source, state-dependent
effective values, page scope and continuation, and does not persist or
automatically replay private data.

## Browser candidate browsing

After signing in, open **Settings → AI suggestion records** or `/ai/reviews`.
The read-only screen displays retained candidates and their state-dependent
values, with an optional exact state filter and explicit live-page continuation.
It does not accept, correct or reject candidates; the decision workflow remains
unfinished. A user may explicitly inspect a candidate to recheck the session,
read the actual Item, complete that Item's live review pages and reread the Item.
The screen presents the actual selected candidate and Item, warns if the
candidate changed since the list read, and does not interpret that bracket as a
frozen snapshot or write permission. Inspection is canceled and cleared when
changing list pages, going offline, backgrounding, suspending or clearing the
session. Complete Item-scoped review reads can require many requests and
unbounded aggregate browser memory. An effective review value may differ from
the current curated Item field. Model identifiers, confidence and review timestamps are retained claims,
not proof of a model run or a human decision.

Candidate text is private and may include sensitive OCR. The screen renders it
as inert, exact text and hides previous results during reauthorization, read
failures and offline operation. A delivered session-clear signal cancels and
clears the query; before back-forward-cache suspension the screen is redacted,
and restoration requires another session check and explicit continuation.
Cross-window session notifications are best effort. The continuation stays in
volatile page state and is discarded on suspension, session clearance and an
offline transition. It is sent in the endpoint query, so proxy and access logs
must be protected. Each page is a live read, not a frozen or complete queue.

## Source and privacy

The service reads actual review rows and their independent revision counters,
validates the owning Item and any referenced Media metadata, and returns the
retained raw and corrected values to the authorized caller. It preserves null
values, exact UTF-8 text and the independent review revision. A stored job ID
must reference an existing job; job, model, confidence, review state and review
timestamp are retained claims, not proof of machine provenance or human review.
A Media metadata reference does not verify image bytes or ownership. The source
read does not depend on a current review projection: a missing or inconsistent
projection is neither trusted nor repaired.

For accepted and corrected rows, `effective_value` is respectively the raw or
corrected value. Pending and rejected rows have a null effective value. This
private raw-source read does not alter the separate redacted offline review
projection, approved search documents or FTS index. Raw pending or rejected OCR
must never enter published text search or offline search projections merely
because a caller viewed it.

Raw and corrected candidate values are validated as UTF-8 and at most 10,000
Unicode code points; fields too large to read or invalid retained metadata fail
the entire page without truncation or repair. Reviewed timestamps returned by
this service must be valid bounded RFC 3339 instants. Rows whose independent
revision is missing fail closed; migration and operator reconciliation for such
legacy rows are not yet provided.

## Review decisions

A caller must explicitly supply a completed session, an original review revision,
the owning Item revision, a unique idempotency key and one action. `correct`
requires a nonempty, bounded UTF-8 correction; `accept` and `reject` must not
include a correction. Both the input pointer and the idempotency fingerprint
preserve the submitted correction rather than adopting a later edit. A stale
review or Item proof is a conflict. A matching revision assumes all legitimate
candidate changes advance their counter atomically; it cannot detect every
out-of-band database rewrite between a source read and a decision. The current
method permits Category and Tag acceptance or correction only with their explicit
reviewed targets. Unknown field keys fail closed. A new action always records a
decision, including repeated equal intent.

A Category/Tag rejection sets the review's effective value to null without
removing or changing the Item's existing category or Tag memberships, even if
the review was previously accepted or corrected. It does not interpret candidate
text as a classification identity. The same original review and Item revisions,
transactional publication and explicit original-key reconciliation apply.

### Explicit Category target

To accept or correct a Category candidate, the caller selects an actual Category
and sends `category_path` as a complete leaf-to-root array of its original
`{id, name, revision}` proofs. The server compares every supplied identity,
exact name and revision with the real source and parent chain in the mutation
transaction; missing, reordered, duplicate, stale or changed proofs do not apply
a classification. The existing Item category and the selected leaf must each have
a valid current Category projection when present. A path contains at most 1,024
entries, and the entire request is still limited to 128 KiB.

`accept` keeps the original candidate as its effective review value but assigns
the explicitly selected Category, even when the candidate text differs from its
name. `correct` requires the exact selected leaf name as `corrected_value` and
assigns that Category. Neither action interprets text as an identity or creates
a new Category. Rejection carries no target, clears only the review's effective
value and never reverses a previous or subsequent curated classification.

A changed assignment advances each affected old/new Category ancestor aggregate
once, including shared ancestors, and publishes its source-derived current and
frozen projections with the Item, review, Item/Unit search, audit and reply in the
same transaction. Missing ancestor projections may be materialized only when an
explicit assignment actually touches their aggregate; an unchanged assignment
does not repair them. Before and after either a changed or equal assignment, every
old/selected Category counter must not trail its retained changes or same-dataset
snapshot rows. Migration 0032 adds classification-identity indexes for those
checks without changing historical bytes. This relies on a truthful retention
floor and does not recover history removed outside the protocol. Late source,
projection, frozen-change, retained-history or authorization failure rolls back
the entire decision. The audit note records the prior Category
identity and the selected leaf's original identity, name and revision; the full
submitted path is bound by the request fingerprint but is not stored as a readable
before-image. An exact original-key reconciliation does not reapply the Category,
even after it was changed or the originally selected Category was deleted.

### Explicit Tag target

To accept or correct a Tag candidate, the caller selects an existing Tag and
sends its exact original `{id, name, revision}` as `tag_target`. The server checks
that target against its actual source, retained revision history and current
projection in the same transaction. It never chooses a Tag from candidate text
and does not create a new Tag. `accept` retains the original candidate as its
effective review value; `correct` requires the selected Tag's exact name. Either
action adds the selected Tag when absent, preserving all existing memberships.
Rejection never removes a previously assigned Tag; removal is a separate explicit
curated Tag action.

A new assignment may create at most 100 total Tag memberships, matching the normal
Tag-set write limit. Retained larger legacy sets are never truncated; an explicit
decision for a Tag already in such a set is still allowed, but adding another
requires reducing the set first. When an absent pair is added, its independent
canonical Item/Tag counter advances from its retained value, or starts at one
only when the counter/history/floor checks permit it. The Tag aggregate, membership,
Item, review, search, audit and frozen changes commit together. Already-present
membership is left unchanged, including a missing derived membership projection.
The audit note records the reviewed Tag proof and whether it was already assigned;
original-key reconciliation returns the frozen review without re-adding a later
removed Tag, even after the Tag has been deleted. The transaction snapshots and
rechecks every other actual Item/Tag owner of the selected Tag, including each
owner's source, independent Item/link counters, their retained revision bounds and
any present Item/link projection; missing unrelated derived rows are not repaired. Matching retained changes and
same-dataset snapshots are checked before and after the transaction. This relies
on a truthful retention floor, not proof of history removed outside the protocol.

For the selected free-text candidate, `accept` makes the original raw text
effective, `correct` makes the submitted correction effective, and `reject`
removes any effective contribution. A later explicit decision may change a
previous decision. Raw text remains private; acceptance or rejection retains the
current corrected value, while a later correction replaces it. Earlier decisions
made by this service retain their responses in immutable events, but old review
history is not inferred. An accepted value can be empty if that is the retained
raw source. Keyword and specification decisions do not overwrite manually curated
Item fields.

In one immediate transaction the service validates actual source and independent
counters, checks retained revision bounds and any present current projections,
then advances the review and Item revisions and stages the Item and all actual
Unit search scopes. It publishes redacted review and Item upserts, source-derived
approved search and FTS rows, signed search changes, the idempotent response and
an immutable mutation event together. After audit and session activity it
rechecks the original expected source, affected Unit membership, caches,
counters, exact new current/frozen bytes, search proofs, dataset and session;
a failed check or failed COMMIT returns no result. Missing current projections
for these identities may be published by this explicit decision if their real
source and retained counters pass; a conflicting present projection fails
without repair. This is not a general legacy-backfill operation.

The decision also snapshots the actual Category path, assigned Tags and canonical
Item/Tag memberships, including their source counters and any existing current
projection bytes and timestamps. It validates them again after the last mandatory
transaction write. Comparing approved search text alone is insufficient: different
classification sources can produce identical text. A present Item Category and
an explicitly selected Category or Tag must each have a valid current projection.
Missing unrelated ancestor, Tag or membership current projections are not silently
repaired; an explicit Category reassignment or Tag addition publishes the
classification aggregates it changes.
An invalid source or unexpected changed, inserted or removed current projection
fails the decision and rolls it back. These
checks do not prove historical classification completeness or detect every
out-of-band rewrite before the original proof was obtained. Full Item membership,
selected-Tag owner and Category-ancestor traversal, SQLite allocations and deployment
latency are not bounded by one page or measured here.

The private mutation event and 30-day idempotent response contain the full review
response, including raw and corrected candidate text; protect the database and
its backups accordingly. The audit associates the result with the authenticated
administrator and dataset. Except for the classification target details described
above, the original request and Item proof are retained only as a fingerprint,
not as a readable complete before-image. This is not proof
that legacy states were human-approved or that a model or source image is genuine.
The retained-history counter check relies on a truthful retention floor; cache
checks do not certify FTS shadow-table integrity against unrestricted database
or schema changes. Source aggregation and per-Unit checks have no measured production
resource bound.

An exact original-key reconciliation returns its frozen response before checking
current candidate and Item state, including after source deletion, provided a
completed session is still authorized and the receipt has not expired. A key
cannot be reused for different intent. Reconciliation is caller-initiated, never
an automatic retry.

### Curated title, brand and model

For these three candidate fields, an explicit `accept` applies the exact raw
value to the corresponding Item name, brand or model; `correct` applies the exact
supplied correction instead. Only the selected field changes. The original Item
and review revisions must both still match. The Item title must contain 1–300
Unicode code points; brand and model may contain 0–300. Corrections are always
nonempty. An overlong or empty-title suggestion can still be rejected without
being applied. No trimming or Unicode normalization occurs.

The Item field write, independent review and Item revisions, current and frozen
projections, affected Item/Unit search, audit and idempotent reply share the
same transaction. A rejected candidate has no effective review value, but rejection
does not undo an existing curated field or a later manual edit; the same text can
therefore remain searchable if it is still the actual Item value. If the user later
edits the Item, search reflects that actual Item rather than resurrecting an old
accepted suggestion. Offline search must likewise use the approved `search_doc`
projection, not independently re-index historical curated-field review values.
Reapplying a suggestion requires another explicit decision
with the current Item and review proofs; reconciling the original key returns its
frozen acknowledgement without reapplying it. The browser adapter and command
validator enforce the same field bounds before dispatch; the server remains
authoritative.

### HTTP and browser boundaries

The existing `PATCH /ai/reviews/{id}` route accepts an exact path-safe review ID
and no query. `PATCH /ai/reviews-by-identity?id=...` accepts one exact retained
review ID, including slash, backslash, NUL, dot segments and path-encoding edge
cases, in a URL-encoded query capped at 16 KiB. Both use the same Store operation,
original-key receipt and decision semantics; a caller can explicitly reconcile a
path request through the query form or vice versa without reapplying it. Query
identities may appear in access or proxy logs; do not put candidate text or
credentials in an identity.

Both forms require a strong quoted original review revision in `If-Match` and an
`application/json` body up to 128 KiB with `action`, original `item_revision`,
`corrected_value` only for `correct`, and exactly one applicable `category_path`
or `tag_target` for an explicit classification acceptance or correction. They
require the configured Origin, completed session, CSRF token,
client version and idempotency key. Unknown/duplicate fields, invalid Unicode,
unsafe integers, unsupported content encoding and malformed revisions are
rejected; the Store revalidates the session and source after body reading.
Successful responses are private `no-store` review resources with their own
strong ETag. A stale review, Item or selected Category-path proof returns a
conflict; invalid or inconsistent persisted source returns a generic service error. Unsupported
candidate fields fail validation instead of applying an incomplete classification.

The stateless browser `submitReviewDecision` adapter requires the whole original
review and Item resources, derives the two revision proofs from those snapshots,
and uses the existing path for unreserved ASCII review IDs and the exact-identity
query for other valid retained IDs. It checks the exact response identity, source
fields, decision, independent revision and ETag. For a classification application
it validates target shape,
unique Category identities, correction/target-name agreement and serialized body
size; it cannot independently certify that the supplied target is complete or
current. It sends
once with caller-owned cancellation and does not
persist, automatically retry or install a frozen response as current state. A
timeout or cancellation after dispatch does not prove the server rolled back: a
future screen must retain the complete original intent/key/proofs and offer
explicit reconciliation, then invalidate affected reads. Runtime checks do not
replace server validation or make a stale reviewed page authoritative.

A separate volatile review model can prepare a selected candidate for a future
screen. It reads the exact Item by identity, completes all live review pages for
that Item while rejecting duplicate IDs and cyclic cursors, and then rereads the
Item. Both complete Item snapshots must match before returning the selected actual
candidate; an absent candidate or failed page is not an empty successful review.
This bracket is not a frozen traversal or proof of every concurrent candidate
change, and the number and total bytes of Item review pages are not bounded by a
single page size. Callers must cancel reads and clear private source when session
or foreground authority is lost.

A separate volatile classification source builds on that selected review. For a
Category candidate it completes the actual Category pages and validates the full
parent graph; for a Tag candidate it completes the exact-Item assigned pages and
the global Tag index, checking that every assigned ID, exact name and revision
matches the index. It then rereads the actual Item and withholds the result if its
complete metadata changed. Duplicate identities, cyclic cursors, invalid graphs,
missing current categories, inconsistent Tag sources, failed pages and canceled
reads do not become empty results. A Category or Tag choice requires an explicitly
selected actual ID; candidate text is never used to infer one. The copied choice
keeps its selected Item and review context together with the current and selected
Category paths or the complete assigned Tags and selected Tag. Comparing choices
also compares that original context, path identities/names/revisions and exact Tag
membership, independent of membership order. An existing Tag remains eligible in
a legacy set over 100; adding another does not. Category proofs are leaf-to-root,
and correction uses the exact selected name. Decision preparation also checks the
1,024-entry and serialized 128-KiB limits before freezing a command.

These are live reads: bracketing cannot prove a frozen traversal or detect every
out-of-band rewrite. The server remains authoritative for target, membership and
revision checks. The model does not render a selector, fetch images, persist data,
automatically retry or dispatch a decision; a future screen must cancel and clear
private sources on lost authority and preserve a sent command's original key.
Complete pages and ancestry may require many requests and unbounded aggregate
browser memory; deployment and physical-device performance are not established.

A reviewed command freezes copies of the selected Item, candidate, decision and
one fresh key without credentials. It may also retain the complete selected
classification impact for display: the prior and target Category paths, or the
complete assigned Tag set and target. The command validator checks that impact's
structure, common Category ancestry, membership flags, Item/review context and
selected target agree with the decision before copying and freezing them. The
impact remains available with the original key for explicit reconciliation even
if current reads later fail or the source disappears.

This impact is volatile display context, not an additional HTTP body field or
server concurrency proof. The server validates the actual Item, review and selected
target proofs described above; it does not compare every displayed prior Category
name or unrelated assigned Tag revision to a client-supplied before-image. Those
values can change after the last live read, so a confirmation must not claim a
frozen whole-classification snapshot. Dispatch revalidates the original command,
uses the caller-provided CSRF and signal, and never reads/rebases/retries automatically.
After any dispatched attempt, a future foreground controller must invalidate
review, catalog, holding, purchase, Asset, Media and sync-status reads rather
than install a frozen acknowledgement. For Category or Tag acceptance or
correction it also invalidates the corresponding taxonomy reads after a possible
dispatch. These model and command
helpers are not a decision screen, image viewer, batch workflow or legacy backfill.

## Live pagination

Pages accept an optional exact Item identity and state filter, a limit from 1 to
100 and a signed continuation. The service validates the lookahead record before
returning a page, so corrupt source does not yield a successful partial prefix.
The 15-minute continuation binds the administrator, dataset epoch, exact filters
and page size. It is not encrypted, a frozen snapshot, or authorization in
itself. Every call checks a completed session in the database transaction and
revalidates it after the session activity write. A new session of the same
administrator may continue while the scope is valid.

These live pages can change between requests. They do not certify complete
review coverage or enable synchronization. ID, source-field and page-size limits
do not bound SQLite's internal work or related source lookups, and do not impose
an explicit JSON response-byte budget; deployment host performance has not been measured. Generated
TypeScript requires all response properties and the nullable continuation, but
the generator does not encode the schema's state-dependent conditions; clients
must also validate those conditions at runtime.
