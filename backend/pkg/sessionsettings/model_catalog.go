package sessionsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const (
	// CodexModelOptionsEnv is the session environment variable that carries the
	// model ids the ACP chat model switcher should be able to select, as a JSON
	// array of strings.
	CodexModelOptionsEnv = "CODEX_MODEL_OPTIONS"
	// CodexModelCatalogFile is the catalog written next to config.toml.
	CodexModelCatalogFile = "ccplant-model-catalog.json"
	// codexModelCatalogTimeout bounds the bundled-catalog read so a broken Codex
	// installation cannot stall session provisioning.
	codexModelCatalogTimeout = 30 * time.Second
)

// codexModelCatalog keeps entries as raw maps so unknown fields survive the
// round trip. Codex validates the catalog strictly and version-specific fields
// must not be dropped.
type codexModelCatalog struct {
	Models []map[string]any `json:"models"`
}

// generateCodexModelCatalog registers the session profile's model candidates in
// the Codex model catalog. Codex replaces its built-in catalog with the file
// referenced by `model_catalog_json`, therefore entries are cloned from the
// bundled catalog of the installed Codex binary to stay schema compatible.
//
// Returns the catalog path, or "" when no catalog should be written (no model
// candidates or known selected model require a pinned catalog, or the bundled
// catalog is unavailable).
func generateCodexModelCatalog(outputDir string, env map[string]string) string {
	candidates := codexModelOptionIDs(env)
	current := strings.TrimSpace(env["CODEX_MODEL"])
	if current == "" {
		current = strings.TrimSpace(env["OPENAI_MODEL"])
	}
	if len(candidates) == 0 && current == "" {
		return ""
	}

	catalog, err := codexBundledModelCatalog(env)
	if err != nil {
		log.Printf("[COMPILE-SETTINGS] Skipping Codex model catalog: %v", err)
		return ""
	}

	// The session model itself must stay selectable even when it is not one of
	// the profile candidates.
	wanted := append([]string{}, candidates...)
	if current != "" {
		wanted = append(wanted, current)
	}

	known := map[string]map[string]any{}
	for _, model := range catalog.Models {
		if slug, ok := model["slug"].(string); ok {
			known[slug] = model
		}
	}
	reference := codexModelCatalogReference(catalog.Models, current)
	if reference == nil {
		log.Printf("[COMPILE-SETTINGS] Skipping Codex model catalog: bundled catalog has no usable model entry")
		return ""
	}

	added, promoted := 0, 0
	for _, slug := range wanted {
		if slug == "" {
			continue
		}
		if entry := known[slug]; entry != nil {
			if visibility, _ := entry["visibility"].(string); visibility != "list" {
				entry["visibility"] = "list"
				promoted++
			}
			continue
		}
		// A selected model alone is not enough evidence to synthesize metadata
		// for an unknown slug. Preserve the existing behavior of registering it
		// only when the profile explicitly configured model candidates.
		if len(candidates) == 0 {
			continue
		}
		entry := codexModelCatalogEntry(reference, slug)
		catalog.Models = append(catalog.Models, entry)
		known[slug] = entry
		added++
	}
	// Pin the bundled catalog whenever the explicitly selected model is known,
	// even if it is already visible. Codex may otherwise replace the bundled
	// entry with provider-discovered metadata after startup. Those remote entries
	// commonly omit supported_reasoning_levels, which makes codex-acp suppress
	// the reasoning_effort config option.
	pinnedCurrent := current != "" && known[current] != nil
	if added == 0 && promoted == 0 && !pinnedCurrent {
		return ""
	}

	codexDir := filepath.Join(outputDir, ".codex")
	if err := os.MkdirAll(codexDir, 0755); err != nil {
		log.Printf("[COMPILE-SETTINGS] Skipping Codex model catalog: %v", err)
		return ""
	}
	encoded, err := json.Marshal(catalog)
	if err != nil {
		log.Printf("[COMPILE-SETTINGS] Skipping Codex model catalog: %v", err)
		return ""
	}
	catalogPath := filepath.Join(codexDir, CodexModelCatalogFile)
	if err := os.WriteFile(catalogPath, encoded, 0644); err != nil {
		log.Printf("[COMPILE-SETTINGS] Skipping Codex model catalog: %v", err)
		return ""
	}
	log.Printf("[COMPILE-SETTINGS] Registered %d, promoted %d, and pinned selected=%t Codex model candidate(s) in %s", added, promoted, pinnedCurrent, catalogPath)
	return catalogPath
}

