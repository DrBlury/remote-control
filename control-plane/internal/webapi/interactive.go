package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/drblury/remote-controller/control-plane/internal/sessions"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

// Optional agent features, as announced in AgentIdentity.capabilities.
const (
	capabilityTerminal = "terminal"
	capabilityFiles    = "files"
	capabilityDesktop  = "desktop"
)

// Interactive features let an operator act on a host directly, so they need
// the same roles as running commands.
var interactiveRoles = []string{"operator", "admin"}

// File operations the web client may request. Listing is not audited; every
// other operation is.
var fileOps = map[string]bool{
	"list":   false,
	"stat":   false,
	"mkdir":  true,
	"rename": true,
	"move":   true,
	"copy":   true,
	"delete": true,
}

const (
	uploadChunkSize   = 256 << 10
	maxSessionParams  = 4 << 10
	maxSocketMessage  = 1 << 20
	socketAuthTimeout = 10 * time.Second
	socketPingEvery   = 25 * time.Second
	transferEndWait   = 2 * time.Minute
	maxDownloadPaths  = 1000
)

// WebSocket close codes in the private range, mirroring HTTP statuses.
const (
	closeBadRequest   websocket.StatusCode = 4400
	closeUnauthorized websocket.StatusCode = 4401
	closeConflict     websocket.StatusCode = 4409
	closeTooMany      websocket.StatusCode = 4429
	closeAgentError   websocket.StatusCode = 4502
	closeTimeout      websocket.StatusCode = 4504
)

func (a *API) registerInteractive() {
	a.mux.HandleFunc("POST /api/v1/agents/{id}/sessions", a.handleCreateSession)
	a.mux.HandleFunc("GET /api/v1/sessions/{id}/socket", a.handleSessionSocket)
	a.mux.HandleFunc("GET /api/v1/agents/{id}/files", a.handleListFiles)
	a.mux.HandleFunc("POST /api/v1/agents/{id}/files/ops", a.handleFileOp)
	a.mux.HandleFunc("PUT /api/v1/agents/{id}/files/content", a.handleUpload)
	a.mux.HandleFunc("POST /api/v1/agents/{id}/files/downloads", a.handleCreateDownload)
	a.mux.HandleFunc("GET /api/v1/downloads/{id}", a.handleDownload)
}

// isStreamingUpload reports whether a request body is a file upload, which is
// exempt from the JSON body limit.
func isStreamingUpload(r *http.Request) bool {
	return r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/files/content")
}

func (a *API) capabilities(agentID string) []string {
	if a.presence == nil {
		return nil
	}
	return a.presence.Capabilities(agentID)
}

// requireFeature checks that the agent is connected and serves a feature.
func (a *API) requireFeature(w http.ResponseWriter, agentID, feature string) bool {
	if a.sessions == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "interactive sessions are not enabled on this control plane")
		return false
	}
	if !a.isConnected(agentID) {
		writeError(w, http.StatusConflict, "agent_offline", "the agent is not connected")
		return false
	}
	if !slices.Contains(a.capabilities(agentID), feature) {
		writeError(w, http.StatusConflict, "feature_unavailable", "this agent does not offer "+feature+" access; it may be disabled or need an upgrade")
		return false
	}
	return true
}

// writeSessionError maps broker and agent errors to HTTP responses.
func (a *API) writeSessionError(w http.ResponseWriter, r *http.Request, err error) {
	var agentErr *sessions.AgentError
	switch {
	case errors.As(err, &agentErr):
		statusCode := http.StatusBadGateway
		switch agentErr.Code {
		case "not_found":
			statusCode = http.StatusNotFound
		case "permission_denied":
			statusCode = http.StatusForbidden
		case "already_exists":
			statusCode = http.StatusConflict
		case "invalid_argument":
			statusCode = http.StatusBadRequest
		case "unsupported", "unavailable":
			statusCode = http.StatusConflict
		case "busy":
			statusCode = http.StatusTooManyRequests
		}
		code := agentErr.Code
		if code == "" {
			code = "agent_error"
		}
		writeError(w, statusCode, code, agentErr.Message)
	case errors.Is(err, sessions.ErrAgentOffline):
		writeError(w, http.StatusConflict, "agent_offline", "the agent is not connected")
	case errors.Is(err, sessions.ErrTooManySessions):
		writeError(w, http.StatusTooManyRequests, "too_many_sessions", err.Error())
	case errors.Is(err, sessions.ErrAttachTimeout), errors.Is(err, sessions.ErrRequestTimeout):
		writeError(w, http.StatusGatewayTimeout, "timeout", err.Error())
	case errors.Is(err, sessions.ErrInvalidReservation):
		writeError(w, http.StatusNotFound, "not_found", "this link has expired or was already used")
	case errors.Is(err, context.Canceled):
		// The client went away.
	default:
		a.internalError(w, r, err)
	}
}

