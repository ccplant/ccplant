package entities

import "slices"

const (
	PermissionNotificationSubscribe         Permission = "notification:subscribe"
	PermissionNotificationListSubscriptions Permission = "notification:list_subscriptions"
	PermissionNotificationUnsubscribe       Permission = "notification:unsubscribe"
	PermissionNotificationWebhook           Permission = "notification:webhook"
	PermissionNotificationHistory           Permission = "notification:history"
	PermissionNotificationSend              Permission = "notification:send"
	PermissionNotificationConfigure         Permission = "notification:configure"
	PermissionNotificationMarkRead          Permission = "notification:mark_read"
)

func NotificationPermissions() []Permission {
	return []Permission{PermissionNotificationSubscribe, PermissionNotificationListSubscriptions, PermissionNotificationUnsubscribe, PermissionNotificationWebhook, PermissionNotificationHistory, PermissionNotificationSend, PermissionNotificationConfigure, PermissionNotificationMarkRead}
}

// v38 introduced mark_read. No legacy named token could perform it.
func InheritLegacyNotificationPermissions(input []Permission, admin bool) []Permission {
	ops := NotificationPermissions()
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(ops, p) })
	if admin || slices.Contains(input, PermissionSessionRead) {
		out = append(out, ops[:6]...)
	}
	if admin || slices.Contains(input, PermissionSettingsWrite) {
		out = append(out, PermissionNotificationConfigure)
	}
	return out
}
func (u *User) refreshNotificationDefaults() {
	u.notificationDefaults = nil
	if u.namedAPIToken {
		return
	}
	if u.IsAdmin() || slices.Contains(u.permissions, PermissionSessionRead) {
		u.notificationDefaults = append(u.notificationDefaults, NotificationPermissions()[:6]...)
		u.notificationDefaults = append(u.notificationDefaults, PermissionNotificationMarkRead)
	}
	if u.IsAdmin() || u.HasPermission(PermissionSettingsWrite) {
		u.notificationDefaults = append(u.notificationDefaults, PermissionNotificationConfigure)
	}
}