// codexModelCatalogEnv narrows the session environment to the keys the catalog
// generator needs. A resolved Codex connection owns the session model, so its
// value is preferred over the profile environment.
func codexModelCatalogEnv(settings *SessionSettings) map[string]string {
	env := map[string]string{}
	for _, key := range []string{"CODEX_PATH", CodexModelOptionsEnv, "CODEX_MODEL", "OPENAI_MODEL"} {
		if value := strings.TrimSpace(settings.Env[key]); value != "" {
			env[key] = value
		}
	}
	// An explicit per-session model is merged into config.toml for account-backed
	// Codex sessions instead of being exported as CODEX_MODEL. Read that value
	// before consulting the resolved connection so the startup catalog sees the
	// same model that codex-acp will start with.
	if model := codexModelFromConfigTOML(settings.Codex.ConfigTOML); model != "" {
		env["CODEX_MODEL"] = model
	}
	// codex-acp's supported startup interface carries the final per-session
	// model in CODEX_CONFIG. model_catalog_json cannot be applied there because
	// app-server has already loaded its catalog, but its model still tells us
	// which bundled entry must be made visible in the on-disk startup catalog.
	if model := codexModelFromACPConfig(settings.Env["CODEX_CONFIG"]); model != "" {
		env["CODEX_MODEL"] = model
	}
	if settings.CodexConnection != nil {
		if model := strings.TrimSpace(settings.CodexConnection.Model); model != "" {
			env["CODEX_MODEL"] = model
		}
	}
	return env
}

func codexModelFromACPConfig(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	config := map[string]any{}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		return ""
	}
	model, _ := config["model"].(string)
	return strings.TrimSpace(model)
}

func codexModelFromConfigTOML(content string) string {
	if strings.TrimSpace(content) == "" {
		return ""
	}
	config := map[string]any{}
	if err := toml.Unmarshal([]byte(content), &config); err != nil {
		return ""
	}
	model, _ := config["model"].(string)
	return strings.TrimSpace(model)
}

// codexModelOptionIDs parses CODEX_MODEL_OPTIONS. A JSON array is the canonical
// form; comma or newline separated values are accepted as a fallback.
func codexModelOptionIDs(env map[string]string) []string {
	raw := strings.TrimSpace(env[CodexModelOptionsEnv])
	if raw == "" {
		return nil
	}

	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		values = strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r'
		})
	}

	seen := map[string]bool{}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		id := strings.TrimSpace(value)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// codexBundledModelCatalog reads the catalog shipped with the installed Codex
// binary. --bundled skips the remote refresh and ignores model_catalog_json, so
// this always returns Codex's own entries.
func codexBundledModelCatalog(env map[string]string) (*codexModelCatalog, error) {
	codexPath := strings.TrimSpace(env["CODEX_PATH"])
	if codexPath == "" {
		codexPath = "codex"
	}

	ctx, cancel := context.WithTimeout(context.Background(), codexModelCatalogTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, codexPath, "debug", "models", "--bundled").Output()
	if err != nil {
		return nil, fmt.Errorf("codex debug models --bundled failed: %w", err)
	}

	var catalog codexModelCatalog
	if err := json.Unmarshal(output, &catalog); err != nil {
		return nil, fmt.Errorf("failed to parse the bundled Codex model catalog: %w", err)
	}
	if len(catalog.Models) == 0 {
		return nil, errors.New("bundled Codex model catalog is empty")
	}
	return &catalog, nil
}

// codexModelCatalogReference picks the entry cloned for custom models. The
// current model is preferred because its prompt scaffolding and tool settings
// best match what the session already runs.
func codexModelCatalogReference(models []map[string]any, current string) map[string]any {
	if current != "" {
		for _, model := range models {
			if slug, ok := model["slug"].(string); ok && slug == current {
				return model
			}
		}
	}
	for _, model := range models {
		if visibility, ok := model["visibility"].(string); ok && visibility == "list" {
			return model
		}
	}
	if len(models) > 0 {
		return models[0]
	}
	return nil
}

// codexModelCatalogEntry clones the reference entry and renames it. The clone
// keeps Codex's own instructions and tool configuration, which the catalog
// schema requires for every model.
func codexModelCatalogEntry(reference map[string]any, slug string) map[string]any {
	entry := make(map[string]any, len(reference)+1)
	for key, value := range reference {
		entry[key] = value
	}
	entry["slug"] = slug
	entry["display_name"] = slug
	entry["description"] = fmt.Sprintf("Custom model registered from the session profile (%s)", slug)
	// The reference entry may be hidden from the picker; candidates must not be.
	entry["visibility"] = "list"
	// Newer bundled models opt into "responses lite": tools travel as
	// additional_tools input items, which OpenAI-compatible providers behind a
	// custom base_url generally reject. Custom models use the classic format.
	entry["use_responses_lite"] = false
	delete(entry, "tool_mode")
	entry["experimental_supported_tools"] = []any{}
	return entry
}

// appendCodexModelCatalogConfig pins config.toml to the generated catalog.
func appendCodexModelCatalogConfig(content string, catalogPath string) string {
	line := "model_catalog_json = " + tomlString(catalogPath)
	content = removeTopLevelTOMLKey(content, "model_catalog_json")
	content = strings.TrimRight(content, "\n")
	if content == "" {
		return line + "\n"
	}
	return line + "\n" + content + "\n"
}
