package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

// SessionStateStore is the backend-owned durable store for ACP snapshots.
type SessionStateStore interface {
	Save(context.Context, string, io.Reader) error
	Load(context.Context, string) (io.ReadCloser, error)
}

// SessionStateDeleter removes an immutable snapshot when its owning template is deleted.
type SessionStateDeleter interface {
	Delete(context.Context, string) error
}

type MultipartPart struct {
	Number int32  `json:"number"`
	ETag   string `json:"etag"`
}

type MultipartSessionStateStore interface {
	SessionStateStore
	BeginMultipart(context.Context, string) (string, int64, error)
	PresignPart(context.Context, string, string, int32) (string, error)
	CompleteMultipart(context.Context, string, string, []MultipartPart) error
	AbortMultipart(context.Context, string, string) error
	PresignDownload(context.Context, string) (string, error)
}

type volumeSessionStateStore struct{ root string }

// podVolumeSessionStateStore marks volume persistence as enabled for lifecycle
// scheduling. The archive itself lives on each Session Pod's workdir PVC, so
// manager-side upload and download endpoints are intentionally unavailable.
type podVolumeSessionStateStore struct{}

type routedSessionStateStore struct {
	volume    SessionStateStore
	templates SessionStateStore
}

func isTemplateSnapshotID(id string) bool { return strings.HasPrefix(id, "tpl_") }

func (s routedSessionStateStore) store(id string) SessionStateStore {
	if isTemplateSnapshotID(id) {
		return s.templates
	}
	return s.volume
}

type unavailableSessionStateStore struct{}

func (unavailableSessionStateStore) Save(context.Context, string, io.Reader) error {
	return fmt.Errorf("session persistence is disabled")
}
func (unavailableSessionStateStore) Load(context.Context, string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("session persistence is disabled")
}

func (s routedSessionStateStore) Save(ctx context.Context, id string, r io.Reader) error {
	return s.store(id).Save(ctx, id, r)
}

func (s routedSessionStateStore) Load(ctx context.Context, id string) (io.ReadCloser, error) {
	return s.store(id).Load(ctx, id)
}

func (s routedSessionStateStore) Delete(ctx context.Context, id string) error {
	deleter, ok := s.store(id).(SessionStateDeleter)
	if !ok {
		return fmt.Errorf("session state deletion is unavailable")
	}
	return deleter.Delete(ctx, id)
}

func (s routedSessionStateStore) multipart(id string) (MultipartSessionStateStore, error) {
	store, ok := s.store(id).(MultipartSessionStateStore)
	if !ok {
		return nil, fmt.Errorf("direct session state transfer is unavailable")
	}
	return store, nil
}

func (s routedSessionStateStore) BeginMultipart(ctx context.Context, id string) (string, int64, error) {
	store, err := s.multipart(id)
	if err != nil {
		return "", 0, err
	}
	return store.BeginMultipart(ctx, id)
}

func (s routedSessionStateStore) PresignPart(ctx context.Context, id, uploadID string, number int32) (string, error) {
	store, err := s.multipart(id)
	if err != nil {
		return "", err
	}
	return store.PresignPart(ctx, id, uploadID, number)
}

func (s routedSessionStateStore) CompleteMultipart(ctx context.Context, id, uploadID string, parts []MultipartPart) error {
	store, err := s.multipart(id)
	if err != nil {
		return err
	}
	return store.CompleteMultipart(ctx, id, uploadID, parts)
}

func (s routedSessionStateStore) AbortMultipart(ctx context.Context, id, uploadID string) error {
	store, err := s.multipart(id)
	if err != nil {
		return err
	}
	return store.AbortMultipart(ctx, id, uploadID)
}

func (s routedSessionStateStore) PresignDownload(ctx context.Context, id string) (string, error) {
	store, err := s.multipart(id)
	if err != nil {
		return "", err
	}
	return store.PresignDownload(ctx, id)
}

func (podVolumeSessionStateStore) Save(context.Context, string, io.Reader) error {
	return fmt.Errorf("volume session state is owned by the session pod")
}

func (podVolumeSessionStateStore) Load(context.Context, string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("volume session state is owned by the session pod")
}
func (podVolumeSessionStateStore) Delete(context.Context, string) error {
	return fmt.Errorf("volume session state is owned by the session pod")
}

func newVolumeSessionStateStore(root string) (SessionStateStore, error) {
	if root == "" {
		return nil, fmt.Errorf("session persistence path is required")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &volumeSessionStateStore{root: root}, nil
}

func safeSessionStateID(id string) error {
	if id == "" || filepath.Base(id) != id || strings.ContainsAny(id, `/\\`) {
		return fmt.Errorf("invalid session state id")
	}
	return nil
}

func (s *volumeSessionStateStore) path(id string) (string, error) {
	if err := safeSessionStateID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.root, id+".tar.gz"), nil
}
func (s *volumeSessionStateStore) Save(_ context.Context, id string, data io.Reader) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.root, id+"-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = io.Copy(tmp, data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, p)
}
func (s *volumeSessionStateStore) Load(_ context.Context, id string) (io.ReadCloser, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}
func (s *volumeSessionStateStore) Delete(_ context.Context, id string) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

type sessionStateS3Client interface {
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}
type sessionStateS3Uploader interface {
	Upload(context.Context, *s3.PutObjectInput, ...func(*manager.Uploader)) (*manager.UploadOutput, error)
}
type s3SessionStateStore struct {
	client         sessionStateS3Client
	presigner      *s3.PresignClient
	uploader       sessionStateS3Uploader
	bucket, prefix string
}

