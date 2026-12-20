import type { YooEditor, YooptaContentValue } from '@yoopta/editor';
import type * as awarenessProtocol from 'y-protocols/awareness';
import type { Doc as YDoc } from 'yjs';

// ---- Origin markers for preventing sync loops ----

export const LOCAL_ORIGIN = 'yoopta-local' as const;
export const COLLAB_ORIGIN = 'yoopta-collaboration' as const;

// ---- Roles ----

export type CollaborationRole = 'viewer' | 'commenter' | 'editor';

// ---- Injected provider contract (LocalFirstProvider, WebSocketProvider, loopback…) ----

export type ProviderEvent = 'status' | 'connection-error' | 'synced' | string;

export interface CollaborationProvider {
  awareness: awarenessProtocol.Awareness;
  on(event: ProviderEvent, fn: (...args: any[]) => void): void;
  off(event: ProviderEvent, fn: (...args: any[]) => void): void;
  connect(): void;
  disconnect(): void;
  destroy(): void;
  setToken(token: string): void;
}

// ---- Configuration ----

export type CollaborationConfig = {
  /** WebSocket server URL (ignored when `provider` is injected) */
  url?: string;
  /** Room/document identifier */
  roomId: string;
  /** User info for awareness (display only — server overwrites identity) */
  user: CollaborationUser;
  /** Optional: provide your own Y.Doc instance */
  document?: YDoc;
  /** Optional: inject a provider (LocalFirstProvider) instead of the built-in WebSocketProvider */
  provider?: CollaborationProvider;
  /** Initial value to seed the document if no remote state exists */
  initialValue?: YooptaContentValue;
  /** Whether to connect immediately (default: false) */
  connect?: boolean;
  /** Authentication token sent to the server on connect */
  token?: string;
  /** Enforce read-only client-side (server enforces for real) */
  readOnly?: boolean;
  /** Effective role (viewer/commenter are read-only for body edits) */
  role?: CollaborationRole;
};

// ---- User ----

export type CollaborationUser = {
  id: string;
  name: string;
  color: string;
  avatar?: string;
};

// ---- Connection ----

export type ConnectionStatus = 'disconnected' | 'connecting' | 'connected' | 'error';

export type ConnectionError = {
  code: number;
  reason: string;
};

// ---- State ----

export type CollaborationState = {
  status: ConnectionStatus;
  connectedUsers: CollaborationUser[];
  document: YDoc | null;
  isSynced: boolean;
  error: ConnectionError | null;
  isReadOnly: boolean;
};

// ---- Remote Cursors ----

export type RemoteCursorData = {
  clientId: number;
  user: CollaborationUser;
  blockId: string | null;
  selection: {
    anchor: { path: number[]; offset: number };
    focus: { path: number[]; offset: number };
  } | null;
  /** Block orders selected during multi-block selection (Shift+click / drag) */
  selectedBlocks: number[] | null;
};

// ---- Editor Extension ----

export type CollaborationAPI = {
  readonly state: CollaborationState;
  readonly isReadOnly: boolean;
  readonly role: CollaborationRole;
  setToken: (token: string) => void;
  connect: () => void;
  disconnect: () => void;
  destroy: () => void;
  getDocument: () => YDoc;
  /** Re-sync the editor from the current Y.Doc state (restore/import path). */
  refreshFromDocument: () => void;
};

export type CollaborationYooEditor = YooEditor & {
  collaboration: CollaborationAPI;
};
