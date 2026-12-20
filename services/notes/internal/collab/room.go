package collab

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/collab/store"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
)

const (
	roomOpen int32 = iota
	roomClosing
	roomClosed
)

type peer struct {
	conn               *websocketConn
	send               chan []byte
	userID             uuid.UUID
	name               string
	role               authz.Role
	awarenessClientID  uint64
	awarenessIDs       map[uint64]struct{}
	catchingUp         bool
	queued             [][]byte
	closed             bool
	pushLimiter        *tokenBucket
	byteLimiter        *tokenBucket
}

type websocketConn = connShim

// joinEvt etc. are the only messages the room loop accepts.
type joinEvt struct {
	peer  *peer
	hello *pb.Hello
}

type leaveEvt struct{ peer *peer }

type pushEvt struct {
	peer *peer
	push *pb.Push
}

type awareEvt struct {
	peer    *peer
	payload []byte
}

type catchupEvt struct {
	peer   *peer
	frames [][]byte
}

type restoreEvt struct {
	seq    int64
	userID uuid.UUID
	data   []byte
}

type idleEvt struct{}

type shutdownEvt struct{}

type pendingBatch struct {
	remaining int
	lastSeq   int64
	peer      *peer
}

type room struct {
	docID   uuid.UUID
	cfg     Config
	logger  *zap.Logger
	manager *Manager
	store   *store.Store
	notes   *notes.Service

	writer *durableWriter
	seq    *seqAllocator
	lease  *lease

	inbox  chan any
	done   chan struct{}
	state  atomic.Int32

	conns          map[*peer]struct{}
	peerByUser     map[uuid.UUID]int
	pendingBatches map[string]*pendingBatch
	lastAwareness  map[*peer][]byte

	ring      []store.LogItem
	ringBytes int
	headSeq   int64

	idleTimer *idleTimerHandle
	lastTouch time.Time
}

type idleTimerHandle struct {
	t *time.Timer
}

func (r *room) post(ev any) bool {
	select {
	case r.inbox <- ev:
		return true
	case <-r.done:
		return false
	}
}

func (r *room) start() {
	r.writer = newDurableWriter(r.docID, r.store, r.logger, func(ev durableEvt) {
		r.post(ev)
	})
	go r.loop()
}

func (r *room) loop() {
	defer close(r.done)
	for ev := range r.inbox {
		if r.state.Load() == roomClosed {
			return
		}
		switch e := ev.(type) {
		case joinEvt:
			r.onJoin(e)
		case leaveEvt:
			r.onLeave(e.peer)
		case pushEvt:
			r.onPush(e)
		case awareEvt:
			r.onAwareness(e)
		case catchupEvt:
			r.onCatchup(e)
		case restoreEvt:
			r.onRestore(e)
		case durableEvt:
			r.onDurable(e)
		case idleEvt:
			if len(r.conns) == 0 && r.state.Load() == roomOpen {
				r.closeRoom()
				return
			}
		case shutdownEvt:
			r.closeRoom()
			return
		}
	}
}

func (r *room) onJoin(e joinEvt) {
	if r.state.Load() != roomOpen {
		_ = r.enqueuePeer(e.peer, errorFrame("RESYNC", "room is closing", true))
		r.closePeer(e.peer)
		return
	}
	if e.peer.role.Rank() < authz.RoleViewer.Rank() {
		_ = r.enqueuePeer(e.peer, errorFrame("FORBIDDEN", "access revoked", true))
		r.closePeer(e.peer)
		return
	}
	if r.cfg.MaxConnsPerUserDoc > 0 && r.peerByUser[e.peer.userID] >= r.cfg.MaxConnsPerUserDoc {
		_ = r.enqueuePeer(e.peer, errorFrame("TOO_MANY_CONNECTIONS", "connection limit reached", true))
		r.closePeer(e.peer)
		return
	}
	if r.idleTimer != nil {
		r.idleTimer.t.Stop()
		r.idleTimer = nil
	}
	r.conns[e.peer] = struct{}{}
	r.peerByUser[e.peer.userID]++
	e.peer.catchingUp = true
	hello := e.hello
	if hello == nil {
		hello = &pb.Hello{}
	}
	go r.catchup(e.peer, hello)
}

