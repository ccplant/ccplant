package entities

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// UserID represents a unique user identifier
type UserID string

// UserType represents the type of user authentication
type UserType string

const (
	UserTypeAPIKey         UserType = "api_key"
	UserTypeGitHub         UserType = "github"
	UserTypeRegular        UserType = "regular"
	UserTypeAdmin          UserType = "admin"
	UserTypeServiceAccount UserType = "service_account"
)

// Permission represents a user permission
type Permission string

const (
	PermissionSessionCreate Permission = "session:create"
	PermissionSessionRead   Permission = "session:read"
	PermissionSessionUpdate Permission = "session:update"
	PermissionSessionDelete Permission = "session:delete"
	PermissionAdmin         Permission = "admin"
)

// UserStatus represents the status of a user
type UserStatus string

const (
	UserStatusActive    UserStatus = "active"
	UserStatusInactive  UserStatus = "inactive"
	UserStatusSuspended UserStatus = "suspended"
)

var ErrInvalidUserStatusTransition = errors.New("invalid user status transition")

// Role represents a user role
type Role string

const (
	RoleAdmin     Role = "admin"
	RoleUser      Role = "user"
	RoleMember    Role = "member"
	RoleDeveloper Role = "developer"
	RoleReadOnly  Role = "readonly"
)

// User represents a user domain entity
type User struct {
	githubDefaults       []Permission
	namedAPIToken        bool
	profileDefaults      []Permission
	storageDefaults      []Permission
	settingsDefaults     []Permission
	userFileDefaults     []Permission
	shareDefaults        []Permission
	oneTimeDefaults      []Permission
	runnerDefaults       []Permission
	notificationDefaults []Permission
	membershipDefaults   []Permission
	sessionDefaults      []Permission
	poolDefaults         []Permission
	codexDefaults        []Permission
	antigravityDefaults  []Permission
	id                   UserID
	userType             UserType
	username             string
	email                *string
	displayName          *string
	avatarURL            *string
	status               UserStatus
	roles                []Role
	permissions          []Permission
	envFile              string
	createdAt            time.Time
	lastUsedAt           *time.Time
	githubInfo           *GitHubUserInfo
	teamID               string // For service accounts only
	resolvedTeamIDs      []string
	teamsResolved        bool
}

// Clone returns a request-local copy. Authentication services may cache User
// pointers, so middleware must clone before applying session-scoped grants.
func (u *User) Clone() *User {
	if u == nil {
		return nil
	}
	copy := *u
	copy.roles = append([]Role(nil), u.roles...)
	copy.permissions = append([]Permission(nil), u.permissions...)
	copy.resolvedTeamIDs = append([]string(nil), u.resolvedTeamIDs...)
	return &copy
}

// SetResolvedTeamIDs stores canonical ccplant team IDs resolved from external
// memberships. Calling it with an empty slice intentionally suppresses the
// legacy organization/team fallback.
func (u *User) SetResolvedTeamIDs(teamIDs []string) {
	u.resolvedTeamIDs = append([]string(nil), teamIDs...)
	u.teamsResolved = true
}

// ResolvedTeamIDs returns canonical ccplant team IDs and whether resolution
// was explicitly performed.
func (u *User) ResolvedTeamIDs() ([]string, bool) {
	return append([]string(nil), u.resolvedTeamIDs...), u.teamsResolved
}

// ClearResolvedTeamIDs restores the fallback to provider memberships.
func (u *User) ClearResolvedTeamIDs() {
	u.resolvedTeamIDs = nil
	u.teamsResolved = false
}

// GitHubUserInfo contains GitHub-specific user information
type GitHubUserInfo struct {
	login         string
	id            int64
	name          string
	email         string
	avatarURL     string
	company       string
	location      string
	organizations []GitHubOrganization
	teams         []GitHubTeamMembership
}

// Login returns the GitHub login
func (g *GitHubUserInfo) Login() string {
	return g.login
}

// ID returns the GitHub ID
func (g *GitHubUserInfo) ID() int64 {
	return g.id
}

// Name returns the GitHub name
func (g *GitHubUserInfo) Name() string {
	return g.name
}

// Email returns the GitHub email
func (g *GitHubUserInfo) Email() string {
	return g.email
}

// AvatarURL returns the GitHub avatar URL
func (g *GitHubUserInfo) AvatarURL() string {
	return g.avatarURL
}

