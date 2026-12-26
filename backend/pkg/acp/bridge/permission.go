package bridge

import (
	"encoding/json"
	"slices"
)

type pendingPermission struct {
	message jsonRPCMsg
	reply   chan json.RawMessage
}

func (b *Bridge) permissionViewsLocked() []jsonRPCMsg {
	ids := make([]int64, 0, len(b.pendingPermissions))
	for id := range b.pendingPermissions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	views := make([]jsonRPCMsg, 0, len(ids))
	for _, id := range ids {
		views = append(views, b.pendingPermissions[id].message)
	}
	return views
}

func (b *Bridge) publishPermissionsLocked() {
	views := b.permissionViewsLocked()
	for _, sub := range b.subs {
		select {
		case <-sub.permissions:
		default:
		}
		sub.permissions <- views
	}
}

func (b *Bridge) removePermission(id int64) {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	if _, exists := b.pendingPermissions[id]; exists {
		delete(b.pendingPermissions, id)
		b.publishPermissionsLocked()
	}
}

func (b *Bridge) cancelPermissions() {
	b.subsMu.Lock()
	defer b.subsMu.Unlock()
	if len(b.pendingPermissions) == 0 {
		return
	}
	for _, pending := range b.pendingPermissions {
		pending.reply <- nil
	}
	clear(b.pendingPermissions)
	b.publishPermissionsLocked()
}