func (a *API) audit(ctx context.Context, operatorID, action, subjectType, subjectID string, metadata map[string]any) {
	if err := a.auditor.Record(ctx, "operator", operatorID, action, subjectType, subjectID, metadata); err != nil {
		a.logger.Error("record audit event failed", "action", action, "error", err)
	}
}

// ---- terminal and desktop sessions ----

type createSessionRequest struct {
	Kind   string          `json:"kind"`
	Params json.RawMessage `json:"params"`
}

func (a *API) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, interactiveRoles...)
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	var req createSessionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var kind pb.SessionKind
	switch req.Kind {
	case capabilityTerminal:
		kind = pb.SessionKind_SESSION_KIND_TERMINAL
	case capabilityDesktop:
		kind = pb.SessionKind_SESSION_KIND_DESKTOP
	default:
		writeError(w, http.StatusBadRequest, "invalid_argument", `kind must be "terminal" or "desktop"`)
		return
	}
	params := req.Params
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage("{}")
	}
	var object map[string]any
	if len(params) > maxSessionParams || json.Unmarshal(params, &object) != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "params must be a small JSON object")
		return
	}
	if !a.requireFeature(w, agentID, req.Kind) {
		return
	}

	reservation := a.sessions.Reserve(sessions.Reservation{
		AgentID:    agentID,
		OperatorID: op.ID,
		Kind:       kind,
		Params:     params,
	}, true)
	a.audit(r.Context(), op.ID, "session.open", "agent", agentID, map[string]any{"kind": req.Kind})
	writeJSON(w, http.StatusCreated, map[string]any{
		"session_id": reservation.ID,
		"ticket":     reservation.Ticket,
		"expires_at": reservation.ExpiresAt.UTC(),
	})
}

type socketAuth struct {
	Ticket string `json:"ticket"`
}

type socketEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
	ExitCode  *int32 `json:"exit_code,omitempty"`
}

// handleSessionSocket bridges a browser WebSocket to an agent session. The
// URL carries the reservation ID; the ticket is sent as the first message so
// it never appears in URLs or logs. Binary messages carry session data and
// text messages carry JSON control messages, in both directions.
func (a *API) handleSessionSocket(w http.ResponseWriter, r *http.Request) {
	if a.sessions == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "interactive sessions are not enabled on this control plane")
		return
	}
	// The server's read timeout would otherwise cut long-lived sockets.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  a.allowedOrigins,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		a.logger.Warn("websocket upgrade failed", "error", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxSocketMessage)
	ctx := r.Context()

	authCtx, cancel := context.WithTimeout(ctx, socketAuthTimeout)
	_, message, err := conn.Read(authCtx)
	cancel()
	if err != nil {
		conn.Close(closeUnauthorized, "expected session ticket")
		return
	}
	var auth socketAuth
	if json.Unmarshal(message, &auth) != nil || auth.Ticket == "" {
		conn.Close(closeBadRequest, "expected session ticket")
		return
	}
	reservation, err := a.sessions.Claim(r.PathValue("id"), auth.Ticket,
		pb.SessionKind_SESSION_KIND_TERMINAL, pb.SessionKind_SESSION_KIND_DESKTOP)
	if err != nil {
		conn.Close(closeUnauthorized, "session ticket is invalid or expired")
		return
	}

	session, err := a.sessions.Open(ctx, reservation)
	if err != nil {
		code, reason := socketCloseFor(err)
		conn.Close(code, reason)
		return
	}
	defer session.Close()

	started := time.Now()
	a.logger.Info("interactive session started", "session_id", session.ID, "agent_id", reservation.AgentID, "kind", reservation.Kind.String(), "operator_id", reservation.OperatorID)
	result := a.bridge(ctx, conn, session)
	a.logger.Info("interactive session ended", "session_id", session.ID, "agent_id", reservation.AgentID, "reason", result.reason, "duration", time.Since(started).Round(time.Millisecond))

	auditCtx, cancelAudit := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelAudit()
	a.audit(auditCtx, reservation.OperatorID, "session.close", "agent", reservation.AgentID, map[string]any{
		"kind":          strings.ToLower(strings.TrimPrefix(reservation.Kind.String(), "SESSION_KIND_")),
		"session_id":    session.ID,
		"duration_ms":   time.Since(started).Milliseconds(),
		"reason":        result.reason,
		"bytes_to_host": result.bytesIn,
		"bytes_to_user": result.bytesOut,
	})
}

