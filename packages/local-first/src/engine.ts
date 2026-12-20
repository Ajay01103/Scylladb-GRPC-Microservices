/**
 * Worker-side local-first engine. Owns SQLite/IDB, the outbox/cursor state
 * machine, the collab.v1 WebSocket transport, validation and local compaction.
 * Runs in a Dedicated Worker owned by the leader tab.
 */
import * as Y from 'yjs';
import { createLocalStore, type DocRow, type LocalStore, type UpdateRow } from './store';
import {
  awarenessFrame,
  decodeServerFrame,
  encodeClientFrame,
  helloFrame,
  pushFrame,
  type ClientFrame,
  type ServerFrame,
} from './protocol';

export type SyncState = 'READY_LOCAL' | 'CONNECTING' | 'LIVE' | 'OFFLINE';

export type TicketInfo = { ticket: string; wsUrl: string; role: string; userId: string };

const MAX_UPDATE_BYTES = 1 << 20;
const COMPACT_ROWS = 200;
const COMPACT_BYTES = 256 * 1024;

export type WorkerInbound =
  | { type: 'openDoc'; docId: string; workspaceId: string }
  | { type: 'persistLocal'; docId: string; data: Uint8Array }
  | { type: 'awarenessOut'; docId: string; payload: Uint8Array }
  | { type: 'setConnect'; docId: string; connect: boolean }
  | { type: 'ticketResponse'; requestId: string; ticket?: string; wsUrl?: string; role?: string; userId?: string; error?: string };

export type WorkerOutbound =
  | { type: 'hydrated'; docId: string; snapshot: Uint8Array | null; updates: UpdateRow[]; serverCursor: number; snapshotSeq: number }
  | { type: 'snapshot'; docId: string; data: Uint8Array; snapshotSeq: number }
  | { type: 'remoteUpdate'; docId: string; data: Uint8Array; seq: number | null }
  | { type: 'status'; docId: string; state: SyncState; outbox: number; role: string }
  | { type: 'awareness'; docId: string; userId: string; clientId: number; payload: Uint8Array }
  | { type: 'peerLeft'; docId: string; clientId: number }
  | { type: 'needTicket'; docId: string; requestId: string }
  | { type: 'notice'; docId: string; message: string }
  | { type: 'leader-ready' };

class DocEngine {
  private store: LocalStore;
  private post: (msg: WorkerOutbound) => void;
  private docId: string;
  private workspaceId: string;
  private probe = new Y.Doc();
  private row!: DocRow;
  private ws: WebSocket | null = null;
  private state: SyncState = 'READY_LOCAL';
  private connectRequested = false;
  private retryAttempt = 0;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private batchSeq = Date.now();
  private flushing = false;
  private compactTimer: ReturnType<typeof setTimeout> | null = null;
  private ticketWaiters = new Map<string, { resolve: (t: TicketInfo) => void; reject: (e: Error) => void }>();
  private role = 'editor';
  private closed = false;
  private log: (...args: any[]) => void;

  constructor(docId: string, workspaceId: string, store: LocalStore, post: (msg: WorkerOutbound) => void, log: (...a: any[]) => void) {
    this.docId = docId;
    this.workspaceId = workspaceId;
    this.store = store;
    this.post = post;
    this.log = log;
  }

  async open(): Promise<void> {
    this.row = await this.store.ensureDoc(this.docId, this.workspaceId);
    const updates = await this.store.getAllUpdates(this.docId);
    if (this.row.snapshot) {
      try {
        Y.applyUpdate(this.probe, this.row.snapshot, 'hydrate');
      } catch (err) {
        this.log('snapshot apply failed', err);
      }
    }
    for (const row of updates) {
      try {
        Y.applyUpdate(this.probe, row.data, 'hydrate');
      } catch (err) {
        this.log('stored update apply failed (ignored)', err);
      }
    }
    this.post({
      type: 'hydrated',
      docId: this.docId,
      snapshot: this.row.snapshot,
      updates,
      serverCursor: this.row.serverCursor,
      snapshotSeq: this.row.snapshotSeq,
    });
    await this.emitStatus();
  }

