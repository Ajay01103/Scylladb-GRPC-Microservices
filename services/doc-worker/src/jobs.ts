/**
 * doc-worker jobs: compact, validate/quarantine, version, extract, asset refs,
 * touch, restore, and asset GC.
 */
import * as Y from "yjs"
import {
  applyValueDiff,
  ensureContent,
  extractAssetIds,
  getBlockOrder,
  toPlainText,
  toYooptaValue,
} from "@notes/ydoc-schema"
import { DeleteObjectCommand, GetObjectCommand, PutObjectCommand, S3Client } from "@aws-sdk/client-s3"
import type { WorkerConfig } from "./config.ts"
import { type DocStore, type Head, type LogItem, type Snapshot, BUCKET_SIZE } from "./store.ts"

export type Logger = (msg: string, fields?: Record<string, unknown>) => void

export type ExtractEvent = {
  docId: string
  text: string
  headings: string[]
  assetIds: string[]
  snapshotSeq: number
}

export class Jobs {
  private s3: S3Client
  private lastVersionAt = new Map<string, number>()
  private lastTouchAt = new Map<string, number>()
  private store: DocStore
  private config: WorkerConfig
  private log: Logger
  private publishExtract: (event: ExtractEvent) => Promise<void>

  constructor(
    store: DocStore,
    config: WorkerConfig,
    log: Logger,
    publishExtract: (event: ExtractEvent) => Promise<void>,
  ) {
    this.store = store
    this.config = config
    this.log = log
    this.publishExtract = publishExtract
    this.s3 = new S3Client({
      endpoint: config.s3Endpoint,
      region: "us-east-1",
      forcePathStyle: true,
      credentials: {
        accessKeyId: config.s3AccessKeyId,
        secretAccessKey: config.s3SecretAccessKey,
      },
    })
  }

  private async loadSnapshotBytes(snap: Snapshot): Promise<Uint8Array | null> {
    if (snap.data && snap.data.length > 0) return snap.data
    if (!snap.s3Key) return null
    const res = await this.s3.send(
      new GetObjectCommand({ Bucket: this.config.s3Bucket, Key: snap.s3Key }),
    )
    const bytes = await res.Body?.transformToByteArray()
    return bytes ? new Uint8Array(bytes) : null
  }

  /** Validates + merges snapshot & tail into one throwaway Y.Doc. */
  private buildDoc(
    snapBytes: Uint8Array | null,
    tail: LogItem[],
    docId?: string,
  ): { doc: Y.Doc; good: LogItem[]; quarantined: LogItem[] } {
    const doc = new Y.Doc()
    if (snapBytes && snapBytes.length > 0) {
      try {
        Y.applyUpdate(doc, snapBytes)
      } catch (err) {
        this.log("snapshot apply failed", { docId, error: String(err) })
      }
    }
    const good: LogItem[] = []
    const quarantined: LogItem[] = []
    for (const item of tail) {
      try {
        Y.applyUpdate(doc, item.data)
        good.push(item)
      } catch (err) {
        quarantined.push(item)
        if (docId) {
          this.log("quarantined invalid update", { docId, seq: item.seq, error: String(err) })
        }
      }
    }
    return { doc, good, quarantined }
  }

  async compact(docId: string, force = false): Promise<boolean> {
    const head = await this.store.getHead(docId)
    if (!head || head.headSeq <= head.snapshotSeq) return false
    const tail = await this.store.loadTail(docId, head.snapshotSeq, head.headSeq)
    if (tail.length === 0) return false
    const tailBytes = tail.reduce((n, t) => n + t.data.length, 0)
    if (
      !force &&
      tail.length < this.config.compactMinUpdates &&
      tailBytes < this.config.compactMinBytes
    ) {
      return false
    }

    const latest = await this.store.latestSnapshot(docId)
    let baseSnap: Snapshot | null = null
    if (head.snapshotSeq > 0) {
      baseSnap =
        latest && latest.snapshotSeq === head.snapshotSeq
          ? latest
          : await this.store.snapshotAt(docId, head.snapshotSeq)
    }
    const baseBytes = baseSnap ? await this.loadSnapshotBytes(baseSnap) : null

    const { doc, good, quarantined } = this.buildDoc(baseBytes, tail, docId)
    for (const q of quarantined) {
      await this.store.quarantine(docId, q.seq, "Y.applyUpdate failed during compaction", q.data)
    }

    const newSeq = tail[tail.length - 1].seq
    const merged = Y.mergeUpdates([
      ...(baseBytes && baseBytes.length > 0 ? [baseBytes] : []),
      ...good.map((g) => g.data),
    ])

    let s3Key: string | null = null
    let data: Uint8Array | null = merged
    if (merged.length > this.config.snapshotS3ThresholdBytes) {
      s3Key = `docs/${docId}/snapshots/${newSeq}.yjs`
      await this.s3.send(
        new PutObjectCommand({
          Bucket: this.config.s3Bucket,
          Key: s3Key,
          Body: merged,
          ContentType: "application/octet-stream",
        }),
      )
      data = null
    }

    await this.store.putSnapshot(docId, newSeq, data, s3Key, merged.length)
    const swapped = await this.store.casSnapshotSeq(docId, head.snapshotSeq, newSeq)
    if (swapped) {
      // Drop only buckets fully below/inside the new snapshot; the active tail
      // bucket is never removed.
      await this.store.dropBucketsUpTo(docId, newSeq - BUCKET_SIZE)
      // Also drop the bucket that ends exactly at newSeq when it is fully covered.
      if ((newSeq + 1) % BUCKET_SIZE === 0) {
        await this.store.dropBucketsUpTo(docId, newSeq)
      }
    }

    // Extract plaintext + asset refs from the compacted doc.
    ensureContent(doc)
    const assetIds = extractAssetIds(doc)
    await this.store.replaceAssetRefs(docId, assetIds)
    const text = toPlainText(doc)
    const headings: string[] = []
    const meta = doc.getMap<Y.Map<string | number | undefined>>("blockMeta")
    for (const blockId of getBlockOrder(doc).toArray()) {
      const m = meta.get(blockId)
      const type = m?.get("type")
      if (typeof type === "string" && type.startsWith("heading")) {
        const line = toYooptaValue(doc)[blockId]
        if (line) {
          const blockText = JSON.stringify(line.value)
          const match = blockText.match(/"text":"([^"]+)"/)
          if (match) headings.push(match[1])
        }
      }
    }
    await this.publishExtract({
      docId,
      text,
      headings,
      assetIds,
      snapshotSeq: swapped ? newSeq : head.snapshotSeq,
    })

