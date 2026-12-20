/**
 * Local durable store (worker side). SQLite-WASM (opfs-sahpool) is the primary
 * implementation; IndexedDB is the fallback for private modes / missing OPFS.
 */
export type UpdateRow = {
  id: number;
  docId: string;
  data: Uint8Array;
  origin: 0 | 1; // 0 local, 1 remote
  serverSeq: number | null;
  pushState: 0 | 1 | 2; // pending, in-flight, acked
  batchId: number | null;
  createdAt: number;
};

export type DocRow = {
  docId: string;
  workspaceId: string;
  snapshot: Uint8Array | null;
  snapshotSeq: number;
  serverCursor: number;
};

export interface LocalStore {
  kind: 'sqlite' | 'indexeddb';
  init(): Promise<void>;
  ensureDoc(docId: string, workspaceId: string): Promise<DocRow>;
  getDoc(docId: string): Promise<DocRow | null>;
  /** Hydration: all updates (local + remote) in id order. */
  getAllUpdates(docId: string): Promise<UpdateRow[]>;
  getPendingLocal(docId: string): Promise<UpdateRow[]>;
  addUpdate(
    docId: string,
    data: Uint8Array,
    origin: 0 | 1,
    serverSeq: number | null,
    pushState: 0 | 1 | 2,
  ): Promise<UpdateRow>;
  markBatchInFlight(docId: string, ids: number[], batchId: number): Promise<void>;
  resetInFlight(docId: string): Promise<void>;
  ackBatch(docId: string, batchId: number, durableSeq: number): Promise<UpdateRow[]>;
  advanceCursor(docId: string, cursor: number): Promise<void>;
  saveSnapshot(docId: string, snapshot: Uint8Array, snapshotSeq: number): Promise<void>;
  hasRemoteSeq(docId: string, seq: number): Promise<boolean>;
  countOutbox(docId: string): Promise<number>;
  getCompactionRows(docId: string): Promise<UpdateRow[]>;
  deleteUpdates(ids: number[]): Promise<void>;
}

// ── IndexedDB fallback (in-memory cache + IDB persistence) ──────────────────

export class IdbStore implements LocalStore {
  kind = 'indexeddb' as const;
  private db: IDBDatabase | null = null;
  private docs = new Map<string, DocRow>();
  private updates = new Map<string, UpdateRow[]>();
  private nextId = 1;

  async init(): Promise<void> {
    await new Promise<void>((resolve) => {
      try {
        const req = indexedDB.open('notes-local-first', 1);
        req.onupgradeneeded = () => {
          const db = req.result;
          if (!db.objectStoreNames.contains('docs')) db.createObjectStore('docs', { keyPath: 'docId' });
          if (!db.objectStoreNames.contains('updates')) {
            const s = db.createObjectStore('updates', { keyPath: 'id' });
            s.createIndex('docId', 'docId');
          }
        };
        req.onerror = () => resolve();
        req.onsuccess = () => {
          this.db = req.result;
          const tx = this.db.transaction(['docs', 'updates'], 'readonly');
          tx.objectStore('docs').getAll().onsuccess = (e) => {
            for (const d of (e.target as IDBRequest<DocRow[]>).result) this.docs.set(d.docId, d);
          };
          tx.objectStore('updates').getAll().onsuccess = (e) => {
            const rows = (e.target as IDBRequest<UpdateRow[]>).result.sort((a, b) => a.id - b.id);
            for (const r of rows) {
              const list = this.updates.get(r.docId) || [];
              list.push(r);
              this.updates.set(r.docId, list);
              if (r.id >= this.nextId) this.nextId = r.id + 1;
            }
          };
          tx.oncomplete = () => resolve();
          tx.onerror = () => resolve();
        };
      } catch {
        resolve();
      }
    });
  }

  private persistDoc(doc: DocRow): void {
    this.docs.set(doc.docId, doc);
    try {
      this.db?.transaction('docs', 'readwrite').objectStore('docs').put(doc);
    } catch {
      /* ignore */
    }
  }

  private persistUpdate(row: UpdateRow): void {
    const list = this.updates.get(row.docId) || [];
    const idx = list.findIndex((r) => r.id === row.id);
    if (idx >= 0) list[idx] = row;
    else list.push(row);
    this.updates.set(row.docId, list);
    try {
      this.db?.transaction('updates', 'readwrite').objectStore('updates').put(row);
    } catch {
      /* ignore */
    }
  }

  async deleteUpdates(ids: number[]): Promise<void> {
    const set = new Set(ids);
    for (const [docId, list] of this.updates) {
      this.updates.set(docId, list.filter((r) => !set.has(r.id)));
    }
    try {
      const tx = this.db?.transaction('updates', 'readwrite');
      const store = tx?.objectStore('updates');
      for (const id of ids) store?.delete(id);
    } catch {
      /* ignore */
    }
    return Promise.resolve();
  }

