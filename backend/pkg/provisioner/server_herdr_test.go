package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHerdrRPCForwardsAllowedMethod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses a POSIX shell")
	}
	dir := t.TempDir()
	hc := filepath.Join(dir, "hc")
	if err := os.WriteFile(hc, []byte("#!/bin/sh\nread request\nprintf '%s\\n' \"$request\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	body := `{"jsonrpc":"2.0","id":7,"method":"terminal.list","params":{"all":false}}`
	req := httptest.NewRequest(http.MethodPost, "/herdr/rpc", strings.NewReader(body))
	rec := httptest.NewRecorder()
	server := New(9001, "")
	defer server.closeHerdrRPC()
	server.handleHerdrRPC(rec, req)

	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || response["id"] != float64(7) || response["method"] != "terminal.list" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHerdrRPCMultiplexesConcurrentRequestsOverOneConnection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses a POSIX shell")
	}
	dir := t.TempDir()
	countFile := filepath.Join(dir, "connect-count")
	hc := filepath.Join(dir, "hc")
	script := "#!/bin/sh\nprintf 'started\\n' >> \"$HC_COUNT_FILE\"\nwhile IFS= read -r request; do printf '%s\\n' \"$request\"; done\n"
	if err := os.WriteFile(hc, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HC_COUNT_FILE", countFile)
	server := New(9001, "")
	defer server.closeHerdrRPC()

	const requests = 20
	responses := make([]*httptest.ResponseRecorder, requests)
	var wg sync.WaitGroup
	for index := 0; index < requests; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			// Reusing an id models independent browser clients. The broker must
			// still route each rewritten response to the right HTTP request.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			req := httptest.NewRequest(http.MethodPost, "/herdr/rpc", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"terminal.list"}`)).WithContext(ctx)
			responses[index] = httptest.NewRecorder()
			server.handleHerdrRPC(responses[index], req)
		}(index)
	}
	wg.Wait()

	for index, response := range responses {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"id":1`) {
			t.Fatalf("response %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
	}
	started, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(started), "started\n"); got != 1 {
		t.Fatalf("hc connect starts = %d, want 1", got)
	}
}

func TestHerdrRPCRejectsProcessControlMethods(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","id":8,"method":"terminal.run","params":{"line":"echo unsafe"}}`)
	req := httptest.NewRequest(http.MethodPost, "/herdr/rpc", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	New(9001, "").handleHerdrRPC(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":-32601`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHerdrRPCDoesNotRestartParkedCore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	if err := os.WriteFile(herdrParkMarkerPath(), []byte("parked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/herdr/rpc", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"terminal.list"}`))
	rec := httptest.NewRecorder()
	New(9001, "").handleHerdrRPC(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