    // Touch metadata (debounced to once per minute).
    const now = Date.now()
    const last = this.lastTouchAt.get(docId) ?? 0
    if (now - last > 60_000) {
      const ws = await this.store.getWorkspaceId(docId)
      if (ws) await this.store.touchNote(docId, ws, null)
      this.lastTouchAt.set(docId, now)
    }
    return swapped
  }

  /** Idle trigger: compact, then write a version snapshot. */
  async onIdle(docId: string): Promise<void> {
    const head = await this.store.getHead(docId)
    if (!head) return
    const compacted = await this.compact(docId, false)
    const now = Date.now()
    const lastVersion = this.lastVersionAt.get(docId) ?? 0
    const currentHead = await this.store.getHead(docId)
    if (!currentHead || currentHead.headSeq === 0) return
    const due = now - lastVersion >= this.config.versionMinIntervalMs
    if (compacted || due) {
      // Ensure the snapshot pointer equals the newest valid content.
      let snap = await this.store.latestSnapshot(docId)
      if (!snap && currentHead.headSeq > 0) {
        await this.compact(docId, true)
        snap = await this.store.latestSnapshot(docId)
      }
      if (snap) {
        await this.store.putVersion(docId, snap.snapshotSeq, compacted ? "autosave" : "idle", null)
        this.lastVersionAt.set(docId, now)
      }
    }
  }

  /**
   * Restore a historical snapshot as a new CRDT diff transaction: the current
   * doc is mutated via applyValueDiff toward the target value, and the
   * resulting Yjs update is appended with a fresh sequence number.
   */
  async restore(
    docId: string,
    snapshotSeq: number,
    userId: string,
  ): Promise<{ seq: number; data: Uint8Array | null } | null> {
    const targetSnap = await this.store.snapshotAt(docId, snapshotSeq)
    if (!targetSnap) {
      this.log("restore target snapshot missing", { docId, snapshotSeq })
      return null
    }
    const targetBytes = await this.loadSnapshotBytes(targetSnap)
    if (!targetBytes) return null
    const targetDoc = new Y.Doc()
    try {
      Y.applyUpdate(targetDoc, targetBytes)
    } catch (err) {
      this.log("restore target snapshot corrupt", { docId, snapshotSeq, error: String(err) })
      return null
    }
    const targetValue = toYooptaValue(targetDoc)

    // Build current doc from latest snapshot + valid tail.
    const head = await this.store.getHead(docId)
    if (!head) return null
    const latest = await this.store.latestSnapshot(docId)
    const baseBytes = latest ? await this.loadSnapshotBytes(latest) : null
    const tail = await this.store.loadTail(docId, head.snapshotSeq, head.headSeq)
    const { doc: currentDoc } = this.buildDoc(baseBytes, tail, docId)
    ensureContent(currentDoc)

    const stateVectorBefore = Y.encodeStateVector(currentDoc)
    applyValueDiff(currentDoc, targetValue, "restore-diff")
    const update = Y.encodeStateAsUpdate(currentDoc, stateVectorBefore)
    if (!update || update.length <= 2) {
      // Empty update (already equal to target) — no-op.
      return { seq: head.headSeq, data: null }
    }
    const seq = await this.store.appendWorkerUpdate(docId, update, userId)
    this.log("restore appended", { docId, snapshotSeq, seq })
    return { seq, data: update }
  }

  /** Deletes pending uploads > 24h and unreferenced ready assets > 7d. */
  async gcAssets(): Promise<number> {
    const now = Date.now()
    let removed = 0
    let rows
    try {
      rows = await this.store.listAssets()
    } catch (err) {
      this.log("asset gc scan failed", { error: String(err) })
      return 0
    }
    for (const row of rows) {
      const created = row.createdAt?.getTime() ?? 0
      const ready = row.readyAt?.getTime() ?? created
      let stale = false
      if (row.state === "pending" && now - created > this.config.gcPendingMaxAgeMs) {
        stale = true
      } else if (row.state === "ready" && now - ready > this.config.gcUnreferencedMaxAgeMs) {
        if (row.noteId) {
          try {
            const refs = await this.store.referencedAssetIds(row.noteId)
            stale = !refs.has(row.assetId)
          } catch {
            stale = false
          }
        }
      }
      if (!stale) continue
      try {
        if (row.s3Key) {
          await this.s3.send(
            new DeleteObjectCommand({ Bucket: this.config.s3Bucket, Key: row.s3Key }),
          )
        }
        await this.store.deleteAsset(row.assetId, row.noteId)
        removed += 1
      } catch (err) {
        this.log("asset gc delete failed", { assetId: row.assetId, error: String(err) })
      }
    }
    return removed
  }
}
