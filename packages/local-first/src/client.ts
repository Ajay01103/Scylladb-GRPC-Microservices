/**
 * Main-thread local-first client.
 *
 * - One tab is the leader (Web Locks). It spawns the Dedicated Worker that
 *   owns SQLite/IDB and the WebSocket sync engine.
 * - All tabs talk to the worker through a BroadcastChannel, so cross-tab
 *   realtime works for free (tab A -> worker -> tab B) even offline.
 * - The leader tab also answers `needTicket` requests via the injected RPC.
 */
import * as Y from 'yjs';
import { LocalFirstProvider } from './provider';
import type { SyncState, WorkerOutbound } from './engine';

export type TicketProvider = (docId: string) => Promise<{
  ticket: string;
  wsUrl: string;
  role: string;
  userId: string;
}>;

export type LocalFirstClientOptions = {
  channelName?: string;
  createWorker: () => Worker;
  getTicket: TicketProvider;
};

export type OpenedDoc = {
  doc: Y.Doc;
  provider: LocalFirstProvider;
};

type SyncSnapshot = { state: SyncState; outbox: number; role: string };

const LEADER_LOCK = 'notes-lf-owner';

export class LocalFirstClient {
  private channel: BroadcastChannel;
  private worker: Worker | null = null;
  private isLeader = false;
  private leadResolve: (() => void) | null = null;
  private listeners = new Map<string, Set<(msg: WorkerOutbound) => void>>();
  private syncListeners = new Map<string, Set<(s: SyncSnapshot) => void>>();
  private syncState = new Map<string, SyncSnapshot>();
  private openDocs = new Map<string, { workspaceId: string; seed?: (doc: Y.Doc) => void }>();
  private providers = new Map<string, LocalFirstProvider>();
  private connectWanted = new Set<string>();
  private getTicket: TicketProvider;
  private createWorker: () => Worker;
  private disposed = false;

  constructor(opts: LocalFirstClientOptions) {
    this.getTicket = opts.getTicket;
    this.createWorker = opts.createWorker;
    this.channel = new BroadcastChannel(opts.channelName ?? 'notes-lf');
    this.channel.onmessage = (ev) => void this.onChannelMessage(ev.data);
    this.acquireLeadership();

    if (typeof window !== 'undefined') {
      window.addEventListener('online', () => this.channel.postMessage({ type: 'online' }));
      document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible') this.channel.postMessage({ type: 'online' });
      });
    }
  }

  private acquireLeadership(): void {
    if (typeof navigator === 'undefined' || !navigator.locks?.request) {
      // No Web Locks: this tab hosts the worker directly.
      this.becomeLeader();
      return;
    }
    const hold = new Promise<void>((resolve) => {
      this.leadResolve = resolve;
    });
    void navigator.locks
      .request(LEADER_LOCK, { mode: 'exclusive' }, async () => {
        this.becomeLeader();
        await hold;
      })
      .catch(() => {
        // Lock API failure: host locally as a best effort.
        this.becomeLeader();
      });
  }

  private becomeLeader(): void {
    if (this.isLeader || this.disposed) return;
    this.isLeader = true;
    try {
      this.worker = this.createWorker();
      this.worker.onerror = (err) => console.error('[local-first] worker error', err);
    } catch (err) {
      console.error('[local-first] failed to spawn worker', err);
    }
    // Re-open every document this tab currently shows with the new worker.
    this.reopenDocs();
    // Tabs in the background also need to re-open; they react to leader-ready.
    this.channel.postMessage({ type: 'leader-ready' });
  }

  private async onChannelMessage(raw: unknown): Promise<void> {
    if (!raw || typeof raw !== 'object') return;
    const msg = raw as { type: string } & Record<string, any>;
    if (msg.type === 'needTicket') {
      if (!this.isLeader) return;
      try {
        const res = await this.getTicket(msg.docId);
        this.channel.postMessage({
          type: 'ticketResponse',
          requestId: msg.requestId,
          ticket: res.ticket,
          wsUrl: res.wsUrl,
          role: res.role,
          userId: res.userId,
        });
      } catch (err) {
        this.channel.postMessage({
          type: 'ticketResponse',
          requestId: msg.requestId,
          error: err instanceof Error ? err.message : 'ticket failed',
        });
      }
      return;
    }
    if (msg.type === 'leader-ready') {
      // Worker restarted on a new leader: re-open our docs and restore
      // connection intent that may have been posted before it was listening.
      this.reopenDocs();
      return;
    }
    const out = msg as WorkerOutbound;
    if (out.type === 'leader-ready') return;
    if (out.type === 'status') {
      const snap: SyncSnapshot = { state: out.state, outbox: out.outbox, role: out.role };
      this.syncState.set(out.docId, snap);
      this.syncListeners.get(out.docId)?.forEach((fn) => fn(snap));
    }
    this.listeners.get(out.docId)?.forEach((fn) => fn(out));
  }

  private reopenDocs(): void {
    for (const [docId, meta] of this.openDocs) {
      this.channel.postMessage({ type: 'openDoc', docId, workspaceId: meta.workspaceId });
    }
    for (const docId of this.connectWanted) {
      if (this.openDocs.has(docId)) {
        this.channel.postMessage({ type: 'setConnect', docId, connect: true });
      }
    }
  }

  /** Wire protocol used by LocalFirstProvider (kept internal). */
  send(msg: unknown): void {
    const m = msg as { type?: string; docId?: string; connect?: boolean };
    if (m?.type === 'setConnect' && typeof m.docId === 'string') {
      if (m.connect) this.connectWanted.add(m.docId);
      else this.connectWanted.delete(m.docId);
    }
    this.channel.postMessage(msg);
  }

  subscribe(docId: string, fn: (msg: WorkerOutbound) => void): () => void {
    if (!this.listeners.has(docId)) this.listeners.set(docId, new Set());
    this.listeners.get(docId)!.add(fn);
    return () => this.listeners.get(docId)?.delete(fn);
  }

  subscribeStatus(docId: string, fn: (s: SyncSnapshot) => void): () => void {
    if (!this.syncListeners.has(docId)) this.syncListeners.set(docId, new Set());
    this.syncListeners.get(docId)!.add(fn);
    const current = this.syncState.get(docId);
    if (current) fn(current);
    return () => this.syncListeners.get(docId)?.delete(fn);
  }

  getSyncSnapshot(docId: string): SyncSnapshot {
    return this.syncState.get(docId) ?? { state: 'READY_LOCAL', outbox: 0, role: 'editor' };
  }

  openDoc(docId: string, opts: { workspaceId: string; seed?: (doc: Y.Doc) => void }): OpenedDoc {
    const doc = new Y.Doc({ guid: docId });
    const provider = new LocalFirstProvider(this, doc, docId, { seed: opts.seed });
    this.providers.set(docId, provider);
    this.openDocs.set(docId, { workspaceId: opts.workspaceId, seed: opts.seed });
    this.channel.postMessage({ type: 'openDoc', docId, workspaceId: opts.workspaceId });
    return { doc, provider };
  }

  closeDoc(docId: string): void {
    this.connectWanted.delete(docId);
    const provider = this.providers.get(docId);
    if (provider) {
      provider.destroy();
      this.providers.delete(docId);
    }
    this.openDocs.delete(docId);
  }

  dispose(): void {
    this.disposed = true;
    for (const [docId] of this.providers) this.closeDoc(docId);
    this.worker?.terminate();
    this.channel.close();
    this.leadResolve?.();
  }
}
