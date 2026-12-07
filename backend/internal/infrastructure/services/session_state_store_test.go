package services

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type testStateStore struct{ data map[string][]byte }

func (s *testStateStore) Save(_ context.Context, id string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err == nil {
		s.data[id] = b
	}
	return err
}
func (s *testStateStore) Load(_ context.Context, id string) (io.ReadCloser, error) {
	b, ok := s.data[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (s *testStateStore) Delete(_ context.Context, id string) error { delete(s.data, id); return nil }

type testMultipartStateStore struct {
	testStateStore
	presignedID string
}

func (*testMultipartStateStore) BeginMultipart(context.Context, string) (string, int64, error) {
	return "upload", 8 << 20, nil
}
func (*testMultipartStateStore) PresignPart(context.Context, string, string, int32) (string, error) {
	return "https://example.invalid/part", nil
}
func (*testMultipartStateStore) CompleteMultipart(context.Context, string, string, []MultipartPart) error {
	return nil
}
func (*testMultipartStateStore) AbortMultipart(context.Context, string, string) error { return nil }
func (s *testMultipartStateStore) PresignDownload(_ context.Context, id string) (string, error) {
	s.presignedID = id
	return "https://example.invalid/snapshot", nil
}

func TestVolumeSessionStateStore(t *testing.T) {
	store, err := newVolumeSessionStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := []byte("snapshot")
	if err := store.Save(ctx, "session-1", bytes.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = got.Close() }()
	gotBytes, err := io.ReadAll(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != string(want) {
		t.Fatalf("got %q", gotBytes)
	}
	if err := store.Save(ctx, "../escape", bytes.NewReader(want)); err == nil {
		t.Fatal("expected invalid id error")
	}
}

func TestVolumeSessionStateStoreDelete(t *testing.T) {
	store, err := newVolumeSessionStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), "tpl_one", strings.NewReader("snapshot")); err != nil {
		t.Fatal(err)
	}
	deleter := store.(SessionStateDeleter)
	if err := deleter.Delete(context.Background(), "tpl_one"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(context.Background(), "tpl_one"); !os.IsNotExist(err) {
		t.Fatalf("Load error = %v, want not exist", err)
	}
}

func TestVolumeSessionStateStoreIsOwnedBySessionPod(t *testing.T) {
	path := t.TempDir() + "/manager-state"
	store, err := NewSessionStateStore(context.Background(), config.SessionPersistenceConfig{Backend: "volume", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.(podVolumeSessionStateStore); !ok {
		t.Fatalf("store type = %T, want podVolumeSessionStateStore", store)
	}
}

func TestSessionStateStoreS3ConfigDoesNotImplicitlyEnablePersistence(t *testing.T) {
	store, err := NewSessionStateStore(context.Background(), config.SessionPersistenceConfig{
		S3: &config.S3StorageConfig{Bucket: "shared-bucket"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if store != nil {
		t.Fatalf("store type = %T, want disabled persistence", store)
	}
}

func TestSessionStateStoreWorkspaceOnlyRoutesTemplatesWithoutPersistence(t *testing.T) {
	store, err := NewSessionStateStoreWithWorkspace(context.Background(), config.SessionPersistenceConfig{}, config.WorkspaceConfig{
		Enabled: true,
		S3:      &config.S3StorageConfig{Bucket: "workspaces", Region: "us-east-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	routed, ok := store.(routedSessionStateStore)
	if !ok {
		t.Fatalf("store type = %T, want routedSessionStateStore", store)
	}
	if _, ok := routed.volume.(unavailableSessionStateStore); !ok {
		t.Fatalf("ordinary store type = %T, want unavailableSessionStateStore", routed.volume)
	}
	if _, ok := routed.templates.(*s3SessionStateStore); !ok {
		t.Fatalf("template store type = %T, want s3SessionStateStore", routed.templates)
	}
}

func TestRoutedSessionStateStoreKeepsSessionsOnVolumeAndTemplatesPortable(t *testing.T) {
	volume := &testStateStore{data: map[string][]byte{}}
	templates := &testStateStore{data: map[string][]byte{}}
	store := routedSessionStateStore{volume: volume, templates: templates}
	ctx := context.Background()
	if err := store.Save(ctx, "session-1", strings.NewReader("volume")); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, "tpl_one", strings.NewReader("portable")); err != nil {
		t.Fatal(err)
	}
	if string(volume.data["session-1"]) != "volume" || string(templates.data["tpl_one"]) != "portable" {
		t.Fatalf("incorrect routing: volume=%v templates=%v", volume.data, templates.data)
	}
	if err := store.Delete(ctx, "tpl_one"); err != nil {
		t.Fatal(err)
	}
	if _, ok := templates.data["tpl_one"]; ok {
		t.Fatal("template snapshot was not deleted")
	}
}

func TestRoutedSessionStateStorePresignsTemplateDownload(t *testing.T) {
	templates := &testMultipartStateStore{testStateStore: testStateStore{data: map[string][]byte{}}}
	store := routedSessionStateStore{volume: podVolumeSessionStateStore{}, templates: templates}
	url, err := store.PresignDownload(context.Background(), "tpl_one")
	if err != nil || url == "" || templates.presignedID != "tpl_one" {
		t.Fatalf("url=%q id=%q err=%v", url, templates.presignedID, err)
	}
}
