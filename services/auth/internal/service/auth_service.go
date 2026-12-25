package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dgraph-io/ristretto"
	"go.uber.org/zap"

	"github.com/google/uuid"

	"github.com/Ajay01103/go-notion/auth/config"
	"github.com/Ajay01103/go-notion/auth/internal/repository"
	"github.com/Ajay01103/go-notion/auth/internal/scyllastore"
	"github.com/Ajay01103/go-notion/auth/internal/tokencache"
	"github.com/Ajay01103/go-notion/pkg/token"
)

// AuthService holds all dependencies needed by the auth business logic.
type AuthService struct {
	userRepo        *repository.UserRepo
	tokenMaker      token.TokenMaker
	sessionStore    *scyllastore.SessionStore
	revocationStore revocationStore
	cache           *ristretto.Cache
	cfg             config.Config
	logger          *zap.Logger
}

type revocationStore interface {
	GetUserRevocation(ctx context.Context, userID string) (*scyllastore.UserRevocationRecord, error)
	BumpUserGlobalVer(ctx context.Context, userID string) (int, error)
}

// New creates an AuthService with its dependencies wired.
func New(
	userRepo *repository.UserRepo,
	tokenMaker token.TokenMaker,
	sessionStore *scyllastore.SessionStore,
	revocationStore revocationStore,
	cache *ristretto.Cache,
	cfg config.Config,
	logger *zap.Logger,
) *AuthService {
	return &AuthService{
		userRepo:        userRepo,
		tokenMaker:      tokenMaker,
		sessionStore:    sessionStore,
		revocationStore: revocationStore,
		cache:           cache,
		cfg:             cfg,
		logger:          logger,
	}
}

// ─── Register ─────────────────────────────────────────────────────────────────

// RegisterResult contains the result of a successful registration
type RegisterResult struct {
	User         repository.User
	AccessToken  string
	RefreshToken string
}

func (s *AuthService) Register(ctx context.Context, email, name, password string) (*RegisterResult, error) {
	hashed, err := HashPassword(password)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	user, err := s.userRepo.CreateUser(ctx, email, name, hashed)
	if err != nil {
		if errors.Is(err, repository.ErrEmailTaken) {
			return nil, ErrEmailAlreadyExists
		}
		return nil, fmt.Errorf("create user: %w", err)
	}

	accessToken, refreshToken, err := s.mintSessionTokenPair(ctx, user)
	if err != nil {
		return nil, err
	}

	return &RegisterResult{User: user, AccessToken: accessToken, RefreshToken: refreshToken}, nil
}

// ─── Login ────────────────────────────────────────────────────────────────────

// LoginResult contains the result of a successful login
type LoginResult struct {
	User         repository.User
	AccessToken  string
	RefreshToken string
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*LoginResult, error) {
	user, err := s.userRepo.GetByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("get user: %w", err)
	}

	if err := VerifyPassword(user.Password, password); err != nil {
		return nil, ErrInvalidCredentials
	}

	accessToken, refreshToken, err := s.mintSessionTokenPair(ctx, user)
	if err != nil {
		return nil, err
	}

	return &LoginResult{User: user, AccessToken: accessToken, RefreshToken: refreshToken}, nil
}

// ─── RefreshToken ─────────────────────────────────────────────────────────────

// refreshGraceWindow is the short period after a rotation during which the
// previous refresh token is treated as a concurrent/duplicate refresh instead
// of token theft. It prevents benign parallel requests from killing a valid
// session when several page requests refresh at the same time.
const refreshGraceWindow = 30 * time.Second

type RefreshResult struct {
	AccessToken  string
	RefreshToken string
}

