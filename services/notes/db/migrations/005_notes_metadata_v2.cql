-- 005_notes_metadata_v2.cql — Notion-quality metadata (tree, icon, cover, trash,
-- doc kind/engine, per-note ACL). Evolves existing tables in place.
-- Note: set RF=3 in real environments (ALTER KEYSPACE notes_ks replication
-- to NetworkTopologyStrategy with 3 replicas in your datacenter).

ALTER TABLE notes_ks.notes_by_id ADD (
    parent_id UUID,
    icon TEXT,
    cover_asset_id TEXT,
    sort_key TEXT,
    archived_at TIMESTAMP,
    doc_kind TEXT,
    engine TEXT,
    meta_version BIGINT,
    last_edited_by UUID,
    migration_lease TEXT,
    migration_lease_until TIMESTAMP,
    legacy_retained_until TIMESTAMP
);

ALTER TABLE notes_ks.notes ADD (
    parent_id UUID,
    icon TEXT,
    cover_asset_id TEXT,
    sort_key TEXT,
    archived_at TIMESTAMP,
    doc_kind TEXT,
    engine TEXT,
    meta_version BIGINT,
    last_edited_by UUID
);

CREATE TABLE IF NOT EXISTS notes_ks.note_acl (
    note_id UUID,
    user_id UUID,
    role TEXT,
    PRIMARY KEY (note_id, user_id)
);

CREATE TABLE IF NOT EXISTS notes_ks.notes_trash_by_workspace (
    workspace_id UUID,
    archived_at TIMESTAMP,
    note_id UUID,
    title TEXT,
    archived_by UUID,
    PRIMARY KEY (workspace_id, archived_at, note_id)
) WITH CLUSTERING ORDER BY (archived_at DESC, note_id ASC);