  async ensureDoc(docId: string, workspaceId: string): Promise<DocRow> {
    let row = this.docs.get(docId);
    if (!row) {
      row = { docId, workspaceId, snapshot: null, snapshotSeq: 0, serverCursor: 0 };
      this.persistDoc(row);
    }
    return row;
  }

  async getDoc(docId: string): Promise<DocRow | null> {
    return this.docs.get(docId) ?? null;
  }

  async getAllUpdates(docId: string): Promise<UpdateRow[]> {
    return [...(this.updates.get(docId) || [])].sort((a, b) => a.id - b.id);
  }

  async getPendingLocal(docId: string): Promise<UpdateRow[]> {
    return (await this.getAllUpdates(docId)).filter((r) => r.origin === 0 && r.pushState < 2);
  }

  async addUpdate(
    docId: string,
    data: Uint8Array,
    origin: 0 | 1,
    serverSeq: number | null,
    pushState: 0 | 1 | 2,
  ): Promise<UpdateRow> {
    const row: UpdateRow = {
      id: this.nextId++,
      docId,
      data,
      origin,
      serverSeq,
      pushState,
      batchId: null,
      createdAt: Date.now(),
    };
    this.persistUpdate(row);
    return row;
  }

  async markBatchInFlight(docId: string, ids: number[], batchId: number): Promise<void> {
    const list = this.updates.get(docId) || [];
    const set = new Set(ids);
    for (const row of list) {
      if (set.has(row.id)) {
        row.pushState = 1;
        row.batchId = batchId;
        this.persistUpdate(row);
      }
    }
  }

  async resetInFlight(docId: string): Promise<void> {
    for (const row of this.updates.get(docId) || []) {
      if (row.origin === 0 && row.pushState === 1) {
        row.pushState = 0;
        row.batchId = null;
        this.persistUpdate(row);
      }
    }
  }

  async ackBatch(docId: string, batchId: number, durableSeq: number): Promise<UpdateRow[]> {
    const acked: UpdateRow[] = [];
    for (const row of this.updates.get(docId) || []) {
      if (row.origin === 0 && row.batchId === batchId && row.pushState === 1) {
        row.pushState = 2;
        row.serverSeq = durableSeq;
        this.persistUpdate(row);
        acked.push(row);
      }
    }
    const doc = this.docs.get(docId);
    if (doc && durableSeq > doc.serverCursor) {
      doc.serverCursor = durableSeq;
      this.persistDoc(doc);
    }
    return acked;
  }

  async advanceCursor(docId: string, cursor: number): Promise<void> {
    const doc = this.docs.get(docId);
    if (doc && cursor > doc.serverCursor) {
      doc.serverCursor = cursor;
      this.persistDoc(doc);
    }
  }

  async saveSnapshot(docId: string, snapshot: Uint8Array, snapshotSeq: number): Promise<void> {
    const doc = this.docs.get(docId);
    if (!doc) return;
    doc.snapshot = snapshot;
    doc.snapshotSeq = Math.max(doc.snapshotSeq, snapshotSeq);
    this.persistDoc(doc);
  }

  async hasRemoteSeq(docId: string, seq: number): Promise<boolean> {
    return (this.updates.get(docId) || []).some((r) => r.origin === 1 && r.serverSeq === seq);
  }

  async countOutbox(docId: string): Promise<number> {
    return (this.updates.get(docId) || []).filter((r) => r.origin === 0 && r.pushState < 2).length;
  }

  async getCompactionRows(docId: string): Promise<UpdateRow[]> {
    return (this.updates.get(docId) || []).filter((r) => r.origin === 1 || r.pushState === 2);
  }
}

// ── SQLite-WASM (opfs-sahpool) primary store ────────────────────────────────