type bridgeResult struct {
	reason   string
	bytesIn  int64
	bytesOut int64
}

func (a *API) bridge(ctx context.Context, conn *websocket.Conn, session *sessions.Session) bridgeResult {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var bytesIn, bytesOut atomic.Int64
	reasons := make(chan string, 3)

	writeEvent := func(event socketEvent) error {
		payload, _ := json.Marshal(event)
		return conn.Write(ctx, websocket.MessageText, payload)
	}
	if err := writeEvent(socketEvent{Type: "ready", SessionID: session.ID}); err != nil {
		return bridgeResult{reason: "operator disconnected"}
	}

	// Agent to browser.
	go func() {
		for {
			frame, err := session.Recv()
			if err != nil {
				_ = writeEvent(socketEvent{Type: "end", Reason: "agent disconnected", Error: "the connection to the agent was lost"})
				conn.Close(closeAgentError, "agent disconnected")
				reasons <- "agent disconnected"
				return
			}
			switch payload := frame.Payload.(type) {
			case *pb.SessionFrame_Data:
				bytesOut.Add(int64(len(payload.Data)))
				if err := conn.Write(ctx, websocket.MessageBinary, payload.Data); err != nil {
					reasons <- "operator disconnected"
					return
				}
			case *pb.SessionFrame_Control:
				if err := conn.Write(ctx, websocket.MessageText, []byte(payload.Control)); err != nil {
					reasons <- "operator disconnected"
					return
				}
			case *pb.SessionFrame_End:
				end := payload.End
				exitCode := end.GetExitCode()
				_ = writeEvent(socketEvent{Type: "end", Reason: end.GetReason(), Error: end.GetError(), ExitCode: &exitCode})
				conn.Close(websocket.StatusNormalClosure, "session ended")
				reason := end.GetReason()
				if reason == "" {
					reason = "ended by agent"
				}
				reasons <- reason
				return
			}
		}
	}()

	// Browser to agent.
	go func() {
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				_ = session.SendEnd("operator disconnected")
				reasons <- "closed by operator"
				return
			}
			if typ == websocket.MessageBinary {
				bytesIn.Add(int64(len(data)))
				err = session.SendData(data)
			} else {
				err = session.SendControl(string(data))
			}
			if err != nil {
				conn.Close(closeAgentError, "agent disconnected")
				reasons <- "agent disconnected"
				return
			}
		}
	}()

	// Keep proxies from closing idle sockets and notice dead peers.
	go func() {
		ticker := time.NewTicker(socketPingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pingCtx, cancelPing := context.WithTimeout(ctx, 15*time.Second)
				err := conn.Ping(pingCtx)
				cancelPing()
				if err != nil {
					if ctx.Err() == nil {
						reasons <- "operator connection lost"
					}
					return
				}
			}
		}
	}()

	var reason string
	select {
	case reason = <-reasons:
	case <-ctx.Done():
		reason = "operator disconnected"
	}
	return bridgeResult{reason: reason, bytesIn: bytesIn.Load(), bytesOut: bytesOut.Load()}
}

func socketCloseFor(err error) (websocket.StatusCode, string) {
	var agentErr *sessions.AgentError
	switch {
	case errors.As(err, &agentErr):
		return closeAgentError, truncateReason(agentErr.Message)
	case errors.Is(err, sessions.ErrAgentOffline):
		return closeConflict, "the agent is not connected"
	case errors.Is(err, sessions.ErrTooManySessions):
		return closeTooMany, "too many open sessions for this agent"
	case errors.Is(err, sessions.ErrAttachTimeout):
		return closeTimeout, "the agent did not respond in time"
	default:
		return websocket.StatusInternalError, "could not open the session"
	}
}

