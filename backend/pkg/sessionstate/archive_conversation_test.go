package sessionstate

import (
	"archive/tar"
	"bytes"
	"io"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func archiveEntries(t *testing.T, data []byte) []string {
	t.Helper()
	zr, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	sort.Strings(names)
	return names
}

func conversationWorkspace(t *testing.T) (home, cwd, id string) {
	t.Helper()
	home, cwd = t.TempDir(), t.TempDir()
	runTestGit(t, cwd, "init")
	runTestGit(t, cwd, "config", "user.email", "test@example.com")
	runTestGit(t, cwd, "config", "user.name", "Test")
	mustWrite(t, filepath.Join(cwd, "tracked.txt"), "base\n")
	runTestGit(t, cwd, "add", ".")
	runTestGit(t, cwd, "commit", "-m", "base")
	mustWrite(t, filepath.Join(cwd, "tracked.txt"), "base\nchanged\n")
	mustWrite(t, filepath.Join(cwd, "untracked.bin"), strings.Repeat("x", 1<<20))
	id = "88888888-8888-8888-8888-888888888888"
	mustWrite(t, filepath.Join(cwd, ".acp-session-id"), id)
	mustWrite(t, filepath.Join(home, ".claude", "projects", "p", id+".jsonl"), "turn1\n")
	mustWrite(t, filepath.Join(home, ".session", "acp-history.jsonl"), "turn1\n")
	return home, cwd, id
}

func TestPackConversationOmitsWorkspace(t *testing.T) {
	home, cwd, id := conversationWorkspace(t)
	var archive bytes.Buffer
	if err := PackConversation(&archive, "claude-acp", id, home, cwd); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"cwd/.acp-session-id",
		"home/.claude/projects/p/" + id + ".jsonl",
		"home/.session/acp-history.jsonl",
	}
	if got := archiveEntries(t, archive.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func TestPackConversationRestoresConversationAndKeepsWorkspace(t *testing.T) {
	home, cwd, id := conversationWorkspace(t)
	var archive bytes.Buffer
	if err := PackConversation(&archive, "claude-acp", id, home, cwd); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(cwd, "tracked.txt"), "base\nchanged\nnewer\n")
	runTestGit(t, cwd, "commit", "-am", "local")
	head := runTestGit(t, cwd, "rev-parse", "HEAD")

	for name, unpack := range map[string]func(io.Reader, string, string) error{"UnpackMissing": UnpackMissing, "Unpack": Unpack} {
		t.Run(name, func(t *testing.T) {
			dstHome := t.TempDir()
			if err := unpack(bytes.NewReader(archive.Bytes()), dstHome, cwd); err != nil {
				t.Fatal(err)
			}
			assertFile(t, filepath.Join(dstHome, ".claude", "projects", "p", id+".jsonl"), "turn1\n")
			assertFile(t, filepath.Join(dstHome, ".session", "acp-history.jsonl"), "turn1\n")
			assertFile(t, filepath.Join(cwd, "tracked.txt"), "base\nchanged\nnewer\n")
			if got := runTestGit(t, cwd, "rev-parse", "HEAD"); got != head {
				t.Fatalf("HEAD = %q, want %q", got, head)
			}
		})
	}
}

func TestPackClaudeTranscriptCreatesMinimalResumeSnapshot(t *testing.T) {
	id := "99999999-9999-9999-9999-999999999999"
	transcript := bytes.NewReader([]byte("{\"sessionId\":\"" + id + "\"}\n"))
	var archive bytes.Buffer
	if err := PackClaudeTranscript(&archive, id, transcript); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"cwd/.acp-session-id",
		"home/.claude/projects/-ccplant-import/" + id + ".jsonl",
		"home/.session/imported-claude-transcript",
	}
	if got := archiveEntries(t, archive.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	home, cwd := t.TempDir(), t.TempDir()
	if err := Unpack(bytes.NewReader(archive.Bytes()), home, cwd); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(cwd, ".acp-session-id"), id)
	assertFile(t, filepath.Join(home, ImportedClaudeTranscriptMarker), id)
	assertFile(t, filepath.Join(home, ".claude", "projects", "-ccplant-import", id+".jsonl"), transcriptString(id))
}

func transcriptString(id string) string { return "{\"sessionId\":\"" + id + "\"}\n" }

func TestPackConversationPreservesACPForkState(t *testing.T) {
	home, cwd, source := conversationWorkspace(t)
	const forkID = "5f0bef2d-481d-4698-b4bf-a04a226a721f"
	const childID = "99999999-9999-9999-9999-999999999999"
	files := map[string]string{
		".session/acp-history.jsonl.cursors.json":                            "source cursor state",
		".session/acp-history.jsonl.forks/" + forkID + ".id":                 childID,
		".session/acp-history.jsonl.forks/" + forkID + ".jsonl":              "fork history",
		".session/acp-history.jsonl.forks/" + forkID + ".jsonl.cursors.json": "fork cursor state",
		".claude/projects/p/" + childID + ".jsonl":                           "fork transcript",
	}
	for path, content := range files {
		mustWrite(t, filepath.Join(home, path), content)
	}
	var archive bytes.Buffer
	if err := PackConversation(&archive, "claude-acp", source, home, cwd); err != nil {
		t.Fatal(err)
	}
	destination := t.TempDir()
	if err := Unpack(bytes.NewReader(archive.Bytes()), destination, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for path, content := range files {
		assertFile(t, filepath.Join(destination, path), content)
	}
	var promoted bytes.Buffer
	if err := PromoteFork(&promoted, bytes.NewReader(archive.Bytes()), forkID); err != nil {
		t.Fatal(err)
	}
	forkHome, forkCWD := t.TempDir(), t.TempDir()
	if err := Unpack(&promoted, forkHome, forkCWD); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(forkCWD, ".acp-session-id"), childID)
	assertFile(t, filepath.Join(forkHome, ".session/acp-history.jsonl"), "fork history")
	assertFile(t, filepath.Join(forkHome, ".session/acp-history.jsonl.cursors.json"), "fork cursor state")
}

func TestPromoteForkKeepsCodexParentRollout(t *testing.T) {
	home, cwd, source := conversationWorkspace(t)
	const forkID = "5f0bef2d-481d-4698-b4bf-a04a226a721f"
	const childID = "99999999-9999-4999-8999-999999999999"
	mustWrite(t, filepath.Join(home, ".session/acp-history.jsonl.forks", forkID+".id"), childID)
	rollout := func(id string) string { return filepath.Join(".codex/sessions", "rollout-"+id+".jsonl") }
	for _, id := range []string{source, childID} {
		mustWrite(t, filepath.Join(home, rollout(id)), id)
	}
	var snapshot, promoted bytes.Buffer
	if err := PackConversation(&snapshot, "codex-acp", source, home, cwd); err != nil {
		t.Fatal(err)
	}
	if err := PromoteFork(&promoted, &snapshot, forkID); err != nil {
		t.Fatal(err)
	}
	dstHome, dstCWD := t.TempDir(), t.TempDir()
	if err := Unpack(&promoted, dstHome, dstCWD); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dstCWD, ".acp-session-id"), childID)
	assertFile(t, filepath.Join(dstHome, rollout(source)), source)
	assertFile(t, filepath.Join(dstHome, rollout(childID)), childID)
}
