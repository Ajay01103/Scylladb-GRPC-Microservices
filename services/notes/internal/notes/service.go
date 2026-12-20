// Package notes implements note metadata v2: tree, icons, trash, per-note ACL,
// version history, WatchWorkspace events and legacy migration claims.
// Body content never lives here — only Yjs updates in the collab log.
package notes

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/gocql/gocql"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/internal/apperr"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
)

const (
	notesByIDColumns = `note_id, workspace_id, title, created_by, is_private, created_at, updated_at,
		parent_id, icon, cover_asset_id, sort_key, archived_at, doc_kind, engine, meta_version,
		last_edited_by, migration_lease, migration_lease_until`
	notesByWorkspaceColumns = `note_id, workspace_id, title, created_by, is_private, created_at, updated_at,
		parent_id, icon, cover_asset_id, sort_key, archived_at, doc_kind, engine, meta_version,
		last_edited_by`
)

type NoteRecord struct {
	ID               uuid.UUID
	WorkspaceID      uuid.UUID
	Title            string
	CreatedBy        uuid.UUID
	IsPrivate        bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
	ParentID         *uuid.UUID
	Icon             *string
	CoverAssetID     *string
	SortKey          *string
	ArchivedAt       *time.Time
	DocKind          *string
	Engine           *string
	MetaVersion      int64
	LastEditedBy     *uuid.UUID
	MigrationLease   *string
	MigrationLeaseTo *time.Time
}

type Service struct {
	session *gocql.Session
	logger  *zap.Logger
	authz   *authz.Service
	rdb     *redis.Client
}

func New(session *gocql.Session, logger *zap.Logger, az *authz.Service, rdb *redis.Client) *Service {
	return &Service{session: session, logger: logger, authz: az, rdb: rdb}
}

func toCQL(id uuid.UUID) gocql.UUID { return gocql.UUID(id) }
func fromCQL(id gocql.UUID) uuid.UUID { return uuid.UUID(id) }

func strPtr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func uuidPtrStr(v *uuid.UUID) string {
	if v == nil {
		return ""
	}
	return v.String()
}

func (s *Service) scanNote(scan func(dest ...any) error) (*NoteRecord, error) {
	var (
		id, wsID, createdBy                    gocql.UUID
		title                                  string
		isPrivate                              bool
		createdAt, updatedAt                   time.Time
		parentID, lastEditedBy                 *gocql.UUID
		icon, cover, sortKey, docKind, engine  *string
		archivedAt                             *time.Time
		metaVersion                            *int64
		migrationLease                         *string
		migrationLeaseUntil                    *time.Time
	)
	if err := scan(
		&id, &wsID, &title, &createdBy, &isPrivate, &createdAt, &updatedAt,
		&parentID, &icon, &cover, &sortKey, &archivedAt, &docKind, &engine, &metaVersion,
		&lastEditedBy, &migrationLease, &migrationLeaseUntil,
	); err != nil {
		return nil, err
	}
	rec := &NoteRecord{
		ID:               fromCQL(id),
		WorkspaceID:      fromCQL(wsID),
		Title:            title,
		CreatedBy:        fromCQL(createdBy),
		IsPrivate:        isPrivate,
		CreatedAt:        createdAt,
		UpdatedAt:        updatedAt,
		Icon:             icon,
		CoverAssetID:     cover,
		SortKey:          sortKey,
		ArchivedAt:       archivedAt,
		DocKind:          docKind,
		Engine:           engine,
		LastEditedBy:     nil,
		MigrationLease:   migrationLease,
		MigrationLeaseTo: migrationLeaseUntil,
	}
	if parentID != nil {
		v := fromCQL(*parentID)
		rec.ParentID = &v
	}
	if lastEditedBy != nil {
		v := fromCQL(*lastEditedBy)
		rec.LastEditedBy = &v
	}
	if metaVersion != nil {
		rec.MetaVersion = *metaVersion
	}
	return rec, nil
}

