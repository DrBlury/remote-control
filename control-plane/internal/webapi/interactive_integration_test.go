package webapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/drblury/remote-controller/control-plane/internal/grpcserver"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/grpc/metadata"
)

// fakeStream is an in-process stand-in for an agent's SessionStream.
type fakeStream struct {
	ctx      context.Context
	toServer chan *pb.SessionFrame
	toAgent  chan *pb.SessionFrame
}

func (f *fakeStream) Recv() (*pb.SessionFrame, error) {
	select {
	case frame, ok := <-f.toServer:
		if !ok {
			return nil, io.EOF
		}
		return frame, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}

func (f *fakeStream) Send(frame *pb.SessionFrame) error {
	select {
	case f.toAgent <- frame:
		return nil
	case <-f.ctx.Done():
		return f.ctx.Err()
	}
}

func (f *fakeStream) Context() context.Context { return f.ctx }

func (f *fakeStream) SendHeader(metadata.MD) error { return nil }

// fakeAgent answers OpenSession and FileRequest messages the way the real
// agent does: a terminal that echoes, uploads that are collected in memory
// and a fixed download.
type fakeAgent struct {
	t   *testing.T
	srv *grpcserver.Server

	mu       sync.Mutex
	uploads  map[string][]byte
	requests []*pb.FileRequest
}

func startFakeAgent(t *testing.T, srv *grpcserver.Server, agentID string, capabilities ...string) *fakeAgent {
	t.Helper()
	conn := srv.Registry().Register(agentID, "session-"+agentID)
	srv.Registry().SetCapabilities(agentID, "session-"+agentID, capabilities)
	agent := &fakeAgent{t: t, srv: srv, uploads: map[string][]byte{}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		srv.Registry().Unregister(agentID, "session-"+agentID)
	})
	go func() {
		for envelope := range conn.SendCh {
			switch payload := envelope.Payload.(type) {
			case *pb.ServerEnvelope_OpenSession:
				go agent.serveSession(ctx, agentID, payload.OpenSession)
			case *pb.ServerEnvelope_FileRequest:
				agent.mu.Lock()
				agent.requests = append(agent.requests, payload.FileRequest)
				agent.mu.Unlock()
				srv.Sessions().DeliverFileResponse(agentID, agent.answerFile(payload.FileRequest))
			}
		}
	}()
	return agent
}

func (a *fakeAgent) answerFile(req *pb.FileRequest) *pb.FileResponse {
	var params map[string]any
	_ = json.Unmarshal([]byte(req.ParamsJson), &params)
	resp := &pb.FileResponse{RequestId: req.RequestId, Ok: true}
	switch {
	case params["path"] == "/missing":
		resp.Ok, resp.ErrorCode, resp.Error = false, "not_found", "no such file or directory"
	case req.Op == "list":
		resp.ResultJson = `{"path":"/srv","entries":[{"name":"a.txt","kind":"file","size":3}]}`
	default:
		resp.ResultJson = `{"done":true}`
	}
	return resp
}

func (a *fakeAgent) serveSession(ctx context.Context, agentID string, open *pb.OpenSession) {
	stream := &fakeStream{ctx: ctx, toServer: make(chan *pb.SessionFrame, 16), toAgent: make(chan *pb.SessionFrame, 16)}
	stream.toServer <- &pb.SessionFrame{Payload: &pb.SessionFrame_Attach{Attach: &pb.SessionAttach{SessionId: open.SessionId}}}
	attached := make(chan struct{})
	go func() {
		defer close(attached)
		_ = a.srv.Sessions().Attach(stream, func(id string) error {
			if id != agentID {
				return errors.New("wrong agent")
			}
			return nil
		})
	}()
	send := func(frame *pb.SessionFrame) {
		select {
		case stream.toServer <- frame:
		case <-attached:
		}
	}
	data := func(b []byte) *pb.SessionFrame { return &pb.SessionFrame{Payload: &pb.SessionFrame_Data{Data: b}} }
	control := func(s string) *pb.SessionFrame {
		return &pb.SessionFrame{Payload: &pb.SessionFrame_Control{Control: s}}
	}
	end := func(e *pb.SessionEnd) *pb.SessionFrame {
		return &pb.SessionFrame{Payload: &pb.SessionFrame_End{End: e}}
	}

	var params struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	_ = json.Unmarshal([]byte(open.ParamsJson), &params)

	switch open.Kind {
	case pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD:
		if params.Paths[0] == "/missing" {
			send(end(&pb.SessionEnd{Reason: "not_found", Error: "no such file"}))
			break
		}
		send(control(`{"type":"meta","name":"report \"q1\".txt","size":11}`))
		send(data([]byte("hello ")))
		send(data([]byte("world")))
		send(end(&pb.SessionEnd{Reason: "complete"}))
	case pb.SessionKind_SESSION_KIND_FILE_UPLOAD:
		if params.Path == "/exists" {
			send(end(&pb.SessionEnd{Reason: "already_exists", Error: "destination exists"}))
			break
		}
		var buf bytes.Buffer
		for frame := range stream.toAgent {
			if chunk := frame.GetData(); chunk != nil {
				buf.Write(chunk)
				continue
			}
			if frame.GetEnd() != nil {
				break
			}
		}
		a.mu.Lock()
		a.uploads[params.Path] = buf.Bytes()
		a.mu.Unlock()
		result, _ := json.Marshal(map[string]any{"type": "result", "path": params.Path, "size": buf.Len()})
		send(control(string(result)))
		send(end(&pb.SessionEnd{Reason: "complete"}))
	case pb.SessionKind_SESSION_KIND_TERMINAL:
		for frame := range stream.toAgent {
			switch payload := frame.Payload.(type) {
			case *pb.SessionFrame_Data:
				if string(payload.Data) == "exit" {
					send(end(&pb.SessionEnd{Reason: "exited", ExitCode: 3}))
					<-attached
					return
				}
				send(data(append([]byte("echo:"), payload.Data...)))
			case *pb.SessionFrame_Control:
				send(control(`{"type":"ack","of":` + payload.Control + `}`))
			case *pb.SessionFrame_End:
				return
			}
		}
	}
	<-attached
}

