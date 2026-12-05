package slackidentity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

var (
	ErrInvalidCode = errors.New("invalid or expired Slack link code")
	ErrConflict    = errors.New("Slack identity is already linked")
)

type challengeCAS interface {
	CompareAndSetSlackChallenge(context.Context, string, string, *entities.SlackIdentityChallenge, *entities.SlackMemberIdentity) error
}

// NewCode creates a copy-friendly 80-bit code. The first eight characters are
// a non-secret lookup prefix; the full code is still required for completion.
func NewCode() (display, normalized, lookup string, err error) {
	raw := make([]byte, 10)
	if _, err = rand.Read(raw); err != nil {
		return "", "", "", err
	}
	normalized = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	lookup = normalized[:8]
	groups := make([]string, 0, 4)
	for i := 0; i < len(normalized); i += 4 {
		groups = append(groups, normalized[i:i+4])
	}
	return strings.Join(groups, "-"), normalized, lookup, nil
}

func NormalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\t", "", "\n", "").Replace(strings.TrimSpace(code)))
}

func Digest(owner, workspaceID, salt, normalizedCode string) string {
	sum := sha256.Sum256([]byte(owner + "\x00" + workspaceID + "\x00" + salt + "\x00" + normalizedCode))
	return hex.EncodeToString(sum[:])
}

// Complete resolves the CCPlant owner from a Slack-side link command. Slack
// supplies workspaceID/memberID; neither value is accepted from the browser.
func Complete(ctx context.Context, repo repositories.SettingsRepository, workspaceID, memberID, code string) (string, error) {
	normalized := NormalizeCode(code)
	if len(normalized) != 16 || workspaceID == "" || memberID == "" {
		return "", ErrInvalidCode
	}
	all, err := repo.List(ctx)
	if err != nil {
		return "", fmt.Errorf("list Slack link challenges: %w", err)
	}
	lookup := normalized[:8]
	for _, settings := range all {
		challenge := settings.SlackChallenge()
		if challenge == nil || challenge.Lookup != lookup || challenge.WorkspaceID != workspaceID {
			continue
		}
		if time.Now().After(challenge.ExpiresAt) || challenge.AttemptsRemaining <= 0 {
			return "", ErrInvalidCode
		}
		provided := Digest(settings.Name(), workspaceID, challenge.Salt, normalized)
		if subtle.ConstantTimeCompare([]byte(provided), []byte(challenge.Hash)) != 1 {
			challenge.AttemptsRemaining--
			next := challenge
			if challenge.AttemptsRemaining == 0 {
				next = nil
			}
			if cas, ok := repo.(challengeCAS); ok {
				_ = cas.CompareAndSetSlackChallenge(ctx, settings.Name(), challenge.Hash, next, nil)
			} else {
				settings.SetSlackChallenge(next)
				_ = repo.Save(ctx, settings)
			}
			return "", ErrInvalidCode
		}

		identity := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: workspaceID, MemberID: memberID, Assurance: "dm_verified", VerifiedAt: time.Now().UTC()}
		if bindings, ok := repo.(repositories.SlackIdentityBindingRepository); ok {
			if err := bindings.ClaimVerifiedSlackIdentity(ctx, settings.Name(), challenge.Hash, identity); err != nil {
				return "", fmt.Errorf("%w: %v", ErrConflict, err)
			}
			return settings.Name(), nil
		}
		for _, candidate := range all {
			existing := candidate.SlackIdentity()
			if candidate.Name() != settings.Name() && existing != nil && existing.ConnectionID == "managed" && existing.WorkspaceID == workspaceID && existing.MemberID == memberID {
				return "", ErrConflict
			}
		}
		if cas, ok := repo.(challengeCAS); ok {
			if err := cas.CompareAndSetSlackChallenge(ctx, settings.Name(), challenge.Hash, nil, identity); err != nil {
				return "", ErrInvalidCode
			}
		} else {
			settings.SetSlackIdentity(identity)
			settings.SetSlackChallenge(nil)
			if err := repo.Save(ctx, settings); err != nil {
				return "", err
			}
		}
		return settings.Name(), nil
	}
	return "", ErrInvalidCode
}
