/**
 * Scylla store for doc-worker: reads the sequenced Yjs log (`doc_head`,
 * `doc_updates`, `doc_snapshots`) and writes snapshots/quarantine/versions/
 * asset references. Mirrors services/notes/internal/collab/store semantics.
 */
import cassandra from "cassandra-driver"

const { Client, types } = cassandra

export const BUCKET_SIZE = 4096

export type Head = {
  headSeq: number
  seqReserved: number
  snapshotSeq: number
  sizeBytes: number
}

export type Snapshot = {
  snapshotSeq: number
  data: Uint8Array | null
  s3Key: string | null
  sizeBytes: number
}

export type LogItem = {
  seq: number
  data: Uint8Array
  userId: string
  createdAt: Date
}

export type AssetRow = {
  assetId: string
  noteId: string | null
  workspaceId: string | null
  s3Key: string | null
  state: string | null
  createdAt: Date | null
  readyAt: Date | null
}

function toBytes(value: unknown): Uint8Array {
  if (value instanceof Uint8Array) return new Uint8Array(value)
  if (value instanceof Buffer) return new Uint8Array(value)
  if (value instanceof ArrayBuffer) return new Uint8Array(value)
  return new Uint8Array(0)
}

export class DocStore {
  private client: cassandra.Client

  constructor(config: { hosts: string[]; keyspace: string; datacenter: string }) {
    this.client = new Client({
      contactPoints: config.hosts,
      localDataCenter: config.datacenter,
      keyspace: config.keyspace,
      queryOptions: { consistency: types.consistencies.localQuorum },
    })
  }

  async connect(): Promise<void> {
    await this.client.connect()
  }

  async close(): Promise<void> {
    await this.client.shutdown()
  }

  private uuid(id: string) {
    return types.Uuid.fromString(id)
  }

  private async query(cql: string, params: unknown[] = []): Promise<cassandra.types.Row[]> {
    const res = await this.client.execute(cql, params, { prepare: true })
    return res.rows
  }

  async getHead(docId: string): Promise<Head | null> {
    const rows = await this.query(
      "SELECT head_seq, seq_reserved, snapshot_seq, size_bytes FROM doc_head WHERE doc_id = ?",
      [this.uuid(docId)],
    )
    if (rows.length === 0) return null
    const r = rows[0]
    return {
      headSeq: Number(r.head_seq ?? 0),
      seqReserved: Number(r.seq_reserved ?? 0),
      snapshotSeq: Number(r.snapshot_seq ?? 0),
      sizeBytes: Number(r.size_bytes ?? 0),
    }
  }

  async latestSnapshot(docId: string): Promise<Snapshot | null> {
    const rows = await this.query(
      "SELECT snapshot_seq, data, s3_key, size_bytes FROM doc_snapshots WHERE doc_id = ? LIMIT 1",
      [this.uuid(docId)],
    )
    if (rows.length === 0) return null
    return this.mapSnapshot(rows[0])
  }

  async snapshotAt(docId: string, seq: number): Promise<Snapshot | null> {
    const rows = await this.query(
      "SELECT snapshot_seq, data, s3_key, size_bytes FROM doc_snapshots WHERE doc_id = ? AND snapshot_seq = ?",
      [this.uuid(docId), seq],
    )
    if (rows.length === 0) return null
    return this.mapSnapshot(rows[0])
  }

  private mapSnapshot(r: cassandra.types.Row): Snapshot {
    return {
      snapshotSeq: Number(r.snapshot_seq),
      data: r.data ? toBytes(r.data) : null,
      s3Key: r.s3_key ?? null,
      sizeBytes: Number(r.size_bytes ?? 0),
    }
  }

