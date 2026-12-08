# Normalized Image Embeddings

An [image embedding](../CONTEXT.md) is evidence of visual similarity, not a
unique identity or an identity probability. HomeBox includes a pure Go
`internal/embedding` utility for validating explicitly bound normalized
float32 vectors and computing cosine similarity between compatible models. This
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
Quantized vectors, model installation, bounded search caches and ranking,
coverage reporting, worker result validation, and NAS performance testing remain
unfinished. The separate [perceptual image hash utility](ai-image-hash.md) uses
pixel brightness differences rather than a model and is not an embedding or
identity proof.