func (h *harness) createSession(agentID, kind, token string) (int, string, string) {
	h.t.Helper()
	code, body := h.do(http.MethodPost, "/api/v1/agents/"+agentID+"/sessions", token, map[string]any{"kind": kind, "params": map[string]any{"cols": 80, "rows": 24}})
	sessionID, _ := body["session_id"].(string)
	ticket, _ := body["ticket"].(string)
	return code, sessionID, ticket
}

func (h *harness) dialSession(sessionID string, header http.Header) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/v1/sessions/" + sessionID + "/socket"
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
	return conn, err
}

func readMessage(t *testing.T, conn *websocket.Conn) (websocket.MessageType, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read websocket: %v", err)
	}
	return typ, string(data)
}

func writeMessage(t *testing.T, conn *websocket.Conn, typ websocket.MessageType, data string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, typ, []byte(data)); err != nil {
		t.Fatalf("write websocket: %v", err)
	}
}

func TestTerminalSessionRelaysDataControlAndExit(t *testing.T) {
	h := newHarness(t)
	startFakeAgent(t, h.srv, "agent-1", "terminal", "files")

	if code, _, _ := h.createSession("agent-1", "terminal", viewerToken); code != http.StatusForbidden {
		t.Fatalf("viewer must not open terminals, got %d", code)
	}
	code, sessionID, ticket := h.createSession("agent-1", "terminal", operatorToken)
	if code != http.StatusCreated || sessionID == "" || ticket == "" {
		t.Fatalf("create session: %d %q %q", code, sessionID, ticket)
	}

	conn, err := h.dialSession(sessionID, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	writeMessage(t, conn, websocket.MessageText, `{"ticket":"`+ticket+`"}`)
	if typ, msg := readMessage(t, conn); typ != websocket.MessageText || !strings.Contains(msg, `"type":"ready"`) {
		t.Fatalf("expected ready, got %v %s", typ, msg)
	}

	writeMessage(t, conn, websocket.MessageBinary, "ls\r")
	if typ, msg := readMessage(t, conn); typ != websocket.MessageBinary || msg != "echo:ls\r" {
		t.Fatalf("expected echoed data, got %v %q", typ, msg)
	}
	writeMessage(t, conn, websocket.MessageText, `{"type":"resize","cols":120,"rows":40}`)
	if typ, msg := readMessage(t, conn); typ != websocket.MessageText || !strings.Contains(msg, `"cols":120`) {
		t.Fatalf("expected control round trip, got %v %q", typ, msg)
	}
	writeMessage(t, conn, websocket.MessageBinary, "exit")
	_, msg := readMessage(t, conn)
	var end map[string]any
	if err := json.Unmarshal([]byte(msg), &end); err != nil || end["type"] != "end" || end["exit_code"] != float64(3) {
		t.Fatalf("expected end with exit code 3, got %s", msg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("expected normal closure, got %v", err)
	}

	waitFor(t, func() bool { return h.srv.Sessions().ActiveSessions("agent-1") == 0 }, "session to be released")
	waitFor(t, func() bool { return h.hasAuditAction("session.close") }, "session.close audit event")
	if !h.hasAuditAction("session.open") {
		t.Fatal("expected session.open audit event")
	}
}

func TestSessionTicketIsRequiredAndSingleUse(t *testing.T) {
	h := newHarness(t)
	startFakeAgent(t, h.srv, "agent-1", "terminal")

	_, sessionID, _ := h.createSession("agent-1", "terminal", operatorToken)
	conn, err := h.dialSession(sessionID, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	writeMessage(t, conn, websocket.MessageText, `{"ticket":"not-the-ticket"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != 4401 {
		t.Fatalf("expected 4401 for a wrong ticket, got %v", err)
	}

	_, sessionID, ticket := h.createSession("agent-1", "terminal", operatorToken)
	first, err := h.dialSession(sessionID, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer first.CloseNow()
	writeMessage(t, first, websocket.MessageText, `{"ticket":"`+ticket+`"}`)
	readMessage(t, first) // ready

	second, err := h.dialSession(sessionID, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	writeMessage(t, second, websocket.MessageText, `{"ticket":"`+ticket+`"}`)
	if _, _, err := second.Read(ctx); websocket.CloseStatus(err) != 4401 {
		t.Fatalf("expected a reused ticket to be rejected, got %v", err)
	}
}

func TestSessionSocketRejectsCrossOriginPages(t *testing.T) {
	h := newHarness(t)
	startFakeAgent(t, h.srv, "agent-1", "terminal")
	_, sessionID, _ := h.createSession("agent-1", "terminal", operatorToken)
	header := http.Header{"Origin": []string{"https://evil.example"}}
	if _, err := h.dialSession(sessionID, header); err == nil {
		t.Fatal("expected the handshake from a foreign origin to fail")
	}
}

func TestInteractiveFeaturesNeedAConnectedCapableAgent(t *testing.T) {
	h := newHarness(t)
	startFakeAgent(t, h.srv, "agent-1", "files")

	code, body := h.do(http.MethodPost, "/api/v1/agents/agent-2/sessions", operatorToken, map[string]any{"kind": "terminal"})
	if code != http.StatusConflict || errorCode(body) != "agent_offline" {
		t.Fatalf("offline agent: %d %v", code, body)
	}
	code, body = h.do(http.MethodPost, "/api/v1/agents/agent-1/sessions", operatorToken, map[string]any{"kind": "desktop"})
	if code != http.StatusConflict || errorCode(body) != "feature_unavailable" {
		t.Fatalf("missing capability: %d %v", code, body)
	}
	code, _ = h.do(http.MethodPost, "/api/v1/agents/agent-1/sessions", operatorToken, map[string]any{"kind": "shell"})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown kind: %d", code)
	}

	code, body = h.do(http.MethodGet, "/api/v1/agents/agent-1", viewerToken, nil)
	agent, _ := body["agent"].(map[string]any)
	if code != http.StatusOK || len(agent["capabilities"].([]any)) != 1 {
		t.Fatalf("expected capabilities in the agent view: %v", body)
	}
	code, body = h.do(http.MethodGet, "/api/v1/session", operatorToken, nil)
	permissions, _ := body["permissions"].(map[string]any)
	if code != http.StatusOK || permissions["terminal"] != true || permissions["files"] != true {
		t.Fatalf("operator permissions: %v", body)
	}
	_, body = h.do(http.MethodGet, "/api/v1/session", viewerToken, nil)
	permissions, _ = body["permissions"].(map[string]any)
	if permissions["files"] != false || permissions["desktop"] != false {
		t.Fatalf("viewer permissions: %v", body)
	}
}

func TestFileListingAndOperations(t *testing.T) {
	h := newHarness(t)
	agent := startFakeAgent(t, h.srv, "agent-1", "files")

	if code, _ := h.do(http.MethodGet, "/api/v1/agents/agent-1/files?path=/srv", viewerToken, nil); code != http.StatusForbidden {
		t.Fatalf("viewer listing: %d", code)
	}
	code, body := h.do(http.MethodGet, "/api/v1/agents/agent-1/files?path=/srv", operatorToken, nil)
	if code != http.StatusOK || body["path"] != "/srv" {
		t.Fatalf("list: %d %v", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/v1/agents/agent-1/files?path=/missing", operatorToken, nil)
	if code != http.StatusNotFound || errorCode(body) != "not_found" {
		t.Fatalf("missing path: %d %v", code, body)
	}
	code, _ = h.do(http.MethodPost, "/api/v1/agents/agent-1/files/ops", operatorToken, map[string]any{"op": "chmod", "path": "/srv"})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown op: %d", code)
	}
	code, body = h.do(http.MethodPost, "/api/v1/agents/agent-1/files/ops", operatorToken, map[string]any{"op": "delete", "paths": []string{"/srv/a.txt"}})
	if code != http.StatusOK || body["done"] != true {
		t.Fatalf("delete: %d %v", code, body)
	}
	agent.mu.Lock()
	last := agent.requests[len(agent.requests)-1]
	agent.mu.Unlock()
	if last.Op != "delete" || last.OperatorId != "otto" || strings.Contains(last.ParamsJson, `"op"`) {
		t.Fatalf("unexpected request forwarded: %+v", last)
	}
	if !h.hasAuditAction("file.delete") {
		t.Fatal("expected file.delete audit event")
	}
	if h.hasAuditAction("file.list") {
		t.Fatal("listing must not be audited")
	}
}

func TestUploadStreamsLargeBodies(t *testing.T) {
	h := newHarness(t)
	agent := startFakeAgent(t, h.srv, "agent-1", "files")

	// Larger than the JSON body limit and than one chunk.
	payload := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	status, body := h.upload("/srv/big.bin", payload, operatorToken)
	if status != http.StatusCreated || body["size"] != float64(len(payload)) || body["path"] != "/srv/big.bin" {
		t.Fatalf("upload: %d %v", status, body)
	}
	agent.mu.Lock()
	received := agent.uploads["/srv/big.bin"]
	agent.mu.Unlock()
	if !bytes.Equal(received, payload) {
		t.Fatalf("agent received %d bytes, want %d", len(received), len(payload))
	}

	status, body = h.upload("/exists", []byte("x"), operatorToken)
	if status != http.StatusConflict || errorCode(body) != "already_exists" {
		t.Fatalf("existing destination: %d %v", status, body)
	}
	if status, _ := h.upload("/srv/x", []byte("x"), viewerToken); status != http.StatusForbidden {
		t.Fatalf("viewer upload: %d", status)
	}
	waitFor(t, func() bool { return h.srv.Sessions().ActiveSessions("agent-1") == 0 }, "upload sessions to be released")
}

func TestDownloadLinksAreSingleUse(t *testing.T) {
	h := newHarness(t)
	startFakeAgent(t, h.srv, "agent-1", "files")

	code, body := h.do(http.MethodPost, "/api/v1/agents/agent-1/files/downloads", operatorToken, map[string]any{"paths": []string{"/srv/report.txt"}})
	url, _ := body["url"].(string)
	if code != http.StatusCreated || !strings.HasPrefix(url, "/api/v1/downloads/") {
		t.Fatalf("create download: %d %v", code, body)
	}

	resp, err := http.Get(h.ts.URL + url)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	content, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(content) != "hello world" {
		t.Fatalf("download: %d %q", resp.StatusCode, content)
	}
	if disposition := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(disposition, "attachment;") || strings.Contains(disposition, `\"`) {
		t.Fatalf("unexpected Content-Disposition %q", disposition)
	}
	if resp.Header.Get("Content-Length") != "11" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected headers %v", resp.Header)
	}

	again, err := http.Get(h.ts.URL + url)
	if err != nil {
		t.Fatalf("second download: %v", err)
	}
	again.Body.Close()
	if again.StatusCode != http.StatusNotFound {
		t.Fatalf("a download link must work once, got %d", again.StatusCode)
	}

	_, body = h.do(http.MethodPost, "/api/v1/agents/agent-1/files/downloads", operatorToken, map[string]any{"paths": []string{"/missing"}})
	missing, err := http.Get(h.ts.URL + body["url"].(string))
	if err != nil {
		t.Fatalf("download missing: %v", err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing file: %d", missing.StatusCode)
	}
	if code, _ := h.do(http.MethodPost, "/api/v1/agents/agent-1/files/downloads", operatorToken, map[string]any{"paths": []string{}}); code != http.StatusBadRequest {
		t.Fatalf("empty paths: %d", code)
	}
}

func (h *harness) upload(path string, payload []byte, token string) (int, map[string]any) {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPut, h.ts.URL+"/api/v1/agents/agent-1/files/content?path="+path, bytes.NewReader(payload))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded
}

func (h *harness) hasAuditAction(action string) bool {
	_, body := h.do(http.MethodGet, "/api/v1/audit?page_size=200", adminToken, nil)
	events, _ := body["events"].([]any)
	for _, raw := range events {
		if event, ok := raw.(map[string]any); ok && event["action"] == action {
			return true
		}
	}
	return false
}

func errorCode(body map[string]any) string {
	if errBody, ok := body["error"].(map[string]any); ok {
		code, _ := errBody["code"].(string)
		return code
	}
	return ""
}

func waitFor(t *testing.T, condition func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
