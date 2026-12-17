// Package webapi exposes the operator API over HTTP/JSON with Server-Sent
// Events for live updates. It is consumed by the embedded web client.
//
// Mutating operations are delegated to the gRPC ControlAPI implementation so
// authentication, RBAC, dispatch and auditing behave identically on both
// transports.
package webapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/audit"
	"github.com/drblury/remote-controller/control-plane/internal/auth"
	"github.com/drblury/remote-controller/control-plane/internal/events"
	"github.com/drblury/remote-controller/control-plane/internal/rbac"
	"github.com/drblury/remote-controller/control-plane/internal/sessions"
	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const maxBodyBytes = 1 << 20

// ControlService is the subset of the gRPC ControlAPI used for mutations.
type ControlService interface {
	CreateCommand(ctx context.Context, req *pb.CreateCommandRequest) (*pb.CreateCommandResponse, error)
	CancelCommand(ctx context.Context, req *pb.CancelCommandRequest) (*pb.CancelCommandResponse, error)
}

// Presence reports whether an agent currently has a live control stream and
// which optional features it offers.
type Presence interface {
	IsOnline(agentID string) bool
	Capabilities(agentID string) []string
}

// Options configures the web API.
type Options struct {
	Store    *store.Store
	Auth     *auth.Authenticator
	Control  ControlService
	Events   *events.Broker
	Presence Presence
	// Sessions brokers terminals, remote desktops and file access (optional).
	Sessions *sessions.Broker
	Logger   *slog.Logger
	Version  string
	// KeepAlive is the SSE keep-alive interval (default 15s).
	KeepAlive time.Duration
	// AllowedOrigins lists extra host patterns (such as "console.example.com")
	// whose pages may open session WebSockets. The API's own origin is always
	// allowed.
	AllowedOrigins []string
}

// API serves /api/v1/*.
type API struct {
	store     *store.Store
	auth      *auth.Authenticator
	control   ControlService
	events    *events.Broker
	presence  Presence
	sessions  *sessions.Broker
	auditor   *audit.Recorder
	logger    *slog.Logger
	version   string
	keepAlive time.Duration
	mux       *http.ServeMux

	allowedOrigins []string
}

// New builds the web API handler.
func New(opts Options) *API {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	keepAlive := opts.KeepAlive
	if keepAlive <= 0 {
		keepAlive = 15 * time.Second
	}
	a := &API{
		store:     opts.Store,
		auth:      opts.Auth,
		control:   opts.Control,
		events:    opts.Events,
		presence:  opts.Presence,
		sessions:  opts.Sessions,
		auditor:   audit.NewRecorder(opts.Store),
		logger:    logger,
		version:   opts.Version,
		keepAlive: keepAlive,
		mux:       http.NewServeMux(),

		allowedOrigins: opts.AllowedOrigins,
	}

	a.mux.HandleFunc("GET /api/v1/session", a.handleSession)
	a.mux.HandleFunc("GET /api/v1/overview", a.handleOverview)
	a.mux.HandleFunc("GET /api/v1/agents", a.handleListAgents)
	a.mux.HandleFunc("GET /api/v1/agents/{id}", a.handleGetAgent)
	a.mux.HandleFunc("POST /api/v1/agents/{id}/reset-identity", a.handleResetAgentIdentity)
	a.mux.HandleFunc("GET /api/v1/commands", a.handleListCommands)
	a.mux.HandleFunc("POST /api/v1/commands", a.handleCreateCommand)
	a.mux.HandleFunc("GET /api/v1/commands/{id}", a.handleGetCommand)
	a.mux.HandleFunc("POST /api/v1/commands/{id}/cancel", a.handleCancelCommand)
	a.mux.HandleFunc("GET /api/v1/targets/{id}/output", a.handleListOutput)
	a.mux.HandleFunc("GET /api/v1/targets/{id}/output/stream", a.handleStreamOutput)
	a.mux.HandleFunc("GET /api/v1/events", a.handleEvents)
	a.mux.HandleFunc("GET /api/v1/audit", a.handleListAudit)
	a.registerInteractive()
	a.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown API endpoint")
	})
	return a
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := r.Header.Get("X-Request-Id")
	if requestID == "" || len(requestID) > 128 {
		requestID = uuid.NewString()
	}
	w.Header().Set("X-Request-Id", requestID)
	w.Header().Set("Cache-Control", "no-store")
	if r.Body != nil && !isStreamingUpload(r) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	}
	a.mux.ServeHTTP(w, r)
}

