package authz

import (
	"context"

	"connectrpc.com/connect"
	"github.com/Ajay01103/go-notion/notes/internal/apperr"
)

// connectReq builds a Connect request, converting client failures to apperr.
func connectReq[T any](msg *T) *connect.Request[T] {
	return connect.NewRequest(msg)
}

// classifyConnect maps transport errors to apperr codes.
func classifyConnect(err error) error {
	if err == nil {
		return nil
	}
	switch connect.CodeOf(err) {
	case connect.CodeInvalidArgument:
		return apperr.Wrap(apperr.CodeInvalid, "invalid request", err)
	case connect.CodePermissionDenied:
		return apperr.Wrap(apperr.CodeForbidden, "permission denied", err)
	case connect.CodeNotFound:
		return apperr.Wrap(apperr.CodeNotFound, "not found", err)
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return apperr.Wrap(apperr.CodeUnavailable, "upstream unavailable", err)
	default:
		return apperr.Wrap(apperr.CodeInternal, "upstream error", err)
	}
}

func ctxWithTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 5_000_000_000)
}
