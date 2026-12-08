-- Preserve shared serials while supporting exact, Unit-ID-ordered lookups.
CREATE INDEX idx_units_serial_id ON item_units(serial_number COLLATE BINARY,id COLLATE BINARY) WHERE serial_number IS NOT NULL;