  /** Reads updates with seq in (afterSeq, headSeq], ascending, bucket-bounded. */
  async loadTail(docId: string, afterSeq: number, headSeq: number, maxRows = 50000): Promise<LogItem[]> {
    if (headSeq <= afterSeq) return []
    const firstBucket = Math.floor(Math.max(afterSeq, 0) / BUCKET_SIZE)
    const lastBucket = Math.floor(headSeq / BUCKET_SIZE)
    const out: LogItem[] = []
    for (let bucket = firstBucket; bucket <= lastBucket && out.length < maxRows; bucket++) {
      const rows =
        bucket === firstBucket
          ? await this.query(
              "SELECT seq, data, user_id, created_at FROM doc_updates WHERE doc_id = ? AND bucket = ? AND seq > ? ORDER BY seq ASC",
              [this.uuid(docId), bucket, afterSeq],
            )
          : await this.query(
              "SELECT seq, data, user_id, created_at FROM doc_updates WHERE doc_id = ? AND bucket = ? ORDER BY seq ASC",
              [this.uuid(docId), bucket],
            )
      for (const r of rows) {
        const seq = Number(r.seq)
        if (seq > headSeq) break
        out.push({
          seq,
          data: toBytes(r.data),
          userId: r.user_id ? String(r.user_id) : "",
          createdAt: r.created_at instanceof Date ? r.created_at : new Date(),
        })
        if (out.length >= maxRows) break
      }
    }
    return out
  }

  async putSnapshot(
    docId: string,
    seq: number,
    data: Uint8Array | null,
    s3Key: string | null,
    sizeBytes: number,
  ): Promise<void> {
    await this.client.execute(
      `INSERT INTO doc_snapshots (doc_id, snapshot_seq, data, s3_key, size_bytes, created_at)
       VALUES (?, ?, ?, ?, ?, ?)`,
      [this.uuid(docId), seq, s3Key || !data ? null : Buffer.from(data), s3Key, sizeBytes, new Date()],
      { prepare: true },
    )
  }

  async casSnapshotSeq(docId: string, oldSeq: number, newSeq: number): Promise<boolean> {
    const res = await this.client.execute(
      "UPDATE doc_head SET snapshot_seq = ?, updated_at = ? WHERE doc_id = ? IF snapshot_seq = ?",
      [newSeq, new Date(), this.uuid(docId), oldSeq],
      { prepare: true },
    )
    return res.rows.length > 0 && res.rows[0]["[applied]"] === true
  }

  /** Deletes whole buckets whose every seq is <= maxSeq. */
  async dropBucketsUpTo(docId: string, maxSeq: number): Promise<void> {
    if (maxSeq < 0) return
    const lastBucket = Math.floor((maxSeq + 1) / BUCKET_SIZE) - 1
    for (let bucket = 0; bucket <= lastBucket; bucket++) {
      await this.client.execute(
        "DELETE FROM doc_updates WHERE doc_id = ? AND bucket = ?",
        [this.uuid(docId), bucket],
        { prepare: true },
      )
    }
  }

  async quarantine(docId: string, seq: number, reason: string, data: Uint8Array): Promise<void> {
    await this.client.execute(
      `INSERT INTO doc_quarantine (doc_id, seq, reason, data, detected_at) VALUES (?, ?, ?, ?, ?)`,
      [this.uuid(docId), seq, reason.slice(0, 500), Buffer.from(data), new Date()],
      { prepare: true },
    )
  }

  async putVersion(docId: string, snapshotSeq: number, label: string, createdBy: string | null): Promise<void> {
    await this.client.execute(
      `INSERT INTO doc_versions (doc_id, created_at, snapshot_seq, label, created_by) VALUES (?, ?, ?, ?, ?)`,
      [
        this.uuid(docId),
        new Date(),
        snapshotSeq,
        label,
        createdBy && createdBy.length === 36 ? this.uuid(createdBy) : null,
      ],
      { prepare: true },
    )
  }

  async replaceAssetRefs(docId: string, assetIds: string[]): Promise<void> {
    const unique = [...new Set(assetIds)]
    await this.client.execute("DELETE FROM doc_asset_refs WHERE doc_id = ?", [this.uuid(docId)], {
      prepare: true,
    })
    for (const assetId of unique) {
      await this.client.execute(
        "INSERT INTO doc_asset_refs (doc_id, asset_id, updated_at) VALUES (?, ?, ?)",
        [this.uuid(docId), assetId, new Date()],
        { prepare: true },
      )
    }
  }

  async getWorkspaceId(noteId: string): Promise<string | null> {
    const rows = await this.query("SELECT workspace_id FROM notes_by_id WHERE note_id = ?", [
      this.uuid(noteId),
    ])
    if (rows.length === 0 || !rows[0].workspace_id) return null
    return String(rows[0].workspace_id)
  }