// GetNoteRecord loads the authoritative metadata row by id.
func (s *Service) GetNoteRecord(ctx context.Context, noteID uuid.UUID) (*NoteRecord, error) {
	rec, err := s.scanNote(s.session.Query(
		`SELECT `+notesByIDColumns+` FROM notes_by_id WHERE note_id = ?`,
		toCQL(noteID),
	).WithContext(ctx).Scan)
	if err == gocql.ErrNotFound {
		return nil, apperr.NotFound("note not found")
	}
	if err != nil {
		return nil, apperr.Internal("get note", err)
	}
	return rec, nil
}

func (s *Service) aclRole(ctx context.Context, noteID, userID uuid.UUID) (authz.Role, error) {
	var role string
	err := s.session.Query(
		`SELECT role FROM note_acl WHERE note_id = ? AND user_id = ?`,
		toCQL(noteID), toCQL(userID),
	).WithContext(ctx).Scan(&role)
	if err == gocql.ErrNotFound {
		return authz.RoleNone, nil
	}
	if err != nil {
		return authz.RoleNone, apperr.Internal("get note acl", err)
	}
	return authz.Role(role), nil
}

// ResolveRole computes the effective role = max(workspace role, note ACL).
// Private notes are creator (+ explicit ACL) only.
func (s *Service) ResolveRole(ctx context.Context, noteID, userID uuid.UUID) (authz.Role, error) {
	rec, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return authz.RoleNone, err
	}
	acl, err := s.aclRole(ctx, noteID, userID)
	if err != nil {
		return authz.RoleNone, err
	}
	if rec.IsPrivate && rec.CreatedBy != userID {
		return acl, nil
	}
	wsRole, err := s.authz.WorkspaceRole(ctx, rec.WorkspaceID, userID)
	if err != nil {
		return authz.RoleNone, err
	}
	if rec.CreatedBy == userID {
		wsRole = authz.Max(wsRole, authz.RoleEditor)
	}
	return authz.Max(wsRole, acl), nil
}

// RequireRole ensures the user has at least min role on the note.
func (s *Service) RequireRole(ctx context.Context, noteID, userID uuid.UUID, min authz.Role) (*NoteRecord, authz.Role, error) {
	role, err := s.ResolveRole(ctx, noteID, userID)
	if err != nil {
		return nil, authz.RoleNone, err
	}
	if role.Rank() < min.Rank() {
		return nil, role, apperr.Forbidden("insufficient note permissions")
	}
	rec, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, authz.RoleNone, err
	}
	return rec, role, nil
}

func (s *Service) toProto(rec *NoteRecord, myRole authz.Role) *pb.Note {
	n := &pb.Note{
		Id:           rec.ID.String(),
		WorkspaceId:  rec.WorkspaceID.String(),
		Title:        rec.Title,
		CreatedBy:    rec.CreatedBy.String(),
		IsPrivate:    rec.IsPrivate,
		CreatedAt:    timestamppb.New(rec.CreatedAt),
		UpdatedAt:    timestamppb.New(rec.UpdatedAt),
		ParentId:     uuidPtrStr(rec.ParentID),
		Icon:         strPtr(rec.Icon),
		CoverAssetId: strPtr(rec.CoverAssetID),
		SortKey:      strPtr(rec.SortKey),
		DocKind:      strPtr(rec.DocKind),
		Engine:       strPtr(rec.Engine),
		MetaVersion:  rec.MetaVersion,
		MyRole:       string(myRole),
	}
	if rec.ArchivedAt != nil {
		n.ArchivedAt = timestamppb.New(*rec.ArchivedAt)
	}
	if rec.LastEditedBy != nil {
		n.LastEditedBy = rec.LastEditedBy.String()
	}
	if n.DocKind == "" {
		n.DocKind = "note"
	}
	if n.Engine == "" {
		n.Engine = "yjs"
	}
	return n
}

const eventsChannelPrefix = "note.events:"

