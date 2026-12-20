package service

import (
	"context"

	"github.com/gocql/gocql"
	"github.com/google/uuid"
)

// CheckAccess returns the user's workspace role ("" when not a member).
// This is the authoritative cross-service access check: other services must
// call this RPC instead of reading workspace_ks tables directly.
func (s *Service) CheckAccess(ctx context.Context, workspaceID, userID uuid.UUID) (string, error) {
	role, err := s.getMemberRole(ctx, workspaceID, userID)
	if err == gocql.ErrNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return role, nil
}

// Membership describes a user's role in one workspace.
type Membership struct {
	WorkspaceID string
	Role        string
}

// ListMemberships returns every workspace the user belongs to with the role.
func (s *Service) ListMemberships(ctx context.Context, userID uuid.UUID) ([]Membership, error) {
	out := make([]Membership, 0)
	seen := make(map[string]struct{})

	iter := s.session.Query(
		`SELECT workspace_id, role FROM workspace_members_by_user WHERE user_id = ?`,
		userID.String(),
	).WithContext(ctx).Iter()
	var wsID, role string
	for iter.Scan(&wsID, &role) {
		if _, ok := seen[wsID]; ok {
			continue
		}
		seen[wsID] = struct{}{}
		out = append(out, Membership{WorkspaceID: wsID, Role: role})
	}
	if err := iter.Close(); err != nil {
		return nil, err
	}

	// Canonical table fallback (same recovery path as ListMyWorkspaces).
	membersIter := s.session.Query(
		`SELECT workspace_id, role FROM workspace_members WHERE user_id = ? ALLOW FILTERING`,
		userID.String(),
	).WithContext(ctx).Iter()
	for membersIter.Scan(&wsID, &role) {
		if _, ok := seen[wsID]; ok {
			continue
		}
		seen[wsID] = struct{}{}
		out = append(out, Membership{WorkspaceID: wsID, Role: role})
	}
	if err := membersIter.Close(); err != nil {
		return nil, err
	}

	return out, nil
}