// Company returns the GitHub company
func (g *GitHubUserInfo) Company() string {
	return g.company
}

// Location returns the GitHub location
func (g *GitHubUserInfo) Location() string {
	return g.location
}

// Organizations returns the GitHub organizations
func (g *GitHubUserInfo) Organizations() []GitHubOrganization {
	orgs := make([]GitHubOrganization, len(g.organizations))
	copy(orgs, g.organizations)
	return orgs
}

// Teams returns the GitHub teams
func (g *GitHubUserInfo) Teams() []GitHubTeamMembership {
	teams := make([]GitHubTeamMembership, len(g.teams))
	copy(teams, g.teams)
	return teams
}

// NewGitHubUserInfo creates a new GitHubUserInfo
func NewGitHubUserInfo(id int64, login, name, email, avatarURL, company, location string) *GitHubUserInfo {
	return &GitHubUserInfo{
		id:        id,
		login:     login,
		name:      name,
		email:     email,
		avatarURL: avatarURL,
		company:   company,
		location:  location,
	}
}

// GitHubOrganization represents a GitHub organization
type GitHubOrganization struct {
	Login string
	ID    int64
}

// GitHubTeamMembership represents GitHub team membership
type GitHubTeamMembership struct {
	ConnectionID string
	Organization string
	TeamSlug     string
	TeamName     string
	Role         string
}

// NewUser creates a new user
func NewUser(id UserID, userType UserType, username string) *User {
	now := time.Now()
	user := &User{
		id:          id,
		userType:    userType,
		username:    username,
		status:      UserStatusActive,
		roles:       []Role{RoleUser},
		permissions: append([]Permission{PermissionSessionCreate, PermissionSessionRead}, DefaultInteractiveResourcePermissions()...),
		createdAt:   now,
		lastUsedAt:  &now,
	}
	user.refreshGitHubDefaults()
	user.refreshProfileDefaults()
	user.refreshStorageDefaults()
	user.refreshShareDefaults()
	user.refreshOneTimeDefaults()
	user.refreshMembershipDefaults()
	user.refreshRunnerDefaults()
	user.refreshPoolDefaults()
	user.refreshSessionDefaults()
	user.refreshCodexDefaults()
	user.refreshAntigravityDefaults()
	user.refreshSettingsDefaults()
	user.refreshUserFileDefaults()
	return user
}

// NewGitHubUser creates a new GitHub user
func NewGitHubUser(id UserID, username, email string, githubInfo *GitHubUserInfo) *User {
	now := time.Now()
	user := &User{
		id:          id,
		userType:    UserTypeGitHub,
		username:    username,
		email:       &email,
		status:      UserStatusActive,
		roles:       []Role{RoleUser},
		permissions: append([]Permission{PermissionSessionCreate, PermissionSessionRead}, DefaultInteractiveResourcePermissions()...),
		createdAt:   now,
		lastUsedAt:  &now,
		githubInfo:  githubInfo,
	}
	user.refreshGitHubDefaults()
	user.refreshProfileDefaults()
	user.refreshStorageDefaults()
	user.refreshShareDefaults()
	user.refreshOneTimeDefaults()
	user.refreshMembershipDefaults()
	user.refreshRunnerDefaults()
	user.refreshPoolDefaults()
	user.refreshSessionDefaults()
	user.refreshCodexDefaults()
	user.refreshAntigravityDefaults()
	user.refreshSettingsDefaults()
	user.refreshUserFileDefaults()
	return user
}

// NewParentProxyUser intentionally skips every interactive role expansion.
func NewParentProxyUser(id UserID, team string, op Permission) *User {
	if id == "" || op != PermissionSessionResume && op != PermissionSessionTerminate {
		return nil
	}
	return &User{id: id, userType: UserTypeServiceAccount, username: string(id), status: UserStatusActive, roles: []Role{RoleUser}, teamID: team, namedAPIToken: true, permissions: []Permission{op}}
}

// NewServiceAccountUser creates a new service account user
func NewServiceAccountUser(id UserID, teamID string, permissions []Permission) *User {
	now := time.Now()
	user := &User{
		id:          id,
		userType:    UserTypeServiceAccount,
		username:    string(id),
		status:      UserStatusActive,
		roles:       []Role{RoleUser},
		permissions: slices.Clone(permissions),
		createdAt:   now,
		lastUsedAt:  &now,
		teamID:      teamID,
	}
	user.refreshGitHubDefaults()
	user.refreshProfileDefaults()
	user.refreshStorageDefaults()
	user.refreshShareDefaults()
	user.refreshOneTimeDefaults()
	user.refreshMembershipDefaults()
	user.refreshRunnerDefaults()
	user.refreshPoolDefaults()
	user.refreshSessionDefaults()
	user.refreshCodexDefaults()
	user.refreshAntigravityDefaults()
	user.refreshSettingsDefaults()
	user.refreshUserFileDefaults()
	return user
}

