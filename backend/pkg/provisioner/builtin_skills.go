package provisioner

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
)

//go:embed skills/ccplant-slack-posting/SKILL.md
var slackPostingSkill []byte

func installSlackPostingSkill(home, agent string) error {
	var skillsDir string
	switch agent {
	case "claude-acp":
		skillsDir = ".claude/skills"
	case "codex-acp":
		skillsDir = ".agents/skills"
	case "antigravity":
		skillsDir = ".gemini/antigravity-cli/skills"
	case "pi":
		skillsDir = ".pi/agent/skills"
	case "cursor":
		skillsDir = ".cursor/skills"
	default:
		return nil
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	dir := filepath.Join(skillsDir, "ccplant-slack-posting")
	if err := root.MkdirAll(dir, 0755); err != nil {
		return err
	}
	path := filepath.Join(dir, "SKILL.md")
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := file.Write(slackPostingSkill)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return errors.Join(err, root.Remove(path))
	}
	return nil
}