// ---- auth helpers ----

func (a *API) authorize(w http.ResponseWriter, r *http.Request, roles ...string) (auth.Operator, context.Context, bool) {
	header := r.Header.Get("Authorization")
	op, err := a.auth.Authenticate(r.Context(), header)
	if err == nil {
		err = rbac.RequireAnyRole(op, roles...)
	}
	if err != nil {
		a.writeStatusError(w, r, err)
		return auth.Operator{}, nil, false
	}
	// Carry the bearer token as gRPC metadata so delegated ControlAPI calls
	// authenticate the same operator.
	ctx := metadata.NewIncomingContext(r.Context(), metadata.Pairs(
		"authorization", header,
		"x-correlation-id", w.Header().Get("X-Request-Id"),
	))
	return op, ctx, true
}

func hasRole(op auth.Operator, roles ...string) bool {
	return rbac.RequireAnyRole(op, roles...) == nil
}

// ---- handlers ----

func (a *API) handleSession(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, "viewer", "operator", "admin")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"operator_id":  op.ID,
		"display_name": op.DisplayName,
		"roles":        op.Roles,
		"permissions": map[string]bool{
			"run_commands":    hasRole(op, "operator", "admin"),
			"cancel_commands": hasRole(op, "operator", "admin"),
			"view_audit":      hasRole(op, "admin"),
			"manage_agents":   hasRole(op, "admin"),
			"terminal":        hasRole(op, interactiveRoles...),
			"files":           hasRole(op, interactiveRoles...),
			"desktop":         hasRole(op, interactiveRoles...),
		},
		"server_time": time.Now().UTC(),
		"version":     a.version,
	})
}

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	ctx := r.Context()
	agentCounts, err := a.store.CountAgentsByStatus(ctx)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	commandCounts, err := a.store.CountCommandsByStatus(ctx)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	queueDepth, err := a.store.CountDispatchQueueDepth(ctx)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	terminal, err := a.store.CountTerminalCommandTargets(ctx)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	recent, err := a.commandsPage(ctx, store.CommandFilter{PageSize: 8})
	if err != nil {
		a.internalError(w, r, err)
		return
	}

	var agentTotal, commandTotal int64
	for _, v := range agentCounts {
		agentTotal += v
	}
	for _, v := range commandCounts {
		commandTotal += v
	}
	agentCounts["total"] = agentTotal
	commandCounts["total"] = commandTotal

	writeJSON(w, http.StatusOK, map[string]any{
		"agents":          agentCounts,
		"commands":        commandCounts,
		"targets":         terminal,
		"queue_depth":     queueDepth,
		"recent_commands": recent,
		"server_time":     time.Now().UTC(),
	})
}

func (a *API) handleListAgents(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	pageSize, page := pagination(r, 500, 1000)
	records, err := a.store.ListAgents(r.Context(), pageSize, page)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	agents := make([]agentView, 0, len(records))
	for _, record := range records {
		agents = append(agents, agentFromRecord(record, a.isConnected(record.ID), a.capabilities(record.ID)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents, "page": page, "page_size": pageSize})
}

func (a *API) handleGetAgent(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	agentID := r.PathValue("id")
	record, err := a.store.GetAgent(r.Context(), agentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "not_found", "agent not found")
			return
		}
		a.internalError(w, r, err)
		return
	}
	sessions, err := a.store.ListSessionsForAgent(r.Context(), agentID, 15)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	targets, err := a.store.ListTargetsForAgent(r.Context(), agentID, 25)
	if err != nil {
		a.internalError(w, r, err)
		return
	}

	sessionViews := make([]sessionView, 0, len(sessions))
	for _, session := range sessions {
		sessionViews = append(sessionViews, sessionFromRecord(session))
	}
	targetViews := make([]agentTargetView, 0, len(targets))
	for _, target := range targets {
		targetViews = append(targetViews, agentTargetView{
			targetView:    targetFromRecord(target.CommandTargetRecord),
			CommandStatus: target.CommandStatus,
			Summary:       summarize(specFromJSON(target.CommandSpecJSON)),
			CreatedBy:     target.CreatedBy,
			CreatedAt:     target.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent":          agentFromRecord(record, a.isConnected(record.ID), a.capabilities(record.ID)),
		"sessions":       sessionViews,
		"recent_targets": targetViews,
	})
}

