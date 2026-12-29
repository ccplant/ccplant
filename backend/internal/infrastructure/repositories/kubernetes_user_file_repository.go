package repositories

import (
	"context"
	infraservices "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

const (
	// UserFilesSecretPrefix is the prefix for agentapi-user-files-* Secrets.
	UserFilesSecretPrefix = "agentapi-user-files-"

	// LabelUserFiles is the label key for user-files Secrets.
	LabelUserFiles = "agentapi.proxy/user-files"

	// Annotation keys for user-files Secrets.
	AnnotationUserFilesUpdatedAt = "agentapi.proxy/user-files-updated-at"
)

// KubernetesUserFileRepository implements UserFileRepository using a
// agentapi-user-files-{userID} Kubernetes Secret with index-based KV format.
//
// Each file is stored as:
//
//	"{i}.id"          → UUID
//	"{i}.name"        → display name
//	"{i}.path"        → destination path inside the container
//	"{i}.content"     → file content
//	"{i}.permissions" → permissions string (optional, e.g. "0600")
type KubernetesUserFileRepository struct {
	settings  *KubernetesSettingsRepository
	client    kubernetes.Interface
	namespace string
}

// NewKubernetesUserFileRepository creates a new KubernetesUserFileRepository.
func NewKubernetesUserFileRepository(client kubernetes.Interface, namespace string, registry ...*infraservices.EncryptionServiceRegistry) *KubernetesUserFileRepository {
	return &KubernetesUserFileRepository{settings: NewKubernetesSettingsRepository(client, namespace, registry...),
		client:    client,
		namespace: namespace,
	}
}

const (
	userFileOwner   = "agentapi.proxy/user-files-owner"
	userFileVersion = "agentapi.proxy/user-files-version"
)

// Legacy records have only a lossy DNS key. Accept a canonical spelling only;
// once written, require the exact original owner even on a colliding key.
func (r *KubernetesUserFileRepository) load(ctx context.Context, owner string) (*corev1.Secret, error) {
	secret, err := r.client.CoreV1().Secrets(r.namespace).Get(ctx, r.secretName(owner), metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stored := secret.Annotations[userFileOwner]
	if stored == "" {
		stored = strings.TrimPrefix(secret.Name, UserFilesSecretPrefix)
	}
	if stored != owner || secret.Labels[LabelUserFiles] != "true" {
		return nil, portrepos.ErrUserFileDenied
	}
	return secret, nil
}

func userFileRevision(secret *corev1.Secret) string {
	if version := secret.Annotations[userFileVersion]; version != "" {
		return strconv.Quote(version)
	}
	return strconv.Quote(secret.ResourceVersion)
}

// Save the entire per-owner collection with the exact resourceVersion read
// above. Never retry a failed CAS against a replacement record.
func (r *KubernetesUserFileRepository) commit(ctx context.Context, owner string, secret *corev1.Secret, files []*entities.UserFile) (string, error) {
	if err := r.bindFiles(ctx, owner, files, secret); err != nil {
		return "", err
	}
	client := r.client.CoreV1().Secrets(r.namespace)
	create := secret == nil
	if create {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.secretName(owner), Namespace: r.namespace, Labels: map[string]string{LabelUserFiles: "true"}}, Type: corev1.SecretTypeOpaque}
	}
	if secret.Annotations == nil {
		secret.Annotations = make(map[string]string)
	}
	secret.Annotations[userFileOwner] = owner
	secret.Annotations[userFileVersion] = uuid.NewString()
	secret.Annotations[AnnotationUserFilesUpdatedAt] = time.Now().UTC().Format(time.RFC3339Nano)
	secret.Data = userFilesToSecretData(files)
	var err error
	switch {
	case create:
		_, err = client.Create(ctx, secret, metav1.CreateOptions{})
	default:
		// Keep an empty record on last deletion. LibSQL resets the CAS version on recreation.
		_, err = client.Update(ctx, secret, metav1.UpdateOptions{})
	}
	if errors.IsConflict(err) || errors.IsAlreadyExists(err) || errors.IsNotFound(err) {
		return "", portrepos.ErrUserFileConflict
	}
	return userFileRevision(secret), err
}