func (s *AuthService) RefreshToken(ctx context.Context, refreshTokenStr string) (*RefreshResult, error) {
	// Parse session-mode refresh token
	payload, err := s.tokenMaker.VerifySessionRefreshToken(refreshTokenStr)
	if err != nil {
		if errors.Is(err, token.ErrExpiredToken) {
			return nil, ErrTokenExpired
		}
		return nil, ErrInvalidToken
	}

	uid := payload.UserID.String()
	sid := payload.SessionID.String()

	// ── L1: Ristretto session cache ────────────────────────────────────────
	var sessionGen int64
	var minGlobalVer int
	if cached, ok := s.cache.Get(tokencache.SessionKey(sid)); ok {
		if entry, ok := cached.(*CachedSession); ok {
			sessionGen = entry.Gen
			minGlobalVer = entry.MinGlobalVer
			// Check user revocation from cache
			if payload.GlobalVer < minGlobalVer {
				s.logger.Info("globally revoked refresh attempt",
					zap.String("userID", uid),
					zap.Int("storedGv", minGlobalVer),
					zap.Int("tokenGv", payload.GlobalVer),
				)
				return nil, ErrTokenRevoked
			}
			// Verify generation counter (replay protection)
			if payload.Gen != sessionGen {
				if s.isWithinRefreshGrace(payload.Gen, sessionGen, entry.RotatedAt) {
					s.logger.Info("concurrent refresh within grace window (cache)",
						zap.String("userID", uid),
						zap.String("sessionID", sid),
					)
					return s.mintTokensForSession(uid, payload.Email, payload.Name, sid, sessionGen, minGlobalVer)
				}
				s.logger.Warn("replay detected: gen mismatch",
					zap.String("userID", uid),
					zap.String("sessionID", sid),
					zap.Int64("expected", sessionGen),
					zap.Int64("got", payload.Gen),
				)
				go s.handleTheftDetected(uid, sid)
				return nil, ErrReplayDetected
			}
			// Cache hit: mint and update cache
			return s.issueAndUpdateSessionCache(ctx, uid, payload.Email, payload.Name, sid, sessionGen, minGlobalVer)
		}
	}

	// ── L2: ScyllaDB (cache miss only) ─────────────────────────────────────
	sessionRec, err := s.sessionStore.GetSession(ctx, uid, sid)
	if err != nil || sessionRec == nil {
		s.logger.Warn("session not found during refresh",
			zap.String("userID", uid),
			zap.String("sessionID", sid),
		)
		return nil, ErrSessionNotFound
	}

	// Get user global version
	userRev, err := s.revocationStore.GetUserRevocation(ctx, uid)
	if err != nil {
		return nil, fmt.Errorf("get user revocation: %w", err)
	}
	globalVer := 0
	if userRev != nil {
		globalVer = userRev.GlobalVer
	}

	// Check revocation
	if payload.GlobalVer < globalVer {
		return nil, ErrTokenRevoked
	}

	// Verify generation counter
	if payload.Gen != sessionRec.Gen {
		if s.isWithinRefreshGrace(payload.Gen, sessionRec.Gen, sessionRec.UpdatedAt) {
			s.logger.Info("concurrent refresh within grace window (from Scylla)",
				zap.String("userID", uid),
				zap.String("sessionID", sid),
			)
			return s.mintTokensForSession(uid, payload.Email, payload.Name, sid, sessionRec.Gen, globalVer)
		}
		s.logger.Warn("replay detected: gen mismatch (from Scylla)",
			zap.String("userID", uid),
			zap.String("sessionID", sid),
		)
		go s.handleTheftDetected(uid, sid)
		return nil, ErrReplayDetected
	}

	// Atomic CAS update: bump generation
	newGen := sessionRec.Gen + 1
	ok, err := s.sessionStore.AtomicBumpGen(ctx, uid, sid, sessionRec.Gen, newGen)
	if err != nil {
		return nil, fmt.Errorf("bump session gen: %w", err)
	}
	if !ok {
		s.logger.Warn("concurrent refresh detected: gen mismatch on CAS",
			zap.String("userID", uid),
			zap.String("sessionID", sid),
		)
		// Another request rotated the session while this one was in flight.
		// Re-read the current generation and treat this as a benign duplicate
		// if the previous generation is still inside the grace window.
		latest, latestErr := s.sessionStore.GetSession(ctx, uid, sid)
		if latestErr == nil && latest != nil && s.isWithinRefreshGrace(payload.Gen, latest.Gen, latest.UpdatedAt) {
			s.cache.SetWithTTL(
				tokencache.SessionKey(sid),
				&CachedSession{Gen: latest.Gen, MinGlobalVer: globalVer, RotatedAt: latest.UpdatedAt},
				tokencache.SessionStateCost,
				tokencache.SessionStateTTL,
			)
			return s.mintTokensForSession(uid, payload.Email, payload.Name, sid, latest.Gen, globalVer)
		}
		return nil, ErrConcurrentRotation
	}

	// Warm cache with new generation
	s.cache.SetWithTTL(
		tokencache.SessionKey(sid),
		&CachedSession{Gen: newGen, MinGlobalVer: globalVer, RotatedAt: time.Now().UTC()},
		tokencache.SessionStateCost,
		tokencache.SessionStateTTL,
	)

	return s.mintTokensForSession(uid, payload.Email, payload.Name, sid, newGen, globalVer)
}