const SCHEMA_SQL = `
CREATE TABLE IF NOT EXISTS doc (
  doc_id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  doc_kind TEXT NOT NULL DEFAULT 'note',
  snapshot BLOB,
  snapshot_seq INTEGER NOT NULL DEFAULT 0,
  server_cursor INTEGER NOT NULL DEFAULT 0,
  schema_version INTEGER NOT NULL DEFAULT 1,
  last_opened_at INTEGER,
  last_synced_at INTEGER,
  pinned INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS doc_update (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  doc_id TEXT NOT NULL,
  data BLOB NOT NULL,
  origin INTEGER NOT NULL,
  server_seq INTEGER,
  push_state INTEGER NOT NULL DEFAULT 0,
  batch_id INTEGER,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS doc_update_doc ON doc_update(doc_id, id);
CREATE TABLE IF NOT EXISTS note_meta (
  note_id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, parent_id TEXT, title TEXT NOT NULL DEFAULT '',
  icon TEXT, sort_key TEXT, is_private INTEGER, archived_at INTEGER, doc_kind TEXT,
  my_role TEXT, meta_version INTEGER NOT NULL DEFAULT 0, updated_at INTEGER, dirty INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS mutation (
  id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, payload BLOB NOT NULL,
  idempotency_key TEXT NOT NULL UNIQUE, state INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS asset_cache (
  asset_id TEXT PRIMARY KEY, note_id TEXT, name TEXT, mime TEXT, size INTEGER,
  opfs_path TEXT, url TEXT, url_expires_at INTEGER, last_used_at INTEGER, state INTEGER
);
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value BLOB);
`;

type SqliteDb = {
  exec: (opts: any) => any;
  close?: () => void;
};

export class SqliteStore implements LocalStore {
  kind = 'sqlite' as const;
  private db: SqliteDb | null = null;

  async init(): Promise<void> {
    const mod: any = await import('@sqlite.org/sqlite-wasm');
    const init = mod.default ?? mod.sqlite3InitModule;
    const sqlite3 = await init({
      locateFile: (file: string) => {
        if (file.endsWith('.wasm')) return '/sqlite3.wasm';
        if (file.includes('opfs-async-proxy')) return '/sqlite3-opfs-async-proxy.js';
        return file;
      },
    });
    let db: SqliteDb | null = null;
    try {
      if (sqlite3?.installOpfsSAHPoolVfs) {
        const pool = await sqlite3.installOpfsSAHPoolVfs({ name: 'notes-lf' });
        db = new pool.OpfsSAHPoolDb('/notes.db');
      }
    } catch {
      db = null;
    }
    if (!db && sqlite3?.oo1?.DB) {
      // Private modes: fall back to in-memory SQLite if OPFS is unavailable.
      db = new sqlite3.oo1.DB(':memory:', 'c');
    }
    if (!db) throw new Error('sqlite init failed');
    this.db = db;
    this.db.exec('PRAGMA synchronous=NORMAL;');
    this.db.exec(SCHEMA_SQL);
  }

  private rows(sql: string, bind: any[] = []): any[] {
    if (!this.db) return [];
    return (this.db.exec({ sql, bind, rowMode: 'object', returnValue: 'resultRows' }) as any[]) || [];
  }

  private run(sql: string, bind: any[] = []): void {
    this.db?.exec({ sql, bind });
  }

  private toBytes(v: any): Uint8Array {
    if (v instanceof Uint8Array) return v;
    if (v instanceof ArrayBuffer) return new Uint8Array(v);
    if (typeof v === 'string') {
      const out = new Uint8Array(v.length);
      for (let i = 0; i < v.length; i += 1) out[i] = v.charCodeAt(i) & 0xff;
      return out;
    }
    return new Uint8Array(0);
  }

  private mapUpdate(r: any): UpdateRow {
    return {
      id: Number(r.id),
      docId: r.doc_id,
      data: this.toBytes(r.data),
      origin: r.origin === 1 ? 1 : 0,
      serverSeq: r.server_seq == null ? null : Number(r.server_seq),
      pushState: (Number(r.push_state) as 0 | 1 | 2) || 0,
      batchId: r.batch_id == null ? null : Number(r.batch_id),
      createdAt: Number(r.created_at),
    };
  }

  async ensureDoc(docId: string, workspaceId: string): Promise<DocRow> {
    const existing = await this.getDoc(docId);
    if (existing) return existing;
    this.run(
      `INSERT OR IGNORE INTO doc (doc_id, workspace_id, snapshot, snapshot_seq, server_cursor) VALUES (?, ?, NULL, 0, 0)`,
      [docId, workspaceId],
    );
    return (await this.getDoc(docId))!;
  }

  async getDoc(docId: string): Promise<DocRow | null> {
    const rows = this.rows(
      `SELECT doc_id, workspace_id, snapshot, snapshot_seq, server_cursor FROM doc WHERE doc_id = ?`,
      [docId],
    );
    if (rows.length === 0) return null;
    const r = rows[0];
    return {
      docId: r.doc_id,
      workspaceId: r.workspace_id,
      snapshot: r.snapshot == null ? null : this.toBytes(r.snapshot),
      snapshotSeq: Number(r.snapshot_seq) || 0,
      serverCursor: Number(r.server_cursor) || 0,
    };
  }

  async getAllUpdates(docId: string): Promise<UpdateRow[]> {
    return this.rows(
      `SELECT id, doc_id, data, origin, server_seq, push_state, batch_id, created_at
       FROM doc_update WHERE doc_id = ? ORDER BY id ASC`,
      [docId],
    ).map((r) => this.mapUpdate(r));
  }