func (r *room) catchup(p *peer, hello *pb.Hello) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	head, err := r.store.GetHead(ctx, r.docID)
	if err != nil {
		r.post(catchupEvt{peer: p, frames: [][]byte{errorFrame("RESYNC", "catch-up failed", true)}})
		return
	}
	var snap *store.Snapshot
	if head.SnapshotSeq > 0 && hello.GetSnapshotSeq() < head.SnapshotSeq {
		snap, err = r.store.LatestSnapshot(ctx, r.docID)
		if err != nil {
			snap = nil
		}
	}

	welcome := &pb.Welcome{
		Role:         roleToCollabProto(p.role),
		HeadSeq:      head.HeadSeq,
		ServerUserId: p.userID.String(),
	}
	nextAfter := hello.GetCursor() - 64
	if nextAfter < 0 {
		nextAfter = 0
	}
	if snap != nil && snap.Data != nil {
		welcome.Snapshot = &pb.Snapshot{
			SnapshotSeq: snap.SnapshotSeq,
			Data:        snap.Data,
			S3Url:       snap.S3Key,
		}
		if snap.SnapshotSeq > nextAfter {
			nextAfter = snap.SnapshotSeq
		}
	}
	frames := make([][]byte, 0, 4)
	frames = append(frames, encodeServerFrame(&serverFrame{kind: serverFrameWelcome, welcome: welcome}))

	after := nextAfter
	for {
		items, err := r.store.UpdatesAfter(ctx, r.docID, after, 256)
		if err != nil || len(items) == 0 {
			break
		}
		logged := make([]*pb.Logged, 0, len(items))
		for _, it := range items {
			logged = append(logged, loggedItem(it.Seq, it.Data, it.UserID.String()))
			after = it.Seq
		}
		frames = append(frames, updatesFrame(logged))
		if len(items) < 256 {
			break
		}
	}
	frames = append(frames, encodeServerFrame(&serverFrame{kind: serverFrameCaughtUp, caughtUp: &pb.CaughtUp{HeadSeq: head.HeadSeq}}))
	r.post(catchupEvt{peer: p, frames: frames})
}

func (r *room) onCatchup(e catchupEvt) {
	p := e.peer
	if p.closed || r.state.Load() != roomOpen {
		return
	}
	for _, f := range e.frames {
		if !r.enqueuePeer(p, f) {
			r.dropPeer(p)
			return
		}
	}
	if len(p.queued) > 0 {
		for _, f := range p.queued {
			if !r.enqueuePeer(p, f) {
				r.dropPeer(p)
				return
			}
		}
		p.queued = nil
	}
	// Presence catch-up: late joiners see peers that already published awareness.
	for other := range r.conns {
		if other == p {
			continue
		}
		if frame := r.lastAwareness[other]; len(frame) > 0 {
			if !r.enqueuePeer(p, frame) {
				r.dropPeer(p)
				return
			}
		}
	}
	p.catchingUp = false
}

