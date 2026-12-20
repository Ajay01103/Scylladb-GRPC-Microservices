import type { YooEditor } from '@yoopta/editor';
import * as Y from 'yjs';

import { AwarenessManager } from './awareness/awareness-manager';
import { createCursorDecorator, createCursorLeafRenderer } from './awareness/cursor-decorations';
import { YDocBinding } from './binding/y-doc-binding';
import { WebSocketProvider } from './provider/web-socket-provider';
import type {
  CollaborationConfig,
  CollaborationProvider,
  CollaborationRole,
  CollaborationState,
  CollaborationYooEditor,
  ConnectionError,
  ConnectionStatus,
} from './types';

type CollaborationEmit = (event: string, payload: unknown) => void;

// NOTES-FORK: provider injection (Path C). No unconditional WebSocketProvider.
export function withCollaboration(
  editor: YooEditor,
  config: CollaborationConfig,
): CollaborationYooEditor {
  const collabEditor = editor as CollaborationYooEditor;

  const doc = config.document ?? new Y.Doc();

  const provider: CollaborationProvider =
    config.provider ??
    new WebSocketProvider(config.url ?? '', config.roomId, doc, {
      token: config.token,
    });

  const role: CollaborationRole = config.role ?? (config.readOnly ? 'viewer' : 'editor');
  const readOnly = config.readOnly === true || role === 'viewer' || role === 'commenter';

  const awareness = new AwarenessManager(provider, config.user, editor);

  const binding = new YDocBinding(editor, doc);
  binding.setReadOnly(readOnly);

  // NOTES-FORK: client-side read-only enforcement. The server enforces for real
  // (VIEWER/COMMENTER pushes are rejected with FORBIDDEN).
  if (readOnly) {
    (editor as any).readOnly = true;
  }

  const emit = editor.emit as CollaborationEmit;

  let state: CollaborationState = {
    status: 'disconnected',
    connectedUsers: [config.user],
    document: doc,
    isSynced: false,
    error: null,
    isReadOnly: readOnly,
  };

  function updateState(partial: Partial<CollaborationState>): void {
    state = { ...state, ...partial };
    emit('collaboration:state-change', state);
  }

  provider.on('status', (status: ConnectionStatus) => {
    const patch: Partial<CollaborationState> = { status };
    if (status === 'connected') {
      patch.error = null;
    }
    updateState(patch);
    emit('collaboration:status-change', { status });
  });

  provider.on('connection-error', (error: ConnectionError) => {
    updateState({ error });
    emit('collaboration:connection-error', error);
  });

  // NOTES-FORK (F13): `synced` only runs initialSync ONCE per editor session.
  // Network reconnects change `status` only, so undo history and selection are
  // never wiped by a reconnect.
  let initialSynced = false;
  provider.on('synced', () => {
    updateState({ isSynced: true });
    if (initialSynced) return;
    initialSynced = true;
    binding.initialSync(config.initialValue);
    // NOTES-FORK (F16): ensure per-block content bindings exist for read-only
    // viewers too, so remote typing renders without a local transform.
    binding.reconcileContentBindings();
  });

  // Register leaf renderer once (stateless)
  const cursorLeafRenderer = createCursorLeafRenderer();
  editor.leafDecorators.set('remote-cursors', cursorLeafRenderer);

  // Listen to awareness changes for connected users
  awareness.onChange(() => {
    const users = awareness.getConnectedUsers();
    updateState({ connectedUsers: users });

    const cursors = awareness.getRemoteCursors();
    emit('collaboration:cursors-change', cursors);

    // Update cursor decorator with latest cursor positions
    const cursorDecorator = createCursorDecorator(cursors);
    editor.decorators.set('remote-cursors', cursorDecorator);
    emit('decorations:change', undefined);
  });

  const originalApplyTransforms = editor.applyTransforms;
  const originalIsRemoteSlateOp = editor.isRemoteSlateOp;
  const originalUndo = editor.undo;
  const originalRedo = editor.redo;

  editor.applyTransforms = (ops, options) => {
    // NOTES-FORK: read-only sessions ignore local transforms entirely.
    if (readOnly && !binding.isApplyingRemote) {
      return;
    }
    // Apply locally first
    originalApplyTransforms(ops, options);

    if (!binding.isApplyingRemote) {
      binding.pushLocalOperations(ops);
    }

    // Reconcile per-block content bindings after every transform
    // (handles new/deleted/changed blocks)
    binding.reconcileContentBindings();
  };

  // Wire up isRemoteSlateOp so hooks.ts can skip history for remote changes
  editor.isRemoteSlateOp = (slate) => binding.isRemoteForSlate(slate);

  // Override undo/redo to use Y.UndoManager (only undoes local changes)
  editor.undo = () => {
    if (!readOnly) binding.undo();
  };
  editor.redo = () => {
    if (!readOnly) binding.redo();
  };

  const pathChangeHandler = (path: { current: number | null; selected?: number[] | null }) => {
    if (binding.isApplyingRemote) return;

    const selectedBlocks = path.selected && path.selected.length > 0 ? path.selected : null;

    if (path.current !== null) {
      const blocks = Object.values(editor.children);
      const block = blocks.find((b) => b.meta.order === path.current);

      if (block) {
        const slate = editor.blockEditorsMap[block.id];
        awareness.updateCursor(block.id, slate?.selection ?? null, selectedBlocks);
      }
    } else if (selectedBlocks) {
      awareness.updateCursor(null, null, selectedBlocks);
    } else {
      awareness.updateCursor(null, null);
    }
  };

  editor.on('path-change', pathChangeHandler);

  collabEditor.collaboration = {
    get state() {
      return state;
    },
    get isReadOnly() {
      return readOnly;
    },
    get role() {
      return role;
    },

    setToken: (token: string) => {
      provider.setToken(token);
    },

    connect: () => {
      provider.connect();
    },

    disconnect: () => {
      provider.disconnect();
      // Keep isSynced: local content stays usable after disconnect.
      updateState({ status: 'disconnected' });
    },

    destroy: () => {
      editor.off('path-change', pathChangeHandler);
      editor.decorators.delete('remote-cursors');
      editor.leafDecorators.delete('remote-cursors');
      emit('decorations:change', undefined);

      awareness.destroy();

      binding.destroy();
      provider.destroy();

      editor.applyTransforms = originalApplyTransforms;
      editor.isRemoteSlateOp = originalIsRemoteSlateOp;
      editor.undo = originalUndo;
      editor.redo = originalRedo;

      updateState({ status: 'disconnected', isSynced: false, connectedUsers: [] });
    },

    getDocument: () => doc,

    // NOTES-FORK: reload editor content from the Y.Doc (restore/import).
    refreshFromDocument: () => {
      binding.reloadFromDocument();
      binding.reconcileContentBindings();
    },
  };

  if (config.connect === true) {
    provider.connect();
  }

  return collabEditor;
}