func newS3SessionStateStore(ctx context.Context, cfg *config.S3StorageConfig) (SessionStateStore, error) {
	if cfg == nil || cfg.Bucket == "" {
		return nil, fmt.Errorf("session persistence S3 bucket is required")
	}
	opts := []func(*awsconfig.LoadOptions) error{}
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	if cfg.AccessKeyID != "" || cfg.SecretAccessKey != "" {
		if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
			return nil, fmt.Errorf("session persistence S3 access key ID and secret access key must be configured together")
		}
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	s3opts := []func(*s3.Options){}
	if cfg.Endpoint != "" {
		s3opts = append(s3opts, func(o *s3.Options) { o.BaseEndpoint = aws.String(cfg.Endpoint); o.UsePathStyle = true })
	}
	prefix := cfg.Prefix
	if prefix == "" {
		prefix = "agentapi-sessions/"
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	client := s3.NewFromConfig(awsCfg, s3opts...)
	uploader := manager.NewUploader(client, func(u *manager.Uploader) {
		u.PartSize = 8 << 20
		u.Concurrency = 2
	})
	return &s3SessionStateStore{client: client, presigner: s3.NewPresignClient(client), uploader: uploader, bucket: cfg.Bucket, prefix: prefix}, nil
}
func (s *s3SessionStateStore) key(id string) (string, error) {
	if err := safeSessionStateID(id); err != nil {
		return "", err
	}
	return s.prefix + id + ".tar.gz", nil
}
func (s *s3SessionStateStore) Save(ctx context.Context, id string, data io.Reader) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	_, err = s.uploader.Upload(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k), Body: data, ContentType: aws.String("application/zstd")})
	return err
}

const directUploadPartSize = 8 << 20

func (s *s3SessionStateStore) BeginMultipart(ctx context.Context, id string) (string, int64, error) {
	k, err := s.key(id)
	if err != nil {
		return "", 0, err
	}
	out, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(k), ContentType: aws.String("application/zstd")})
	if err != nil {
		return "", 0, err
	}
	return aws.ToString(out.UploadId), directUploadPartSize, nil
}

func (s *s3SessionStateStore) PresignPart(ctx context.Context, id, uploadID string, number int32) (string, error) {
	k, err := s.key(id)
	if err != nil {
		return "", err
	}
	out, err := s.presigner.PresignUploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(s.bucket), Key: aws.String(k), UploadId: aws.String(uploadID), PartNumber: aws.Int32(number)}, s3.WithPresignExpires(10*time.Minute))
	if err != nil {
		return "", err
	}
	return out.URL, nil
}

func (s *s3SessionStateStore) CompleteMultipart(ctx context.Context, id, uploadID string, parts []MultipartPart) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	completed := make([]types.CompletedPart, 0, len(parts))
	for _, part := range parts {
		completed = append(completed, types.CompletedPart{PartNumber: aws.Int32(part.Number), ETag: aws.String(part.ETag)})
	}
	_, err = s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(k), UploadId: aws.String(uploadID), MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}})
	return err
}

func (s *s3SessionStateStore) AbortMultipart(ctx context.Context, id, uploadID string) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	_, err = s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(k), UploadId: aws.String(uploadID)})
	return err
}

func (s *s3SessionStateStore) PresignDownload(ctx context.Context, id string) (string, error) {
	k, err := s.key(id)
	if err != nil {
		return "", err
	}
	out, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)}, s3.WithPresignExpires(10*time.Minute))
	if err != nil {
		return "", err
	}
	return out.URL, nil
}

type checkpointBody struct {
	io.ReadCloser
	modified time.Time
}

func (b checkpointBody) SavedAt() time.Time { return b.modified }

func (s *s3SessionStateStore) Load(ctx context.Context, id string) (io.ReadCloser, error) {
	k, err := s.key(id)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
	if err != nil {
		var nsk *types.NoSuchKey
		if errors.As(err, &nsk) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	return checkpointBody{out.Body, aws.ToTime(out.LastModified)}, nil
}
func (s *s3SessionStateStore) Delete(ctx context.Context, id string) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
	return err
}

// NewSessionStateStore builds the configured backend. Empty backend disables persistence.
func NewSessionStateStore(ctx context.Context, cfg config.SessionPersistenceConfig) (SessionStateStore, error) {
	return NewSessionStateStoreWithWorkspace(ctx, cfg, config.WorkspaceConfig{})
}

// NewSessionStateStoreWithWorkspace keeps ordinary checkpoint persistence and
// immutable Workspace snapshots independently configurable. Workspace-only
// mode exposes template snapshot transfer without enabling idle suspension or
// durable per-session checkpoints.
func NewSessionStateStoreWithWorkspace(ctx context.Context, cfg config.SessionPersistenceConfig, workspace config.WorkspaceConfig) (SessionStateStore, error) {
	var persistence SessionStateStore
	switch cfg.Backend {
	case "":
		persistence = nil
	case "volume":
		persistence = podVolumeSessionStateStore{}
	case "s3":
		store, err := newS3SessionStateStore(ctx, cfg.S3)
		if err != nil {
			return nil, err
		}
		persistence = store
	default:
		return nil, fmt.Errorf("unsupported session persistence backend %q", cfg.Backend)
	}
	if !workspace.Enabled {
		return persistence, nil
	}
	templates, err := newS3SessionStateStore(ctx, workspace.S3)
	if err != nil {
		return nil, fmt.Errorf("initialize workspace store: %w", err)
	}
	if persistence == nil {
		persistence = unavailableSessionStateStore{}
	}
	return routedSessionStateStore{volume: persistence, templates: templates}, nil
}