func (s *Service) publishEvent(ctx context.Context, ev *pb.NoteEvent) {
	if s.rdb == nil || ev.Note == nil {
		return
	}
	payload, err := protojson.Marshal(ev)
	if err != nil {
		return
	}
	_ = s.rdb.Publish(ctx, eventsChannelPrefix+ev.Note.WorkspaceId, payload).Err()
}

// EventsChannel returns the Redis pub/sub channel for a workspace event stream.
func EventsChannel(workspaceID string) string { return eventsChannelPrefix + workspaceID }

// Redis exposes the shared client for streaming handlers.
func (s *Service) Redis() *redis.Client { return s.rdb }

// WorkspaceRole exposes workspace membership checks for the RPC layer.
func (s *Service) WorkspaceRole(ctx context.Context, workspaceID, userID uuid.UUID) (authz.Role, error) {
	return s.authz.WorkspaceRole(ctx, workspaceID, userID)
}

// UserProfile returns the display name for presence/awareness attribution.
func (s *Service) UserProfile(ctx context.Context, userID uuid.UUID) (string, error) {
	var name string
	err := s.session.Query(
		`SELECT name FROM auth_ks.users WHERE id = ? LIMIT 1`,
		userID.String(),
	).WithContext(ctx).Scan(&name)
	if err == gocql.ErrNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(name), nil
}

// DocSeeded reports whether the doc already has a durable Yjs update/snapshot.
// New notes return false so only the creator seeds the first empty block.
func (s *Service) DocSeeded(ctx context.Context, noteID uuid.UUID) bool {
	var headSeq, snapSeq *int64
	err := s.session.Query(
		`SELECT head_seq, snapshot_seq FROM doc_head WHERE doc_id = ?`,
		toCQL(noteID),
	).WithContext(ctx).Scan(&headSeq, &snapSeq)
	if err != nil {
		return false
	}
	return (headSeq != nil && *headSeq > 0) || (snapSeq != nil && *snapSeq > 0)
}

// CreateNote creates a note idempotently on a client-supplied UUID (UUIDv7).
func (s *Service) CreateNote(ctx context.Context, req *pb.CreateNoteRequest, userID uuid.UUID) (*pb.Note, error) {
	wsID, err := uuid.Parse(req.GetWorkspaceId())
	if err != nil {
		return nil, apperr.Invalid("invalid workspace_id")
	}
	role, err := s.authz.WorkspaceRole(ctx, wsID, userID)
	if err != nil {
		return nil, err
	}
	if role.Rank() < authz.RoleEditor.Rank() {
		return nil, apperr.Forbidden("workspace editor role required")
	}

	noteID := uuid.New()
	if req.GetId() != "" {
		parsed, err := uuid.Parse(req.GetId())
		if err != nil {
			return nil, apperr.Invalid("invalid note id")
		}
		noteID = parsed
	}
	title := strings.TrimSpace(req.GetTitle())
	if title == "" {
		title = "Untitled"
	}
	docKind := req.GetDocKind()
	if docKind == "" {
		docKind = "note"
	}
	now := time.Now().UTC()
	var parentID any
	if req.GetParentId() != "" {
		pid, err := uuid.Parse(req.GetParentId())
		if err != nil {
			return nil, apperr.Invalid("invalid parent_id")
		}
		parentID = toCQL(pid)
	}
	var icon any
	if req.GetIcon() != "" {
		icon = req.GetIcon()
	}
	var sortKey any
	if req.GetSortKey() != "" {
		sortKey = req.GetSortKey()
	}

	claimed := map[string]any{}
	applied, err := s.session.Query(
		`INSERT INTO notes_by_id (`+notesByIDColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) IF NOT EXISTS`,
		toCQL(noteID), toCQL(wsID), title, toCQL(userID), req.GetIsPrivate(), now, now,
		parentID, icon, nil, sortKey, nil, docKind, "yjs", int64(1),
		toCQL(userID), nil, nil,
	).WithContext(ctx).MapScanCAS(claimed)
	if err == nil && !applied {
		// Idempotent offline create: if the note already exists in this
		// workspace, return the existing row.
		rec, getErr := s.GetNoteRecord(ctx, noteID)
		if getErr != nil {
			return nil, getErr
		}
		if rec.WorkspaceID != wsID {
			return nil, apperr.Conflict("note id already exists")
		}
		myRole, _ := s.ResolveRole(ctx, noteID, userID)
		existing := s.toProto(rec, myRole)
		existing.DocSeeded = s.DocSeeded(ctx, noteID)
		return existing, nil
	}
	if err != nil {
		return nil, apperr.Internal("create note", err)
	}

	if err := s.session.Query(
		`INSERT INTO notes (workspace_id, note_id, title, created_by, is_private, created_at, updated_at,
		 parent_id, icon, cover_asset_id, sort_key, archived_at, doc_kind, engine, meta_version, last_edited_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		toCQL(wsID), toCQL(noteID), title, toCQL(userID), req.GetIsPrivate(), now, now,
		parentID, icon, nil, sortKey, nil, docKind, "yjs", int64(1), toCQL(userID),
	).WithContext(ctx).Exec(); err != nil {
		// Roll back the id row so a retry can succeed cleanly.
		_ = s.session.Query(`DELETE FROM notes_by_id WHERE note_id = ?`, toCQL(noteID)).WithContext(ctx).Exec()
		return nil, apperr.Internal("create note index row", err)
	}

	rec, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, err
	}
	note := s.toProto(rec, role)
	note.DocSeeded = false
	s.publishEvent(ctx, &pb.NoteEvent{Type: "created", NoteId: noteID.String(), Note: note, Version: rec.MetaVersion})
	return note, nil
}

