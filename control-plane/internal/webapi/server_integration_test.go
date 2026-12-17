package webapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/events"
	"github.com/drblury/remote-controller/control-plane/internal/grpcserver"
	"github.com/drblury/remote-controller/control-plane/internal/store"
	"github.com/drblury/remote-controller/control-plane/internal/testdb"
	"github.com/drblury/remote-controller/control-plane/internal/webapi"
)

const (
	adminToken    = "Bearer test-admin-token"
	operatorToken = "Bearer operator:otto"
	viewerToken   = "Bearer operator:vera"
)

type harness struct {
	t   *testing.T
	st  *store.Store
	srv *grpcserver.Server
	ts  *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st := testdb.New(t)
	ctx := context.Background()
	for operator, role := range map[string]string{"otto": "operator", "vera": "viewer", "dev-admin": "admin"} {
		if err := st.EnsureOperator(ctx, operator, operator); err != nil {
			t.Fatalf("ensure operator: %v", err)
		}
		if err := st.EnsureRoleBinding(ctx, operator, role); err != nil {
			t.Fatalf("ensure role binding: %v", err)
		}
	}
	for _, agentID := range []string{"agent-1", "agent-2"} {
		if err := st.UpsertAgent(ctx, store.AgentRecord{
			ID: agentID, Fingerprint: agentID + "-fp", Hostname: "host-" + agentID,
			OS: "linux", Arch: "amd64", AgentVersion: "test", Labels: map[string]string{"env": "test"},
		}); err != nil {
			t.Fatalf("upsert agent: %v", err)
		}
	}

	srv := grpcserver.New(st, "test-admin-token", slog.New(slog.NewTextHandler(io.Discard, nil)))
	api := webapi.New(webapi.Options{
		Store:     st,
		Auth:      srv.Authenticator(),
		Control:   srv,
		Events:    srv.Events(),
		Presence:  srv.Registry(),
		Sessions:  srv.Sessions(),
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version:   "test",
		KeepAlive: 200 * time.Millisecond,
	})
	ts := httptest.NewServer(api)
	t.Cleanup(func() {
		srv.Events().Close()
		ts.Close()
	})
	return &harness{t: t, st: st, srv: srv, ts: ts}
}

func (h *harness) do(method, path, token string, body any) (int, map[string]any) {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal body: %v", err)
		}
		reader = strings.NewReader(string(payload))
	}
	req, err := http.NewRequest(method, h.ts.URL+path, reader)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded
}

func (h *harness) createCommand(key string, agents ...string) map[string]any {
	h.t.Helper()
	code, body := h.do(http.MethodPost, "/api/v1/commands", operatorToken, map[string]any{
		"idempotency_key": key,
		"agent_ids":       agents,
		"spec":            map[string]any{"shell": true, "shell_command": "echo hi", "timeout_seconds": 30},
	})
	if code != http.StatusCreated {
		h.t.Fatalf("create command: expected 201, got %d %v", code, body)
	}
	return body["command"].(map[string]any)
}

func TestSessionAndRBAC(t *testing.T) {
	h := newHarness(t)

	code, body := h.do(http.MethodGet, "/api/v1/session", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", code)
	}
	if errBody, _ := body["error"].(map[string]any); errBody["code"] != "unauthenticated" {
		t.Fatalf("unexpected error body %v", body)
	}
	if code, _ := h.do(http.MethodGet, "/api/v1/session", "Bearer wrong", nil); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", code)
	}

	code, body = h.do(http.MethodGet, "/api/v1/session", adminToken, nil)
	if code != http.StatusOK || body["operator_id"] != "dev-admin" {
		t.Fatalf("unexpected admin session %d %v", code, body)
	}
	if perms := body["permissions"].(map[string]any); perms["view_audit"] != true || perms["run_commands"] != true {
		t.Fatalf("unexpected admin permissions %v", perms)
	}

	code, body = h.do(http.MethodGet, "/api/v1/session", viewerToken, nil)
	if code != http.StatusOK {
		t.Fatalf("viewer session: %d", code)
	}
	if perms := body["permissions"].(map[string]any); perms["run_commands"] != false || perms["view_audit"] != false {
		t.Fatalf("unexpected viewer permissions %v", perms)
	}

	code, _ = h.do(http.MethodPost, "/api/v1/commands", viewerToken, map[string]any{
		"idempotency_key": "viewer-attempt",
		"agent_ids":       []string{"agent-1"},
		"spec":            map[string]any{"executable": "/bin/true"},
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected viewer create to be forbidden, got %d", code)
	}
	if code, _ := h.do(http.MethodGet, "/api/v1/audit", operatorToken, nil); code != http.StatusForbidden {
		t.Fatalf("expected operator audit read to be forbidden, got %d", code)
	}
	if code, _ := h.do(http.MethodGet, "/api/v1/nope", adminToken, nil); code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown endpoint, got %d", code)
	}
}