func (r *room) onPush(e pushEvt) {
	p := e.peer
	if p.closed || r.state.Load() != roomOpen {
		return
	}
	if p.role.Rank() < authz.RoleEditor.Rank() {
		_ = r.enqueuePeer(p, errorFrame("FORBIDDEN", "viewers cannot push updates", true))
		r.dropPeer(p)
		return
	}
	batch := e.push
	if batch == nil || len(batch.GetUpdates()) == 0 {
		return
	}
	for _, update := range batch.GetUpdates() {
		if len(update) == 0 {
			continue
		}
		if len(update) > r.cfg.MaxUpdateBytes {
			_ = r.enqueuePeer(p, errorFrame("UPDATE_TOO_LARGE", "update exceeds max_update_bytes", false))
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		seq, err := r.seq.Next(ctx)
		cancel()
		if err != nil {
			r.logger.Warn("collab seq allocation failed", zap.String("doc_id", r.docID.String()), zap.Error(err))
			_ = r.enqueuePeer(p, errorFrame("RESYNC", "sequence allocation failed", false))
			continue
		}
		item := &pb.Logged{Seq: seq, Data: update, UserId: p.userID.String()}
		frame := updatesFrame([]*pb.Logged{item})
		// Fan out immediately to every other peer.
		for other := range r.conns {
			if other == p {
				continue
			}
			if other.catchingUp {
				if len(other.queued) > 1024 {
					r.dropPeer(other)
					continue
				}
				other.queued = append(other.queued, frame)
				continue
			}
			if !r.enqueuePeer(other, frame) {
				r.dropPeer(other)
			}
		}
		r.appendRing(store.LogItem{Seq: seq, Data: append([]byte(nil), update...), UserID: p.userID})
		r.headSeq = seq

		key := batchKey(p, batch.GetBatchId())
		pbState := r.pendingBatches[key]
		if pbState == nil {
			pbState = &pendingBatch{peer: p}
			r.pendingBatches[key] = pbState
		}
		pbState.remaining++
		if seq > pbState.lastSeq {
			pbState.lastSeq = seq
		}
		write := writeItem{seq: seq, data: append([]byte(nil), update...), userID: p.userID, batchID: batch.GetBatchId(), peer: p}
		if !r.enqueueWriter(write) {
			delete(r.pendingBatches, key)
			_ = r.enqueuePeer(p, errorFrame("RESYNC", "durable writer saturated", true))
			r.dropPeer(p)
		}
	}
}

func (r *room) enqueueWriter(item writeItem) bool {
	select {
	case r.writer.input <- item:
		return true
	default:
		select {
		case r.writer.input <- item:
			return true
		case <-time.After(2 * time.Second):
			return false
		case <-r.done:
			return false
		}
	}
}

func batchKey(p *peer, batchID uint64) string {
	return fmt.Sprintf("%p:%d", p, batchID)
}

func (r *room) onDurable(e durableEvt) {
	item := e.item
	if item.peer == nil {
		return
	}
	key := batchKey(item.peer, item.batchID)
	pbState := r.pendingBatches[key]
	if pbState != nil {
		pbState.remaining--
		if item.seq > pbState.lastSeq {
			pbState.lastSeq = item.seq
		}
		if pbState.remaining <= 0 {
			delete(r.pendingBatches, key)
			if !pbState.peer.closed {
				frame := encodeServerFrame(&serverFrame{
					kind: serverFrameAck,
					ack:  &pb.Ack{BatchId: item.batchID, DurableSeq: pbState.lastSeq},
				})
				if !r.enqueuePeer(pbState.peer, frame) {
					r.dropPeer(pbState.peer)
				}
			}
		}
	}
	if time.Since(r.lastTouch) > time.Minute && r.notes != nil {
		r.lastTouch = time.Now()
		noteID := r.docID
		userID := item.userID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := r.notes.TouchNote(ctx, noteID, userID); err != nil {
				r.logger.Debug("touch note failed", zap.String("doc_id", noteID.String()), zap.Error(err))
			}
		}()
	}
}

func (r *room) onAwareness(e awareEvt) {
	if e.peer.closed || r.state.Load() != roomOpen {
		return
	}
	payload, ids, ok := rewriteAwareness(e.payload, e.peer.userID, e.peer.name)
	if !ok {
		return
	}
	if e.peer.awarenessIDs == nil {
		e.peer.awarenessIDs = make(map[uint64]struct{})
	}
	var primary uint64
	for _, id := range ids {
		e.peer.awarenessIDs[id] = struct{}{}
		if primary == 0 {
			primary = id
		}
	}
	frame := encodeServerFrame(&serverFrame{
		kind: serverFrameAwareness,
		awareness: &pb.AwarenessRelay{
			UserId:   e.peer.userID.String(),
			ClientId: primary,
			Payload:  payload,
		},
	})
	r.lastAwareness[e.peer] = frame
	for other := range r.conns {
		if other == e.peer {
			continue
		}
		if other.catchingUp {
			if len(other.queued) < 1024 {
				other.queued = append(other.queued, frame)
			}
			continue
		}
		if !r.enqueuePeer(other, frame) {
			r.dropPeer(other)
		}
	}
}

func (r *room) onRestore(e restoreEvt) {
	if r.state.Load() != roomOpen || len(e.data) == 0 {
		return
	}
	item := &pb.Logged{Seq: e.seq, Data: e.data, UserId: e.userID.String()}
	frame := updatesFrame([]*pb.Logged{item})
	for p := range r.conns {
		if p.catchingUp {
			if len(p.queued) > 1024 {
				r.dropPeer(p)
				continue
			}
			p.queued = append(p.queued, frame)
			continue
		}
		if !r.enqueuePeer(p, frame) {
			r.dropPeer(p)
		}
	}
	r.appendRing(store.LogItem{Seq: e.seq, Data: append([]byte(nil), e.data...), UserID: e.userID})
	if e.seq > r.headSeq {
		r.headSeq = e.seq
	}
	if r.seq != nil {
		r.seq.AdvancePast(e.seq)
	}
}

