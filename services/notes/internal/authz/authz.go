// Package authz resolves workspace/note roles through the workspace service.
// notes-svc and collab-svc never read workspace_ks tables directly.
package authz

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Ajay01103/go-notion/notes/internal/apperr"
	workspacepb "github.com/Ajay01103/go-notion/workspace/gen/pb"
	workspaceconnect "github.com/Ajay01103/go-notion/workspace/gen/pb/pbconnect"
)

type Role string

const (
	RoleNone      Role = ""
	RoleViewer    Role = "viewer"
	RoleCommenter Role = "commenter"
	RoleEditor    Role = "editor"
)

func (r Role) Rank() int {
	switch r {
	case RoleViewer:
		return 1
	case RoleCommenter:
		return 2
	case RoleEditor:
		return 3
	default:
		return 0
	}
}

func Max(a, b Role) Role {
	if a.Rank() >= b.Rank() {
		return a
	}
	return b
}

func FromWorkspaceRole(r workspacepb.WorkspaceRole) Role {
	switch r {
	case workspacepb.WorkspaceRole_WORKSPACE_ROLE_OWNER,
		workspacepb.WorkspaceRole_WORKSPACE_ROLE_ADMIN,
		workspacepb.WorkspaceRole_WORKSPACE_ROLE_EDITOR,
		workspacepb.WorkspaceRole_WORKSPACE_ROLE_MEMBER:
		return RoleEditor
	case workspacepb.WorkspaceRole_WORKSPACE_ROLE_GUEST:
		return RoleViewer
	default:
		return RoleNone
	}
}

type cacheEntry struct {
	role    Role
	expires time.Time
}

type Service struct {
	client workspaceconnect.WorkspaceServiceClient

	mu    sync.RWMutex
	cache map[string]cacheEntry
	ttl   time.Duration
}

func New(client workspaceconnect.WorkspaceServiceClient) *Service {
	return &Service{
		client: client,
		cache:  make(map[string]cacheEntry),
		ttl:    30 * time.Second,
	}
}

func cacheKey(ws, user uuid.UUID) string { return ws.String() + ":" + user.String() }

// WorkspaceRole returns the user's effective role in the workspace.
func (s *Service) WorkspaceRole(ctx context.Context, workspaceID, userID uuid.UUID) (Role, error) {
	key := cacheKey(workspaceID, userID)
	if cached, ok := s.lookup(key); ok {
		return cached, nil
	}

	resp, err := s.client.CheckAccess(ctx, connectReq(&workspacepb.CheckAccessRequest{
		WorkspaceId: workspaceID.String(),
		UserId:      userID.String(),
	}))
	if err != nil {
		return RoleNone, apperr.Wrap(apperr.CodeUnavailable, "workspace access check failed", err)
	}
	role := RoleNone
	if resp.Msg.GetAllowed() {
		role = FromWorkspaceRole(resp.Msg.GetRole())
	}
	s.store(key, role)
	return role, nil
}

// Invalidate drops cached access for a workspace (member removed/role changed).
func (s *Service) Invalidate(workspaceID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := workspaceID.String() + ":"
	for k := range s.cache {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(s.cache, k)
		}
	}
}

func (s *Service) lookup(key string) (Role, bool) {
	s.mu.RLock()
	e, ok := s.cache[key]
	s.mu.RUnlock()
	if !ok || time.Now().After(e.expires) {
		return RoleNone, false
	}
	return e.role, true
}

func (s *Service) store(key string, role Role) {
	s.mu.Lock()
	s.cache[key] = cacheEntry{role: role, expires: time.Now().Add(s.ttl)}
	s.mu.Unlock()
}

// WorkspaceIDs returns every workspace the user belongs to.
func (s *Service) WorkspaceIDs(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	resp, err := s.client.ListMemberships(ctx, connectReq(&workspacepb.ListMembershipsRequest{
		UserId: userID.String(),
	}))
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeUnavailable, "list workspace memberships", err)
	}
	out := make([]uuid.UUID, 0, len(resp.Msg.GetMemberships()))
	for _, m := range resp.Msg.GetMemberships() {
		id, err := uuid.Parse(m.GetWorkspaceId())
		if err != nil {
			continue
		}
		out = append(out, id)
	}
	return out, nil
}
