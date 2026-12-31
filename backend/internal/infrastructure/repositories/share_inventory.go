package repositories

import "time"

type shareInventory struct {
	unexpired, permanent, expired, current int
}

// inspectShares counts before cleanup in the same pass. An expired row may
// coexist with its replacement, but only indexed rows can grant access.
func inspectShares(data *shareDataJSON, now time.Time) ([]string, shareInventory, bool) {
	var toDelete []string
	var counts shareInventory
	valid := data.Shares != nil && data.SessionToToken != nil
	indexed := 0
	for token, row := range data.Shares {
		if row == nil {
			valid = false
			continue
		}
		expired := row.ExpiresAt != nil && !now.Before(*row.ExpiresAt)
		if expired {
			toDelete = append(toDelete, token)
		}
		active := data.SessionToToken[row.SessionID]
		if token == "" || row.Token != token || row.SessionID == "" || active == "" {
			valid = false
		} else if active == token {
			indexed++
		} else if !expired {
			valid = false
		}
		switch {
		case row.Mode.Valid():
			counts.current++
		case row.Mode != "":
			valid = false
		case expired:
			counts.expired++
		case row.ExpiresAt == nil:
			counts.permanent++
		default:
			counts.unexpired++
		}
	}
	return toDelete, counts, valid && indexed == len(data.SessionToToken)
}
