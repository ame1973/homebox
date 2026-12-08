# Normalized Image Embeddings

An [image embedding](../CONTEXT.md) is evidence of visual similarity, not a
unique identity or an identity probability. HomeBox includes a pure Go
`internal/embedding` utility for validating explicitly bound normalized
float32 vectors, computing compatible-model cosine similarity and selecting a
bounded set of best-scoring Media candidates from caller-supplied vectors. This
utility does not run a model, verify an artifact or image, schedule a job, store a
vector, search the catalog, or expose an API or browser feature.

## Model and source binding

A model interpretation comprises an exact model key, ID, revision, preprocessing
version, dimension and model-artifact SHA-256 claim. Dimensions are limited to
1–4,096. Two vectors are comparable only when every model field matches exactly;
labels and digests are not normalized or inferred. The utility requires a
separate caller-supplied expected binding to match the vector's complete claimed
binding before accepting components. Identical caller-supplied values are not
proof of authority: the caller must independently validate the active model,
its actual artifact bytes and preprocessing implementation, and the source. A
[registry-source diagnostic](ai-models.md) reads the retained model fields, but
neither verifies bytes nor supplies a complete model manifest.

A retained Media vector claims the exact Media ID and source-image SHA-256. Its
caller must compare the claim against current authoritative Media metadata and
verify actual image bytes before treating the vector as current. Two valid
vectors for *different* images normally have different Media IDs and source
digests; cosine comparison does not require those two digests to be equal.

An unpersisted query vector is a distinct source kind. It does not invent a
Media ID and may omit a source digest when only a vector was supplied. If a
query includes a digest, callers must verify any bytes and source claims they
rely on; a matching client claim alone is not proof. Never classify a retained
Media vector as a query to bypass its source checks.

## Representation and calculation

The utility accepts finite float32 components only, requires the exact declared
dimension and L2 normalization, and rejects a Euclidean norm whose absolute distance from one is
greater than `0.0001`. It does not silently normalize, truncate, pad or repair
input. Input slices are copied; returned byte slices are independent. Validated
vectors may be read concurrently once callers stop mutating their input.

`Bytes` and `Decode` use exactly four **little-endian IEEE-754** bytes per
component, preserving float32 bits, including signed zero. This is the explicit
encoding of new data passed through the utility, not evidence about historical
SQLite BLOBs. Existing `image_embeddings` rows do not record the source digest
or encoding version; never infer either from a current Media row, reinterpret or
silently migrate those bytes. Establish a separate verified legacy and
provenance policy before using them in a search or worker result.

Cosine uses float64 accumulation and the actual validated norms, rather than
pretending that float32 rounding leaves them exactly one. The mathematical
result is bounded to `[-1, 1]` to correct floating-point roundoff; no threshold,
calibration or probability is implied. The utility rejects a different model
interpretation and cannot establish that either supplied binding is truthful.

## Bounded candidate ranking

`embedding.Rank` compares one validated query vector with a caller-supplied slice
of validated Media vectors. The caller must independently establish every model
and source binding, validate any actual image or model bytes it relies on, and
keep the slice unchanged during the call. A query may also be an existing Media
vector; its own Media ID is not silently removed from the candidates. Different
images normally have different source digests. The helper never reinterprets
legacy `image_embeddings` BLOBs whose encoding or source digest is unknown.

Candidates must be in strictly increasing exact UTF-8 byte order by Media ID.
Repeated or out-of-order IDs, non-Media candidates, incompatible models, invalid
vectors, an invalid limit or cancellation reject the whole request without a
partial result, including when a problem occurs after the requested number of
matches has already been found. The caller can request 1–50 results. Higher cosine
comes first; exact ties use increasing Media ID byte order. Returned source
claims and scores are copies, without rounding, thresholding or interpreting a
score as probability. Cancellation is checked before scanning, between candidates
and before returning. Concurrent calls can share the same immutable vectors and
slice.

The returned list covers only the supplied candidate slice. It is not proof that
the slice is a complete index, a match is the same object, an absent item is not
owned, or a Media record is linked to a particular Item or location. Result
memory is bounded by the requested limit; the caller still owns and must bound
candidate storage, loading, source validation and total work. Time grows with
both candidate count and model dimension; interruption within a single cosine
comparison is bounded by the 4,096-component vector limit. Merging photos by
Item, exact barcode/text/hash evidence tiers, real ownership and location reads,
coverage reporting, quantized vectors, persistent indexing, model installation,
worker result validation and target-NAS performance testing remain unfinished. The separate
[perceptual image hash utility](ai-image-hash.md) uses pixel brightness differences
rather than a model and is not an embedding or identity proof.
