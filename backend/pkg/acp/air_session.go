package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	fileChangeReportCapability       = "agentFileChangeReport"
	nativeSubagentSessionsCapability = "nativeSubagentSessions"
	backgroundSubagentsCapability    = "backgroundSubagents"
)

type airPayload struct {
	Version      int      `json:"version"`
	Capabilities []string `json:"capabilities"`
}

func agentSupportsAIR(snapshot NegotiatedCapabilities, capability string) bool {
	var meta struct {
		AIR airPayload `json:"air"`
	}
	return json.Unmarshal(snapshot.Meta["jetbrains"], &meta) == nil &&
		meta.AIR.Version == 1 && slices.Contains(meta.AIR.Capabilities, capability)
}

type FileChangeReport struct {
	Version          int      `json:"version"`
	RequestID        string   `json:"requestId"`
	Status           string   `json:"status"`
	Paths            []string `json:"paths"`
	DeclaredComplete bool     `json:"declaredComplete"`
	Truncated        bool     `json:"truncated"`
	Reason           string   `json:"reason,omitempty"`
}

func fileChangeRequest(id string) map[string]any {
	return map[string]any{"jetbrains": map[string]any{"air": map[string]any{
		"version": 1, "agentFileChangeReportRequest": map[string]any{"version": 1, "requestId": id},
	}}}
}

func (c *Client) consumeFileChangeReport(update *SessionUpdate) {
	// Only the locally validated field may leave the ACP client.
	update.FileChanges = nil
	// Strip the wire report without discarding other metadata on the update.
	var outer, jetbrains, air map[string]json.RawMessage
	if json.Unmarshal(update.Meta, &outer) != nil ||
		json.Unmarshal(outer["jetbrains"], &jetbrains) != nil ||
		json.Unmarshal(jetbrains["air"], &air) != nil {
		return
	}
	wireReport, ok := air[fileChangeReportCapability]
	if !ok {
		return
	}
	delete(air, fileChangeReportCapability)
	jetbrains["air"], _ = json.Marshal(air)
	outer["jetbrains"], _ = json.Marshal(jetbrains)
	update.Meta, _ = json.Marshal(outer)

	var report FileChangeReport
	if string(air["version"]) != "1" || len(wireReport) > 256*1024 ||
		json.Unmarshal(wireReport, &report) != nil || report.Version != 1 ||
		(report.Status != "reported" && report.Status != "unavailable") {
		return
	}
	c.mu.Lock()
	_, requested := c.fileChangeRequests[report.RequestID]
	if requested && update.SourceSessionId == c.sessionId {
		delete(c.fileChangeRequests, report.RequestID)
	} else {
		requested = false
	}
	c.mu.Unlock()
	if !requested {
		return
	}

	paths := make([]string, 0)
	seen := make(map[string]bool)
	for _, path := range report.Paths {
		if report.Status != "reported" || len(paths) >= 1024 {
			report.Truncated = true
			break
		}
		relative, ok := c.reportPath(update.SourceSessionId, path)
		if !ok {
			report.Truncated = true
			continue
		}
		if !seen[relative] {
			seen[relative] = true
			paths = append(paths, relative)
		}
	}
	switch report.Reason {
	case "cancelled", "timeout", "invalidOutput", "notReported", "providerError":
	default:
		report.Reason = ""
	}
	report.Paths = paths
	report.DeclaredComplete = report.DeclaredComplete && !report.Truncated
	update.FileChanges = &report
}

func (c *Client) reportPath(sessionID, path string) (string, bool) {
	if len(path) > 4096 || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return "", false
	}
	root, relative, err := c.filesystemTarget(sessionID, path)
	if err != nil {
		return "", false
	}
	defer root.Close()
	if relative == "." {
		return "", false
	}
	// Deleted files may be absent. Check their existing ancestors as well
	// so an absent target beneath a symlink cannot pass the workspace check.
	for candidate := relative; candidate != "."; candidate = filepath.Dir(candidate) {
		if _, err := root.Stat(candidate); err == nil {
			return filepath.ToSlash(relative), true
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		if _, err := root.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
			return "", false
		}
	}
	return filepath.ToSlash(relative), true
}

func (c *Client) requestFileChanges(params *PromptParams) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionId != params.SessionId || !agentSupportsAIR(c.negotiated, fileChangeReportCapability) ||
		!c.clientCapabilities.supportsAIR(fileChangeReportCapability) {
		return func() {}
	}
	id := uuid.NewString()
	if c.fileChangeRequests == nil {
		c.fileChangeRequests = make(map[string]struct{})
	}
	c.fileChangeRequests[id] = struct{}{}
	params.Meta = fileChangeRequest(id)
	return func() {
		c.mu.Lock()
		delete(c.fileChangeRequests, id)
		c.mu.Unlock()
	}
}

type KnownModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *Client) loadKnownModels(ctx context.Context) []KnownModel {
	c.mu.RLock()
	supported := c.clientCapabilities.Meta["jetbrains"] != nil && agentSupportsAIR(c.negotiated, "knownModels")
	c.mu.RUnlock()
	if !supported {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := c.rpc.Call(ctx, "_providers/models", struct{}{})
	if err != nil {
		return nil
	}
	var result struct {
		KnownModels []KnownModel `json:"knownModels"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	return slices.DeleteFunc(result.KnownModels, func(model KnownModel) bool {
		return model.ID == "" || model.Name == ""
	})
}

// Refresh the catalog on every new or resumed adapter session.
func (c *Client) refreshKnownModels(ctx context.Context, sessionID string) {
	models := c.loadKnownModels(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionId == sessionID {
		c.sessionInfo.KnownModels = models
	}
}
