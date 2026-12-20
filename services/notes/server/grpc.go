package server

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/Ajay01103/go-notion/pkg/interceptor"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/gen/pb/pbconnect"
	"github.com/Ajay01103/go-notion/notes/internal/apperr"
	"github.com/Ajay01103/go-notion/notes/internal/assets"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
	"github.com/Ajay01103/go-notion/notes/internal/tickets"
)

type NotesServer struct {
	pbconnect.UnimplementedNotesServiceHandler
	svc     *notes.Service
	assets  *assets.Service
	tickets *tickets.Store
	wsURL   string
}

func New(svc *notes.Service, assetsSvc *assets.Service, ticketStore *tickets.Store, wsURL string) *NotesServer {
	return &NotesServer{svc: svc, assets: assetsSvc, tickets: ticketStore, wsURL: wsURL}
}

func userIDFrom(ctx context.Context) (uuid.UUID, error) {
	id, err := interceptor.UserIDFromContext(ctx)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeUnauthenticated, err)
	}
	return id, nil
}

func parseID(raw, field string) (uuid.UUID, error) {
	if raw == "" {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New(field+" is required"))
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid "+field))
	}
	return id, nil
}

// ── Metadata ─────────────────────────────────────────────────────────────────

func (s *NotesServer) CreateNote(ctx context.Context, req *connect.Request[pb.CreateNoteRequest]) (*connect.Response[pb.Note], error) {
	if req.Msg.GetWorkspaceId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("workspace_id is required"))
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.CreateNote(ctx, req.Msg, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

func (s *NotesServer) GetNote(ctx context.Context, req *connect.Request[pb.GetNoteRequest]) (*connect.Response[pb.Note], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.GetNote(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

func (s *NotesServer) ListNotes(ctx context.Context, req *connect.Request[pb.ListNotesRequest]) (*connect.Response[pb.ListNotesResponse], error) {
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.ListNotes(ctx, req.Msg, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(res), nil
}

func (s *NotesServer) UpdateNote(ctx context.Context, req *connect.Request[pb.UpdateNoteRequest]) (*connect.Response[pb.Note], error) {
	if _, err := parseID(req.Msg.GetNoteId(), "note_id"); err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.UpdateNote(ctx, req.Msg, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

func (s *NotesServer) ArchiveNote(ctx context.Context, req *connect.Request[pb.ArchiveNoteRequest]) (*connect.Response[pb.Note], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.ArchiveNote(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

func (s *NotesServer) RestoreNote(ctx context.Context, req *connect.Request[pb.RestoreNoteRequest]) (*connect.Response[pb.Note], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.RestoreNote(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

func (s *NotesServer) DeleteNotePermanently(ctx context.Context, req *connect.Request[pb.DeleteNotePermanentlyRequest]) (*connect.Response[emptypb.Empty], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.DeleteNotePermanently(ctx, noteID, userID); err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *NotesServer) WatchWorkspace(ctx context.Context, req *connect.Request[pb.WatchWorkspaceRequest], stream *connect.ServerStream[pb.NoteEvent]) error {
	wsID, err := parseID(req.Msg.GetWorkspaceId(), "workspace_id")
	if err != nil {
		return err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return err
	}
	role, err := s.svc.WorkspaceRole(ctx, wsID, userID)
	if err != nil {
		return apperr.ToConnect(err)
	}
	if role == authz.RoleNone {
		return apperr.ToConnect(apperr.Forbidden("access denied"))
	}

	// Delta replay when reconnecting with since_version.
	if req.Msg.GetSinceVersion() > 0 {
		res, err := s.svc.ListNotes(ctx, &pb.ListNotesRequest{
			WorkspaceId:   wsID.String(),
			PageSize:      200,
			SinceVersion:  req.Msg.GetSinceVersion(),
			IncludeArchived: true,
		}, userID)
		if err == nil {
			for _, n := range res.GetNotes() {
				if err := stream.Send(&pb.NoteEvent{Type: "updated", NoteId: n.Id, Note: n, Version: n.MetaVersion}); err != nil {
					return err
				}
			}
		}
	}

	rdb := s.svc.Redis()
	if rdb == nil {
		<-ctx.Done()
		return nil
	}
	pubsub := rdb.Subscribe(ctx, notes.EventsChannel(wsID.String()))
	defer func() { _ = pubsub.Close() }()
	ch := pubsub.Channel()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-ch:
			if !ok {
				return nil
			}
			var ev pb.NoteEvent
			if err := protojson.Unmarshal([]byte(msg.Payload), &ev); err != nil {
				continue
			}
			if req.Msg.GetSinceVersion() > 0 && ev.GetVersion() <= req.Msg.GetSinceVersion() {
				continue
			}
			if err := stream.Send(&ev); err != nil {
				return err
			}
		}
	}
}

func (s *NotesServer) ClaimMigration(ctx context.Context, req *connect.Request[pb.ClaimMigrationRequest]) (*connect.Response[pb.ClaimMigrationResponse], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.svc.ClaimMigration(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(res), nil
}

func (s *NotesServer) CompleteMigration(ctx context.Context, req *connect.Request[pb.CompleteMigrationRequest]) (*connect.Response[emptypb.Empty], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.CompleteMigration(ctx, noteID, userID); err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *NotesServer) IssueCollabTicket(ctx context.Context, req *connect.Request[pb.IssueCollabTicketRequest]) (*connect.Response[pb.IssueCollabTicketResponse], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	role, err := s.svc.ResolveRole(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	if role.Rank() < authz.RoleViewer.Rank() {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("access denied"))
	}
	token, err := s.tickets.Issue(ctx, userID, noteID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	var protoRole pb.Role
	switch role {
	case authz.RoleViewer:
		protoRole = pb.Role_ROLE_VIEWER
	case authz.RoleCommenter:
		protoRole = pb.Role_ROLE_COMMENTER
	case authz.RoleEditor:
		protoRole = pb.Role_ROLE_EDITOR
	default:
		protoRole = pb.Role_ROLE_UNSPECIFIED
	}
	return connect.NewResponse(&pb.IssueCollabTicketResponse{
		Ticket: token,
		WsUrl:  s.wsURL,
		Role:   protoRole,
		DocId:  noteID.String(),
	}), nil
}

func (s *NotesServer) ListVersions(ctx context.Context, req *connect.Request[pb.ListVersionsRequest]) (*connect.Response[pb.ListVersionsResponse], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := s.svc.ListVersions(ctx, noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(&pb.ListVersionsResponse{Versions: versions}), nil
}

func (s *NotesServer) RestoreVersion(ctx context.Context, req *connect.Request[pb.RestoreVersionRequest]) (*connect.Response[pb.Note], error) {
	noteID, err := parseID(req.Msg.GetNoteId(), "note_id")
	if err != nil {
		return nil, err
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	note, err := s.svc.RestoreVersion(ctx, noteID, req.Msg.GetSnapshotSeq(), userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(note), nil
}

// ── Assets ───────────────────────────────────────────────────────────────────

func (s *NotesServer) CreateAssetUpload(ctx context.Context, req *connect.Request[pb.CreateAssetUploadRequest]) (*connect.Response[pb.CreateAssetUploadResponse], error) {
	if req.Msg.GetNoteId() == "" || req.Msg.GetName() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("note_id and name are required"))
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.assets.CreateAssetUpload(ctx, req.Msg, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(res), nil
}

func (s *NotesServer) CompleteAssetUpload(ctx context.Context, req *connect.Request[pb.CompleteAssetUploadRequest]) (*connect.Response[pb.Asset], error) {
	if req.Msg.GetAssetId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("asset_id is required"))
	}
	var noteID uuid.UUID
	if req.Msg.GetNoteId() != "" {
		parsed, err := uuid.Parse(req.Msg.GetNoteId())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid note_id"))
		}
		noteID = parsed
	}
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.assets.CompleteAssetUpload(ctx, req.Msg.GetAssetId(), noteID, userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(res), nil
}

func (s *NotesServer) GetAssetUrls(ctx context.Context, req *connect.Request[pb.GetAssetUrlsRequest]) (*connect.Response[pb.GetAssetUrlsResponse], error) {
	userID, err := userIDFrom(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.assets.GetAssetUrls(ctx, req.Msg.GetAssetIds(), userID)
	if err != nil {
		return nil, apperr.ToConnect(err)
	}
	return connect.NewResponse(res), nil
}

var _ = redis.Nil