func (a *API) handleResetAgentIdentity(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, "admin")
	if !ok {
		return
	}
	agentID := r.PathValue("id")
	reset, err := a.store.ResetAgentIdentity(r.Context(), agentID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if !reset {
		writeError(w, http.StatusNotFound, "not_found", "agent not found")
		return
	}
	if err := a.auditor.Record(r.Context(), "operator", op.ID, "agent.reset_identity", "agent", agentID, map[string]any{}); err != nil {
		a.logger.Error("audit reset agent identity failed", "agent_id", agentID, "error", err)
	}
	a.events.Publish(events.Event{Type: events.TypeAgent, AgentID: agentID})
	writeJSON(w, http.StatusOK, map[string]any{"reset": true})
}

func (a *API) handleListCommands(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	pageSize, page := pagination(r, 25, 200)
	filter := store.CommandFilter{
		Status:   strings.TrimSpace(r.URL.Query().Get("status")),
		AgentID:  strings.TrimSpace(r.URL.Query().Get("agent_id")),
		PageSize: pageSize,
		Page:     page,
	}
	records, total, err := a.store.ListCommandsFiltered(r.Context(), filter)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	commands, err := a.withTargets(r.Context(), records)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"commands":  commands,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

type createCommandBody struct {
	IdempotencyKey string   `json:"idempotency_key"`
	AgentIDs       []string `json:"agent_ids"`
	Spec           specView `json:"spec"`
}

func (a *API) handleCreateCommand(w http.ResponseWriter, r *http.Request) {
	_, ctx, ok := a.authorize(w, r, "operator", "admin")
	if !ok {
		return
	}
	var body createCommandBody
	if !decodeJSON(w, r, &body) {
		return
	}
	idempotencyKey := strings.TrimSpace(body.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = r.Header.Get("Idempotency-Key")
	}
	if len(idempotencyKey) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_argument", "idempotency_key must be at most 200 characters")
		return
	}

	resp, err := a.control.CreateCommand(ctx, &pb.CreateCommandRequest{
		IdempotencyKey: idempotencyKey,
		AgentIds:       body.AgentIDs,
		Spec: &pb.CommandSpec{
			Executable:     strings.TrimSpace(body.Spec.Executable),
			Args:           body.Spec.Args,
			Shell:          body.Spec.Shell,
			ShellCommand:   body.Spec.ShellCommand,
			TimeoutSeconds: body.Spec.TimeoutSeconds,
			WorkingDir:     strings.TrimSpace(body.Spec.WorkingDir),
			Environment:    body.Spec.Environment,
		},
	})
	if err != nil {
		a.writeStatusError(w, r, err)
		return
	}
	command, err := a.loadCommand(r.Context(), resp.Command.GetId())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	statusCode := http.StatusCreated
	if resp.Deduplicated {
		statusCode = http.StatusOK
	}
	writeJSON(w, statusCode, map[string]any{"command": command, "deduplicated": resp.Deduplicated})
}

func (a *API) handleGetCommand(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	command, err := a.loadCommand(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
			writeError(w, http.StatusNotFound, "not_found", "command not found")
			return
		}
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"command": command})
}

func (a *API) handleCancelCommand(w http.ResponseWriter, r *http.Request) {
	_, ctx, ok := a.authorize(w, r, "operator", "admin")
	if !ok {
		return
	}
	commandID := r.PathValue("id")
	if _, err := uuid.Parse(commandID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "command not found")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &body) {
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "cancelled by operator"
	}
	if len(reason) > 500 {
		reason = reason[:500]
	}
	resp, err := a.control.CancelCommand(ctx, &pb.CancelCommandRequest{CommandId: commandID, Reason: reason})
	if err != nil {
		a.writeStatusError(w, r, err)
		return
	}
	command, err := a.loadCommand(r.Context(), commandID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": resp.Cancelled, "command": command})
}

func (a *API) handleListOutput(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	targetID := r.PathValue("id")
	target, err := a.store.GetTarget(r.Context(), targetID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isInvalidUUID(err) {
			writeError(w, http.StatusNotFound, "not_found", "command target not found")
			return
		}
		a.internalError(w, r, err)
		return
	}
	fromSeq := parseUint(r.URL.Query().Get("from_seq"), 0)
	limit := uint32(parseUint(r.URL.Query().Get("limit"), 1000))
	if limit == 0 || limit > 5000 {
		limit = 1000
	}
	chunks, err := a.store.ListOutputChunks(r.Context(), targetID, fromSeq, limit)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	views := make([]outputChunkView, 0, len(chunks))
	for _, chunk := range chunks {
		views = append(views, chunkFromRecord(chunk))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chunks": views,
		"target": targetFromRecord(target),
		"more":   len(chunks) == int(limit),
	})
}

