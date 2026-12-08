# Perceptual Image Hashing

A [perceptual image hash](../CONTEXT.md) is a compact visual-similarity hint,
not a cryptographic digest, evidence of the same object, or an identity
probability. HomeBox provides a bounded Go `internal/mediaimage.DifferenceHash`
calculation and Hamming distance for already-decoded pixels. This utility does
not read files, authenticate a session, decode an image, publish a Media record,
store a hash, index images, search the catalog, or expose an API or screen.

## Defined interpretation

The named interpretation is `dhash9x8-box-luma299587114-white-v1`:

1. The caller supplies an unchanged, already-oriented image. Bounds must be
   nonempty, at most 16,384 pixels per dimension and at most 64 million pixels.
   Nonzero and negative image origins are preserved when reading pixels.
2. Divide the image into nine columns and eight rows using integer boundaries
   `floor(index × source_size / grid_size)`. Where an image is smaller than the
   grid and a cell would be empty, repeat the corresponding source pixel.
3. Convert each pixel's 16-bit, alpha-premultiplied RGB to RGB composited on
   white. For each cell, average `299 × red + 587 × green + 114 × blue`, rounding
   to the nearest integer; exact halves round up. This is a defined integer
   luma approximation, not color-profile or human-vision calibration.
4. For each row from top to bottom and each adjacent cell pair from left to
   right, set a bit if the left mean is strictly greater than the right. Ties
   produce zero. The first comparison is the most significant bit. Format the
   resulting 64 bits as exactly 16 lowercase hexadecimal digits.
5. The distance between two values is the number of differing bits, from zero
   to 64. Compare only values independently produced with the same complete
   interpretation and an appropriate, separately validated source.

The calculation rejects invalid dimensions, malformed alpha-premultiplied pixel
values, and canceled work without returning a partial hash. Cancellation is
checked before processing, once per cell scanline, and before return. The caller
must keep the supplied image unchanged during the call. The dimension limit does
not bound the cost or memory of a custom `image.Image` implementation or of
prior decoding; an image at the maximum limit requires scanning its pixels.
Target-NAS latency and memory have not been measured.

## Source, version and search limitations

The utility accepts pixels, not image bytes. Its caller must independently bind
and verify actual source bytes, decoder and orientation before associating a
hash with a Media record or a query. For reproducibility against a saved image,
compute from the actual verified encoded bytes after decoding them under the same
interpretation: JPEG re-encoding can alter pixels and comparison bits. A
caller-provided digest, successful decoding or matching dHash alone does not
establish source authority or continued file integrity.

The existing `media.perceptual_hash` field can contain arbitrary retained
16-character values and has no established algorithm or source version. The new
helper does **not** read, reinterpret, overwrite or backfill that field, even
when a historic value happens to look like hexadecimal. A future persistent
index must record and validate its algorithm, exact source digest and associated
provenance, and safely handle incompatible or unverified legacy rows.

Uniform images and different images with the same local brightness ordering can
have identical hashes; a one-pixel image always has the zero value. Cropping,
rotation, image contrast, transparent-background choice, decoding, JPEG loss
and resizing may also change the result. No distance threshold has been
calibrated, and no absence, duplicate, object identity or confidence claim follows
from a distance. [Model-bound image embeddings](ai-embeddings.md) are a separate
similarity method with different compatibility requirements.

## Retained SHA-256 claim discovery

The private `MediaLibrary.PageDigestClaims` reads one live page of actual Media
metadata whose retained SHA-256 claim exactly equals a requested 64-character
lowercase digest. It includes independently identified linked and unlinked
records, validates each actual Media source and counter, and validates one
lookahead row before returning any page. An empty source is an explicit empty
page. The read uses the completed-session transaction after session activity and
rechecks authorization before committing; invalid source, a bad lookahead or
transaction failure withholds the whole page. It does not read current
projections, change Media, open files or inspect ownership links.

Protected `GET /api/v1/media?sha256=...` exposes this exact claim filter through
the existing Media discovery route. Omit the parameter for the original global
page. The request accepts a 64-character lowercase hexadecimal value, a default
page size of 50 or explicit size 1–100, and an optional 2,048-byte continuation;
it rejects duplicate or unknown parameters, bodies, content encoding and queries
above 16 KiB. The stateless `fetchMediaPage({ sha256 }, signal)` adapter makes one
caller-cancellable request, validates each returned digest and UTF-8 ID order,
and does not store or retry it. Neither the endpoint nor the adapter returns an
ETag or requests image bytes. Only the global Media collection accepts this
filter; owner and Media-link pages keep their own scope.

A 15-minute signed continuation binds the principal, dataset epoch, exact digest
and page size; it is not encrypted, an authorization credential or a frozen
snapshot. It can contain a retained Media ID, including one that happens to be
the digest. Protect cursors and access logs accordingly. The 100-row limit plus
lookahead bounds selected identities, not all source allocations, transaction
latency or SQLite work. Migration 0033 supplies a non-unique binary digest/ID
index, but does not verify a claim or any file.

The Media digest and `verification` field are retained metadata claims, not
proof of current image bytes. The read does not map Media to Item or Unit,
compute image hashes, validate an embedding, or produce a user-facing search
result. The future `/search/images` operation must independently verify any
bytes and ownership relationships it relies on and explain incomplete
coverage; this diagnostic does not implement that endpoint.
