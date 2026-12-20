// Package assets implements the secure asset lifecycle:
// CreateAssetUpload (server builds key, presigns PUT with content-type+length)
// → client PUT → CompleteAssetUpload (HeadObject verification) → GetAssetUrls.
// The client never supplies an s3_key.
package assets

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gocql/gocql"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/internal/apperr"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
	"github.com/Ajay01103/go-notion/notes/internal/s3"
)

const (
	uploadTTL     = 15 * time.Minute
	downloadTTL   = 1 * time.Hour
	maxAssetSize  = 100 << 20 // 100 MiB
	maxNameLength = 255
)

var allowedMimePrefixes = []string{
	"image/", "video/", "audio/", "text/",
	"application/pdf", "application/zip",
	"application/msword",
	"application/vnd.openxmlformats-officedocument",
	"application/vnd.oasis.opendocument",
}

func mimeAllowed(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if mime == "" {
		return false
	}
	for _, p := range allowedMimePrefixes {
		if strings.HasPrefix(mime, p) {
			return true
		}
	}
	return false
}

func sanitizeExt(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if len(ext) > 12 {
		return ""
	}
	for _, r := range ext {
		if !(r == '.' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return ext
}

type Service struct {
	notes     *notes.Service
	presigner *s3.Presigner
	session   *gocql.Session
	logger    *zap.Logger
	maxSize   int64
}

func New(session *gocql.Session, logger *zap.Logger, notesSvc *notes.Service, presigner *s3.Presigner) *Service {
	return &Service{notes: notesSvc, presigner: presigner, session: session, logger: logger, maxSize: maxAssetSize}
}

func (s *Service) CreateAssetUpload(ctx context.Context, req *pb.CreateAssetUploadRequest, userID uuid.UUID) (*pb.CreateAssetUploadResponse, error) {
	noteID, err := uuid.Parse(req.GetNoteId())
	if err != nil {
		return nil, apperr.Invalid("invalid note_id")
	}
	rec, _, err := s.notes.RequireRole(ctx, noteID, userID, authz.RoleEditor)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.GetName())
	if name == "" || len(name) > maxNameLength {
		return nil, apperr.Invalid("invalid asset name")
	}
	size := req.GetSizeBytes()
	if size <= 0 || size > s.maxSize {
		return nil, apperr.TooLarge("asset exceeds size limit")
	}
	mime := strings.ToLower(strings.TrimSpace(req.GetMimeType()))
	if !mimeAllowed(mime) {
		return nil, apperr.Invalid("unsupported asset type")
	}

	assetID := uuid.New()
	if req.GetAssetId() != "" {
		parsed, err := uuid.Parse(req.GetAssetId())
		if err != nil {
			return nil, apperr.Invalid("invalid asset_id")
		}
		assetID = parsed
	}

	// Server owns the key: ws/{workspace}/notes/{note}/assets/{asset_id}{ext}
	key := fmt.Sprintf("ws/%s/notes/%s/assets/%s%s", rec.WorkspaceID, noteID, assetID, sanitizeExt(name))
	uploadURL, expiresAt, err := s.presigner.PutObject(ctx, key, mime, size, uploadTTL)
	if err != nil {
		return nil, apperr.Internal("presign upload", err)
	}

	now := time.Now().UTC()
	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(
		`INSERT INTO note_assets (asset_id, note_id, workspace_id, name, mime_type, size_bytes, s3_key, created_at, state, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
		assetID.String(), gocql.UUID(noteID), gocql.UUID(rec.WorkspaceID), name, mime, size, key, now, gocql.UUID(userID),
	)
	batch.Query(
		`INSERT INTO note_assets_by_note (note_id, asset_id, size_bytes, mime_type, name, state) VALUES (?, ?, ?, ?, ?, 'pending')`,
		gocql.UUID(noteID), assetID.String(), size, mime, name,
	)
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return nil, apperr.Internal("create asset", err)
	}

	return &pb.CreateAssetUploadResponse{
		AssetId:       assetID.String(),
		S3Key:         key,
		UploadUrl:     uploadURL,
		ExpiresAtUnix: expiresAt,
		State:         "pending",
	}, nil
}

type assetRow struct {
	AssetID     string
	NoteID      gocql.UUID
	WorkspaceID gocql.UUID
	Name        string
	MimeType    string
	SizeBytes   int64
	S3Key       string
	CreatedAt   time.Time
	State       *string
	CreatedBy   *gocql.UUID
}

func (s *Service) loadAsset(ctx context.Context, assetID string) (*assetRow, error) {
	var row assetRow
	err := s.session.Query(
		`SELECT asset_id, note_id, workspace_id, name, mime_type, size_bytes, s3_key, created_at, state, created_by
		 FROM note_assets WHERE asset_id = ?`,
		assetID,
	).WithContext(ctx).Scan(
		&row.AssetID, &row.NoteID, &row.WorkspaceID, &row.Name, &row.MimeType,
		&row.SizeBytes, &row.S3Key, &row.CreatedAt, &row.State, &row.CreatedBy,
	)
	if err == gocql.ErrNotFound {
		return nil, apperr.NotFound("asset not found")
	}
	if err != nil {
		return nil, apperr.Internal("get asset", err)
	}
	return &row, nil
}

func (s *Service) CompleteAssetUpload(ctx context.Context, assetID string, noteID uuid.UUID, userID uuid.UUID) (*pb.Asset, error) {
	row, err := s.loadAsset(ctx, assetID)
	if err != nil {
		return nil, err
	}
	rowNoteID := uuid.UUID(row.NoteID)
	if noteID != uuid.Nil && rowNoteID != noteID {
		return nil, apperr.Forbidden("asset belongs to another note")
	}
	if _, _, err := s.notes.RequireRole(ctx, rowNoteID, userID, authz.RoleEditor); err != nil {
		return nil, err
	}
	state := "pending"
	if row.State != nil && *row.State != "" {
		state = *row.State
	}
	if state == "ready" {
		return s.toProto(row), nil
	}

	// Verify the object really exists and matches the requested size/type.
	size, contentType, err := s.presigner.HeadObject(ctx, row.S3Key)
	if err != nil {
		return nil, apperr.Invalid("uploaded object not found")
	}
	if size <= 0 || size > s.maxSize {
		return nil, apperr.TooLarge("uploaded object exceeds size limit")
	}
	if row.SizeBytes > 0 && size > row.SizeBytes {
		return nil, apperr.Invalid("uploaded object is larger than declared")
	}
	if contentType != "" && row.MimeType != "" && !strings.HasPrefix(strings.ToLower(contentType), strings.ToLower(row.MimeType)) {
		return nil, apperr.Invalid("uploaded content type does not match")
	}

	now := time.Now().UTC()
	batch := s.session.NewBatch(gocql.LoggedBatch)
	batch.Query(`UPDATE note_assets SET state = 'ready', ready_at = ?, size_bytes = ? WHERE asset_id = ?`, now, size, assetID)
	batch.Query(`UPDATE note_assets_by_note SET state = 'ready', size_bytes = ? WHERE note_id = ? AND asset_id = ?`, size, row.NoteID, assetID)
	if err := s.session.ExecuteBatch(batch.WithContext(ctx)); err != nil {
		return nil, apperr.Internal("complete asset", err)
	}
	row.State = strptr("ready")
	row.SizeBytes = size
	return s.toProto(row), nil
}

func strptr(s string) *string { return &s }

func (s *Service) toProto(row *assetRow) *pb.Asset {
	state := "pending"
	if row.State != nil && *row.State != "" {
		state = *row.State
	}
	a := &pb.Asset{
		AssetId:     row.AssetID,
		NoteId:      uuid.UUID(row.NoteID).String(),
		WorkspaceId: uuid.UUID(row.WorkspaceID).String(),
		Name:        row.Name,
		MimeType:    row.MimeType,
		SizeBytes:   row.SizeBytes,
		State:       state,
		CreatedAt:   timestamppb.New(row.CreatedAt),
	}
	if row.CreatedBy != nil {
		a.CreatedBy = uuid.UUID(*row.CreatedBy).String()
	}
	return a
}

// GetAssetUrls batch-signs GET URLs; each asset is authorized against its note.
func (s *Service) GetAssetUrls(ctx context.Context, assetIDs []string, userID uuid.UUID) (*pb.GetAssetUrlsResponse, error) {
	out := make([]*pb.AssetUrl, 0, len(assetIDs))
	seen := make(map[string]struct{}, len(assetIDs))
	for _, id := range assetIDs {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		row, err := s.loadAsset(ctx, id)
		if err != nil {
			// Skip assets the caller cannot see (never leak existence).
			continue
		}
		if row.State != nil && *row.State == "deleted" {
			continue
		}
		role, err := s.notes.ResolveRole(ctx, uuid.UUID(row.NoteID), userID)
		if err != nil || role == authz.RoleNone {
			continue
		}
		url, expiresAt, err := s.presigner.GetObject(ctx, row.S3Key, downloadTTL)
		if err != nil {
			s.logger.Warn("presign asset failed", zap.String("asset_id", id), zap.Error(err))
			continue
		}
		out = append(out, &pb.AssetUrl{
			AssetId:       row.AssetID,
			Url:           url,
			ExpiresAtUnix: expiresAt,
			Name:          row.Name,
			MimeType:      row.MimeType,
			SizeBytes:     row.SizeBytes,
		})
	}
	return &pb.GetAssetUrlsResponse{Assets: out}, nil
}