// ─── Logout ───────────────────────────────────────────────────────────────────

func (s *AuthService) Logout(ctx context.Context, refreshTokenStr string) error {
	payload, err := s.tokenMaker.VerifySessionRefreshToken(refreshTokenStr)
	if err != nil {
		if errors.Is(err, token.ErrExpiredToken) {
			return ErrTokenExpired
		}
		return ErrInvalidToken
	}

	sid := payload.SessionID.String()
	uid := payload.UserID.String()

	// Delete the session row from Scylla so the refresh token cannot be used
	// again. Cache eviction alone is not enough because refresh and validation
	// fall back to Scylla on a cache miss.
	if s.sessionStore != nil {
		if err := s.sessionStore.DeleteSession(ctx, uid, sid); err != nil {
			return fmt.Errorf("delete session: %w", err)
		}
	}

	// Delete session from cache
	s.cache.Del(tokencache.SessionKey(sid))

	return nil
}

func (s *AuthService) LogoutAllDevices(ctx context.Context, userID string) error {
	if _, err := uuid.Parse(userID); err != nil {
		return ErrInvalidToken
	}

	// Bump user global version (invalidates all tokens)
	newGv, err := s.revocationStore.BumpUserGlobalVer(ctx, userID)
	if err != nil {
		return fmt.Errorf("bump global version: %w", err)
	}

	// Warm cache with new global version
	s.cache.SetWithTTL(
		tokencache.GlobalVerKey(userID),
		newGv,
		tokencache.GlobalVerCost,
		tokencache.GlobalVerTTL,
	)

	s.logger.Info("user logged out all devices", zap.String("userID", userID), zap.Int("newGv", newGv))
	return nil
}

// ─── ValidateToken ────────────────────────────────────────────────────────────

type ValidateResult struct {
	UserID uuid.UUID
	Email  string
	Name   string
}

func (s *AuthService) GetCurrentUserProfile(ctx context.Context, userID uuid.UUID) (*tokencache.CurrentUserEntry, error) {
	if cached, ok := s.cache.Get(tokencache.CurrentUserKey(userID.String())); ok {
		if entry, ok := cached.(tokencache.CurrentUserEntry); ok {
			return &entry, nil
		}
	}

	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}

	entry := tokencache.CurrentUserEntry{
		UserID: user.ID,
		Email:  user.Email,
		Name:   user.Name,
	}
	s.cache.SetWithTTL(
		tokencache.CurrentUserKey(userID.String()),
		entry,
		tokencache.CurrentUserCost,
		tokencache.CurrentUserTTL,
	)

	return &entry, nil
}

func (s *AuthService) ValidateToken(ctx context.Context, accessTokenStr string) (*ValidateResult, error) {
	payload, err := s.tokenMaker.VerifySessionAccessToken(accessTokenStr)
	if err != nil {
		if errors.Is(err, token.ErrExpiredToken) {
			return nil, ErrTokenExpired
		}
		return nil, ErrInvalidToken
	}

	uid := payload.UserID.String()
	sid := payload.SessionID.String()

	if cached, ok := s.cache.Get(tokencache.SessionKey(sid)); ok {
		if entry, ok := cached.(*CachedSession); ok {
			if payload.Gen != entry.Gen && !s.isWithinRefreshGrace(payload.Gen, entry.Gen, entry.RotatedAt) {
				return nil, ErrTokenRevoked
			}
			if payload.GlobalVer < entry.MinGlobalVer {
				return nil, ErrTokenRevoked
			}
			return &ValidateResult{UserID: payload.UserID, Email: payload.Email, Name: payload.Name}, nil
		}
	}

	sessionRec, err := s.sessionStore.GetSession(ctx, uid, sid)
	if err != nil {
		return nil, fmt.Errorf("get session: %w", err)
	}
	if sessionRec == nil || time.Now().UTC().After(sessionRec.ExpiresAt) {
		return nil, ErrTokenRevoked
	}
	if payload.Gen != sessionRec.Gen && !s.isWithinRefreshGrace(payload.Gen, sessionRec.Gen, sessionRec.UpdatedAt) {
		return nil, ErrTokenRevoked
	}

	userRev, err := s.revocationStore.GetUserRevocation(ctx, uid)
	if err != nil {
		return nil, fmt.Errorf("get user revocation: %w", err)
	}
	currentGv := 0
	if userRev != nil {
		currentGv = userRev.GlobalVer
	}
	if payload.GlobalVer < currentGv {
		return nil, ErrTokenRevoked
	}

	s.cache.SetWithTTL(
		tokencache.SessionKey(sid),
		&CachedSession{Gen: sessionRec.Gen, MinGlobalVer: currentGv, RotatedAt: sessionRec.UpdatedAt},
		tokencache.SessionStateCost,
		tokencache.SessionStateTTL,
	)

	return &ValidateResult{
		UserID: payload.UserID,
		Email:  payload.Email,
		Name:   payload.Name,
	}, nil
}

