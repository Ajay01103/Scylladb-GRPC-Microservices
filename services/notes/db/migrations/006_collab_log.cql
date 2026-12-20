-- 006_collab_log.cql — Sequenced Yjs update log with bounded partitions.
-- Old log is removed by whole-partition delete (bucket <= previous snapshot),
-- never by row TTL.

CREATE TABLE IF NOT EXISTS notes_ks.doc_head (
    doc_id UUID PRIMARY KEY,
    head_seq BIGINT,
    seq_reserved BIGINT,
    snapshot_seq BIGINT,
    size_bytes BIGINT,
    updated_at TIMESTAMP
);

CREATE TABLE IF NOT EXISTS notes_ks.doc_updates (
    doc_id UUID,
    bucket INT,
    seq BIGINT,
    data BLOB,
    user_id UUID,
    created_at TIMESTAMP,
    PRIMARY KEY ((doc_id, bucket), seq)
) WITH CLUSTERING ORDER BY (seq ASC);

CREATE TABLE IF NOT EXISTS notes_ks.doc_snapshots (
    doc_id UUID,
    snapshot_seq BIGINT,
    data BLOB,
    s3_key TEXT,
    size_bytes BIGINT,
    created_at TIMESTAMP,
    PRIMARY KEY (doc_id, snapshot_seq)
) WITH CLUSTERING ORDER BY (snapshot_seq DESC);

CREATE TABLE IF NOT EXISTS notes_ks.doc_versions (
    doc_id UUID,
    created_at TIMESTAMP,
    snapshot_seq BIGINT,
    label TEXT,
    created_by UUID,
    PRIMARY KEY (doc_id, created_at)
) WITH CLUSTERING ORDER BY (created_at DESC);

CREATE TABLE IF NOT EXISTS notes_ks.doc_quarantine (
    doc_id UUID,
    seq BIGINT,
    reason TEXT,
    data BLOB,
    detected_at TIMESTAMP,
    PRIMARY KEY (doc_id, seq)
);
