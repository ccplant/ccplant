package share

import "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"

// CleanupExpiredSharesUseCase handles expired share cleanup
type CleanupExpiredSharesUseCase struct {
	shareRepo repositories.ShareRepository
}

// NewCleanupExpiredSharesUseCase creates a new CleanupExpiredSharesUseCase
func NewCleanupExpiredSharesUseCase(shareRepo repositories.ShareRepository) *CleanupExpiredSharesUseCase {
	return &CleanupExpiredSharesUseCase{
		shareRepo: shareRepo,
	}
}

// Execute cleans up expired shares
func (uc *CleanupExpiredSharesUseCase) Execute() (int, error) {
	return uc.shareRepo.CleanupExpired()
}
