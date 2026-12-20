package collab

import (
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	pingInterval = 30 * time.Second
	pongTimeout  = 60 * time.Second
	writeTimeout = 10 * time.Second
)

// tokenBucket is a tiny per-connection rate limiter.
type tokenBucket struct {
	capacity float64
	refill   float64 // tokens per second
	tokens   atomic.Int64 // stored as tokens * 1000
	last     atomic.Int64 // unix nanos
}

func newTokenBucket(capacity, refillPerSec float64) *tokenBucket {
	b := &tokenBucket{capacity: capacity, refill: refillPerSec}
	b.tokens.Store(int64(capacity * 1000))
	b.last.Store(time.Now().UnixNano())
	return b
}

func (b *tokenBucket) Allow(n float64) bool {
	now := time.Now().UnixNano()
	last := b.last.Load()
	elapsed := float64(now-last) / float64(time.Second)
	tokens := float64(b.tokens.Load())/1000 + elapsed*b.refill
	if tokens > b.capacity {
		tokens = b.capacity
	}
	if tokens < n {
		b.tokens.Store(int64(tokens * 1000))
		b.last.Store(now)
		return false
	}
	tokens -= n
	b.tokens.Store(int64(tokens * 1000))
	b.last.Store(now)
	return true
}

func (r *room) readPump(p *peer) {
	defer func() {
		r.post(leaveEvt{peer: p})
	}()
	p.conn.SetReadDeadline(time.Now().Add(pongTimeout))
	p.conn.SetPongHandler(func(string) error {
		p.conn.SetReadDeadline(time.Now().Add(pongTimeout))
		return nil
	})
	for {
		msgType, payload, err := p.conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType != websocket.BinaryMessage {
			continue
		}
		if len(payload) == 0 || len(payload) > r.cfg.MaxFrameBytes {
			fatal := len(payload) > r.cfg.MaxFrameBytes
			r.enqueuePeer(p, errorFrame("FRAME_TOO_LARGE", "frame exceeds limit", fatal))
			if fatal {
				return
			}
			continue
		}
		frame := &clientFrame{}
		if err := decodeClientFrame(payload, frame); err != nil {
			r.enqueuePeer(p, errorFrame("INVALID_FRAME", "invalid protobuf frame", true))
			return
		}
		switch frame.kind {
		case clientFrameHello:
			// Hello after join is ignored (already processed by server).
		case clientFramePush:
			if !p.pushLimiter.Allow(1) || !p.byteLimiter.Allow(float64(frame.payloadSize)) {
				return
			}
			r.post(pushEvt{peer: p, push: frame.push})
		case clientFrameAwareness:
			r.post(awareEvt{peer: p, payload: frame.awareness})
		case clientFramePing:
			r.enqueuePeer(p, encodeServerFrame(&serverFrame{kind: serverFramePong}))
		}
	}
}

func (r *room) writePump(p *peer) {
	ticker := time.NewTicker(pingInterval)
	defer func() {
		ticker.Stop()
		_ = p.conn.Close()
		r.post(leaveEvt{peer: p})
	}()
	for {
		select {
		case msg, ok := <-p.send:
			if !ok {
				_ = p.conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
					time.Now().Add(writeTimeout))
				return
			}
			_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := p.conn.WriteMessage(websocket.BinaryMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := p.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-r.done:
			return
		}
	}
}

func (r *room) enqueuePeer(p *peer, frame []byte) bool {
	if p.closed {
		return false
	}
	select {
	case p.send <- frame:
		return true
	default:
		return false
	}
}