func (r *KubernetesUserFileRepository) Create(ctx context.Context, owner string, file *entities.UserFile, g auth.UserFileGrant[auth.UserFileCreate]) (string, error) {
	if file == nil || !g.Matches(ctx, owner, file.ID()) {
		return "", portrepos.ErrUserFileDenied
	}
	if file.Source != nil && file.Permissions() == "0644" {
		return "", entities.ErrUserFilePermissions
	}
	if err := file.Validate(); err != nil {
		return "", err
	}
	secret, err := r.load(ctx, owner)
	if err != nil {
		return "", err
	}
	var files []*entities.UserFile
	if secret != nil {
		files = secretDataToUserFiles(secret.Data)
		for _, old := range files {
			if old.ID() == file.ID() {
				return "", portrepos.ErrUserFileConflict
			}
		}
	}
	return r.commit(ctx, owner, secret, append(files, file))
}

func (r *KubernetesUserFileRepository) List(ctx context.Context, owner string, g auth.UserFileGrant[auth.UserFileList]) ([]*entities.UserFile, error) {
	if !g.Matches(ctx, owner, "") {
		return nil, portrepos.ErrUserFileDenied
	}
	secret, err := r.load(ctx, owner)
	if err != nil || secret == nil {
		return nil, err
	}
	files := secretDataToUserFiles(secret.Data)
	for i, file := range files {
		files[i] = file.Metadata()
	}
	return files, nil
}

func (r *KubernetesUserFileRepository) ForSession(ctx context.Context, session, owner string, g auth.UserFileUseGrant) ([]*entities.UserFile, error) {
	if !g.Matches(ctx, session, owner) {
		return nil, portrepos.ErrUserFileDenied
	}
	secret, err := r.load(ctx, owner)
	if err != nil || secret == nil {
		return nil, err
	}
	if !g.Matches(ctx, session, owner) {
		return nil, portrepos.ErrUserFileDenied
	}
	files := secretDataToUserFiles(secret.Data)
	var settings *entities.Settings
	for _, file := range files {
		if file.Source == nil {
			continue
		}
		if settings == nil {
			settings, err = r.settings.FindByName(settingsaccess.Launch(ctx, owner), owner)
			if err != nil {
				return nil, err
			}
		}
		value, found := settings.SecretValue(*file.Source)
		if !found || !g.Matches(ctx, session, owner) {
			return nil, portrepos.ErrUserFileDenied
		}
		updated := file.UpdatedAt()
		file.SetContent(value)
		file.SetUpdatedAt(updated)
	}
	return files, nil
}

func (r *KubernetesUserFileRepository) lookup(ctx context.Context, owner, id, expected string) (*corev1.Secret, []*entities.UserFile, int, error) {
	secret, err := r.load(ctx, owner)
	if err != nil {
		return nil, nil, 0, err
	}
	if secret != nil {
		if expected != "" && expected != "*" && expected != userFileRevision(secret) {
			return nil, nil, 0, portrepos.ErrUserFileConflict
		}
		files := secretDataToUserFiles(secret.Data)
		for i, file := range files {
			if file.ID() == id {
				return secret, files, i, nil
			}
		}
	}
	return nil, nil, 0, portrepos.ErrUserFileNotFound
}

func (r *KubernetesUserFileRepository) FindByID(ctx context.Context, owner, id string, g auth.UserFileGrant[auth.UserFileRead]) (*entities.UserFile, string, error) {
	if !g.Matches(ctx, owner, id) {
		return nil, "", portrepos.ErrUserFileDenied
	}
	secret, files, i, err := r.lookup(ctx, owner, id, "")
	if err != nil {
		return nil, "", err
	}
	return files[i].Metadata(), userFileRevision(secret), nil
}

