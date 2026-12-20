/**
 * LocalFirstProvider: injected into @notes/editor-collab as the
 * CollaborationProvider. It owns Awareness(doc), forwards local updates to the
 * worker, applies remote updates, and emits status/synced/connection-error.
 */
import * as Y from 'yjs';
import * as awarenessProtocol from 'y-protocols/awareness';
import type { CollaborationProvider, CollaborationState, ConnectionStatus } from '@notes/editor-collab';
import type { WorkerOutbound, SyncState } from './engine';

type Handler = (...args: any[]) => void;

export type SyncSnapshot = { state: SyncState; outbox: number; role: string };

export interface LocalFirstClientLike {
  send(msg: unknown): void;
  subscribe(docId: string, fn: (msg: WorkerOutbound) => void): () => void;
  getSyncSnapshot(docId: string): SyncSnapshot;
}

const SELF_ORIGINS = new Set<unknown>(['remote', 'hydrate']);

export class LocalFirstProvider implements CollaborationProvider {
  public awareness: awarenessProtocol.Awareness;
  private listeners = new Map<string, Set<Handler>>();
  private unsub: () => void;
  private syncedOnce = false;
  private status: ConnectionStatus = 'disconnected';
  private localAwarenessHandler: (...args: any[]) => void;
  private docUpdateHandler: (update: Uint8Array, origin: unknown) => void;
  private connected = false;
  private destroyed = false;

  constructor(
    private client: LocalFirstClientLike,
    private doc: Y.Doc,
    private docId: string,
    private opts?: { seed?: (doc: Y.Doc) => void },
  ) {
    this.awareness = new awarenessProtocol.Awareness(doc);

    this.docUpdateHandler = (update, origin) => {
      if (SELF_ORIGINS.has(origin)) return;
      this.client.send({ type: 'persistLocal', docId: this.docId, data: update.slice() });
    };
    this.doc.on('update', this.docUpdateHandler);

    this.localAwarenessHandler = ({ added, updated, removed }: { added: number[]; updated: number[]; removed: number[] }, origin: unknown) => {
      if (origin === 'remote') return;
      const changed = [...added, ...updated, ...removed];
      if (changed.length === 0) return;
      const payload = awarenessProtocol.encodeAwarenessUpdate(this.awareness, changed);
      this.client.send({ type: 'awarenessOut', docId: this.docId, payload });
    };
    this.awareness.on('update', this.localAwarenessHandler);

    this.unsub = this.client.subscribe(this.docId, (msg) => this.onWorkerMessage(msg));
  }

  private onWorkerMessage(msg: WorkerOutbound): void {
    switch (msg.type) {
      case 'hydrated': {
        this.doc.transact(() => {
          if (msg.snapshot && msg.snapshot.length > 0) {
            try {
              Y.applyUpdate(this.doc, msg.snapshot, 'hydrate');
            } catch {
              /* ignore corrupt snapshot */
            }
          }
          for (const row of msg.updates) {
            try {
              Y.applyUpdate(this.doc, row.data, 'hydrate');
            } catch {
              /* ignore */
            }
          }
        }, 'hydrate');
        if (this.opts?.seed) {
          const order = this.doc.getArray('blockOrder');
          if (order.length === 0) {
            this.opts.seed(this.doc);
          }
        }
        if (!this.syncedOnce) {
          this.syncedOnce = true;
          this.emit('synced', true);
        }
        break;
      }
      case 'snapshot': {
        this.doc.transact(() => Y.applyUpdate(this.doc, msg.data, 'remote'), 'remote');
        break;
      }
      case 'remoteUpdate': {
        if (msg.seq === null) {
          // Local update persisted by the worker: own tab already applied it;
          // other tabs receive it as remote and must not echo it back.
        }
        try {
          Y.applyUpdate(this.doc, msg.data, 'remote');
        } catch {
          /* invalid remote update ignored */
        }
        break;
      }
      case 'awareness': {
        if (!msg.payload || msg.payload.length === 0) break;
        try {
          awarenessProtocol.applyAwarenessUpdate(this.awareness, msg.payload, 'remote');
        } catch {
          /* ignore */
        }
        break;
      }
      case 'peerLeft': {
        awarenessProtocol.removeAwarenessStates(this.awareness, [msg.clientId], 'peer-left');
        break;
      }
      	      case 'status': {
	        const next = this.mapStatus(msg.state);
	        if (next !== this.status) {
	          this.status = next;
	          this.emit('status', next);
	        }
	        if (msg.state === 'LIVE' && this.connected) {
	          // Awareness set before the socket opened is not replayed by y-protocols.
	          this.sendLocalAwareness();
	        }
	        break;
	      }
      case 'notice': {
        this.emit('connection-error', { code: 0, reason: msg.message });
        break;
      }
      default:
        break;
    }
  }

  private mapStatus(state: SyncState): ConnectionStatus {
    if (state === 'LIVE') return 'connected';
    if (state === 'CONNECTING') return 'connecting';
    return 'disconnected';
  }

  	  private sendLocalAwareness(): void {
	    try {
	      const payload = awarenessProtocol.encodeAwarenessUpdate(this.awareness, [
	        this.awareness.clientID,
	      ]);
	      this.client.send({ type: 'awarenessOut', docId: this.docId, payload });
	    } catch {
	      /* ignore */
	    }
	  }

	  connect(): void {
	    if (this.connected) return;
    this.connected = true;
    this.status = 'connecting';
    this.emit('status', 'connecting');
    this.client.send({ type: 'setConnect', docId: this.docId, connect: true });
  }

  disconnect(): void {
    this.connected = false;
    this.status = 'disconnected';
    this.client.send({ type: 'setConnect', docId: this.docId, connect: false });
    this.emit('status', 'disconnected');
  }

  setToken(): void {
    /* tickets are fetched per connection attempt by the leader tab */
  }

  destroy(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.disconnect();
    this.doc.off('update', this.docUpdateHandler);
    this.awareness.off('update', this.localAwarenessHandler);
    try {
      awarenessProtocol.removeAwarenessStates(this.awareness, [this.doc.clientID], null);
    } catch {
      /* ignore */
    }
    this.unsub?.();
    this.awareness.destroy();
    this.listeners.clear();
  }

  on(event: string, fn: Handler): void {
    if (!this.listeners.has(event)) this.listeners.set(event, new Set());
    this.listeners.get(event)!.add(fn);
    // Late subscribers (editor mounted after hydration) still get synced/status.
    if (event === 'synced' && this.syncedOnce) {
      queueMicrotask(() => fn(true));
    } else if (event === 'status') {
      queueMicrotask(() => fn(this.status));
    }
  }

  off(event: string, fn: Handler): void {
    this.listeners.get(event)?.delete(fn);
  }

  private emit(event: string, ...args: any[]): void {
    const handlers = this.listeners.get(event);
    if (!handlers) return;
    for (const fn of handlers) fn(...args);
  }
}

export type { CollaborationState };