// ID returns the user ID
func (u *User) ID() UserID {
	return u.id
}

// UserType returns the user type
func (u *User) UserType() UserType {
	return u.userType
}

// Type returns the user type (alias for UserType)
func (u *User) Type() UserType {
	return u.userType
}

// Username returns the username
func (u *User) Username() string {
	return u.username
}

// Email returns the user email
func (u *User) Email() *string {
	return u.email
}

// DisplayName returns the user display name
func (u *User) DisplayName() *string {
	return u.displayName
}

// AvatarURL returns the user avatar URL
func (u *User) AvatarURL() *string {
	return u.avatarURL
}

// Roles returns the user roles
func (u *User) Roles() []Role {
	roles := make([]Role, len(u.roles))
	copy(roles, u.roles)
	return roles
}

// Permissions returns a copy of user permissions
func (u *User) Permissions() []Permission {
	permissions := make([]Permission, len(u.permissions))
	copy(permissions, u.permissions)
	return permissions
}

// EnvFile returns the environment file path
func (u *User) EnvFile() string {
	return u.envFile
}

// CreatedAt returns when the user was created
func (u *User) CreatedAt() time.Time {
	return u.createdAt
}

// LastUsedAt returns when the user was last used
func (u *User) LastUsedAt() *time.Time {
	return u.lastUsedAt
}

// Status returns the user status
func (u *User) Status() UserStatus {
	return u.status
}

// IsActive returns true if the user is active
func (u *User) IsActive() bool {
	return u.status == UserStatusActive
}

// GitHubInfo returns GitHub-specific information
func (u *User) GitHubInfo() *GitHubUserInfo {
	return u.githubInfo
}

// TeamID returns the team ID for service accounts
func (u *User) TeamID() string {
	return u.teamID
}

// SetEmail sets the user email
func (u *User) SetEmail(email string) {
	u.email = &email
}

// SetRoles sets the user roles
func (u *User) SetRoles(roles []Role) error {
	validRoles := []Role{RoleAdmin, RoleUser, RoleMember, RoleDeveloper, RoleReadOnly}
	for _, role := range roles {
		valid := false
		for _, validRole := range validRoles {
			if role == validRole {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("invalid role: %s", role)
		}
	}
	u.roles = make([]Role, len(roles))
	copy(u.roles, roles)
	u.refreshGitHubDefaults()
	return nil
}

// SetPermissions sets the user permissions
func (u *User) SetPermissions(permissions []Permission) {
	u.permissions = make([]Permission, len(permissions))
	copy(u.permissions, permissions)
	u.refreshGitHubDefaults()
	u.refreshProfileDefaults()
	u.refreshStorageDefaults()
	u.refreshShareDefaults()
	u.refreshOneTimeDefaults()
	u.refreshMembershipDefaults()
	u.refreshRunnerDefaults()
	u.refreshPoolDefaults()
	u.refreshSessionDefaults()
	u.refreshCodexDefaults()
	u.refreshAntigravityDefaults()
	u.refreshSettingsDefaults()
	u.refreshUserFileDefaults()
}

// AddPermission adds a permission to the user
func (u *User) AddPermission(permission Permission) {
	// Check if permission already exists
	for _, p := range u.permissions {
		if p == permission {
			return
		}
	}
	u.permissions = append(u.permissions, permission)
	u.refreshGitHubDefaults()
	u.refreshProfileDefaults()
	u.refreshStorageDefaults()
	u.refreshShareDefaults()
	u.refreshOneTimeDefaults()
	u.refreshMembershipDefaults()
	u.refreshRunnerDefaults()
	u.refreshPoolDefaults()
	u.refreshSessionDefaults()
	u.refreshCodexDefaults()
	u.refreshAntigravityDefaults()
	u.refreshSettingsDefaults()
	u.refreshUserFileDefaults()
}

// RemovePermission removes a permission from the user
func (u *User) RemovePermission(permission Permission) {
	for i, p := range u.permissions {
		if p == permission {
			u.permissions = append(u.permissions[:i], u.permissions[i+1:]...)
			u.refreshGitHubDefaults()
			u.refreshProfileDefaults()
			u.refreshStorageDefaults()
			u.refreshShareDefaults()
			u.refreshOneTimeDefaults()
			u.refreshMembershipDefaults()
			u.refreshRunnerDefaults()
			u.refreshPoolDefaults()
			u.refreshSessionDefaults()
			u.refreshCodexDefaults()
			u.refreshAntigravityDefaults()
			u.refreshSettingsDefaults()
			u.refreshUserFileDefaults()
			return
		}
	}
}

// SetEnvFile sets the environment file path
func (u *User) SetEnvFile(envFile string) {
	u.envFile = envFile
}

// UpdateLastUsed updates the last used timestamp
func (u *User) UpdateLastUsed() {
	now := time.Now()
	u.lastUsedAt = &now
}

// Deactivate deactivates the user
func (u *User) Deactivate() {
	u.status = UserStatusInactive
}

// Suspend temporarily disables the user. Only active users can be suspended.
func (u *User) Suspend() error {
	if u.status != UserStatusActive {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidUserStatusTransition, u.status, UserStatusSuspended)
	}
	u.status = UserStatusSuspended
	return nil
}

