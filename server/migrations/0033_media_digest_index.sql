-- Accelerate exact retained digest-claim pages without changing Media source,
-- projection, history, verification or any private image file.
CREATE INDEX idx_media_sha256_id ON media(sha256 COLLATE BINARY,id COLLATE BINARY);
