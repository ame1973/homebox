# AI Job Status

An [AI job](../CONTEXT.md) is a retained request for deferred work, distinct
from a human-reviewed candidate. Core inventory operations do not require an AI
worker.

The Go Store's `Auth.PageAIJobStatus` powers protected, bodyless
`GET /api/v1/ai/jobs` over retained `ai_jobs` rows. The read and its stateless
browser adapter do **not** start a worker, enqueue or lease work, retry or cancel
a job, or inspect an AI result. The queue controls, worker credentials, worker
lifecycle and error-detail workflow remain unfinished.

The independent [image embedding utility](ai-embeddings.md) validates bounded
normalized vectors and model/source claims but does not produce jobs or verify
provenance.

## Browser status screen

After signing in, open **Settings → AI job status** (`/settings/ai-jobs`).
The screen reads a bounded live page after checking the completed session. It
can select an exact status, follow the returned continuation, or explicitly
return to the first page. A filter change starts a new traversal. The cursor is
kept only in page memory, is not displayed or added to the browser route, and
is discarded on session clearance, page suspension or an offline transition.
The endpoint still receives its opaque cursor in the request query, so protect
server and proxy access logs as described below. Reconnection reads from the
first page; it does not change or start any work.

The page preserves the exact retained identifiers and timestamps, flags only
whether a message exists, and labels model and content-digest values as claims.
It hides prior results while checking authorization, after a failed read, and
while offline. A delivered session-clear signal cancels and clears the read;
before back-forward-cache suspension the page is redacted and restoration
requires a fresh session check and explicit continuation. Cross-window session
notifications are best effort, not a guarantee that every other tab cleared.
The status page is not a worker control, a complete queue snapshot, a result
provenance check, or permission to mutate jobs.

A failed job and a pending suggestion are different records. Use **Settings → AI suggestion records** to inspect a candidate and its Item. Opening a job or inspecting a candidate does not publish its text to the catalog. Avoid copying private diagnostics or candidate text into search: a search term can appear in the URL, browser history and access logs.

The `ai-retained-reads.spec.ts` browser test uses disposable synthetic records and the authenticated Go service before and after restart. It checks a failed job's diagnostic redaction, inspects a pending keyword from a separate completed job, then compares a catalog miss for that keyword with a match for the Item's name. This tests retained data, not worker execution or model provenance.

## What a page means

Each entry retains its actual job ID, kind and status, nullable Item and Media
IDs, model ID and revision, source-content SHA-256, attempts, priority,
availability and lease expiry times, and creation and update times. Nullable
fields remain null; valid retained priorities are not rewritten to a new-input
policy. Model and content identifiers are recorded claims. In particular, a
valid content digest is not proof that current image bytes match it or that a
model produced a result. The diagnostic verifies the referenced Item and Media
metadata and their independent authority, but does not verify an image file,
its ownership link, a worker lease or any job result. Those checks are required
separately before actual worker operations.

`has_error_message` reports whether the stored message is non-null, including an
empty message or one retained after a later successful state. It does not mean
that the job is currently failing. The diagnostic never returns the raw error
message, lease owner, parameter hash, Media storage key, image bytes or OCR, and
has no separate credential field. Selected legacy IDs and model labels are
retained as-is rather than classified or sanitized; do not put credentials,
private paths or candidate text in those fields. The error indicator is not a
substitute for the unfinished safe error-detail workflow.

Legacy job rows have no established independent mutation counter. Status
entries therefore contain no fabricated `revision` or ETag and must never be
used as authorization or an optimistic-concurrency proof for a future command.
Reading a page does not repair missing metadata, produce a projection, or
change jobs, search or the outbox.

## Legacy deduplication limits

The original active-Media unique index includes kind, Media, model ID/revision,
content digest and parameter hash, but not Item ID. It can therefore reject
otherwise identical jobs for distinct Item targets sharing one Media record.
It does not index Item-only jobs, and nullable indexed fields such as a missing
parameter hash permit multiple matching rows because SQLite treats nulls as
distinct for uniqueness. Terminal jobs are outside its predicate. These facts do
not by themselves establish whether any two historic jobs are equivalent or
whether their results can be shared.

The future producer must define target, model/preprocessing, source and parameter
identity explicitly and enforce it transactionally, including ambiguous legacy
rows, without guessing missing values or silently merging/deleting history. The
current code neither enqueues nor deduplicates jobs; a successful legacy insert
or migration is not evidence of complete deduplication.

## Live paging and failure

A page uses stable job-ID order and an optional exact status filter, with a
limit of 1–100. HTTP accepts one each of `status`, `limit` and `cursor`, uses a
default limit of 50, and rejects bodies, content encoding, unknown or duplicate
query parameters, queries over 16 KiB, and cursors over 2,048 decoded UTF-8
bytes. It performs the usual Host/Origin and completed-session checks, then
revalidates inside the Store transaction after body reading. Job submission at
the same path remains unimplemented. The stateless `fetchAIJobStatusPage`
adapter performs one caller-cancellable request, validates exact source fields,
UTF-8 byte ordering, scope, size and continuation, and neither persists data nor
retries automatically.

The Store validates the complete page and one lookahead row, including bounded
exact UTF-8 IDs, known kind/status, safe integers, strict
RFC 3339 instants and actual referenced metadata. A malformed or missing source
withholds the whole page rather than returning a prefix or silently repairing
history. Invalid timestamps and unaddressable legacy sources require explicit
operator reconciliation; no automatic repair is provided.

The signed 15-minute continuation binds the administrator, dataset epoch,
status filter and page size. It is not encrypted and may contain an exact job
ID; it is neither an authorization credential nor a frozen snapshot. Query
strings, including decodable cursors, may appear in access or proxy logs; protect
those logs and never encode private text or credentials in identifiers. A fresh
completed session for the same administrator may continue it, but each page
revalidates its session. Jobs can enter or leave a filtered page between reads,
so a traversal cannot prove complete queue coverage or current mutation
eligibility. Session activity is written before the source read in the same
transaction; late authorization or commit failures return no page.

At most 101 job identities are selected per read, including lookahead. Existing
Item and Media validators may read additional underlying metadata and SQLite may
scan more rows for a filter; this limit is not a bound on total allocation or
storage latency. No deployment or physical-device performance acceptance has been
performed.