func (s *Service) GetNote(ctx context.Context, noteID, userID uuid.UUID) (*pb.Note, error) {
	rec, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, err
	}
	role, err := s.ResolveRole(ctx, noteID, userID)
	if err != nil {
		return nil, err
	}
	if role == authz.RoleNone {
		return nil, apperr.Forbidden("access denied")
	}
	note := s.toProto(rec, role)
	note.DocSeeded = s.DocSeeded(ctx, noteID)
	return note, nil
}

func (s *Service) ListNotes(ctx context.Context, req *pb.ListNotesRequest, userID uuid.UUID) (*pb.ListNotesResponse, error) {
	wsID, err := uuid.Parse(req.GetWorkspaceId())
	if err != nil {
		return nil, apperr.Invalid("invalid workspace_id")
	}
	wsRole, err := s.authz.WorkspaceRole(ctx, wsID, userID)
	if err != nil {
		return nil, err
	}
	if wsRole == authz.RoleNone {
		return nil, apperr.Forbidden("access denied")
	}

	pageSize := int(req.GetPageSize())
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}

	q := s.session.Query(
		`SELECT `+notesByWorkspaceColumns+` FROM notes WHERE workspace_id = ?`,
		toCQL(wsID),
	).PageSize(pageSize).WithContext(ctx)
	if req.GetPageToken() != "" {
		state, err := base64.RawURLEncoding.DecodeString(req.GetPageToken())
		if err != nil {
			return nil, apperr.Invalid("invalid page_token")
		}
		q = q.PageState(state)
	}

	iter := q.Iter()
	out := make([]*pb.Note, 0, pageSize)
	var latest int64
	wsRaw := toCQL(wsID)
	for len(out) < pageSize {
		var (
			id, createdBy                    gocql.UUID
			wsScan                           gocql.UUID
			title                            string
			isPrivate                        bool
			createdAt, updatedAt             time.Time
			parentID, lastEditedBy           *gocql.UUID
			icon, cover, sortKey, docKind, engine *string
			archivedAt                       *time.Time
			metaVersion                      *int64
		)
		if !iter.Scan(&id, &wsScan, &title, &createdBy, &isPrivate, &createdAt, &updatedAt,
			&parentID, &icon, &cover, &sortKey, &archivedAt, &docKind, &engine, &metaVersion, &lastEditedBy) {
			break
		}
		_ = wsRaw
		rec := &NoteRecord{
			ID: fromCQL(id), WorkspaceID: fromCQL(wsScan), Title: title, CreatedBy: fromCQL(createdBy),
			IsPrivate: isPrivate, CreatedAt: createdAt, UpdatedAt: updatedAt,
			Icon: icon, CoverAssetID: cover, SortKey: sortKey, ArchivedAt: archivedAt,
			DocKind: docKind, Engine: engine,
		}
		if parentID != nil {
			v := fromCQL(*parentID)
			rec.ParentID = &v
		}
		if lastEditedBy != nil {
			v := fromCQL(*lastEditedBy)
			rec.LastEditedBy = &v
		}
		if metaVersion != nil {
			rec.MetaVersion = *metaVersion
		}
		if rec.MetaVersion > latest {
			latest = rec.MetaVersion
		}
		if req.GetSinceVersion() > 0 && rec.MetaVersion <= req.GetSinceVersion() {
			continue
		}
		if rec.ArchivedAt != nil && !req.GetIncludeArchived() {
			continue
		}
		role := wsRole
		if rec.CreatedBy == userID {
			role = authz.Max(role, authz.RoleEditor)
		}
		if rec.IsPrivate && rec.CreatedBy != userID {
			role = authz.RoleNone
		}
		if role == authz.RoleNone {
			continue
		}
		out = append(out, s.toProto(rec, role))
	}
	nextToken := ""
	if len(out) >= pageSize {
		if ps := iter.PageState(); len(ps) > 0 {
			nextToken = base64.RawURLEncoding.EncodeToString(ps)
		}
	}
	if err := iter.Close(); err != nil {
		return nil, apperr.Internal("list notes", err)
	}
	return &pb.ListNotesResponse{Notes: out, NextPageToken: nextToken, LatestVersion: latest}, nil
}

