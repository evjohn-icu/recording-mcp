CREATE TABLE orphan_gc(r2_key TEXT PRIMARY KEY, uploaded_through_ms INTEGER NOT NULL);
CREATE INDEX chunks_r2_key ON chunks(r2_key);
