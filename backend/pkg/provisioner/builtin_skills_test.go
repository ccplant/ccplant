package provisioner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstallSlackPostingSkill(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".pi", "agent", "skills", "ccplant-slack-posting", "SKILL.md")
	require.NoError(t, installSlackPostingSkill(home, "pi"))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, slackPostingSkill, data)

	require.NoError(t, os.WriteFile(path, []byte("custom instructions"), 0644))
	require.NoError(t, installSlackPostingSkill(home, "pi"))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "custom instructions", string(data))
}

func TestInstallSlackPostingSkillStaysInHome(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(home, ".agents")))
	require.Error(t, installSlackPostingSkill(home, "codex-acp"))
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, entries)
}