func isDescendant(ctx context.Context, session *gocql.Session, candidateParent, noteID uuid.UUID) (bool, error) {
	cur := candidateParent
	for depth := 0; depth < 64; depth++ {
		if cur == noteID {
			return true, nil
		}
		var rawParent *gocql.UUID
		err := session.Query(`SELECT parent_id FROM notes_by_id WHERE note_id = ?`, toCQL(cur)).WithContext(ctx).Scan(&rawParent)
		if err == gocql.ErrNotFound || rawParent == nil {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		cur = fromCQL(*rawParent)
	}
	return true, nil
}

// UpdateNote applies per-field LWW updates with an optional expected version.
func (s *Service) UpdateNote(ctx context.Context, req *pb.UpdateNoteRequest, userID uuid.UUID) (*pb.Note, error) {
	noteID, err := uuid.Parse(req.GetNoteId())
	if err != nil {
		return nil, apperr.Invalid("invalid note_id")
	}
	rec, role, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return nil, err
	}
	if req.ExpectedMetaVersion != nil && *req.ExpectedMetaVersion != rec.MetaVersion {
		// Per-field LWW: the server value wins for fields the client did not
		// touch; touched fields are applied and the new version is returned.
		s.logger.Debug("update note version mismatch (LWW apply)",
			zap.String("note_id", noteID.String()),
			zap.Int64("expected", *req.ExpectedMetaVersion),
			zap.Int64("actual", rec.MetaVersion),
		)
	}

	title := rec.Title
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		if title == "" {
			title = "Untitled"
		}
	}
	icon := rec.Icon
	if req.Icon != nil {
		v := *req.Icon
		icon = &v
	}
	cover := rec.CoverAssetID
	if req.CoverAssetId != nil {
		v := *req.CoverAssetId
		cover = &v
	}
	sortKey := rec.SortKey
	if req.SortKey != nil {
		v := *req.SortKey
		sortKey = &v
	}
	parent := rec.ParentID
	if req.ParentId != nil {
		if *req.ParentId == "" {
			parent = nil
		} else {
			pid, err := uuid.Parse(*req.ParentId)
			if err != nil {
				return nil, apperr.Invalid("invalid parent_id")
			}
			if pid == noteID {
				return nil, apperr.Invalid("note cannot be its own parent")
			}
			cycle, err := isDescendant(ctx, s.session, pid, noteID)
			if err != nil {
				return nil, apperr.Internal("check tree cycle", err)
			}
			if cycle {
				return nil, apperr.Invalid("move would create a cycle")
			}
			parent = &pid
		}
	}
	isPrivate := rec.IsPrivate
	if req.IsPrivate != nil {
		isPrivate = *req.IsPrivate
	}
	now := time.Now().UTC()
	version := rec.MetaVersion + 1

	var parentVal, iconVal, coverVal, sortKeyVal any
	if parent != nil {
		parentVal = toCQL(*parent)
	}
	if icon != nil {
		iconVal = *icon
	}
	if cover != nil {
		coverVal = *cover
	}
	if sortKey != nil {
		sortKeyVal = *sortKey
	}

	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(
		`UPDATE notes_by_id SET title = ?, parent_id = ?, icon = ?, cover_asset_id = ?, sort_key = ?,
		 is_private = ?, meta_version = ?, updated_at = ?, last_edited_by = ? WHERE note_id = ?`,
		title, parentVal, iconVal, coverVal, sortKeyVal, isPrivate, version, now, toCQL(userID), toCQL(noteID),
	)
	batch.Query(
		`UPDATE notes SET title = ?, parent_id = ?, icon = ?, cover_asset_id = ?, sort_key = ?,
		 is_private = ?, meta_version = ?, updated_at = ?, last_edited_by = ?
		 WHERE workspace_id = ? AND note_id = ?`,
		title, parentVal, iconVal, coverVal, sortKeyVal, isPrivate, version, now, toCQL(userID),
		toCQL(rec.WorkspaceID), toCQL(noteID),
	)
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return nil, apperr.Internal("update note", err)
	}

	updated, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, err
	}
	note := s.toProto(updated, role)
	s.publishEvent(ctx, &pb.NoteEvent{Type: "updated", NoteId: noteID.String(), Note: note, Version: version})
	return note, nil
}