// truncateReason keeps a close reason within the 123-byte protocol limit.
func truncateReason(reason string) string {
	const limit = 120
	if len(reason) <= limit {
		return reason
	}
	cut := limit
	for cut > 0 && !utf8RuneStart(reason[cut]) {
		cut--
	}
	return reason[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ---- files ----

func (a *API) handleListFiles(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, interactiveRoles...)
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	if !a.requireFeature(w, agentID, capabilityFiles) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result, err := a.sessions.FileRequest(ctx, agentID, op.ID, "list", map[string]any{"path": r.URL.Query().Get("path")})
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, result)
}

func (a *API) handleFileOp(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, interactiveRoles...)
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	var params map[string]any
	if !decodeJSON(w, r, &params) {
		return
	}
	name, _ := params["op"].(string)
	audited, known := fileOps[name]
	if !known {
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown file operation")
		return
	}
	delete(params, "op")
	if !a.requireFeature(w, agentID, capabilityFiles) {
		return
	}
	result, err := a.sessions.FileRequest(r.Context(), agentID, op.ID, name, params)
	if audited {
		metadata := map[string]any{"params": params, "ok": err == nil}
		if err != nil {
			metadata["error"] = err.Error()
		}
		a.audit(r.Context(), op.ID, "file."+name, "agent", agentID, metadata)
	}
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, result)
}

// handleUpload streams the request body to a file on the agent. The agent
// writes to a temporary file next to the destination and renames it into
// place only after the whole body arrived.
func (a *API) handleUpload(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, interactiveRoles...)
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	path := r.URL.Query().Get("path")
	if strings.TrimSpace(path) == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "path is required")
		return
	}
	overwrite := r.URL.Query().Get("overwrite") == "true"
	if !a.requireFeature(w, agentID, capabilityFiles) {
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})

	params, _ := json.Marshal(map[string]any{"path": path, "overwrite": overwrite, "size": r.ContentLength, "mkdirs": true})
	session, err := a.sessions.Open(r.Context(), sessions.Reservation{
		AgentID:    agentID,
		OperatorID: op.ID,
		Kind:       pb.SessionKind_SESSION_KIND_FILE_UPLOAD,
		Params:     params,
	})
	if err != nil {
		a.recordTransfer(op.ID, "file.upload", agentID, map[string]any{"path": path, "ok": false, "error": err.Error()})
		a.writeSessionError(w, r, err)
		return
	}
	defer session.Close()

	outcome := make(chan transferOutcome, 1)
	go func() { outcome <- awaitTransferEnd(session) }()

	var sent int64
	var early *transferOutcome
	for early == nil {
		// A fresh buffer per chunk: gRPC may still read a sent message.
		buf := make([]byte, uploadChunkSize)
		n, readErr := io.ReadFull(r.Body, buf)
		if n > 0 {
			if err := session.SendData(buf[:n]); err != nil {
				result := <-outcome
				early = &result
				break
			}
			sent += int64(n)
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			_ = session.SendEnd("aborted")
			a.recordTransfer(op.ID, "file.upload", agentID, map[string]any{"path": path, "ok": false, "error": "upload interrupted", "bytes": sent})
			return
		}
		select {
		case result := <-outcome:
			early = &result
		default:
		}
	}

	var result transferOutcome
	if early != nil {
		result = *early
	} else {
		if err := session.SendEnd("complete"); err != nil {
			result = <-outcome
		} else {
			select {
			case result = <-outcome:
			case <-time.After(transferEndWait):
				result = transferOutcome{err: sessions.ErrAttachTimeout}
			}
		}
	}

	metadata := map[string]any{"path": path, "bytes": sent, "overwrite": overwrite, "ok": result.err == nil}
	if result.err != nil {
		metadata["error"] = result.err.Error()
	}
	a.recordTransfer(op.ID, "file.upload", agentID, metadata)
	if result.err != nil {
		a.writeSessionError(w, r, result.err)
		return
	}
	writeRawJSON(w, http.StatusCreated, result.result)
}

type transferOutcome struct {
	result json.RawMessage
	err    error
}

