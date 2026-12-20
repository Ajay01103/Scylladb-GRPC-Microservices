import './awareness/remote-cursors.css';

// Main extension
export { withCollaboration } from './with-collaboration';

// Types
export type {
  CollaborationConfig,
  CollaborationProvider,
  CollaborationRole,
  CollaborationUser,
  CollaborationState,
  ConnectionStatus,
  ConnectionError,
  RemoteCursorData,
  CollaborationAPI,
  CollaborationYooEditor,
} from './types';
export { LOCAL_ORIGIN, COLLAB_ORIGIN } from './types';

// React hooks
export { useCollaboration } from './hooks/useCollaboration';
export { useRemoteCursors } from './hooks/useRemoteCursors';
export { useConnectionStatus } from './hooks/useConnectionStatus';

// React components
export { RemoteCursors } from './awareness/remote-cursors';
export { PresenceAvatars, userColor } from './awareness/presence-avatars';
export type { PresenceAvatarsProps } from './awareness/presence-avatars';

// Cursor decoration utilities
export { createCursorDecorator, createCursorLeafRenderer } from './awareness/cursor-decorations';

// Provider (for advanced usage / custom server integration)
export { WebSocketProvider } from './provider/web-socket-provider';
