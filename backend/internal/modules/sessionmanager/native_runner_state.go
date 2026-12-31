package sessionmanager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

type idleRunner struct {
	ID    string `json:"id"`
	Pool  string `json:"pool"`
	Token string `json:"token"`
}

// RestoreIdleRunners must run before Start. Only resume polling when the
// parent, credentials and execution policy still match the registration.
func (w *RunnerWorker) RestoreIdleRunners(stateDir string, sandbox bool) error {
	scope := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%t", w.upstream, w.managerID, w.token, w.isolationPolicy, sandbox)))
	w.runnerDir = filepath.Join(stateDir, "idle-runners", fmt.Sprintf("%x", scope))
	if err := os.MkdirAll(w.runnerDir, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(w.runnerDir)
	if err != nil {
		return err
	}
	w.saved = make(map[string][]idleRunner)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(w.runnerDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var r idleRunner
		if json.Unmarshal(raw, &r) != nil || uuid.Validate(r.ID) != nil || r.ID+".json" != entry.Name() || r.Pool == "" || r.Token == "" {
			log.Printf("[SESSION_RUNNER] ignoring invalid registration %q", entry.Name())
			continue
		}
		w.saved[r.Pool] = append(w.saved[r.Pool], r)
	}
	return nil
}

func (w *RunnerWorker) acquireRunner(ctx context.Context, pool string) (idleRunner, error) {
	w.mu.Lock()
	if runners := w.saved[pool]; len(runners) > 0 {
		w.saved[pool] = runners[1:]
		w.mu.Unlock()
		return runners[0], nil
	}
	w.mu.Unlock()
	r := idleRunner{ID: uuid.NewString(), Pool: pool}
	token, err := w.register(ctx, r.ID, pool)
	if err != nil {
		return idleRunner{}, err
	}
	if token == "" {
		return idleRunner{}, errors.New("empty runner token")
	}
	r.Token = token
	if w.runnerDir == "" {
		return r, nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return idleRunner{}, err
	}
	f, err := os.CreateTemp(w.runnerDir, ".registration-*")
	if err != nil {
		return idleRunner{}, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return idleRunner{}, err
	}
	if closeErr != nil {
		return idleRunner{}, closeErr
	}
	return r, os.Rename(f.Name(), filepath.Join(w.runnerDir, r.ID+".json"))
}

func (w *RunnerWorker) retireRunner(id string) error {
	if w.runnerDir == "" {
		return nil
	}
	err := os.Remove(filepath.Join(w.runnerDir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
