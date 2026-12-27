package entities

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

type SessionShareMode string

const (
	ShareReadOnly  SessionShareMode = "read_only"
	ShareReadWrite SessionShareMode = "read_write"
)

func (m SessionShareMode) Valid() bool {
	return m == ShareReadOnly || m == ShareReadWrite
}

// SessionShare represents a shared session link
type SessionShare struct {
	token                                   string
	sessionID                               string
	createdBy                               string
	createdAt                               time.Time
	expiresAt                               *time.Time
	Mode                                    SessionShareMode
	TeamID                                  string
	SessionOwner, SessionScope, SessionTeam string
}

// NewSessionShare creates a new SessionShare
func NewSessionShare(sessionID, createdBy string) *SessionShare {
	expiresAt := time.Now().Add(7 * 24 * time.Hour)
	return &SessionShare{
		token:     generateShareToken(),
		sessionID: sessionID,
		createdBy: createdBy,
		createdAt: time.Now(),
		expiresAt: &expiresAt,
	}
}

// NewSessionShareWithToken creates a SessionShare with a specific token (for loading from storage)
func NewSessionShareWithToken(token, sessionID, createdBy string, createdAt time.Time, expiresAt *time.Time) *SessionShare {
	return &SessionShare{
		token:     token,
		sessionID: sessionID,
		createdBy: createdBy,
		createdAt: createdAt,
		expiresAt: expiresAt,
	}
}

// Token returns the share token
func (s *SessionShare) Token() string {
	return s.token
}

// SessionID returns the session ID
func (s *SessionShare) SessionID() string {
	return s.sessionID
}

// CreatedBy returns the user who created the share
func (s *SessionShare) CreatedBy() string {
	return s.createdBy
}

// CreatedAt returns when the share was created
func (s *SessionShare) CreatedAt() time.Time {
	return s.createdAt
}

// ExpiresAt returns when the share expires (nil if no expiration)
func (s *SessionShare) ExpiresAt() *time.Time {
	return s.expiresAt
}

// SetExpiresAt sets the expiration time
func (s *SessionShare) SetExpiresAt(expiresAt *time.Time) {
	s.expiresAt = expiresAt
}

// IsExpired returns true if the share has expired
func (s *SessionShare) IsExpired() bool {
	return s.IsExpiredAt(time.Now())
}

// IsExpiredAt reports whether the share is expired at now. The expiration
// timestamp is the first invalid instant, matching execution and API tokens.
func (s *SessionShare) IsExpiredAt(now time.Time) bool {
	if s.expiresAt == nil {
		return false
	}
	return !now.Before(*s.expiresAt)
}

// generateShareToken generates a random 32-character hex token
func generateShareToken() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		// crypto/rand.Read should never fail on a properly configured system
		// If it does, it indicates a critical system issue - fail loudly
		panic("crypto/rand.Read failed: " + err.Error())
	}
	return hex.EncodeToString(bytes)
}