// Activate restores a suspended user. Inactive users are deliberately not
// restorable: deactivation is the terminal administrative transition.
func (u *User) Activate() error {
	if u.status != UserStatusSuspended {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidUserStatusTransition, u.status, UserStatusActive)
	}
	u.status = UserStatusActive
	return nil
}

// HasPermission checks if the user has a specific permission
func (u *User) HasPermission(permission Permission) bool {
	if slices.Contains(SlackBotPermissions(), permission) || slices.Contains(WebhookPermissions(), permission) || slices.Contains(SchedulePermissions(), permission) {
		return !u.namedAPIToken || slices.Contains(u.permissions, permission)
	}
	if slices.Contains(NotificationPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || !u.namedAPIToken && slices.Contains(u.notificationDefaults, permission)
	}
	if slices.Contains(RunnerPermissions(), permission) {
		if permission != PermissionRunnerLogs && (u.UserType() == UserTypeServiceAccount || !u.IsAdmin() && !slices.Contains(u.permissions, PermissionAdmin)) {
			return false
		}
		return slices.Contains(u.permissions, permission) || !u.namedAPIToken && (u.IsAdmin() || slices.Contains(u.runnerDefaults, permission))
	}
	if slices.Contains(SystemSettingsPermissions(), permission) {
		admin := u.IsAdmin() || slices.Contains(u.permissions, PermissionAdmin)
		return admin && (!u.namedAPIToken || slices.Contains(u.permissions, permission))
	}
	if slices.Contains(MemoryPermissions(), permission) {
		return slices.Contains(u.permissions, permission)
	}
	if IsSessionOperation(permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && (u.IsAdmin() || slices.Contains(u.sessionDefaults, permission)))
	}
	if slices.Contains(SessionPoolPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && (u.IsAdmin() || slices.Contains(u.poolDefaults, permission)))
	}
	if slices.Contains(APITokenPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && slices.Contains(InheritLegacyAPITokenPermissions(u.permissions, u.IsAdmin()), permission))
	}
	if slices.Contains(LocalUserPermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission)
	}
	if slices.Contains(SharePermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.shareDefaults, permission)
	}
	if slices.Contains(AuditPermissions(), permission) {
		return u.CanAdministerAudit() && (!u.namedAPIToken || slices.Contains(u.permissions, permission))
	}
	if slices.Contains(SessionManagerPermissions(), permission) {
		if permission == PermissionSessionManagerAvailable && !u.namedAPIToken {
			return u.HasPermission(PermissionSettingsList)
		}
		if permission == PermissionSessionManagerAdminLogs && !u.IsAdmin() && !slices.Contains(u.permissions, PermissionAdmin) {
			return false
		}
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && slices.Contains(InheritLegacySessionManagerPermissions(u.permissions, u.IsAdmin()), permission))
	}
	if slices.Contains(AddonPermissions(), permission) {
		if slices.Contains(SystemAddonPermissions(), permission) && !u.IsAdmin() && !slices.Contains(u.permissions, PermissionAdmin) {
			return false
		}
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && slices.Contains(InheritLegacyAddonPermissions(u.permissions, u.IsAdmin()), permission))
	}
	if slices.Contains(CodexPermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.codexDefaults, permission)
	}
	if slices.Contains(AntigravityPermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.antigravityDefaults, permission)
	}
	if slices.Contains(MembershipPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && (u.IsAdmin() || slices.Contains(u.membershipDefaults, permission)))
	}
	if slices.Contains(TeamPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && slices.Contains(InheritLegacyTeamPermissions(u.permissions, u.IsAdmin()), permission))
	}
	if slices.Contains(SettingsPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && (u.IsAdmin() || slices.Contains(u.settingsDefaults, permission)))
	}
	if slices.Contains(UserFilePermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.userFileDefaults, permission)
	}
	if slices.Contains(StoragePermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.storageDefaults, permission)
	}
	if slices.Contains(SlackIdentityPermissions(), permission) || slices.Contains(SandboxPolicyPermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission)
	}
	if slices.Contains(SettingsSecretPermissions(), permission) {
		if u.namedAPIToken {
			return slices.Contains(u.permissions, permission)
		}
		return slices.Contains(InheritLegacySettingsSecretPermissions(u.permissions, u.IsAdmin()), permission)
	}
	if slices.Contains(CredentialPermissions(), permission) {
		return slices.Contains(u.CredentialPermissions(), permission)
	}
	if slices.Contains(OneTimeSecretPermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.oneTimeDefaults, permission)
	}
	if slices.Contains(SessionSecretPermissions(), permission) {
		return slices.Contains(u.permissions, permission) || (!u.namedAPIToken && slices.Contains(InheritLegacySessionSecretPermissions(u.permissions, u.IsAdmin()), permission))
	}
	if slices.Contains(SandboxDomainPermissions(), permission) {
		return slices.Contains(u.SandboxDomainPermissions(), permission)
	}
	if legacy := GoogleConnectionLegacyPermission(permission); legacy != "" {
		if legacy == PermissionAdmin && !u.CanAdministerGoogleConnections() {
			return false
		}
		return slices.Contains(u.GoogleConnectionPermissions(), permission)
	}
	if legacy := GitHubConnectionLegacyPermission(permission); legacy != "" {
		if legacy == PermissionAdmin && !u.CanAdministerGitHubConnections() {
			return false
		}
		return slices.Contains(u.GitHubConnectionPermissions(), permission)
	}
	if slices.Contains(WorkspacePermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission)
	}
	if permission == PermissionSlackPostingConfigure || slices.Contains(ProfilePermissions(), permission) {
		return (!u.namedAPIToken && u.IsAdmin()) || slices.Contains(u.permissions, permission) || slices.Contains(u.profileDefaults, permission)
	}
	if permission == PermissionPersonalAPIKeyRevoke {
		return u.UserType() != UserTypeServiceAccount && (u.IsAdmin() || slices.Contains(u.permissions, permission))
	}
	if permission == PermissionPersonalAPIKeyRead || permission == PermissionPersonalAPIKeyIssue {
		return u.UserType() != UserTypeServiceAccount && (u.IsAdmin() ||
			slices.Contains(u.permissions, permission) ||
			(!u.namedAPIToken && slices.Contains(u.permissions, PermissionSessionRead)))
	}
	target := authzscope.PermissionScope(string(permission))
	if u.IsAdmin() {
		return authzscope.Allows(target, target)
	}
	for _, granted := range u.permissions {
		if granted == "*" {
			return authzscope.Allows(target, target)
		}
		if authzscope.Allows(target, authzscope.PermissionScope(string(granted))) {
			return true
		}
	}
	return false
}

