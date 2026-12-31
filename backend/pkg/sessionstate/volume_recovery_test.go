package sessionstate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVolumeRecoveryCorruptionDoesNotWriteFiles(t *testing.T) {
	home := t.TempDir()
	mustWrite(t, filepath.Join(home, ".session", "acp-history.jsonl"), "history\n")
	mustWrite(t, filepath.Join(home, ".session", "env"), "private")
	mustWrite(t, filepath.Join(home, ".session", "startup.sh"), "private")
	var archive bytes.Buffer
	require.NoError(t, PackVolumeRecovery(&archive, "thread", home))
	require.Equal(t, []string{"cwd/.acp-session-id", "home/.session/acp-history.jsonl"}, archiveEntries(t, archive.Bytes()))
	for _, n := range []int{0, archive.Len() / 2, archive.Len() - 1} {
		restored, cwd := t.TempDir(), t.TempDir()
		require.Error(t, UnpackVolume(bytes.NewReader(archive.Bytes()[:n]), restored, cwd))
		require.NoFileExists(t, filepath.Join(restored, ".session", "acp-history.jsonl"))
		require.NoFileExists(t, filepath.Join(cwd, ".acp-session-id"))
	}
}

func TestReadSessionIDRequiresBoundedRegularFile(t *testing.T) {
	cwd := t.TempDir()
	marker := filepath.Join(cwd, ".acp-session-id")
	for _, id := range []string{"../other", "bad\nid", strings.Repeat("x", maxSessionIDBytes+1)} {
		mustWrite(t, marker, id)
		_, err := ReadSessionID(cwd)
		require.Error(t, err)
	}
	require.NoError(t, os.Remove(marker))
	mustWrite(t, filepath.Join(cwd, "other"), "thread")
	require.NoError(t, os.Symlink("other", marker))
	_, err := ReadSessionID(cwd)
	require.Error(t, err)
}

func TestVolumeRecoveryReplacesEmptyMarker(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(home, ".session", "acp-history.jsonl"), "history\n")
	mustWrite(t, filepath.Join(cwd, ".acp-session-id"), "")
	var archive bytes.Buffer
	require.NoError(t, PackVolumeRecovery(&archive, "thread", home))
	require.NoError(t, UnpackVolume(bytes.NewReader(archive.Bytes()), t.TempDir(), cwd))
	assertFile(t, filepath.Join(cwd, ".acp-session-id"), "thread")
}