func (s *Service) ArchiveNote(ctx context.Context, noteID, userID uuid.UUID) (*pb.Note, error) {
	rec, role, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	version := rec.MetaVersion + 1

	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(
		`UPDATE notes_by_id SET archived_at = ?, meta_version = ?, updated_at = ?, last_edited_by = ? WHERE note_id = ?`,
		now, version, now, toCQL(userID), toCQL(noteID),
	)
	batch.Query(
		`UPDATE notes SET archived_at = ?, meta_version = ?, updated_at = ?, last_edited_by = ?
		 WHERE workspace_id = ? AND note_id = ?`,
		now, version, now, toCQL(userID), toCQL(rec.WorkspaceID), toCQL(noteID),
	)
	batch.Query(
		`INSERT INTO notes_trash_by_workspace (workspace_id, archived_at, note_id, title, archived_by) VALUES (?, ?, ?, ?, ?)`,
		toCQL(rec.WorkspaceID), now, toCQL(noteID), rec.Title, toCQL(userID),
	)
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return nil, apperr.Internal("archive note", err)
	}
	updated, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, err
	}
	note := s.toProto(updated, role)
	s.publishEvent(ctx, &pb.NoteEvent{Type: "archived", NoteId: noteID.String(), Note: note, Version: version})
	return note, nil
}

