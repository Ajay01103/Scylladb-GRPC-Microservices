package collab

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/collab/store"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
	"github.com/Ajay01103/go-notion/notes/internal/tickets"
)

var (
	ErrNotOwner   = errors.New("document owned by another node")
	ErrRoomClosed = errors.New("room is closing")
)

// Config holds collab-svc tunables (all bounded by defaults).
type Config struct {
	NodeID             string
	MaxFrameBytes      int
	MaxUpdateBytes     int
	MaxConnsPerUserDoc int
	AllowedOrigins     []string
	IdleTimeout        time.Duration
	LeaseTTL           time.Duration
}

func (c *Config) applyDefaults() {
	if c.NodeID == "" {
		c.NodeID = "collab-node"
	}
	if c.MaxFrameBytes <= 0 {
		c.MaxFrameBytes = 2 << 20
	}
	if c.MaxUpdateBytes <= 0 {
		c.MaxUpdateBytes = 1 << 20
	}
	if c.MaxConnsPerUserDoc <= 0 {
		c.MaxConnsPerUserDoc = 8
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 30 * time.Second
	}
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 15 * time.Second
	}
	if len(c.AllowedOrigins) == 0 {
		c.AllowedOrigins = []string{"http://localhost:3000"}
	}
}

type Manager struct {
	cfg    Config
	logger *zap.Logger
	store  *store.Store
	notes  *notes.Service
	authz  *authz.Service
	tickets *tickets.Store
	rdb    *redis.Client

	mu    sync.RWMutex
	rooms map[uuid.UUID]*room
	sf    singleflight.Group
}

func NewManager(cfg Config, logger *zap.Logger, st *store.Store, notesSvc *notes.Service, az *authz.Service, ticketStore *tickets.Store, rdb *redis.Client) *Manager {
	cfg.applyDefaults()
	return &Manager{
		cfg:     cfg,
		logger:  logger,
		store:   st,
		notes:   notesSvc,
		authz:   az,
		tickets: ticketStore,
		rdb:     rdb,
		rooms:   make(map[uuid.UUID]*room),
	}
}

func (m *Manager) Config() Config { return m.cfg }

// Get returns the open room for docID, acquiring the Redis lease and hydrating
// outside any global lock (singleflight per document).
func (m *Manager) Get(ctx context.Context, docID uuid.UUID) (*room, error) {
	m.mu.RLock()
	existing := m.rooms[docID]
	m.mu.RUnlock()
	if existing != nil && existing.state.Load() == roomOpen {
		return existing, nil
	}

	v, err, _ := m.sf.Do(docID.String(), func() (any, error) {
		m.mu.RLock()
		existing := m.rooms[docID]
		m.mu.RUnlock()
		if existing != nil && existing.state.Load() == roomOpen {
			return existing, nil
		}

		l, err := acquireLease(ctx, m.rdb, docID, m.cfg.NodeID, m.cfg.LeaseTTL)
		if err != nil {
			return nil, err
		}
		head, err := m.store.GetHead(ctx, docID)
		if err != nil {
			l.release(context.Background())
			return nil, err
		}
		rm := &room{
			docID:          docID,
			cfg:            m.cfg,
			logger:         m.logger,
			manager:        m,
			store:          m.store,
			notes:          m.notes,
			seq:            newSeqAllocator(docID, m.store, head.SeqReserved),
			lease:          l,
			inbox:          make(chan any, 2048),
			done:           make(chan struct{}),
			conns:          make(map[*peer]struct{}),
			peerByUser:     make(map[uuid.UUID]int),
			pendingBatches: make(map[string]*pendingBatch),
			lastAwareness:  make(map[*peer][]byte),
			headSeq:        head.HeadSeq,
		}
		rm.state.Store(roomOpen)
		rm.start()
		l.start(m.logger, func() {
			m.logger.Warn("collab lease lost; self-fencing room", zap.String("doc_id", docID.String()))
			rm.SelfFence()
		})

		m.mu.Lock()
		m.rooms[docID] = rm
		m.mu.Unlock()
		return rm, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*room), nil
}

// StartRestoreSubscriber listens for doc-worker restore updates via Redis
// pub/sub and injects them into live rooms so connected clients see the
// restore immediately (clients that reconnect later get it from the log).
func (m *Manager) StartRestoreSubscriber(ctx context.Context) {
	if m.rdb == nil {
		return
	}
	sub := m.rdb.Subscribe(ctx, "doc.restored.live")
	go func() {
		defer func() { _ = sub.Close() }()
		ch := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				m.handleRestoreEvent(msg.Payload)
			}
		}
	}()
}

