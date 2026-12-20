package collab

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Ajay01103/go-notion/notes/internal/collab/store"
)

type writeItem struct {
	seq     int64
	data    []byte
	userID  uuid.UUID
	created time.Time
	batchID uint64
	peer    *peer
}

type durableEvt struct {
	item writeItem
	size int64
}

// durableWriter batches updates and retries forever until Scylla confirms.
// A batch is dropped from memory only after a successful write.
type durableWriter struct {
	docID   uuid.UUID
	store   *store.Store
	logger  *zap.Logger
	input   chan writeItem
	onDurable func(durableEvt)
	flushCh chan chan struct{}
	done    chan struct{}
}

const (
	writerQueueSize   = 2048
	writerMaxBatch    = 50
	writerMaxBytes    = 512 * 1024
	writerFlushWindow = 20 * time.Millisecond
	writerWriteTimeout = 2 * time.Second
)

func newDurableWriter(docID uuid.UUID, st *store.Store, logger *zap.Logger, onDurable func(durableEvt)) *durableWriter {
	w := &durableWriter{
		docID:     docID,
		store:     st,
		logger:    logger,
		input:     make(chan writeItem, writerQueueSize),
		onDurable: onDurable,
		flushCh:   make(chan chan struct{}, 16),
		done:      make(chan struct{}),
	}
	go w.run()
	return w
}

func (w *durableWriter) Enqueue(item writeItem) bool {
	select {
	case w.input <- item:
		return true
	default:
		return false
	}
}

// Flush waits until all queued items have been written (or ctx ends).
func (w *durableWriter) Flush(ctx context.Context) {
	ch := make(chan struct{})
	select {
	case w.flushCh <- ch:
	case <-ctx.Done():
		return
	case <-w.done:
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	case <-w.done:
	}
}

func (w *durableWriter) Stop() {
	close(w.input)
	<-w.done
}

func (w *durableWriter) run() {
	defer close(w.done)
	batch := make([]writeItem, 0, writerMaxBatch)
	batchBytes := 0
	timer := time.NewTimer(writerFlushWindow)
	timer.Stop()
	defer timer.Stop()
	flushRequests := make([]chan struct{}, 0, 4)

	flush := func() {
		if len(batch) == 0 {
			for _, ch := range flushRequests {
				close(ch)
			}
			flushRequests = flushRequests[:0]
			return
		}
		items := make([]store.LogItem, len(batch))
		for i, it := range batch {
			items[i] = store.LogItem{Seq: it.seq, Data: it.data, UserID: it.userID, CreatedAt: it.created}
		}
		// Retry forever with exponential backoff; never drop unpersisted data.
		backoff := 50 * time.Millisecond
		for {
			ctx, cancel := context.WithTimeout(context.Background(), writerWriteTimeout)
			err := w.store.AppendUpdates(ctx, w.docID, items)
			if err == nil {
				last := batch[len(batch)-1]
				err = w.store.SetHeadSeq(ctx, w.docID, last.seq, int64(batchBytes))
			}
			cancel()
			if err == nil {
				break
			}
			w.logger.Warn("collab writer retry",
				zap.String("doc_id", w.docID.String()),
				zap.Int("batch", len(batch)),
				zap.Error(err),
			)
			time.Sleep(backoff)
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
		size := int64(batchBytes)
		for _, it := range batch {
			if w.onDurable != nil {
				w.onDurable(durableEvt{item: it, size: size})
			}
		}
		batch = batch[:0]
		batchBytes = 0
		timer.Stop()
		for _, ch := range flushRequests {
			close(ch)
		}
		flushRequests = flushRequests[:0]
	}

	for {
		select {
		case it, ok := <-w.input:
			if !ok {
				flush()
				return
			}
			batch = append(batch, it)
			batchBytes += len(it.data)
			if len(batch) == 1 {
				timer.Reset(writerFlushWindow)
			}
			if len(batch) >= writerMaxBatch || batchBytes >= writerMaxBytes {
				timer.Stop()
				flush()
			}
		case <-timer.C:
			flush()
		case ch := <-w.flushCh:
			// Drain anything already queued before acknowledging flush.
			for {
				select {
				case it, ok := <-w.input:
					if !ok {
						flush()
						close(ch)
						return
					}
					batch = append(batch, it)
					batchBytes += len(it.data)
					continue
				default:
				}
				break
			}
			flush()
			close(ch)
		}
	}
}