func (s *Service) RestoreNote(ctx context.Context, noteID, userID uuid.UUID) (*pb.Note, error) {
	rec, role, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	version := rec.MetaVersion + 1
	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(
		`UPDATE notes_by_id SET archived_at = null, meta_version = ?, updated_at = ?, last_edited_by = ? WHERE note_id = ?`,
		version, now, toCQL(userID), toCQL(noteID),
	)
	batch.Query(
		`UPDATE notes SET archived_at = null, meta_version = ?, updated_at = ?, last_edited_by = ?
		 WHERE workspace_id = ? AND note_id = ?`,
		version, now, toCQL(userID), toCQL(rec.WorkspaceID), toCQL(noteID),
	)
	if rec.ArchivedAt != nil {
		batch.Query(
			`DELETE FROM notes_trash_by_workspace WHERE workspace_id = ? AND archived_at = ? AND note_id = ?`,
			toCQL(rec.WorkspaceID), *rec.ArchivedAt, toCQL(noteID),
		)
	}
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return nil, apperr.Internal("restore note", err)
	}
	updated, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return nil, err
	}
	note := s.toProto(updated, role)
	s.publishEvent(ctx, &pb.NoteEvent{Type: "restored", NoteId: noteID.String(), Note: note, Version: version})
	return note, nil
}

func (s *Service) DeleteNotePermanently(ctx context.Context, noteID, userID uuid.UUID) error {
	rec, _, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return err
	}
	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(`DELETE FROM notes_by_id WHERE note_id = ?`, toCQL(noteID))
	batch.Query(`DELETE FROM notes WHERE workspace_id = ? AND note_id = ?`, toCQL(rec.WorkspaceID), toCQL(noteID))
	batch.Query(`DELETE FROM note_acl WHERE note_id = ?`, toCQL(noteID))
	if rec.ArchivedAt != nil {
		batch.Query(
			`DELETE FROM notes_trash_by_workspace WHERE workspace_id = ? AND archived_at = ? AND note_id = ?`,
			toCQL(rec.WorkspaceID), *rec.ArchivedAt, toCQL(noteID),
		)
	}
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return apperr.Internal("delete note", err)
	}
	s.publishEvent(ctx, &pb.NoteEvent{
		Type:    "deleted",
		NoteId:  noteID.String(),
		Note:    &pb.Note{Id: noteID.String(), WorkspaceId: rec.WorkspaceID.String()},
		Version: rec.MetaVersion + 1,
	})
	return nil
}

// TouchNote bumps updated_at ("last edited") from document activity.
func (s *Service) TouchNote(ctx context.Context, noteID, userID uuid.UUID) error {
	rec, err := s.GetNoteRecord(ctx, noteID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(`UPDATE notes_by_id SET updated_at = ?, last_edited_by = ? WHERE note_id = ?`,
		now, toCQL(userID), toCQL(noteID))
	batch.Query(`UPDATE notes SET updated_at = ?, last_edited_by = ? WHERE workspace_id = ? AND note_id = ?`,
		now, toCQL(userID), toCQL(rec.WorkspaceID), toCQL(noteID))
	return s.session.ExecuteBatch(batch.WithContext(ctx))
}

// ── Version history ──────────────────────────────────────────────────────────

func (s *Service) ListVersions(ctx context.Context, noteID, userID uuid.UUID) ([]*pb.NoteVersion, error) {
	if _, _, err := s.RequireRole(ctx, noteID, userID, authz.RoleViewer); err != nil {
		return nil, err
	}
	iter := s.session.Query(
		`SELECT snapshot_seq, created_at, label, created_by FROM doc_versions WHERE doc_id = ? LIMIT 100`,
		toCQL(noteID),
	).WithContext(ctx).Iter()
	out := make([]*pb.NoteVersion, 0)
	var seq int64
	var createdAt time.Time
	var label string
	var createdBy gocql.UUID
	for iter.Scan(&seq, &createdAt, &label, &createdBy) {
		out = append(out, &pb.NoteVersion{
			SnapshotSeq: seq,
			CreatedAt:   timestamppb.New(createdAt),
			Label:       label,
			CreatedBy:   fromCQL(createdBy).String(),
		})
	}
	if err := iter.Close(); err != nil {
		return nil, apperr.Internal("list versions", err)
	}
	return out, nil
}

// RestoreVersion enqueues a restore job for doc-worker. Restore is applied as a
// new diff transaction by the worker (never by rewinding the CRDT log).
func (s *Service) RestoreVersion(ctx context.Context, noteID uuid.UUID, snapshotSeq int64, userID uuid.UUID) (*pb.Note, error) {
	rec, role, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return nil, err
	}
	var exists int64
	err = s.session.Query(
		`SELECT snapshot_seq FROM doc_snapshots WHERE doc_id = ? AND snapshot_seq = ?`,
		toCQL(noteID), snapshotSeq,
	).WithContext(ctx).Scan(&exists)
	if err == gocql.ErrNotFound {
		return nil, apperr.NotFound("snapshot not found")
	}
	if err != nil {
		return nil, apperr.Internal("load snapshot", err)
	}
	if s.rdb != nil {
		err = s.rdb.XAdd(ctx, &redis.XAddArgs{
			Stream: "doc.activity",
			Values: map[string]any{
				"kind":         "restore",
				"doc_id":       noteID.String(),
				"snapshot_seq": snapshotSeq,
				"user_id":      userID.String(),
			},
		}).Err()
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeUnavailable, "enqueue restore", err)
		}
	}
	return s.toProto(rec, role), nil
}

