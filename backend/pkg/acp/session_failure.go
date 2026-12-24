package acp

import "encoding/json"

// SessionFailureSeverity identifies a valid AIR failure record without
// discarding extension fields required by the transcript.
func SessionFailureSeverity(meta json.RawMessage) string {
	var extension struct {
		JetBrains struct {
			AIR struct {
				Version        int
				SessionFailure struct {
					ID       string
					Revision int
					Title    string
					Severity string
				}
			}
		}
	}
	if json.Unmarshal(meta, &extension) != nil || extension.JetBrains.AIR.Version != 1 {
		return ""
	}
	failure := extension.JetBrains.AIR.SessionFailure
	if failure.ID == "" || failure.Revision < 1 || failure.Title == "" {
		return ""
	}
	switch failure.Severity {
	case "warning", "error":
		return failure.Severity
	default:
		return ""
	}
}