func TestCommandLifecycleOverHTTP(t *testing.T) {
	h := newHarness(t)

	command := h.createCommand("http-key-1", "agent-1", "agent-2", "agent-1")
	commandID := command["id"].(string)
	targets := command["targets"].([]any)
	if len(targets) != 2 {
		t.Fatalf("expected duplicate agent ids to be collapsed into 2 targets, got %d", len(targets))
	}
	if command["status"] != store.CommandStatusPending {
		t.Fatalf("offline agents must leave the command pending, got %v", command["status"])
	}
	if command["summary"] != "echo hi" {
		t.Fatalf("unexpected summary %v", command["summary"])
	}

	// Same key and payload: deduplicated, 200.
	code, body := h.do(http.MethodPost, "/api/v1/commands", operatorToken, map[string]any{
		"idempotency_key": "http-key-1",
		"agent_ids":       []string{"agent-2", "agent-1"},
		"spec":            map[string]any{"shell": true, "shell_command": "echo hi", "timeout_seconds": 30},
	})
	if code != http.StatusOK || body["deduplicated"] != true {
		t.Fatalf("expected deduplicated 200, got %d %v", code, body)
	}
	// Same key, different payload: conflict.
	code, _ = h.do(http.MethodPost, "/api/v1/commands", operatorToken, map[string]any{
		"idempotency_key": "http-key-1",
		"agent_ids":       []string{"agent-1"},
		"spec":            map[string]any{"shell": true, "shell_command": "echo other"},
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 for idempotency conflict, got %d", code)
	}

	for name, payload := range map[string]map[string]any{
		"unknown agent":    {"idempotency_key": "bad-1", "agent_ids": []string{"ghost"}, "spec": map[string]any{"executable": "/bin/true"}},
		"no agents":        {"idempotency_key": "bad-2", "agent_ids": []string{}, "spec": map[string]any{"executable": "/bin/true"}},
		"empty shell":      {"idempotency_key": "bad-3", "agent_ids": []string{"agent-1"}, "spec": map[string]any{"shell": true}},
		"no executable":    {"idempotency_key": "bad-4", "agent_ids": []string{"agent-1"}, "spec": map[string]any{}},
		"no idempotency":   {"agent_ids": []string{"agent-1"}, "spec": map[string]any{"executable": "/bin/true"}},
		"unknown field":    {"idempotency_key": "bad-5", "agent_ids": []string{"agent-1"}, "spec": map[string]any{"executable": "/bin/true"}, "bogus": 1},
		"bad env variable": {"idempotency_key": "bad-6", "agent_ids": []string{"agent-1"}, "spec": map[string]any{"executable": "/bin/true", "environment": map[string]string{"A=B": "c"}}},
	} {
		if code, body := h.do(http.MethodPost, "/api/v1/commands", operatorToken, payload); code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d %v", name, code, body)
		}
	}

	code, body = h.do(http.MethodGet, "/api/v1/commands?page_size=10", viewerToken, nil)
	if code != http.StatusOK || body["total"].(float64) != 1 {
		t.Fatalf("unexpected command list %d %v", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/v1/commands?agent_id=agent-2", viewerToken, nil)
	if code != http.StatusOK || body["total"].(float64) != 1 {
		t.Fatalf("expected agent filter to match, got %d %v", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/v1/commands?status=succeeded", viewerToken, nil)
	if code != http.StatusOK || body["total"].(float64) != 0 {
		t.Fatalf("expected status filter to exclude, got %d %v", code, body)
	}
	if code, _ := h.do(http.MethodGet, "/api/v1/commands/"+commandID, viewerToken, nil); code != http.StatusOK {
		t.Fatalf("get command: %d", code)
	}
	if code, _ := h.do(http.MethodGet, "/api/v1/commands/not-a-uuid", viewerToken, nil); code != http.StatusNotFound {
		t.Fatalf("expected 404 for malformed id, got %d", code)
	}

	code, body = h.do(http.MethodGet, "/api/v1/overview", viewerToken, nil)
	if code != http.StatusOK {
		t.Fatalf("overview: %d", code)
	}
	if body["queue_depth"].(float64) != 2 || body["agents"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("unexpected overview %v", body)
	}

	code, body = h.do(http.MethodGet, "/api/v1/agents/agent-1", viewerToken, nil)
	if code != http.StatusOK || len(body["recent_targets"].([]any)) != 1 {
		t.Fatalf("unexpected agent detail %d %v", code, body)
	}

	if code, _ := h.do(http.MethodPost, "/api/v1/commands/"+commandID+"/cancel", viewerToken, map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("expected viewer cancel to be forbidden, got %d", code)
	}
	code, body = h.do(http.MethodPost, "/api/v1/commands/"+commandID+"/cancel", operatorToken, map[string]any{"reason": "test"})
	if code != http.StatusOK || body["cancelled"] != true {
		t.Fatalf("unexpected cancel response %d %v", code, body)
	}
	if status := body["command"].(map[string]any)["status"]; status != store.CommandStatusCancelled {
		t.Fatalf("expected cancelled command, got %v", status)
	}

	code, body = h.do(http.MethodGet, "/api/v1/audit", adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("audit list: %d", code)
	}
	actions := map[string]bool{}
	for _, raw := range body["events"].([]any) {
		actions[raw.(map[string]any)["action"].(string)] = true
	}
	if !actions["command.create"] || !actions["command.cancel"] {
		t.Fatalf("expected create and cancel audit events, got %v", actions)
	}
}

func TestOutputStreamReplaysLiveChunksAndEnds(t *testing.T) {
	h := newHarness(t)
	command := h.createCommand("stream-key", "agent-1")
	targetID := command["targets"].([]any)[0].(map[string]any)["id"].(string)
	ctx := context.Background()

	if _, err := h.st.MarkTargetRunning(ctx, targetID); err != nil {
		t.Fatalf("mark running: %v", err)
	}
	for seq, data := range []string{"first\n", "second\n"} {
		if _, err := h.st.AppendOutputChunk(ctx, targetID, uint64(seq+1), "stdout", []byte(data)); err != nil {
			t.Fatalf("append chunk: %v", err)
		}
	}

	stream := openSSE(t, h.ts.URL+"/api/v1/targets/"+targetID+"/output/stream", viewerToken)
	defer stream.Close()

	replayed := stream.expect("chunks")
	var chunks []map[string]any
	_ = json.Unmarshal([]byte(replayed), &chunks)
	if len(chunks) != 2 || chunks[0]["data"] != "first\n" {
		t.Fatalf("unexpected replay %s", replayed)
	}
	stream.expect("status")

	// Live chunk, published the same way the agent stream handler does.
	if _, err := h.st.AppendOutputChunk(ctx, targetID, 3, "stderr", []byte("live\n")); err != nil {
		t.Fatalf("append live chunk: %v", err)
	}
	h.srv.Events().Publish(events.Event{Type: events.TypeOutput, TargetID: targetID, Chunk: &events.OutputChunk{Seq: 3, Stream: "stderr", Data: []byte("live\n"), CreatedAt: time.Now()}})
	live := stream.expect("chunks")
	if !strings.Contains(live, `"live\n"`) || !strings.Contains(live, `"stderr"`) {
		t.Fatalf("unexpected live chunk %s", live)
	}

	exit := int32(0)
	if _, err := h.st.CompleteTarget(ctx, targetID, store.TargetStatusSucceeded, &exit, ""); err != nil {
		t.Fatalf("complete target: %v", err)
	}
	h.srv.Events().Publish(events.Event{Type: events.TypeCommand, TargetID: targetID, Status: store.TargetStatusSucceeded})
	end := stream.expect("end")
	if !strings.Contains(end, `"succeeded"`) {
		t.Fatalf("unexpected end payload %s", end)
	}

	// Replaying a finished target from a sequence returns only newer chunks.
	again := openSSE(t, h.ts.URL+"/api/v1/targets/"+targetID+"/output/stream?from_seq=3", viewerToken)
	defer again.Close()
	tail := again.expect("chunks")
	if strings.Contains(tail, "first") || !strings.Contains(tail, "live") {
		t.Fatalf("expected only chunks from seq 3, got %s", tail)
	}
	again.expect("status")
	again.expect("end")
}

func TestEventsStreamPublishesCommandChanges(t *testing.T) {
	h := newHarness(t)
	stream := openSSE(t, h.ts.URL+"/api/v1/events", viewerToken)
	defer stream.Close()
	stream.expect("ready")

	command := h.createCommand("events-key", "agent-1")
	payload := stream.expect("command")
	if !strings.Contains(payload, command["id"].(string)) {
		t.Fatalf("expected event for created command, got %s", payload)
	}
}

func TestResetAgentIdentityAllowsRebinding(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	rebind := store.AgentRecord{ID: "agent-1", Fingerprint: "rotated-fp", Hostname: "host", OS: "linux", Arch: "amd64", AgentVersion: "test"}
	if err := h.st.UpsertAgent(ctx, rebind); !errors.Is(err, store.ErrFingerprintMismatch) {
		t.Fatalf("expected fingerprint mismatch before reset, got %v", err)
	}
	if code, _ := h.do(http.MethodPost, "/api/v1/agents/agent-1/reset-identity", operatorToken, nil); code != http.StatusForbidden {
		t.Fatalf("expected operator reset to be forbidden, got %d", code)
	}
	if code, _ := h.do(http.MethodPost, "/api/v1/agents/ghost/reset-identity", adminToken, nil); code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown agent, got %d", code)
	}
	if code, body := h.do(http.MethodPost, "/api/v1/agents/agent-1/reset-identity", adminToken, nil); code != http.StatusOK {
		t.Fatalf("reset identity: %d %v", code, body)
	}
	_, body := h.do(http.MethodGet, "/api/v1/agents/agent-1", viewerToken, nil)
	if body["agent"].(map[string]any)["identity_bound"] != false {
		t.Fatalf("expected agent to be unbound after reset, got %v", body["agent"])
	}
	if err := h.st.UpsertAgent(ctx, rebind); err != nil {
		t.Fatalf("expected rebinding after reset to succeed: %v", err)
	}
	if err := h.st.UpsertAgent(ctx, store.AgentRecord{ID: "agent-1", Fingerprint: "third-fp", Hostname: "h", OS: "linux", Arch: "amd64", AgentVersion: "t"}); !errors.Is(err, store.ErrFingerprintMismatch) {
		t.Fatalf("expected new binding to be enforced, got %v", err)
	}
	if err := h.st.UpsertAgent(ctx, store.AgentRecord{ID: "agent-3", Fingerprint: "rotated-fp", Hostname: "h", OS: "linux", Arch: "amd64", AgentVersion: "t"}); !errors.Is(err, store.ErrFingerprintMismatch) {
		t.Fatalf("expected a certificate to be usable by only one agent id, got %v", err)
	}
}

// ---- SSE test client ----

type sseClient struct {
	t      *testing.T
	resp   *http.Response
	events chan [2]string
	cancel context.CancelFunc
}

func openSSE(t *testing.T, url, token string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("new sse request: %v", err)
	}
	req.Header.Set("Authorization", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("open sse: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		t.Fatalf("unexpected sse response %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	c := &sseClient{t: t, resp: resp, events: make(chan [2]string, 64), cancel: cancel}
	go func() {
		defer close(c.events)
		reader := bufio.NewReader(resp.Body)
		var name, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			case line == "":
				if name != "" {
					c.events <- [2]string{name, data}
				}
				name, data = "", ""
			}
		}
	}()
	return c
}

func (c *sseClient) expect(name string) string {
	c.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-c.events:
			if !ok {
				c.t.Fatalf("stream closed while waiting for %q", name)
			}
			if ev[0] == name {
				return ev[1]
			}
		case <-deadline:
			c.t.Fatalf("timed out waiting for %q event", name)
		}
	}
}

func (c *sseClient) Close() {
	c.cancel()
	_ = c.resp.Body.Close()
}
