// Package store persists the sequenced Yjs update log and snapshots in Scylla.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/gocql/gocql"
	"github.com/google/uuid"
)

// BucketSize bounds each doc_updates partition (4096 seqs per bucket).
const BucketSize = 4096

type LogItem struct {
	Seq       int64
	Data      []byte
	UserID    uuid.UUID
	CreatedAt time.Time
}

type Head struct {
	HeadSeq      int64
	SeqReserved  int64
	SnapshotSeq  int64
	SizeBytes    int64
	UpdatedAt    time.Time
	Exists       bool
}

type Snapshot struct {
	SnapshotSeq int64
	Data        []byte
	S3Key       string
	SizeBytes   int64
}

type Store struct {
	session *gocql.Session
}

func New(session *gocql.Session) *Store { return &Store{session: session} }

func (s *Store) GetHead(ctx context.Context, docID uuid.UUID) (Head, error) {
	var h Head
	var headSeq, reserved, snapSeq, size *int64
	var updated *time.Time
	err := s.session.Query(
		`SELECT head_seq, seq_reserved, snapshot_seq, size_bytes, updated_at FROM doc_head WHERE doc_id = ?`,
		gocql.UUID(docID),
	).WithContext(ctx).Scan(&headSeq, &reserved, &snapSeq, &size, &updated)
	if err == gocql.ErrNotFound {
		return Head{}, nil
	}
	if err != nil {
		return Head{}, fmt.Errorf("get doc head: %w", err)
	}
	h.Exists = true
	if headSeq != nil {
		h.HeadSeq = *headSeq
	}
	if reserved != nil {
		h.SeqReserved = *reserved
	}
	if snapSeq != nil {
		h.SnapshotSeq = *snapSeq
	}
	if size != nil {
		h.SizeBytes = *size
	}
	if updated != nil {
		h.UpdatedAt = *updated
	}
	return h, nil
}

// ReserveSeqBlock atomically moves seq_reserved from cur to newEnd.
func (s *Store) ReserveSeqBlock(ctx context.Context, docID uuid.UUID, cur, newEnd int64) (bool, error) {
	now := time.Now().UTC()
	if cur == 0 {
		applied := map[string]any{}
		ok, err := s.session.Query(
			`INSERT INTO doc_head (doc_id, head_seq, seq_reserved, snapshot_seq, size_bytes, updated_at)
			 VALUES (?, 0, ?, 0, 0, ?) IF NOT EXISTS`,
			gocql.UUID(docID), newEnd, now,
		).WithContext(ctx).MapScanCAS(applied)
		if err != nil {
			return false, fmt.Errorf("reserve first seq block: %w", err)
		}
		return ok, nil
	}
	applied := map[string]any{}
	ok, err := s.session.Query(
		`UPDATE doc_head SET seq_reserved = ?, updated_at = ? WHERE doc_id = ? IF seq_reserved = ?`,
		newEnd, now, gocql.UUID(docID), cur,
	).WithContext(ctx).MapScanCAS(applied)
	if err != nil {
		return false, fmt.Errorf("reserve seq block: %w", err)
	}
	return ok, nil
}

