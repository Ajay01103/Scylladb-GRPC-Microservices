import type { CollaborationUser } from '../types';

const PRESENCE_PALETTE = [
  '#e11d48',
  '#2563eb',
  '#059669',
  '#d97706',
  '#7c3aed',
  '#0891b2',
  '#db2777',
  '#4f46e5',
];

/** Deterministic cursor/avatar color (FNV-1a, matches the Go awareness rewrite). */
export function userColor(userId: string): string {
  let hash = 0x811c9dc5;
  for (let i = 0; i < userId.length; i += 1) {
    hash ^= userId.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return PRESENCE_PALETTE[hash % PRESENCE_PALETTE.length];
}

export type PresenceAvatarsProps = {
  users: CollaborationUser[];
  size?: number;
  max?: number;
  className?: string;
};

/**
 * Default presence avatar stack shipped with the collaboration package.
 * Renders the awareness `connectedUsers` with deterministic colors and
 * initials (or the user's avatar image when provided).
 */
export function PresenceAvatars({ users, size = 28, max = 5, className }: PresenceAvatarsProps) {
  const unique: CollaborationUser[] = [];
  for (const user of users) {
    if (!user || !user.id) continue;
    if (unique.some((u) => u.id === user.id)) continue;
    unique.push(user);
  }
  if (unique.length === 0) return null;
  const shown = unique.slice(0, max);
  const extra = unique.length - shown.length;

  return (
    <div
      className={className}
      data-yoopta-presence="true"
      style={{ display: 'flex', alignItems: 'center' }}
    >
      {shown.map((user, index) => {
        const color = user.color || userColor(user.id);
        const initial = (user.name || user.id).trim().charAt(0).toUpperCase() || '?';
        return (
          <span
            key={user.id}
            title={user.name}
            style={{
              width: size,
              height: size,
              marginLeft: index === 0 ? 0 : -6,
              borderRadius: '50%',
              border: `2px solid ${color}`,
              backgroundColor: color,
              color: '#fff',
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              fontSize: Math.max(10, Math.round(size * 0.42)),
              fontWeight: 600,
              overflow: 'hidden',
              flexShrink: 0,
              boxSizing: 'content-box',
            }}
          >
            {user.avatar ? (
              <img
                alt={user.name}
                src={user.avatar}
                style={{ width: '100%', height: '100%', objectFit: 'cover' }}
              />
            ) : (
              initial
            )}
          </span>
        );
      })}
      {extra > 0 ? (
        <span
          style={{
            width: size,
            height: size,
            marginLeft: -6,
            borderRadius: '50%',
            border: '2px solid var(--border, #d4d4d8)',
            backgroundColor: 'var(--muted, #f4f4f5)',
            color: 'var(--muted-foreground, #71717a)',
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontSize: Math.max(10, Math.round(size * 0.38)),
            fontWeight: 600,
            flexShrink: 0,
            boxSizing: 'content-box',
          }}
        >
          +{extra}
        </span>
      ) : null}
    </div>
  );
}
