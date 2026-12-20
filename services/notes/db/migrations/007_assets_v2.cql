-- 007_assets_v2.cql — Asset lifecycle (pending/ready/deleted) + per-note index.

ALTER TABLE notes_ks.note_assets ADD (
    state TEXT,
    created_by UUID,
    ready_at TIMESTAMP
);

CREATE TABLE IF NOT EXISTS notes_ks.note_assets_by_note (
    note_id UUID,
    asset_id TEXT,
    size_bytes BIGINT,
    mime_type TEXT,
    name TEXT,
    state TEXT,
    PRIMARY KEY (note_id, asset_id)
);
