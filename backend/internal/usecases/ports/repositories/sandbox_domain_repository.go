package repositories

import (
	"context"
	"time"
)

// SandboxDomainData is the durable, policy-owned union of runtime sandbox
// observations. It is derived data; authorization is checked against the
// parent sandbox policy.
type SandboxDomainData struct {
	Allowed   []string  `json:"allowed"`
	Denied    []string  `json:"denied"`
	Ignored   []string  `json:"ignored,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SandboxDomainRepository interface {
	Get(context.Context, string) (*SandboxDomainData, error)
	MergeObserved(context.Context, string, []string, []string, time.Time) (*SandboxDomainData, error)
	ReplaceIgnored(context.Context, string, []string, time.Time) (*SandboxDomainData, error)
	Delete(context.Context, string) error
}