// ── Legacy JSON → Yjs migration ──────────────────────────────────────────────

func (s *Service) ClaimMigration(ctx context.Context, noteID, userID uuid.UUID) (*pb.ClaimMigrationResponse, error) {
	if _, _, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	lease := userID.String()
	claimed := map[string]any{}
	applied, err := s.session.Query(
		`UPDATE notes_by_id SET migration_lease = ?, migration_lease_until = ?
		 WHERE note_id = ? IF engine = 'legacy_json' AND migration_lease = null`,
		lease, now.Add(2*time.Minute), toCQL(noteID),
	).WithContext(ctx).MapScanCAS(claimed)
	if err != nil {
		return nil, apperr.Internal("claim migration", err)
	}
	if !applied {
		// LWT not applied: re-read current engine.
		rec, getErr := s.GetNoteRecord(ctx, noteID)
		if getErr != nil {
			return nil, getErr
		}
		engine := strPtr(rec.Engine)
		if engine == "" {
			engine = "legacy_json"
		}
		return &pb.ClaimMigrationResponse{Claimed: false, Engine: engine}, nil
	}
	var legacy []byte
	err = s.session.Query(`SELECT content FROM yjs_state WHERE note_id = ? LIMIT 1`, toCQL(noteID)).
		WithContext(ctx).Scan(&legacy)
	if err != nil && err != gocql.ErrNotFound {
		return nil, apperr.Internal("read legacy note", err)
	}
	return &pb.ClaimMigrationResponse{Claimed: true, LegacyJson: legacy, Engine: "legacy_json"}, nil
}

func (s *Service) CompleteMigration(ctx context.Context, noteID, userID uuid.UUID) error {
	rec, _, err := s.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	applied := map[string]any{}
	ok, err := s.session.Query(
		`UPDATE notes_by_id SET engine = 'yjs', migration_lease = null, migration_lease_until = null,
		 legacy_retained_until = ? WHERE note_id = ? IF engine = 'legacy_json'`,
		now.Add(30*24*time.Hour), toCQL(noteID),
	).WithContext(ctx).MapScanCAS(applied)
	if err != nil {
		return apperr.Internal("complete migration", err)
	}
	if !ok {
		return apperr.Conflict("migration already completed or not claimable")
	}
	_ = s.session.Query(
		`UPDATE notes SET engine = 'yjs' WHERE workspace_id = ? AND note_id = ?`,
		toCQL(rec.WorkspaceID), toCQL(noteID),
	).WithContext(ctx).Exec()
	return nil
}

var _ = fmt.Sprintf