  async getPendingLocal(docId: string): Promise<UpdateRow[]> {
    return this.rows(
      `SELECT id, doc_id, data, origin, server_seq, push_state, batch_id, created_at
       FROM doc_update WHERE doc_id = ? AND origin = 0 AND push_state = 0 ORDER BY id ASC`,
      [docId],
    ).map((r) => this.mapUpdate(r));
  }

  async addUpdate(
    docId: string,
    data: Uint8Array,
    origin: 0 | 1,
    serverSeq: number | null,
    pushState: 0 | 1 | 2,
  ): Promise<UpdateRow> {
    this.run(
      `INSERT INTO doc_update (doc_id, data, origin, server_seq, push_state, batch_id, created_at)
       VALUES (?, ?, ?, ?, ?, NULL, ?)`,
      [docId, data, origin, serverSeq, pushState, Date.now()],
    );
    const rows = this.rows(`SELECT last_insert_rowid() AS id`);
    return {
      id: Number(rows[0]?.id ?? 0),
      docId,
      data,
      origin,
      serverSeq,
      pushState,
      batchId: null,
      createdAt: Date.now(),
    };
  }

  async markBatchInFlight(docId: string, ids: number[], batchId: number): Promise<void> {
    for (const id of ids) {
      this.run(
        `UPDATE doc_update SET push_state = 1, batch_id = ? WHERE doc_id = ? AND id = ? AND origin = 0`,
        [batchId, docId, id],
      );
    }
  }

  async resetInFlight(docId: string): Promise<void> {
    this.run(
      `UPDATE doc_update SET push_state = 0, batch_id = NULL WHERE doc_id = ? AND origin = 0 AND push_state = 1`,
      [docId],
    );
  }

  async ackBatch(docId: string, batchId: number, durableSeq: number): Promise<UpdateRow[]> {
    const rows = this.rows(
      `SELECT id, doc_id, data, origin, server_seq, push_state, batch_id, created_at
       FROM doc_update WHERE doc_id = ? AND origin = 0 AND batch_id = ? AND push_state = 1`,
      [docId, batchId],
    ).map((r) => this.mapUpdate(r));
    this.run(
      `UPDATE doc_update SET push_state = 2, server_seq = ? WHERE doc_id = ? AND origin = 0 AND batch_id = ? AND push_state = 1`,
      [durableSeq, docId, batchId],
    );
    await this.advanceCursor(docId, durableSeq);
    return rows;
  }

  async advanceCursor(docId: string, cursor: number): Promise<void> {
    this.run(`UPDATE doc SET server_cursor = MAX(server_cursor, ?) WHERE doc_id = ?`, [cursor, docId]);
  }

  async saveSnapshot(docId: string, snapshot: Uint8Array, snapshotSeq: number): Promise<void> {
    this.run(
      `UPDATE doc SET snapshot = ?, snapshot_seq = MAX(snapshot_seq, ?) WHERE doc_id = ?`,
      [snapshot, snapshotSeq, docId],
    );
  }

  async hasRemoteSeq(docId: string, seq: number): Promise<boolean> {
    const rows = this.rows(
      `SELECT 1 AS one FROM doc_update WHERE doc_id = ? AND origin = 1 AND server_seq = ? LIMIT 1`,
      [docId, seq],
    );
    return rows.length > 0;
  }

  async countOutbox(docId: string): Promise<number> {
    const rows = this.rows(
      `SELECT COUNT(*) AS c FROM doc_update WHERE doc_id = ? AND origin = 0 AND push_state < 2`,
      [docId],
    );
    return Number(rows[0]?.c ?? 0);
  }

  async getCompactionRows(docId: string): Promise<UpdateRow[]> {
    return this.rows(
      `SELECT id, doc_id, data, origin, server_seq, push_state, batch_id, created_at
       FROM doc_update WHERE doc_id = ? AND (origin = 1 OR push_state = 2) ORDER BY id ASC`,
      [docId],
    ).map((r) => this.mapUpdate(r));
  }

  async deleteUpdates(ids: number[]): Promise<void> {
    for (const id of ids) this.run(`DELETE FROM doc_update WHERE id = ?`, [id]);
  }
}

/** Create the best available store (SQLite-WASM, then IndexedDB). */
export async function createLocalStore(): Promise<LocalStore> {
  try {
    const sqlite = new SqliteStore();
    await sqlite.init();
    return sqlite;
  } catch (err) {
    console.warn('[local-first] SQLite-WASM unavailable, using IndexedDB fallback', err);
    const idb = new IdbStore();
    await idb.init();
    return idb;
  }
}