// HasAnyPermission checks if the user has any of the specified permissions
func (u *User) HasAnyPermission(permissions ...Permission) bool {
	for _, permission := range permissions {
		if u.HasPermission(permission) {
			return true
		}
	}
	return false
}

// IsAdmin returns true if the user is an admin
func (u *User) IsAdmin() bool {
	for _, role := range u.roles {
		if authzscope.Allows(authzscope.RoleScope(string(RoleAdmin)), authzscope.RoleScope(string(role))) {
			return true
		}
	}
	return false
}

// CanAccessSession checks if the user can access a specific session
func (u *User) CanAccessSession(sessionUserID UserID) bool {
	// Admin can access all sessions
	if u.IsAdmin() {
		return true
	}

	// Users can only access their own sessions
	return u.OwnsResource(sessionUserID)
}

// IsMemberOfTeam checks if the user is a member of the specified team
// teamID must be in the format "org/team-slug" (slash-separated)
func (u *User) IsMemberOfTeam(teamID string) bool {
	target := authzscope.TeamScope(teamID)
	// Service accounts are associated with a specific team via teamID field
	if u.userType == UserTypeServiceAccount {
		return authzscope.Allows(target, authzscope.TeamScope(u.teamID))
	}
	if u.teamsResolved {
		for _, resolvedTeamID := range u.resolvedTeamIDs {
			if authzscope.Allows(target, authzscope.TeamScope(resolvedTeamID)) {
				return true
			}
		}
		return false
	}

	if u.githubInfo == nil {
		return false
	}

	for _, team := range u.githubInfo.Teams() {
		fullTeamID := fmt.Sprintf("%s/%s", team.Organization, team.TeamSlug)
		if authzscope.Allows(target, authzscope.TeamScope(fullTeamID)) {
			return true
		}
	}
	return false
}

