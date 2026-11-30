//go:build e2e

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type storageFileVersion struct {
	Path     string `json:"path"`
	Digest   string `json:"digest"`
	Deleted  bool   `json:"deleted"`
	Revision int64  `json:"revision"`
}

func TestStorageFileTombstoneStateMachine(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	var storage struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/storages", map[string]any{
		"name": name, "scope": "user", "kind": "object_snapshot",
	}, &storage, http.StatusCreated)
	if storage.ID == "" {
		t.Fatal("created storage has no id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/storages/"+url.PathEscape(storage.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound, http.StatusConflict)
	})

	filePath := "/storages/" + url.PathEscape(storage.ID) + "/files/shared.txt"
	var initial storageFileVersion
	request(t, c, http.MethodPut, filePath, []byte("initial"), &initial, http.StatusOK)
	if initial.Deleted || initial.Revision != 1 {
		t.Fatalf("initial file = %#v, want present revision 1", initial)
	}

	// Model two storage synchronizers racing with deletion. PUT may serialize
	// before the tombstone, but no PUT may survive after it.
	const writers = 6
	start := make(chan struct{})
	results := make(chan error, writers+1)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			var out storageFileVersion
			err := c.Do(ctx, http.MethodPut, filePath, []byte(fmt.Sprintf("writer-%d", i)), &out,
				http.StatusOK, http.StatusConflict)
			results <- err
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		var out storageFileVersion
		err := c.Do(ctx, http.MethodDelete, filePath, nil, &out, http.StatusOK)
		if err == nil && (!out.Deleted || out.Revision <= initial.Revision) {
			err = fmt.Errorf("delete result = %#v, want a newer tombstone", out)
		}
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	var manifest struct {
		Revision int64                `json:"revision"`
		Files    []storageFileVersion `json:"files"`
	}
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID)+"/files?include_deleted=true", nil, &manifest, http.StatusOK)
	if len(manifest.Files) != 1 || !manifest.Files[0].Deleted || manifest.Files[0].Revision != manifest.Revision {
		t.Fatalf("manifest after race = %#v, want the latest revision to be one tombstone", manifest)
	}
	tombstoneRevision := manifest.Revision

	request(t, c, http.MethodPut, filePath, []byte("late-writer"), nil, http.StatusConflict)
	request(t, c, http.MethodGet, filePath, nil, nil, http.StatusNotFound)
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID)+"/files?include_deleted=true", nil, &manifest, http.StatusOK)
	if manifest.Revision != tombstoneRevision || len(manifest.Files) != 1 || !manifest.Files[0].Deleted {
		t.Fatalf("late PUT changed tombstone: %#v, want revision %d", manifest, tombstoneRevision)
	}
}
