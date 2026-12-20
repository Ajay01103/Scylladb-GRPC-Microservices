-- 008_doc_worker.cql — Asset reference index maintained by doc-worker
-- compaction (asset_id set referenced by a document) for safe GC.

CREATE TABLE IF NOT EXISTS notes_ks.doc_asset_refs (
    doc_id UUID,
    asset_id TEXT,
    updated_at TIMESTAMP,
    PRIMARY KEY (doc_id, asset_id)
);
