# AI Review Sources

HomeBox separates machine-produced candidate text from published text. The
current Go Store includes a completed-session, read-only `Reviews.Page` service
for retained `ai_review_entries`; it is not yet connected to an HTTP handler or
browser screen. The optional worker, candidate producer, review mutation,
rebuild scheduling, model inventory, and complete legacy backfill remain
unfinished.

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
do not bound SQLite's internal work, related source lookups or total encoded
response size; target NAS performance has not been measured.