func (a *API) handleListAudit(w http.ResponseWriter, r *http.Request) {
	op, _, ok := a.authorize(w, r, "admin")
	if !ok {
		return
	}
	pageSize, page := pagination(r, 50, 500)
	records, err := a.store.ListAuditEvents(r.Context(), pageSize, page)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	total, err := a.store.CountAuditEvents(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	views := make([]auditEventView, 0, len(records))
	for _, record := range records {
		views = append(views, auditFromRecord(record))
	}
	if err := a.auditor.Record(r.Context(), "operator", op.ID, "audit.list", "audit_events", "all", map[string]any{
		"page":      page,
		"page_size": pageSize,
		"transport": "http",
	}); err != nil {
		a.logger.Error("audit list events failed", "operator_id", op.ID, "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": views, "total": total, "page": page, "page_size": pageSize})
}

// ---- data helpers ----

func (a *API) isConnected(agentID string) bool {
	return a.presence != nil && a.presence.IsOnline(agentID)
}

func (a *API) loadCommand(ctx context.Context, commandID string) (commandView, error) {
	record, err := a.store.GetCommand(ctx, commandID)
	if err != nil {
		return commandView{}, err
	}
	targets, err := a.store.GetCommandTargets(ctx, record.ID)
	if err != nil {
		return commandView{}, err
	}
	return commandFromRecord(record, targets), nil
}

func (a *API) commandsPage(ctx context.Context, filter store.CommandFilter) ([]commandView, error) {
	records, _, err := a.store.ListCommandsFiltered(ctx, filter)
	if err != nil {
		return nil, err
	}
	return a.withTargets(ctx, records)
}

func (a *API) withTargets(ctx context.Context, records []store.CommandRecord) ([]commandView, error) {
	commands := make([]commandView, 0, len(records))
	for _, record := range records {
		targets, err := a.store.GetCommandTargets(ctx, record.ID)
		if err != nil {
			return nil, err
		}
		commands = append(commands, commandFromRecord(record, targets))
	}
	return commands, nil
}

// ---- response helpers ----

func writeJSON(w http.ResponseWriter, statusCode int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, statusCode int, code, message string) {
	writeJSON(w, statusCode, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func (a *API) internalError(w http.ResponseWriter, r *http.Request, err error) {
	a.logger.Error("web api request failed", "method", r.Method, "path", r.URL.Path, "request_id", w.Header().Get("X-Request-Id"), "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal server error")
}

// writeStatusError maps gRPC status errors (from auth and ControlAPI) to HTTP.
func (a *API) writeStatusError(w http.ResponseWriter, r *http.Request, err error) {
	st, ok := status.FromError(err)
	if !ok {
		a.internalError(w, r, err)
		return
	}
	switch st.Code() {
	case codes.Unauthenticated:
		w.Header().Set("WWW-Authenticate", `Bearer realm="remote-controller"`)
		writeError(w, http.StatusUnauthorized, "unauthenticated", st.Message())
	case codes.PermissionDenied:
		writeError(w, http.StatusForbidden, "permission_denied", st.Message())
	case codes.InvalidArgument:
		writeError(w, http.StatusBadRequest, "invalid_argument", st.Message())
	case codes.NotFound:
		writeError(w, http.StatusNotFound, "not_found", st.Message())
	case codes.AlreadyExists:
		writeError(w, http.StatusConflict, "already_exists", st.Message())
	case codes.Unavailable:
		writeError(w, http.StatusServiceUnavailable, "unavailable", st.Message())
	default:
		a.internalError(w, r, err)
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("invalid JSON body: %v", err))
		return false
	}
	return true
}

func pagination(r *http.Request, defaultSize, maxSize uint64) (uint32, uint32) {
	pageSize := parseUint(r.URL.Query().Get("page_size"), defaultSize)
	if pageSize == 0 {
		pageSize = defaultSize
	}
	if pageSize > maxSize {
		pageSize = maxSize
	}
	page := parseUint(r.URL.Query().Get("page"), 0)
	if page > 1_000_000 {
		page = 1_000_000
	}
	return uint32(pageSize), uint32(page)
}

func parseUint(value string, fallback uint64) uint64 {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

// isInvalidUUID detects Postgres errors raised when a malformed id is compared
// against a UUID column, which should surface as "not found" to clients.
func isInvalidUUID(err error) bool {
	return err != nil && strings.Contains(err.Error(), "invalid input syntax for type uuid")
}
