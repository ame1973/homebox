# AI Model Registry Source

HomeBox's retained `ai_model_registry` contains model-identity **claims**, not
verified model artifacts or a complete installation manifest. The Go Store's
`Auth.ReadAIModelSource` reads one exact model key for a completed session;
`Auth.ReadAIModelSources` reads the complete retained registry in one bounded
transaction. Protected `GET /api/v1/ai/models` exposes the complete bounded
source collection, not a model installation manifest. The separate
`GET /api/v1/ai/models/manifest` route and model installation screen remain
unimplemented.

The result preserves the actual model key, model ID, model revision,
preprocessing version, dimension, SHA-256 claim and active flag. The model
revision is part of the model interpretation, **not** a resource revision,
ETag or optimistic-concurrency proof. The active flag is retained metadata; it
does not establish that an artifact exists or that a worker can use it. The
registry does not record the full manifest, artifact size or location, license,
language, input shape, model kind, normalization policy or application
compatibility. Do not invent these missing fields from a model name or digest.

The key is exact valid UTF-8 of 1–256 Unicode code points, including retained
slashes or NUL; IDs and model/preprocessing revisions are 1–128 code points.
The result requires a canonical lowercase 64-character SHA-256 and a dimension
between 1 and 4,096, matching the current embedding limit. Invalid or oversized
retained fields fail the read without truncation or repair. A missing key returns
not found only after authentication; an incomplete or revoked session receives no
model source. The collection validates all selected rows in exact UTF-8 byte
order and returns no partial prefix if any row is invalid or more than 500 rows
exist. An empty registry is an explicit empty collection. At most 501 rows are
selected, including the overflow check; SQLite allocations and storage latency are
not bounded by this count alone. Session activity is written before the source
is read, and late authorization or commit failure withholds the result. A read
never repairs a registry row or publishes search, projections or a job. The HTTP
read accepts no query, body or content encoding and returns no ETag. It uses the
normal Host/Origin and completed-session checks, revalidates after body reading,
and reports a generic error rather than raw model data on failure. The stateless
`fetchAIModelRegistry` browser adapter issues one caller-cancellable request,
validates the complete bounded collection and exact UTF-8 key order, and does not
persist or retry automatically.

This is a live read: the registry can change immediately after it returns. A
future job or worker operation must revalidate the same complete model
interpretation inside its authoritative transaction, establish the appropriate
model kind and preprocessing, and verify actual artifact and image bytes and
source digests independently. Passing this source to the
[normalized-vector utility](ai-embeddings.md) only binds supplied claims; it is
not evidence that a model ran or that its source or artifact exists. The
utility's L2 policy is not a fact recorded in this legacy registry.

Model keys and labels are retained user-controlled text, not sanitized secret
containers. Never put credentials, private paths or candidate text in them.
Model installation, manifest history, artifact verification, worker
credentials and scheduling remain unfinished; deployment cost and physical
device acceptance are unmeasured.
