package sessionsettings

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// PersistenceURL targets the parent directly. Never send the runtime bearer
// credential to a local Manager or to a destination from a session command.
func (r *ParentRuntimeConfig) PersistenceURL(snapshot string) (string, error) {
	if r == nil || !r.Enabled || r.Endpoint == "" || r.ManagerID == "" || r.SessionID == "" || r.Generation <= 0 || r.Token == "" {
		return "", errors.New("incomplete runtime identity")
	}
	suffix := "managed-files"
	if snapshot != "" {
		if !strings.HasPrefix(snapshot, "tpl_") || strings.ContainsAny(snapshot, "/\\") {
			return "", errors.New("invalid snapshot ID")
		}
		suffix = "template-snapshots/" + url.PathEscape(snapshot)
	}
	return strings.TrimRight(r.Endpoint, "/") + "/internal/session-managers/" + url.PathEscape(r.ManagerID) + "/sessions/" + url.PathEscape(r.SessionID) + "/" + suffix + "?generation=" + strconv.FormatInt(r.Generation, 10), nil
}