func (r *KubernetesUserFileRepository) Update(ctx context.Context, owner, id, expected string, g auth.UserFileGrant[auth.UserFileUpdate], edit entities.UserFilePatch) (*entities.UserFile, string, error) {
	if !g.Matches(ctx, owner, id) {
		return nil, "", portrepos.ErrUserFileDenied
	}
	secret, files, i, err := r.lookup(ctx, owner, id, expected)
	if err != nil {
		return nil, "", err
	}
	file := files[i]
	file.Apply(edit)
	if file.Source != nil && file.Permissions() == "0644" {
		return nil, "", entities.ErrUserFilePermissions
	}
	if !g.Matches(ctx, owner, file.ID()) {
		return nil, "", portrepos.ErrUserFileDenied
	}
	if err = file.Validate(); err != nil {
		return nil, "", err
	}
	file.SetUpdatedAt(time.Now().UTC())
	version, err := r.commit(ctx, owner, secret, files)
	return file.Metadata(), version, err
}

func (r *KubernetesUserFileRepository) Delete(ctx context.Context, owner, id, expected string, g auth.UserFileGrant[auth.UserFileDelete]) error {
	if !g.Matches(ctx, owner, id) {
		return portrepos.ErrUserFileDenied
	}
	secret, files, i, err := r.lookup(ctx, owner, id, expected)
	if err != nil {
		return err
	}
	_, err = r.commit(ctx, owner, secret, slices.Delete(files, i, i+1))
	return err
}

// secretName returns the Secret name for the given userID.
func (r *KubernetesUserFileRepository) secretName(userID string) string {
	sanitized := sanitizeSecretName(userID)
	maxLen := 253 - len(UserFilesSecretPrefix)
	if len(sanitized) > maxLen {
		sanitized = sanitized[:maxLen]
	}
	return UserFilesSecretPrefix + sanitized
}

// --- serialization helpers ---

// userFilesToSecretData serialises a slice of UserFile into a flat map
// suitable for storing in a Kubernetes Secret.
//
// Format:
//
//	"{i}.id"          → file.ID()
//	"{i}.name"        → file.Name()
//	"{i}.path"        → file.Path()
//	"{i}.content"     → file.Content()
//	"{i}.permissions" → file.Permissions()  (omitted when empty)
//	"{i}.created_at"  → RFC3339 timestamp
//	"{i}.updated_at"  → RFC3339 timestamp
func userFilesToSecretData(files []*entities.UserFile) map[string][]byte {
	data := make(map[string][]byte, len(files)*7)
	for i, f := range files {
		prefix := strconv.Itoa(i)
		data[prefix+".id"] = []byte(f.ID())
		data[prefix+".name"] = []byte(f.Name())
		data[prefix+".path"] = []byte(f.Path())
		if f.Source != nil {
			data[prefix+".secret_id"] = []byte(f.Source.SecretID)
			data[prefix+".key"] = []byte(f.Source.Key)
		} else {
			data[prefix+".content"] = []byte(f.Content())
		}
		if f.Permissions() != "" {
			data[prefix+".permissions"] = []byte(f.Permissions())
		}
		data[prefix+".created_at"] = []byte(f.CreatedAt().UTC().Format(time.RFC3339Nano))
		data[prefix+".updated_at"] = []byte(f.UpdatedAt().UTC().Format(time.RFC3339Nano))
	}
	return data
}

