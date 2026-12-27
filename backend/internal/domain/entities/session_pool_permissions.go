package entities

import "slices"

const (
	PermissionSessionPoolList           Permission = "session_pool:list"
	PermissionSessionPoolAvailable      Permission = "session_pool:available"
	PermissionSessionPoolCapacity       Permission = "session_pool:capacity"
	PermissionSessionPoolSupplierList   Permission = "session_pool:supplier_list"
	PermissionSessionPoolBindingList    Permission = "session_pool:binding_list"
	PermissionSessionPoolUse            Permission = "session_pool:use"
	PermissionSessionPoolCreate         Permission = "session_pool:create"
	PermissionSessionPoolUpdate         Permission = "session_pool:update"
	PermissionSessionPoolDelete         Permission = "session_pool:delete"
	PermissionSessionPoolSupplierCreate Permission = "session_pool:supplier_create"
	PermissionSessionPoolSupplierUpdate Permission = "session_pool:supplier_update"
	PermissionSessionPoolSupplierDelete Permission = "session_pool:supplier_delete"
	PermissionSessionPoolBindingCreate  Permission = "session_pool:binding_create"
	PermissionSessionPoolBindingUpdate  Permission = "session_pool:binding_update"
	PermissionSessionPoolBindingDelete  Permission = "session_pool:binding_delete"
)

func SessionPoolPermissions() []Permission {
	return []Permission{PermissionSessionPoolList, PermissionSessionPoolAvailable, PermissionSessionPoolCapacity, PermissionSessionPoolSupplierList, PermissionSessionPoolBindingList, PermissionSessionPoolUse, PermissionSessionPoolCreate, PermissionSessionPoolUpdate, PermissionSessionPoolDelete, PermissionSessionPoolSupplierCreate, PermissionSessionPoolSupplierUpdate, PermissionSessionPoolSupplierDelete, PermissionSessionPoolBindingCreate, PermissionSessionPoolBindingUpdate, PermissionSessionPoolBindingDelete}
}

// Old pool routes were split between session:read and session:create.
// Ignore unknown future names in pre-v30 records.
func InheritLegacySessionPoolPermissions(input []Permission, admin bool) []Permission {
	out := slices.DeleteFunc(slices.Clone(input), func(p Permission) bool { return slices.Contains(SessionPoolPermissions(), p) })
	if admin {
		return append(out, SessionPoolPermissions()...)
	}
	if slices.Contains(input, PermissionSessionRead) {
		out = append(out, PermissionSessionPoolList, PermissionSessionPoolAvailable, PermissionSessionPoolCapacity, PermissionSessionPoolSupplierList, PermissionSessionPoolBindingList)
	}
	if slices.Contains(input, PermissionSessionCreate) {
		out = append(out, PermissionSessionPoolUse, PermissionSessionPoolCreate, PermissionSessionPoolUpdate, PermissionSessionPoolDelete, PermissionSessionPoolSupplierCreate, PermissionSessionPoolSupplierUpdate, PermissionSessionPoolSupplierDelete, PermissionSessionPoolBindingCreate, PermissionSessionPoolBindingUpdate, PermissionSessionPoolBindingDelete)
	}
	return out
}

func (u *User) refreshPoolDefaults() {
	u.poolDefaults = nil
	u.sessionDefaults = nil
	if u.namedAPIToken {
		return
	}
	u.sessionDefaults = InheritLegacySessionPermissions(u.permissions, false)
	u.poolDefaults = InheritLegacySessionPoolPermissions(u.permissions, false)
}
