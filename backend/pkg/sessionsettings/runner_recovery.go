package sessionsettings

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// RunnerRecovery is the part of an accepted allocation kept on its volume.
// It cannot authorize runtime operations or recover settings on its own. The
// parent also requires the current runner credential, held outside the PVC.
// Never include this proof in StockMetadata or a checkpoint.
type RunnerRecovery struct {
	AllocationID string `json:"allocation_id"`
	SessionID    string `json:"session_id"`
	ManagerID    string `json:"manager_id"`
	RunnerID     string `json:"runner_id"`
	Generation   int64  `json:"generation"`
	Proof        string `json:"proof"`
}

func (r *RunnerRecovery) Sign(runtimeToken string) {
	r.Proof = ""
	if runtimeToken == "" || r.AllocationID == "" || r.SessionID == "" || r.ManagerID == "" || r.RunnerID == "" || r.Generation <= 0 {
		return
	}
	mac := hmac.New(sha256.New, []byte(runtimeToken))
	_, _ = fmt.Fprintf(mac, "ccplant/runner-recovery/v1/%q/%q/%q/%q/%d", r.AllocationID, r.SessionID, r.ManagerID, r.RunnerID, r.Generation)
	r.Proof = hex.EncodeToString(mac.Sum(nil))
}

func (r RunnerRecovery) Valid(runtimeToken string) bool {
	proof := r.Proof
	r.Sign(runtimeToken)
	return r.Proof != "" && hmac.Equal([]byte(proof), []byte(r.Proof))
}