// AppendUpdates persists update rows, splitting batches at bucket edges.
func (s *Store) AppendUpdates(ctx context.Context, docID uuid.UUID, items []LogItem) error {
	if len(items) == 0 {
		return nil
	}
	// Items are assumed ascending by seq. Group by bucket.
	var batch *gocql.Batch
	currentBucket := -1
	now := time.Now().UTC()
	flush := func() error {
		if batch == nil {
			return nil
		}
		err := s.session.ExecuteBatch(batch.WithContext(ctx))
		batch = nil
		return err
	}
	for _, it := range items {
		bucket := int(it.Seq / BucketSize)
		if bucket != currentBucket {
			if err := flush(); err != nil {
				return fmt.Errorf("append updates batch: %w", err)
			}
			batch = s.session.NewBatch(gocql.UnloggedBatch)
			currentBucket = bucket
		}
		created := it.CreatedAt
		if created.IsZero() {
			created = now
		}
		batch.Query(
			`INSERT INTO doc_updates (doc_id, bucket, seq, data, user_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			gocql.UUID(docID), bucket, it.Seq, it.Data, gocql.UUID(it.UserID), created,
		)
	}
	if err := flush(); err != nil {
		return fmt.Errorf("append updates batch: %w", err)
	}
	return nil
}

// SetHeadSeq records the highest durable seq (advisory, no LWT).
func (s *Store) SetHeadSeq(ctx context.Context, docID uuid.UUID, seq, sizeBytes int64) error {
	err := s.session.Query(
		`UPDATE doc_head SET head_seq = ?, size_bytes = ?, updated_at = ? WHERE doc_id = ?`,
		seq, sizeBytes, time.Now().UTC(), gocql.UUID(docID),
	).WithContext(ctx).Exec()
	if err != nil {
		return fmt.Errorf("set head seq: %w", err)
	}
	return nil
}

// LatestSnapshot returns the newest snapshot, or nil when none exists.
func (s *Store) LatestSnapshot(ctx context.Context, docID uuid.UUID) (*Snapshot, error) {
	var seq int64
	var data []byte
	var s3Key *string
	var size *int64
	err := s.session.Query(
		`SELECT snapshot_seq, data, s3_key, size_bytes FROM doc_snapshots WHERE doc_id = ? LIMIT 1`,
		gocql.UUID(docID),
	).WithContext(ctx).Scan(&seq, &data, &s3Key, &size)
	if err == gocql.ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("latest snapshot: %w", err)
	}
	snap := &Snapshot{SnapshotSeq: seq, Data: data}
	if s3Key != nil {
		snap.S3Key = *s3Key
	}
	if size != nil {
		snap.SizeBytes = *size
	}
	return snap, nil
}

func (s *Store) SnapshotAt(ctx context.Context, docID uuid.UUID, seq int64) (*Snapshot, error) {
	var data []byte
	var s3Key *string
	var size *int64
	var gotSeq int64
	err := s.session.Query(
		`SELECT snapshot_seq, data, s3_key, size_bytes FROM doc_snapshots WHERE doc_id = ? AND snapshot_seq = ?`,
		gocql.UUID(docID), seq,
	).WithContext(ctx).Scan(&gotSeq, &data, &s3Key, &size)
	if err == gocql.ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot at: %w", err)
	}
	snap := &Snapshot{SnapshotSeq: gotSeq, Data: data}
	if s3Key != nil {
		snap.S3Key = *s3Key
	}
	if size != nil {
		snap.SizeBytes = *size
	}
	return snap, nil
}

// UpdatesAfter reads updates with seq > afterSeq, ascending, up to limit.
func (s *Store) UpdatesAfter(ctx context.Context, docID uuid.UUID, afterSeq int64, limit int) ([]LogItem, error) {
	if limit <= 0 {
		limit = 256
	}
	head, err := s.GetHead(ctx, docID)
	if err != nil {
		return nil, err
	}
	if head.HeadSeq <= afterSeq {
		return nil, nil
	}
	out := make([]LogItem, 0, limit)
	firstBucket := int(afterSeq / BucketSize)
	lastBucket := int(head.HeadSeq / BucketSize)
	for bucket := firstBucket; bucket <= lastBucket && len(out) < limit; bucket++ {
		var iter *gocql.Iter
		if bucket == firstBucket {
			minSeq := afterSeq
			if bucket == 0 && minSeq < 0 {
				minSeq = 0
			}
			iter = s.session.Query(
				`SELECT seq, data, user_id, created_at FROM doc_updates
				 WHERE doc_id = ? AND bucket = ? AND seq > ? ORDER BY seq ASC`,
				gocql.UUID(docID), bucket, minSeq,
			).WithContext(ctx).Iter()
		} else {
			iter = s.session.Query(
				`SELECT seq, data, user_id, created_at FROM doc_updates
				 WHERE doc_id = ? AND bucket = ? ORDER BY seq ASC`,
				gocql.UUID(docID), bucket,
			).WithContext(ctx).Iter()
		}
		var seq int64
		var data []byte
		var userID gocql.UUID
		var createdAt time.Time
		for len(out) < limit && iter.Scan(&seq, &data, &userID, &createdAt) {
			cp := make([]byte, len(data))
			copy(cp, data)
			out = append(out, LogItem{
				Seq: seq, Data: cp, UserID: uuid.UUID(userID), CreatedAt: createdAt,
			})
		}
		if err := iter.Close(); err != nil {
			return nil, fmt.Errorf("read updates bucket %d: %w", bucket, err)
		}
	}
	return out, nil
}

// ── Worker-facing helpers ────────────────────────────────────────────────────

func (s *Store) PutSnapshot(ctx context.Context, docID uuid.UUID, seq int64, data []byte, s3Key string, sizeBytes int64) error {
	var keyVal any
	var dataVal any
	if s3Key != "" {
		keyVal = s3Key
	} else {
		dataVal = data
	}
	return s.session.Query(
		`INSERT INTO doc_snapshots (doc_id, snapshot_seq, data, s3_key, size_bytes, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		gocql.UUID(docID), seq, dataVal, keyVal, sizeBytes, time.Now().UTC(),
	).WithContext(ctx).Exec()
}

func (s *Store) CASSetSnapshotSeq(ctx context.Context, docID uuid.UUID, oldSeq, newSeq int64) (bool, error) {
	applied := map[string]any{}
	ok, err := s.session.Query(
		`UPDATE doc_head SET snapshot_seq = ?, updated_at = ? WHERE doc_id = ? IF snapshot_seq = ?`,
		newSeq, time.Now().UTC(), gocql.UUID(docID), oldSeq,
	).WithContext(ctx).MapScanCAS(applied)
	if err != nil {
		return false, err
	}
	return ok, nil
}

// DropBucketsUpTo deletes whole update partitions up to and including maxSeq.
func (s *Store) DropBucketsUpTo(ctx context.Context, docID uuid.UUID, maxSeq int64) error {
	if maxSeq < 0 {
		return nil
	}
	lastBucket := int(maxSeq / BucketSize)
	for bucket := 0; bucket <= lastBucket; bucket++ {
		if err := s.session.Query(
			`DELETE FROM doc_updates WHERE doc_id = ? AND bucket = ?`,
			gocql.UUID(docID), bucket,
		).WithContext(ctx).Exec(); err != nil {
			return err
		}
	}
	return nil
}