type restoreMessage struct {
	DocID  string `json:"doc_id"`
	Seq    string `json:"seq"`
	UserID string `json:"user_id"`
	Data   string `json:"data"`
}

func (m *Manager) handleRestoreEvent(payload string) {
	var msg restoreMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		return
	}
	docID, err := uuid.Parse(msg.DocID)
	if err != nil {
		return
	}
	seq, err := strconv.ParseInt(msg.Seq, 10, 64)
	if err != nil {
		return
	}
	data, err := base64.StdEncoding.DecodeString(msg.Data)
	if err != nil || len(data) == 0 {
		return
	}
	userID, _ := uuid.Parse(msg.UserID)
	m.mu.RLock()
	r := m.rooms[docID]
	m.mu.RUnlock()
	if r == nil || r.state.Load() != roomOpen {
		return
	}
	r.post(restoreEvt{seq: seq, userID: userID, data: data})
}

func (m *Manager) onRoomClosed(docID uuid.UUID, rm *room) {
	m.mu.Lock()
	if cur, ok := m.rooms[docID]; ok && cur == rm {
		delete(m.rooms, docID)
	}
	m.mu.Unlock()
}

// Join registers a peer on the room (retrying once if the room is closing).
func (m *Manager) Join(ctx context.Context, docID uuid.UUID, p *peer, hello *pb.Hello) error {
	if m.notes != nil {
		if name, err := m.notes.UserProfile(ctx, p.userID); err == nil {
			p.name = name
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		rm, err := m.Get(ctx, docID)
		if err != nil {
			return err
		}
		select {
		case rm.inbox <- joinEvt{peer: p, hello: hello}:
			go rm.writePump(p)
			rm.readPump(p)
			return nil
		case <-rm.done:
			// room closed between Get and send — retry with a fresh room
			continue
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ErrRoomClosed
}

// Shutdown drains every room (writer finishes, lease released).
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.RLock()
	rooms := make([]*room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		r.Shutdown(ctx)
	}
}

// ── Redis lease ──────────────────────────────────────────────────────────────

type lease struct {
	rdb   *redis.Client
	key   string
	val   string
	ttl   time.Duration
	once  sync.Once
	stop  chan struct{}
}

var renewScript = redis.NewScript(`
if redis.call('get', KEYS[1]) == ARGV[1] then
  return redis.call('pexpire', KEYS[1], ARGV[2])
else
  return 0
end`)

var releaseScript = redis.NewScript(`
if redis.call('get', KEYS[1]) == ARGV[1] then
  return redis.call('del', KEYS[1])
else
  return 0
end`)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func acquireLease(ctx context.Context, rdb *redis.Client, docID uuid.UUID, nodeID string, ttl time.Duration) (*lease, error) {
	key := "collab:lease:" + docID.String()
	val := nodeID + ":" + randomHex(12)
	l := &lease{rdb: rdb, key: key, val: val, ttl: ttl, stop: make(chan struct{})}
	if rdb == nil {
		return l, nil
	}
	ok, err := rdb.SetNX(ctx, key, val, ttl).Result()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotOwner
	}
	return l, nil
}

func (l *lease) isNoop() bool { return l == nil || l.rdb == nil }

func (l *lease) start(logger *zap.Logger, onLost func()) {
	if l.isNoop() {
		return
	}
	interval := l.ttl / 3
	if interval < time.Second {
		interval = time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				res, err := renewScript.Run(ctx, l.rdb, []string{l.key}, l.val, l.ttl.Milliseconds()).Int()
				cancel()
				if err != nil || res == 0 {
					if logger != nil {
						logger.Warn("lease renew failed", zap.String("key", l.key), zap.Error(err))
					}
					if onLost != nil {
						onLost()
					}
					return
				}
			}
		}
	}()
}

func (l *lease) release(ctx context.Context) {
	if l.isNoop() {
		return
	}
	l.once.Do(func() {
		close(l.stop)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = releaseScript.Run(ctx, l.rdb, []string{l.key}, l.val).Result()
	})
}