// GetUserByID fetches user details by ID (used by GetCurrentUser endpoint)
func (s *AuthService) GetUserByID(ctx context.Context, userID uuid.UUID) (*repository.User, error) {
	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// ─── Private helpers ──────────────────────────────────────────────────────────

// CachedSession stores session state in Ristretto for fast rotation checks.
type CachedSession struct {
	Gen          int64
	MinGlobalVer int
	RotatedAt    time.Time
}

func (s *AuthService) mintSessionTokenPair(ctx context.Context, user repository.User) (accessToken, refreshToken string, err error) {
	// Create a new session with gen=1
	sessionID := uuid.NewString()
	sessionRec := scyllastore.SessionRecord{
		UserID:    user.ID,
		SessionID: sessionID,
		Gen:       1,
		DeviceFP:  "",
		ExpiresAt: time.Now().UTC().Add(s.cfg.RefreshTokenDuration),
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	if err := s.sessionStore.StoreSession(ctx, sessionRec, s.cfg.RefreshTokenDuration); err != nil {
		return "", "", fmt.Errorf("store session: %w", err)
	}

	// Get or get user global version (will be 0 if not yet created)
	userRev, err := s.revocationStore.GetUserRevocation(ctx, user.ID)
	if err != nil {
		return "", "", fmt.Errorf("get user revocation: %w", err)
	}
	globalVer := 0
	if userRev != nil {
		globalVer = userRev.GlobalVer
	}

	// Mint session-mode refresh token
	refreshStr, _, err := s.tokenMaker.CreateSessionRefreshToken(
		user.ID, user.Email, user.Name, sessionID, 1, globalVer, s.cfg.RefreshTokenDuration,
	)
	if err != nil {
		return "", "", fmt.Errorf("create session refresh token: %w", err)
	}

	// Mint session-mode access token
	accessStr, _, err := s.tokenMaker.CreateSessionAccessToken(
		user.ID, user.Email, user.Name, sessionID, 1, globalVer, s.cfg.AccessTokenDuration,
	)
	if err != nil {
		return "", "", fmt.Errorf("create session access token: %w", err)
	}

	// Cache the session state
	s.cache.SetWithTTL(
		tokencache.SessionKey(sessionID),
		&CachedSession{Gen: 1, MinGlobalVer: globalVer, RotatedAt: time.Now().UTC()},
		tokencache.SessionStateCost,
		tokencache.SessionStateTTL,
	)

	return accessStr, refreshStr, nil
}

func (s *AuthService) issueAndUpdateSessionCache(
	ctx context.Context,
	userID, email, name, sessionID string,
	currentGen int64,
	currentGv int,
) (*RefreshResult, error) {
	// Bump generation via CAS
	newGen := currentGen + 1
	ok, err := s.sessionStore.AtomicBumpGen(ctx, userID, sessionID, currentGen, newGen)
	if err != nil {
		return nil, fmt.Errorf("bump session gen: %w", err)
	}
	if !ok {
		s.logger.Warn("concurrent refresh during cache hit",
			zap.String("userID", userID),
			zap.String("sessionID", sessionID),
		)
		// Another request rotated the session while this one was in flight.
		// Re-read the current generation and treat this as a benign duplicate
		// if the previous generation is still inside the grace window.
		latest, latestErr := s.sessionStore.GetSession(ctx, userID, sessionID)
		if latestErr == nil && latest != nil && s.isWithinRefreshGrace(currentGen, latest.Gen, latest.UpdatedAt) {
			s.cache.SetWithTTL(
				tokencache.SessionKey(sessionID),
				&CachedSession{Gen: latest.Gen, MinGlobalVer: currentGv, RotatedAt: latest.UpdatedAt},
				tokencache.SessionStateCost,
				tokencache.SessionStateTTL,
			)
			return s.mintTokensForSession(userID, email, name, sessionID, latest.Gen, currentGv)
		}
		return nil, ErrConcurrentRotation
	}

	// Refresh cache
	s.cache.SetWithTTL(
		tokencache.SessionKey(sessionID),
		&CachedSession{Gen: newGen, MinGlobalVer: currentGv, RotatedAt: time.Now().UTC()},
		tokencache.SessionStateCost,
		tokencache.SessionStateTTL,
	)

	return s.mintTokensForSession(userID, email, name, sessionID, newGen, currentGv)
}

// isWithinRefreshGrace reports whether tokenGen is the generation that was just
// replaced by sessionGen and the rotation happened inside the grace window.
func (s *AuthService) isWithinRefreshGrace(tokenGen, sessionGen int64, rotatedAt time.Time) bool {
	if tokenGen != sessionGen-1 {
		return false
	}
	if rotatedAt.IsZero() {
		return false
	}
	return time.Since(rotatedAt) <= refreshGraceWindow
}

// mintTokensForSession mints a new refresh/access token pair for an existing
// session generation without bumping the generation.
func (s *AuthService) mintTokensForSession(userID, email, name, sessionID string, gen int64, globalVer int) (*RefreshResult, error) {
	refreshStr, _, err := s.tokenMaker.CreateSessionRefreshToken(
		userID, email, name, sessionID, gen, globalVer, s.cfg.RefreshTokenDuration,
	)
	if err != nil {
		return nil, fmt.Errorf("create session refresh token: %w", err)
	}

	accessStr, _, err := s.tokenMaker.CreateSessionAccessToken(
		userID, email, name, sessionID, gen, globalVer, s.cfg.AccessTokenDuration,
	)
	if err != nil {
		return nil, fmt.Errorf("create session access token: %w", err)
	}

	return &RefreshResult{AccessToken: accessStr, RefreshToken: refreshStr}, nil
}

func (s *AuthService) handleTheftDetected(userID, sessionID string) {
	// Non-negotiable: kill the session immediately on replay detection
	s.logger.Warn("TOKEN REPLAY DETECTED - KILLING SESSION",
		zap.String("userID", userID),
		zap.String("sessionID", sessionID),
	)

	// The theft counter is intentionally best-effort: concurrent replay attempts can
	// under-count, but repeated theft still eventually crosses the threshold.
	attempts := s.recordTheftAttempt(userID)
	if attempts >= tokencache.TheftThreshold && s.revocationStore != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		newGv, err := s.revocationStore.BumpUserGlobalVer(cleanupCtx, userID)
		if err != nil {
			s.logger.Error("failed to bump global version after repeated theft",
				zap.String("userID", userID),
				zap.Error(err),
			)
		} else {
			s.logger.Warn("repeated theft detected, bumping global version",
				zap.String("userID", userID),
				zap.Int("newGv", newGv),
			)
		}
		if s.cache != nil {
			s.cache.Del(tokencache.GlobalVerKey(userID))
			s.cache.Del(tokencache.TheftCounterKey(userID))
		}
	}

	// Delete session from Scylla (best effort, async cleanup)
	// Use a detached context so request cancellation does not abort cleanup.
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if s.sessionStore != nil {
		if err := s.sessionStore.DeleteSession(cleanupCtx, userID, sessionID); err != nil {
		s.logger.Error("failed to delete compromised session from DB",
			zap.String("userID", userID),
			zap.String("sessionID", sessionID),
			zap.Error(err),
		)
		}
	}

	// Evict from cache immediately (must succeed)
	if s.cache != nil {
		s.cache.Del(tokencache.SessionKey(sessionID))
	}

	// TODO: emit audit event for security team
}

func (s *AuthService) recordTheftAttempt(userID string) int {
	if s.cache == nil {
		return 0
	}

	key := tokencache.TheftCounterKey(userID)
	attempts := 1
	if cached, ok := s.cache.Get(key); ok {
		if count, ok := cached.(int); ok {
			attempts = count + 1
		}
	}

	s.cache.SetWithTTL(key, attempts, tokencache.TheftCountCost, tokencache.TheftCountTTL)
	s.cache.Wait()
	return attempts
}