// CanAccessResource checks if the user can access a resource based on its scope
// For team-scoped resources, admin or any team member can access
// For user-scoped resources, only the owner can access (admin privileges do not apply)
func (u *User) CanAccessResource(ownerUserID UserID, scope string, teamID string) bool {
	switch ResourceScope(scope) {
	case ScopeTeam:
		return u.CanAccessTeam(teamID)
	case ScopeUser, "":
		return u.OwnsResource(ownerUserID)
	default:
		return false
	}
}

// UpdateGitHubInfo updates GitHub-specific information
func (u *User) UpdateGitHubInfo(githubInfo *GitHubUserInfo) error {
	if u.userType != UserTypeGitHub {
		return errors.New("cannot update GitHub info for non-GitHub user")
	}
	u.githubInfo = githubInfo
	return nil
}

// SetGitHubInfo sets GitHub information for the user
func (u *User) SetGitHubInfo(info *GitHubUserInfo, teams []GitHubTeamMembership) {
	u.githubInfo = info
	if info != nil {
		u.githubInfo.teams = teams
	}
}

// GetDisplayName returns a display-friendly name
func (u *User) GetDisplayName() string {
	if u.githubInfo != nil && u.githubInfo.Name() != "" {
		return u.githubInfo.Name()
	}
	if u.username != "" {
		return u.username
	}
	return string(u.id)
}

// Validate ensures the user is in a valid state
func (u *User) Validate() error {
	if u.id == "" {
		return errors.New("user ID cannot be empty")
	}

	if u.username == "" {
		return errors.New("username cannot be empty")
	}

	if u.userType == "" {
		return errors.New("user type cannot be empty")
	}

	// Validate user type
	validTypes := []UserType{UserTypeAPIKey, UserTypeGitHub, UserTypeServiceAccount}
	typeValid := false
	for _, validType := range validTypes {
		if u.userType == validType {
			typeValid = true
			break
		}
	}
	if !typeValid {
		return fmt.Errorf("invalid user type: %s", u.userType)
	}

	// Validate roles
	validRoles := []Role{RoleAdmin, RoleUser, RoleMember, RoleDeveloper, RoleReadOnly}
	for _, role := range u.roles {
		roleValid := false
		for _, validRole := range validRoles {
			if role == validRole {
				roleValid = true
				break
			}
		}
		if !roleValid {
			return fmt.Errorf("invalid role: %s", role)
		}
	}

	// Validate email format if provided
	if u.email != nil && !strings.Contains(*u.email, "@") {
		return fmt.Errorf("invalid email format: %s", *u.email)
	}

	if u.createdAt.IsZero() {
		return errors.New("created at time cannot be zero")
	}

	return nil
}

// OwnsResource checks a personal scope against the authenticated user's scope.
func (u *User) OwnsResource(ownerID UserID) bool {
	return u != nil && authzscope.Allows(authzscope.UserScope(string(ownerID)), authzscope.UserScope(string(u.id)))
}

// CanAccessTeam grants team access to members and administrators.
func (u *User) CanAccessTeam(teamID string) bool {
	if u == nil {
		return false
	}
	target := authzscope.TeamScope(teamID)
	if u.IsAdmin() {
		return authzscope.Allows(target, target)
	}
	return u.IsMemberOfTeam(teamID)
}
