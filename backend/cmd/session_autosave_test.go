package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

func TestVolumeAutosaveRecovery(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "workdir", "repo")
	path := filepath.Join(home, "workdir", ".agentapi", "session-state.tar.zst")
	history := filepath.Join(home, ".session", "acp-history.jsonl")
	transcript := filepath.Join(home, ".claude", "projects", "repo", "thread.jsonl")
	write := func(file, value string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, []byte(value), 0600))
	}
	read := func(file string) []byte {
		t.Helper()
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		return data
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "test")
	t.Setenv("AGENTAPI_CLONE_DIR", cwd)
	write(filepath.Join(tmp, "agentapi-session-restore-complete-test"), "ok")
	write(filepath.Join(cwd, ".git", "HEAD"), "main")
	mounts := filepath.Join(filepath.Dir(path), "persistent-home")
	require.NoError(t, os.MkdirAll(mounts, 0700))
	require.NoError(t, os.Symlink(filepath.Join(home, ".claude", "projects"), filepath.Join(mounts, "claude-projects")))
	var last conversationVersion
	generation := make(chan struct{})
	agent := func() (string, <-chan struct{}) { return "claude-acp", generation }
	save := func() error { return last.check(t.Context(), path, agent, home) }
	write(history, "first\n")
	require.NoError(t, save())
	require.NoFileExists(t, path)
	write(filepath.Join(cwd, ".acp-session-id"), "thread")
	write(filepath.Join(cwd, "uncommitted"), "live work")
	write(transcript, "conversation\n")
	require.NoError(t, save())
	first := read(path)
	before, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, save())
	after, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	write(history, "first\nsecond\n")
	require.NoError(t, os.Remove(transcript))
	require.Error(t, save())
	require.Equal(t, first, read(path))
	write(transcript, "updated\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, last.check(ctx, path, agent, home), context.Canceled)
	require.Equal(t, first, read(path))
	// Simulate a same-type process replacement during compression.
	calls := 0
	err = last.check(t.Context(), path, func() (string, <-chan struct{}) {
		calls++
		if calls == 3 {
			generation = make(chan struct{})
		}
		return agent()
	}, home)
	require.Error(t, err)
	require.Equal(t, first, read(path))
	require.NoError(t, save())
	restored, repo := t.TempDir(), t.TempDir()
	require.NoError(t, sessionstate.UnpackVolume(bytes.NewReader(read(path)), restored, repo))
	require.Equal(t, read(history), read(filepath.Join(restored, ".session", "acp-history.jsonl")))
	require.NoFileExists(t, filepath.Join(restored, ".claude", "projects", "repo", "thread.jsonl"))
	require.Equal(t, "thread", string(read(filepath.Join(repo, ".acp-session-id"))))
	require.NoFileExists(t, filepath.Join(repo, "uncommitted"))
}

func TestVolumeAutosaveWaitsForRestore(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "workdir", "repo")
	path := filepath.Join(home, "workdir", ".agentapi", "session-state.tar.zst")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("AGENTAPI_ALLOCATED_SESSION_ID", "test")
	t.Setenv("AGENTAPI_CLONE_DIR", cwd)
	for name, data := range map[string]string{
		"workdir/repo/.git/HEAD":               "main",
		"workdir/repo/.acp-session-id":         "thread",
		".session/acp-history.jsonl":           "history\n",
		".codex/sessions/rollout-thread.jsonl": "rollout\n",
	} {
		file := filepath.Join(home, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, []byte(data), 0600))
	}
	var last conversationVersion
	generation := make(chan struct{})
	agent := func() (string, <-chan struct{}) { return "codex-acp", generation }
	mounts := filepath.Join(filepath.Dir(path), "persistent-home")
	require.NoError(t, os.MkdirAll(mounts, 0700))
	require.NoError(t, os.Symlink(filepath.Join(home, ".codex"), filepath.Join(mounts, "codex")))
	t.Setenv("HOME", home)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go runVolumeAutosave(ctx, path, agent)
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		require.NoFileExists(t, path)
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "agentapi-session-restore-complete-test"), nil, 0600))
		time.Sleep(time.Minute)
		synctest.Wait()
		require.FileExists(t, path)
	})
	// Baseline for verifying a fork-only update with no new parent history.
	var err error
	last, err = currentConversation(home, cwd)
	require.NoError(t, err)
	require.True(t, volumeArchiveHas(t, path, "home/.session/acp-history.jsonl"))
	require.False(t, volumeArchiveHas(t, path, "home/.codex/sessions/rollout-thread.jsonl"))
	fork := "acp-history.jsonl.forks/4408e37e-aa55-4f8b-91d0-f7d972385f5b.id"
	file := filepath.Join(home, ".session", fork)
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
	require.NoError(t, os.WriteFile(file, []byte("child"), 0600))
	require.NoError(t, last.check(t.Context(), path, agent, home))
	require.True(t, volumeArchiveHas(t, path, "home/.session/"+fork))
}

func TestVolumeTemplatePinnedAcrossAutosave(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	path := filepath.Join(t.TempDir(), ".agentapi", "session-state.tar.zst")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".session"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".session", "acp-history.jsonl"), []byte("history\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, ".acp-session-id"), []byte("thread"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "notes"), []byte("work"), 0600))
	template, err := openVolumeArchive(path, func(w io.Writer) error { return sessionstate.Pack(w, "claude-acp", "thread", home, cwd) })
	require.NoError(t, err)
	defer func() { _ = template.Close() }()
	require.NoError(t, publishVolumeArchive(path, func(w io.Writer) error { return sessionstate.PackVolumeRecovery(w, "thread", home) }))
	require.False(t, volumeArchiveHas(t, path, "cwd/notes"))
	restored := t.TempDir()
	require.NoError(t, sessionstate.Unpack(template, t.TempDir(), restored))
	require.FileExists(t, filepath.Join(restored, "notes"))
}