// secretDataToUserFiles reconstructs a slice of UserFile from the flat map
// produced by userFilesToSecretData.
func secretDataToUserFiles(data map[string][]byte) []*entities.UserFile {
	// Collect unique indices.
	indexSet := map[int]struct{}{}
	for k := range data {
		if idx, ok := parseUserFileSecretKey(k); ok {
			indexSet[idx] = struct{}{}
		}
	}

	indices := make([]int, 0, len(indexSet))
	for idx := range indexSet {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	files := make([]*entities.UserFile, 0, len(indices))
	for _, idx := range indices {
		prefix := strconv.Itoa(idx)
		id := string(data[prefix+".id"])
		if id == "" {
			continue
		}
		path := string(data[prefix+".path"])
		if path == "" {
			continue
		}
		name := string(data[prefix+".name"])
		content := string(data[prefix+".content"])
		permissions := string(data[prefix+".permissions"])

		f := entities.NewUserFile(id, name, path, content, permissions)
		if ref, ok := data[prefix+".secret_id"]; ok {
			f.Source = &entities.SecretKeyRef{SecretID: string(ref), Key: string(data[prefix+".key"])}
		}
		if v, ok := data[prefix+".created_at"]; ok {
			if t, err := time.Parse(time.RFC3339, string(v)); err == nil {
				f.SetCreatedAt(t)
			}
		}
		if v, ok := data[prefix+".updated_at"]; ok {
			if t, err := time.Parse(time.RFC3339, string(v)); err == nil {
				f.SetUpdatedAt(t)
			}
		}
		files = append(files, f)
	}
	return files
}

// parseUserFileSecretKey parses a key like "0.id", "1.path", etc.
// and returns the index and true on success.
var userFileSecretSuffixes = []string{"id", "name", "path", "content", "secret_id", "key", "permissions", "created_at", "updated_at"}

func parseUserFileSecretKey(k string) (int, bool) {
	dot := strings.LastIndex(k, ".")
	if dot < 0 {
		return 0, false
	}
	suffix := k[dot+1:]
	valid := false
	for _, s := range userFileSecretSuffixes {
		if suffix == s {
			valid = true
			break
		}
	}
	if !valid {
		return 0, false
	}
	idx, err := strconv.Atoi(k[:dot])
	if err != nil {
		return 0, false
	}
	return idx, true
}

// Stage values before the file collection CAS. A retry of the same file
// revision uses the same ID; appendSettingsSecrets rejects conflicting data.
func (r *KubernetesUserFileRepository) bindFiles(ctx context.Context, owner string, files []*entities.UserFile, previous *corev1.Secret) error {
	existing := map[string]entities.SecretKeyRef{}
	revisions := map[string]string{}
	if previous != nil {
		for _, f := range secretDataToUserFiles(previous.Data) {
			revisions[f.ID()] = userFileRevision(previous)
			if f.Source != nil {
				existing[f.ID()] = *f.Source
			}
		}
	}
	var additions []entities.SecretSetting
	var grants []auth.SettingsSecretGrant
	var stored *entities.Settings
	for _, file := range files {
		if file.Source != nil {
			if ref, ok := existing[file.ID()]; ok && ref == *file.Source {
				continue
			}
			if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, file.Source.SecretID, entities.PermissionSettingsSecretUse); !ok {
				return portrepos.ErrUserFileDenied
			}
			if stored == nil {
				var err error
				stored, err = r.settings.FindByName(settingsaccess.Launch(ctx, owner), owner)
				if err != nil {
					return portrepos.ErrUserFileConflict
				}
			}
			if _, ok := stored.SecretValue(*file.Source); !ok {
				return portrepos.ErrUserFileConflict
			}
			continue
		}
		if file.Content() == "" || file.Permissions() == "0644" {
			continue
		}
		seed := owner + "\x00file\x00" + file.ID() + "\x00" + revisions[file.ID()]
		id := "sec_" + strings.ReplaceAll(uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String(), "-", "")
		grant, ok := auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretCreate)
		if !ok {
			continue
		}
		if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretUse); !ok {
			continue
		}
		additions = append(additions, entities.SecretSetting{ID: id, Name: "File " + file.Path(), Values: map[string]string{"content": file.Content()}, Version: 1, CreatedAt: file.CreatedAt(), UpdatedAt: file.UpdatedAt()})
		grants = append(grants, grant)
		file.Source = &entities.SecretKeyRef{SecretID: id, Key: "content"}
	}
	if len(additions) == 0 {
		return nil
	}
	return r.settings.AppendSettingsSecrets(ctx, owner, additions, grants)
}