  async touchNote(noteId: string, workspaceId: string, lastEditedBy: string | null): Promise<void> {
    const now = new Date()
    const editor = lastEditedBy && lastEditedBy.length === 36 ? this.uuid(lastEditedBy) : null
    if (editor) {
      await this.client.batch(
        [
          {
            query: "UPDATE notes_by_id SET updated_at = ?, last_edited_by = ? WHERE note_id = ?",
            params: [now, editor, this.uuid(noteId)],
          },
          {
            query:
              "UPDATE notes SET updated_at = ?, last_edited_by = ? WHERE workspace_id = ? AND note_id = ?",
            params: [now, editor, this.uuid(workspaceId), this.uuid(noteId)],
          },
        ],
        { prepare: true },
      )
    } else {
      await this.client.batch(
        [
          {
            query: "UPDATE notes_by_id SET updated_at = ? WHERE note_id = ?",
            params: [now, this.uuid(noteId)],
          },
          {
            query: "UPDATE notes SET updated_at = ? WHERE workspace_id = ? AND note_id = ?",
            params: [now, this.uuid(workspaceId), this.uuid(noteId)],
          },
        ],
        { prepare: true },
      )
    }
  }

  /**
   * Reserves the next sequence number for a worker-authored update (restore).
   * Uses the same 1024-seq LWT block allocator as collab-svc so blocks are
   * never reused and concurrent owners cannot collide.
   */
  async appendWorkerUpdate(docId: string, data: Uint8Array, userId: string): Promise<number> {
    for (let attempt = 0; attempt < 8; attempt++) {
      const head = await this.getHead(docId)
      if (!head) throw new Error("doc_head missing")
      const cur = head.seqReserved
      const newEnd = cur + 1024
      const res = await this.client.execute(
        "UPDATE doc_head SET seq_reserved = ? WHERE doc_id = ? IF seq_reserved = ?",
        [newEnd, this.uuid(docId), cur],
        { prepare: true },
      )
      if (res.rows.length === 0 || res.rows[0]["[applied]"] !== true) continue
      const seq = cur + 1
      await this.client.execute(
        `INSERT INTO doc_updates (doc_id, bucket, seq, data, user_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
        [
          this.uuid(docId),
          Math.floor(seq / BUCKET_SIZE),
          seq,
          Buffer.from(data),
          this.uuid(userId),
          new Date(),
        ],
        { prepare: true },
      )
      await this.client.execute(
        "UPDATE doc_head SET head_seq = ?, updated_at = ? WHERE doc_id = ?",
        [seq, new Date(), this.uuid(docId)],
        { prepare: true },
      )
      return seq
    }
    throw new Error("seq block contention while appending worker update")
  }

  async listAssets(): Promise<AssetRow[]> {
    const rows = await this.query(
      "SELECT asset_id, note_id, workspace_id, s3_key, state, created_at, ready_at FROM note_assets",
    )
    return rows.map((r) => ({
      assetId: r.asset_id,
      noteId: r.note_id ? String(r.note_id) : null,
      workspaceId: r.workspace_id ? String(r.workspace_id) : null,
      s3Key: r.s3_key ?? null,
      state: r.state ?? null,
      createdAt: r.created_at instanceof Date ? r.created_at : null,
      readyAt: r.ready_at instanceof Date ? r.ready_at : null,
    }))
  }

  async referencedAssetIds(docId: string): Promise<Set<string>> {
    const rows = await this.query("SELECT asset_id FROM doc_asset_refs WHERE doc_id = ?", [
      this.uuid(docId),
    ])
    return new Set(rows.map((r) => String(r.asset_id)))
  }

  async deleteAsset(assetId: string, noteId: string | null): Promise<void> {
    await this.client.execute("DELETE FROM note_assets WHERE asset_id = ?", [assetId], {
      prepare: true,
    })
    if (noteId) {
      await this.client.execute(
        "DELETE FROM note_assets_by_note WHERE note_id = ? AND asset_id = ?",
        [this.uuid(noteId), assetId],
        { prepare: true },
      )
    }
  }
}
