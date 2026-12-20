package collab

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/Ajay01103/go-notion/notes/internal/collab/store"
)

const seqBlockSize = 1024

type seqAllocator struct {
	docID uuid.UUID
	store *store.Store
	next  int64 // next seq to hand out
	end   int64 // exclusive end of reserved block
}

func newSeqAllocator(docID uuid.UUID, st *store.Store, reserved int64) *seqAllocator {
	// Continue after the highest durable seq. Never reuse a fresh block from
	// another owner: each new owner reserves its own block through LWT.
	return &seqAllocator{docID: docID, store: st, next: reserved + 1, end: reserved + 1}
}

var errSeqContention = errors.New("seq block contention")

// AdvancePast moves the allocator beyond an externally assigned seq (e.g. a
// doc-worker restore update) so later pushes never receive a lower seq.
func (a *seqAllocator) AdvancePast(seq int64) {
	if seq < a.next {
		return
	}
	a.next = seq + 1
	if a.end < a.next {
		a.end = a.next
	}
}

func (a *seqAllocator) Next(ctx context.Context) (int64, error) {
	if a.next >= a.end {
		if err := a.reserve(ctx); err != nil {
			return 0, err
		}
	}
	s := a.next
	a.next++
	return s, nil
}

func (a *seqAllocator) reserve(ctx context.Context) error {
	for attempt := 0; attempt < 6; attempt++ {
		head, err := a.store.GetHead(ctx, a.docID)
		if err != nil {
			return err
		}
		cur := head.SeqReserved
		newEnd := cur + seqBlockSize
		ok, err := a.store.ReserveSeqBlock(ctx, a.docID, cur, newEnd)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		a.next = cur + 1
		a.end = newEnd + 1
		return nil
	}
	return errSeqContention
}