  /** Re-send local state to a tab that opened an already-running doc. */
  async rehydrate(): Promise<void> {
    const row = await this.store.getDoc(this.docId);
    if (row) this.row = row;
    const updates = await this.store.getAllUpdates(this.docId);
    this.post({
      type: 'hydrated',
      docId: this.docId,
      snapshot: this.row.snapshot,
      updates,
      serverCursor: this.row.serverCursor,
      snapshotSeq: this.row.snapshotSeq,
    });
    await this.emitStatus();
  }

  async persistLocal(data: Uint8Array): Promise<void> {
    try {
      Y.applyUpdate(this.probe, data, 'local');
    } catch (err) {
      this.log('invalid local update', err);
      return;
    }
    await this.store.addUpdate(this.docId, data, 0, null, 0);
    this.post({ type: 'remoteUpdate', docId: this.docId, data: data.slice(), seq: null });
    await this.emitStatus();
    this.scheduleCompaction();
    if (this.state === 'LIVE') this.flushOutbox();
  }

  forwardAwareness(payload: Uint8Array): void {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.sendFrame(awarenessFrame(payload));
    }
  }

  setConnect(connect: boolean): void {
    this.connectRequested = connect;
    if (connect) {
      this.connect();
    } else {
      if (this.retryTimer) clearTimeout(this.retryTimer);
      this.ws?.close(1000, 'client disconnect');
      this.ws = null;
      this.setState('OFFLINE');
    }
  }

  private async setState(state: SyncState): Promise<void> {
    this.state = state;
    await this.emitStatus();
  }

  private async emitStatus(): Promise<void> {
    const outbox = await this.store.countOutbox(this.docId);
    this.post({ type: 'status', docId: this.docId, state: this.state, outbox, role: this.role });
  }

  private sendFrame(frame: ClientFrame): void {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    const bytes = encodeClientFrame(frame);
    this.ws.send(bytes.slice().buffer as ArrayBuffer);
  }

  handleTicketResponse(msg: Extract<WorkerInbound, { type: 'ticketResponse' }>): void {
    const waiter = this.ticketWaiters.get(msg.requestId);
    if (!waiter) return;
    this.ticketWaiters.delete(msg.requestId);
    if (msg.error || !msg.ticket || !msg.wsUrl) {
      waiter.reject(new Error(msg.error || 'ticket unavailable'));
      return;
    }
    this.role = msg.role || 'editor';
    waiter.resolve({ ticket: msg.ticket, wsUrl: msg.wsUrl, role: this.role, userId: msg.userId || '' });
  }

  private requestTicket(): Promise<TicketInfo> {
    const requestId = `${this.docId}:${Date.now()}:${Math.random().toString(36).slice(2)}`;
    return new Promise<TicketInfo>((resolve, reject) => {
      this.ticketWaiters.set(requestId, { resolve, reject });
      this.post({ type: 'needTicket', docId: this.docId, requestId });
      setTimeout(() => {
        if (this.ticketWaiters.delete(requestId)) reject(new Error('ticket request timed out'));
      }, 10_000);
    });
  }

  private async connect(): Promise<void> {
    if (this.closed || !this.connectRequested) return;
    if (this.ws && (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)) return;
    this.setState('CONNECTING');
    // reset in-flight so unacked local rows resend; idempotent on server
    await this.store.resetInFlight(this.docId);
    let ticket: TicketInfo;
    try {
      ticket = await this.requestTicket();
    } catch (err) {
      this.log('ticket failed', err);
      this.setState('OFFLINE');
      this.scheduleReconnect();
      return;
    }
    if (this.closed || !this.connectRequested) return;
    const base = ticket.wsUrl.replace(/\/$/, '');
    const url = `${base}/collab/v1/${this.docId}?ticket=${encodeURIComponent(ticket.ticket)}`;
    let ws: WebSocket;
    try {
      ws = new WebSocket(url);
    } catch (err) {
      this.log('ws create failed', err);
      this.scheduleReconnect();
      return;
    }
    this.ws = ws;
    ws.binaryType = 'arraybuffer';
    ws.onopen = () => {
      this.retryAttempt = 0;
      this.sendFrame(helloFrame(this.row.serverCursor, this.row.snapshotSeq, BigInt(0)));
    };
    ws.onmessage = (ev) => {
      try {
        const bytes = new Uint8Array(ev.data as ArrayBuffer);
        void this.handleServerFrame(decodeServerFrame(bytes));
      } catch (err) {
        this.log('bad server frame', err);
      }
    };
    ws.onclose = (ev) => {
      if (this.ws === ws) this.ws = null;
      if (ev.code >= 4000 && ev.code < 4100) {
        this.post({ type: 'notice', docId: this.docId, message: `connection rejected (${ev.code})` });
        this.connectRequested = false;
        this.setState('OFFLINE');
        return;
      }
      if (this.connectRequested) {
        this.setState('OFFLINE');
        this.scheduleReconnect();
      } else {
        this.setState('OFFLINE');
      }
    };
    ws.onerror = () => {
      /* onclose handles retry */
    };
  }

  private scheduleReconnect(): void {
    if (!this.connectRequested || this.closed) return;
    if (this.retryTimer) clearTimeout(this.retryTimer);
    const base = Math.min(250 * 2 ** this.retryAttempt, 30_000);
    const delay = base * (0.75 + Math.random() * 0.5);
    this.retryAttempt += 1;
    this.retryTimer = setTimeout(() => {
      this.retryTimer = null;
      void this.connect();
    }, delay);
  }

  retryNow(): void {
    if (!this.connectRequested) return;
    if (this.retryTimer) {
      clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
    if (!this.ws) void this.connect();
  }

  private async handleServerFrame(frame: ServerFrame): Promise<void> {
    const body = frame.body;
    if (!body || body.case === undefined) return;
    switch (body.case) {
      case 'welcome': {
        const w = body.value;
        this.role = roleName(w.role);
        if (w.snapshot && w.snapshot.data && w.snapshot.data.length > 0) {
          try {
            Y.applyUpdate(this.probe, w.snapshot.data, 'remote');
            await this.store.saveSnapshot(this.docId, w.snapshot.data, Number(w.snapshot.snapshotSeq));
            this.row.snapshot = w.snapshot.data;
            this.row.snapshotSeq = Number(w.snapshot.snapshotSeq);
            this.post({ type: 'snapshot', docId: this.docId, data: w.snapshot.data, snapshotSeq: this.row.snapshotSeq });
          } catch (err) {
            this.log('welcome snapshot failed', err);
          }
        }
        await this.emitStatus();
        break;
      }
      case 'updates': {
        const items = body.value.items || [];
        for (const item of items) {
          const seq = Number(item.seq);
          const data = item.data;
          if (!data || data.length === 0) continue;
          if (await this.store.hasRemoteSeq(this.docId, seq)) continue;
          try {
            Y.applyUpdate(this.probe, data, 'remote');
          } catch (err) {
            this.log(`invalid remote update seq=${seq}; dropping`, err);
            this.post({ type: 'notice', docId: this.docId, message: 'invalid remote update ignored' });
            continue;
          }
          await this.store.addUpdate(this.docId, data, 1, seq, 2);
          await this.store.advanceCursor(this.docId, seq);
          if (seq > this.row.serverCursor) this.row.serverCursor = seq;
          this.post({ type: 'remoteUpdate', docId: this.docId, data, seq });
        }
        break;
      }
      case 'caughtUp': {
        await this.setState('LIVE');
        this.flushOutbox();
        break;
      }
      case 'ack': {
        const ack = body.value;
        await this.store.ackBatch(this.docId, Number(ack.batchId), Number(ack.durableSeq));
        if (Number(ack.durableSeq) > this.row.serverCursor) this.row.serverCursor = Number(ack.durableSeq);
        await this.emitStatus();
        this.scheduleCompaction();
        this.flushOutbox();
        break;
      }
      case 'awareness': {
        const a = body.value;
        this.post({
          type: 'awareness',
          docId: this.docId,
          userId: a.userId || '',
          clientId: Number(a.clientId),
          payload: a.payload || new Uint8Array(0),
        });
        break;
      }
      case 'peerLeft': {
        this.post({ type: 'peerLeft', docId: this.docId, clientId: Number(body.value.clientId) });
        break;
      }
      case 'error': {
        const e = body.value;
        if (e.code === 'UPDATE_TOO_LARGE') {
          this.post({ type: 'notice', docId: this.docId, message: 'edit too large to sync' });
        } else if (e.code === 'FORBIDDEN' || e.code === 'UPGRADE_REQUIRED') {
          this.post({ type: 'notice', docId: this.docId, message: e.message || 'forbidden' });
          this.connectRequested = false;
          this.ws?.close(4001, e.code);
        } else if (e.code === 'RESYNC' || e.code === 'RATE_LIMITED') {
          this.ws?.close(4003, e.code);
        } else {
          this.post({ type: 'notice', docId: this.docId, message: e.message || e.code || 'sync error' });
        }
        break;
      }
      default:
        break;
    }
  }

  private async flushOutbox(): Promise<void> {
    if (this.flushing || this.state !== 'LIVE' || !this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    this.flushing = true;
    try {
      const rows = await this.store.getPendingLocal(this.docId);
      if (rows.length === 0) return;
      const batchId = this.batchSeq++;
      let merged: Uint8Array;
      try {
        merged = Y.mergeUpdates(rows.map((r) => r.data));
      } catch {
        merged = rows[0].data;
      }
      let updates: Uint8Array[];
      if (merged.length <= MAX_UPDATE_BYTES) {
        updates = [merged];
      } else {
        // Large offline session: chunk merged groups under the update limit.
        updates = [];
        let group: Uint8Array[] = [];
        const pushGroup = () => {
          if (group.length === 0) return;
          updates.push(group.length === 1 ? group[0] : Y.mergeUpdates(group));
          group = [];
        };
        for (const r of rows) {
          const candidate = [...group, r.data];
          let candidateSize: number;
          try {
            candidateSize = candidate.length === 1 ? r.data.length : Y.mergeUpdates(candidate).length;
          } catch {
            candidateSize = MAX_UPDATE_BYTES + 1;
          }
          if (candidateSize > MAX_UPDATE_BYTES && group.length > 0) {
            pushGroup();
            group = [r.data];
          } else {
            group = candidate;
          }
        }
        pushGroup();
      }
      await this.store.markBatchInFlight(this.docId, rows.map((r) => r.id), batchId);
      this.sendFrame(pushFrame(BigInt(batchId), updates));
      await this.emitStatus();
    } finally {
      this.flushing = false;
    }
  }

  private scheduleCompaction(): void {
    if (this.compactTimer) return;
    this.compactTimer = setTimeout(() => {
      this.compactTimer = null;
      void this.compact();
    }, 1500);
  }

  private async compact(): Promise<void> {
    try {
      const rows = await this.store.getCompactionRows(this.docId);
      const bytes = rows.reduce((n, r) => n + r.data.length, 0);
      if (rows.length < COMPACT_ROWS && bytes < COMPACT_BYTES) return;
      const parts: Uint8Array[] = [];
      if (this.row.snapshot) parts.push(this.row.snapshot);
      for (const r of rows) parts.push(r.data);
      if (parts.length === 0) return;
      const merged = Y.mergeUpdates(parts);
      const maxSeq = rows.reduce((m, r) => Math.max(m, r.serverSeq ?? 0), 0);
      const snapSeq = Math.max(this.row.snapshotSeq, maxSeq);
      await this.store.saveSnapshot(this.docId, merged, snapSeq);
      await this.store.deleteUpdates(rows.map((r) => r.id));
      this.row.snapshot = merged;
      this.row.snapshotSeq = snapSeq;
    } catch (err) {
      this.log('compaction failed', err);
    }
  }

  close(): void {
    this.closed = true;
    this.connectRequested = false;
    if (this.retryTimer) clearTimeout(this.retryTimer);
    if (this.compactTimer) clearTimeout(this.compactTimer);
    this.ws?.close(1000, 'worker shutdown');
    for (const [, waiter] of this.ticketWaiters) waiter.reject(new Error('engine closed'));
    this.ticketWaiters.clear();
  }
}

function roleName(role: number): string {
  // CollabRole: 1 viewer, 2 commenter, 3 editor
  if (role === 1) return 'viewer';
  if (role === 2) return 'commenter';
  return 'editor';
}

/** Starts the worker-side engine on a BroadcastChannel. */
export async function startEngine(options?: { channelName?: string }): Promise<void> {
  const channelName = options?.channelName ?? 'notes-lf';
  const log = (...args: any[]) => console.log('[local-first-worker]', ...args);
  const store = await createLocalStore();
  log('store ready:', store.kind);
  const channel = new BroadcastChannel(channelName);
  const engines = new Map<string, DocEngine>();

  const post = (msg: WorkerOutbound) => {
    try {
      channel.postMessage(msg);
    } catch (err) {
      log('post failed', err);
    }
  };

  const ensureEngine = async (docId: string, workspaceId: string): Promise<DocEngine> => {
    let engine = engines.get(docId);
    if (!engine) {
      engine = new DocEngine(docId, workspaceId, store, post, log);
      engines.set(docId, engine);
      await engine.open();
    }
    return engine;
  };

  // Process channel messages strictly in order. Async handlers (SQLite I/O,
  // ticket waits) must not let a later setConnect overtake openDoc.
  let messageChain: Promise<void> = Promise.resolve();
  channel.onmessage = (ev: MessageEvent) => {
    const msg = ev.data as WorkerInbound | { type: string };
    if (!msg || typeof msg !== 'object') return;
    messageChain = messageChain
      .then(async () => {
      switch (msg.type) {
        case 'openDoc': {
          const m = msg as Extract<WorkerInbound, { type: 'openDoc' }>;
          const existing = engines.get(m.docId);
          if (existing) {
            await existing.rehydrate();
          } else {
            await ensureEngine(m.docId, m.workspaceId);
          }
          break;
        }
        case 'persistLocal': {
          const m = msg as Extract<WorkerInbound, { type: 'persistLocal' }>;
          const engine = engines.get(m.docId);
          if (engine) await engine.persistLocal(m.data);
          break;
        }
        case 'awarenessOut': {
          const m = msg as Extract<WorkerInbound, { type: 'awarenessOut' }>;
          engines.get(m.docId)?.forwardAwareness(m.payload);
          break;
        }
        case 'setConnect': {
          const m = msg as Extract<WorkerInbound, { type: 'setConnect' }>;
          const engine = engines.get(m.docId);
          if (engine) engine.setConnect(m.connect);
          break;
        }
        case 'ticketResponse': {
          const m = msg as Extract<WorkerInbound, { type: 'ticketResponse' }>;
          const docId = m.requestId.split(':')[0];
          engines.get(docId)?.handleTicketResponse(m);
          break;
        }
        case 'online': {
          for (const engine of engines.values()) engine.retryNow();
          break;
        }
        default:
          break;
      }
      })
      .catch((err) => log('message handler failed', err));
  };

  // Ask the leader tab to resend openDoc after a leader handoff.
  post({ type: 'leader-ready' });
}