// awaitTransferEnd reads agent frames until the session ends. A "result"
// control message carries the transfer's JSON result.
func awaitTransferEnd(session *sessions.Session) transferOutcome {
	var result json.RawMessage = json.RawMessage("{}")
	for {
		frame, err := session.Recv()
		if err != nil {
			return transferOutcome{err: &sessions.AgentError{Code: "unavailable", Message: "the connection to the agent was lost"}}
		}
		switch payload := frame.Payload.(type) {
		case *pb.SessionFrame_Control:
			var message struct {
				Type string `json:"type"`
			}
			if json.Unmarshal([]byte(payload.Control), &message) == nil && message.Type == "result" {
				result = json.RawMessage(payload.Control)
			}
		case *pb.SessionFrame_End:
			if payload.End.GetError() != "" {
				return transferOutcome{err: &sessions.AgentError{Code: payload.End.GetReason(), Message: payload.End.GetError()}}
			}
			return transferOutcome{result: result}
		}
	}
}

func (a *API) recordTransfer(operatorID, action, agentID string, metadata map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.audit(ctx, operatorID, action, "agent", agentID, metadata)
}

type createDownloadRequest struct {
	Paths []string `json:"paths"`
}

// handleCreateDownload authorises a download and returns a single-use link
// valid for a minute. A link is needed because browsers cannot attach the
// bearer token to a plain download.
func (a *API) handleCreateDownload(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, interactiveRoles...)
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	var req createDownloadRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	paths := make([]string, 0, len(req.Paths))
	for _, path := range req.Paths {
		if strings.TrimSpace(path) != "" {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 || len(paths) > maxDownloadPaths {
		writeError(w, http.StatusBadRequest, "invalid_argument", "between 1 and "+strconv.Itoa(maxDownloadPaths)+" paths are required")
		return
	}
	if !a.requireFeature(w, agentID, capabilityFiles) {
		return
	}
	params, _ := json.Marshal(map[string]any{"paths": paths})
	reservation := a.sessions.Reserve(sessions.Reservation{
		AgentID:    agentID,
		OperatorID: op.ID,
		Kind:       pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD,
		Params:     params,
	}, false)
	a.audit(r.Context(), op.ID, "file.download", "agent", agentID, map[string]any{"paths": paths})
	writeJSON(w, http.StatusCreated, map[string]any{
		"url":        "/api/v1/downloads/" + reservation.ID,
		"expires_at": reservation.ExpiresAt.UTC(),
	})
}

type downloadMeta struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Zip  bool   `json:"zip"`
}

func (a *API) handleDownload(w http.ResponseWriter, r *http.Request) {
	if a.sessions == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "interactive sessions are not enabled on this control plane")
		return
	}
	reservation, err := a.sessions.Claim(r.PathValue("id"), "", pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	session, err := a.sessions.Open(r.Context(), reservation)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	defer session.Close()

	// The agent announces the file before any data.
	var meta downloadMeta
	for meta.Type != "meta" {
		frame, err := session.Recv()
		if err != nil {
			a.writeSessionError(w, r, &sessions.AgentError{Code: "unavailable", Message: "the connection to the agent was lost"})
			return
		}
		switch payload := frame.Payload.(type) {
		case *pb.SessionFrame_Control:
			_ = json.Unmarshal([]byte(payload.Control), &meta)
		case *pb.SessionFrame_End:
			a.writeSessionError(w, r, &sessions.AgentError{Code: payload.End.GetReason(), Message: payload.End.GetError()})
			return
		case *pb.SessionFrame_Data:
			a.writeSessionError(w, r, &sessions.AgentError{Code: "io", Message: "agent sent data before the file description"})
			return
		}
	}

	name := sanitizeFilename(meta.Name)
	contentType := "application/octet-stream"
	if meta.Zip {
		contentType = "application/zip"
	}
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox")
	if meta.Size >= 0 && !meta.Zip {
		header.Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)

	for {
		frame, err := session.Recv()
		if err != nil {
			// Abort so the browser reports a failed download instead of
			// saving a truncated file.
			panic(http.ErrAbortHandler)
		}
		switch payload := frame.Payload.(type) {
		case *pb.SessionFrame_Data:
			if _, err := w.Write(payload.Data); err != nil {
				_ = session.SendEnd("operator disconnected")
				return
			}
			_ = rc.Flush()
		case *pb.SessionFrame_End:
			if payload.End.GetError() != "" {
				a.logger.Warn("download failed on the agent", "agent_id", reservation.AgentID, "error", payload.End.GetError())
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
}

// sanitizeFilename keeps a download name safe for Content-Disposition.
func sanitizeFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "download"
	}
	return name
}

func writeRawJSON(w http.ResponseWriter, statusCode int, payload json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(payload)
}