func (r *room) onLeave(p *peer) {
	if _, ok := r.conns[p]; !ok {
		return
	}
	delete(r.conns, p)
	delete(r.lastAwareness, p)
	if n := r.peerByUser[p.userID] - 1; n <= 0 {
		delete(r.peerByUser, p.userID)
	} else {
		r.peerByUser[p.userID] = n
	}
	r.closePeer(p)
	r.cleanupPendingForPeer(p)

	leftIDs := make([]uint64, 0, len(p.awarenessIDs)+1)
	for id := range p.awarenessIDs {
		leftIDs = append(leftIDs, id)
	}
	if p.awarenessClientID != 0 {
		found := false
		for _, id := range leftIDs {
			if id == p.awarenessClientID {
				found = true
				break
			}
		}
		if !found {
			leftIDs = append(leftIDs, p.awarenessClientID)
		}
	}
	for _, id := range leftIDs {
		frame := encodeServerFrame(&serverFrame{
			kind:     serverFramePeerLeft,
			peerLeft: &pb.PeerLeft{UserId: p.userID.String(), ClientId: id},
		})
		for other := range r.conns {
			if !enqueueOrDrop(r, other, frame) {
				continue
			}
		}
	}
	if len(r.conns) == 0 && r.state.Load() == roomOpen {
		r.idleTimer = &idleTimerHandle{t: time.AfterFunc(r.cfg.IdleTimeout, func() {
			r.post(idleEvt{})
		})}
	}
}

func (r *room) cleanupPendingForPeer(p *peer) {
	for k, b := range r.pendingBatches {
		if b.peer == p {
			delete(r.pendingBatches, k)
		}
	}
}

func (r *room) dropPeer(p *peer) {
	if _, ok := r.conns[p]; !ok {
		return
	}
	r.onLeave(p)
}

func enqueueOrDrop(r *room, p *peer, frame []byte) bool {
	if !r.enqueuePeer(p, frame) {
		r.dropPeer(p)
		return false
	}
	return true
}

func (r *room) closePeer(p *peer) {
	if p.closed {
		return
	}
	p.closed = true
	close(p.send)
	_ = p.conn.Close()
}

func (r *room) appendRing(item store.LogItem) {
	r.ring = append(r.ring, item)
	r.ringBytes += len(item.Data)
	for len(r.ring) > 256 || r.ringBytes > 1<<20 {
		if len(r.ring) == 0 {
			break
		}
		r.ringBytes -= len(r.ring[0].Data)
		r.ring = r.ring[1:]
	}
}

func (r *room) closeRoom() {
	if !r.state.CompareAndSwap(roomOpen, roomClosing) && r.state.Load() != roomClosing {
		return
	}
	if r.idleTimer != nil {
		r.idleTimer.t.Stop()
		r.idleTimer = nil
	}
	for p := range r.conns {
		r.closePeer(p)
	}
	r.conns = make(map[*peer]struct{})
	r.pendingBatches = make(map[string]*pendingBatch)
	if r.writer != nil {
		r.writer.Stop()
	}
	if r.lease != nil {
		r.lease.release(context.Background())
	}
	if r.manager != nil {
		r.manager.onRoomClosed(r.docID, r)
	}
	if r.manager != nil && r.manager.rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = r.manager.rdb.XAdd(ctx, &redis.XAddArgs{
			Stream: "doc.activity",
			Values: map[string]any{"kind": "idle", "doc_id": r.docID.String(), "head_seq": r.headSeq},
		}).Err()
		cancel()
	}
	r.state.Store(roomClosed)
}

func (r *room) Shutdown(ctx context.Context) {
	select {
	case r.inbox <- shutdownEvt{}:
	case <-r.done:
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-r.done:
	case <-ctx.Done():
	}
}

func (r *room) SelfFence() {
	r.post(shutdownEvt{})
}

func (r *room) RoleOf(userID uuid.UUID) authz.Role {
	for p := range r.conns {
		if p.userID == userID {
			return p.role
		}
	}
	return authz.RoleNone
}

func roleToCollabProto(r authz.Role) pb.CollabRole {
	switch r {
	case authz.RoleViewer:
		return pb.CollabRole_COLLAB_ROLE_VIEWER
	case authz.RoleCommenter:
		return pb.CollabRole_COLLAB_ROLE_COMMENTER
	case authz.RoleEditor:
		return pb.CollabRole_COLLAB_ROLE_EDITOR
	default:
		return pb.CollabRole_COLLAB_ROLE_UNSPECIFIED
	}
}

func roleFromProto(r authz.Role) pb.CollabRole { return roleToCollabProto(r) }

var _ = fmt.Sprintf
