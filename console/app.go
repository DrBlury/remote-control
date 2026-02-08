package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type App struct {
	mu       sync.RWMutex
	apiURL   string
	caCert   string
	insecure bool
	bearer   string
}

func NewApp(apiURL string) *App {
	return &App{
		apiURL:   apiURL,
		caCert:   os.Getenv("CONTROL_PLANE_CA_CERT_FILE"),
		insecure: strings.EqualFold(os.Getenv("CONTROL_PLANE_INSECURE"), "true"),
	}
}

func (a *App) startup(_ context.Context) {}

func (a *App) SetToken(_ context.Context, token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bearer = strings.TrimSpace(token)
}

func (a *App) GetAPIURL(_ context.Context) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.apiURL
}

func (a *App) Health(ctx context.Context) (string, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return "", err
	}
	defer cleanup()

	_, err = client.ListAgents(withAuth(ctx, a.token()), &pb.ListAgentsRequest{PageSize: 1})
	if err != nil {
		return "", err
	}
	return "ok", nil
}

type AgentView struct {
	ID          string `json:"id"`
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	Version     string `json:"version"`
	Status      string `json:"status"`
	LastSeenRFC string `json:"last_seen_rfc"`
}

func (a *App) ListAgents(ctx context.Context, pageSize, page uint32) ([]AgentView, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	resp, err := client.ListAgents(withAuth(ctx, a.token()), &pb.ListAgentsRequest{PageSize: pageSize, Page: page})
	if err != nil {
		return nil, err
	}

	result := make([]AgentView, 0, len(resp.Agents))
	for _, agent := range resp.Agents {
		lastSeen := ""
		if agent.LastSeenAt != nil {
			lastSeen = agent.LastSeenAt.AsTime().Format(time.RFC3339)
		}
		result = append(result, AgentView{
			ID:          agent.Id,
			Hostname:    agent.Hostname,
			OS:          agent.Os,
			Arch:        agent.Arch,
			Version:     agent.AgentVersion,
			Status:      strings.TrimPrefix(agent.Status.String(), "AGENT_STATUS_"),
			LastSeenRFC: lastSeen,
		})
	}
	return result, nil
}

type CreateCommandInput struct {
	IdempotencyKey string            `json:"idempotency_key"`
	Executable     string            `json:"executable"`
	Args           []string          `json:"args"`
	Shell          bool              `json:"shell"`
	ShellCommand   string            `json:"shell_command"`
	TimeoutSeconds uint32            `json:"timeout_seconds"`
	WorkingDir     string            `json:"working_dir"`
	Environment    map[string]string `json:"environment"`
	AgentIDs       []string          `json:"agent_ids"`
}

type CommandTargetView struct {
	ID         string `json:"id"`
	AgentID    string `json:"agent_id"`
	Status     string `json:"status"`
	ExitCode   int32  `json:"exit_code"`
	Error      string `json:"error"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

type CommandView struct {
	ID             string              `json:"id"`
	IdempotencyKey string              `json:"idempotency_key"`
	CreatedBy      string              `json:"created_by"`
	Status         string              `json:"status"`
	CreatedAt      string              `json:"created_at"`
	UpdatedAt      string              `json:"updated_at"`
	Targets        []CommandTargetView `json:"targets"`
}

func (a *App) CreateCommand(ctx context.Context, input CreateCommandInput) (CommandView, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return CommandView{}, err
	}
	defer cleanup()

	resp, err := client.CreateCommand(withAuth(ctx, a.token()), &pb.CreateCommandRequest{
		IdempotencyKey: input.IdempotencyKey,
		Spec: &pb.CommandSpec{
			Executable:     input.Executable,
			Args:           input.Args,
			Shell:          input.Shell,
			ShellCommand:   input.ShellCommand,
			TimeoutSeconds: input.TimeoutSeconds,
			WorkingDir:     input.WorkingDir,
			Environment:    input.Environment,
		},
		AgentIds: input.AgentIDs,
	})
	if err != nil {
		return CommandView{}, err
	}
	return commandFromPB(resp.Command), nil
}

func (a *App) GetCommand(ctx context.Context, commandID string) (CommandView, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return CommandView{}, err
	}
	defer cleanup()

	resp, err := client.GetCommand(withAuth(ctx, a.token()), &pb.GetCommandRequest{CommandId: commandID})
	if err != nil {
		return CommandView{}, err
	}
	return commandFromPB(resp.Command), nil
}

func (a *App) ListCommands(ctx context.Context, pageSize, page uint32) ([]CommandView, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	resp, err := client.ListCommands(withAuth(ctx, a.token()), &pb.ListCommandsRequest{PageSize: pageSize, Page: page})
	if err != nil {
		return nil, err
	}

	result := make([]CommandView, 0, len(resp.Commands))
	for _, cmd := range resp.Commands {
		result = append(result, commandFromPB(cmd))
	}
	return result, nil
}

type AuditEventView struct {
	ID        uint64 `json:"id"`
	ActorID   string `json:"actor_id"`
	ActorType string `json:"actor_type"`
	Action    string `json:"action"`
	Subject   string `json:"subject"`
	CreatedAt string `json:"created_at"`
}

func (a *App) ListAuditEvents(ctx context.Context, pageSize, page uint32) ([]AuditEventView, error) {
	client, cleanup, err := a.newClient(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	resp, err := client.ListAuditEvents(withAuth(ctx, a.token()), &pb.ListAuditEventsRequest{PageSize: pageSize, Page: page})
	if err != nil {
		return nil, err
	}

	result := make([]AuditEventView, 0, len(resp.Events))
	for _, event := range resp.Events {
		created := ""
		if event.CreatedAt != nil {
			created = event.CreatedAt.AsTime().Format(time.RFC3339)
		}
		result = append(result, AuditEventView{
			ID:        event.Id,
			ActorID:   event.ActorId,
			ActorType: event.ActorType,
			Action:    event.Action,
			Subject:   fmt.Sprintf("%s:%s", event.SubjectType, event.SubjectId),
			CreatedAt: created,
		})
	}
	return result, nil
}

type OutputChunkView struct {
	Seq     uint64 `json:"seq"`
	Stream  string `json:"stream"`
	Payload string `json:"payload"`
}

func (a *App) ReadCommandOutput(ctx context.Context, commandTargetID string, fromSeq uint64, maxChunks int) ([]OutputChunkView, error) {
	if maxChunks <= 0 {
		maxChunks = 200
	}
	readCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	client, cleanup, err := a.newClient(readCtx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	stream, err := client.StreamCommandOutput(withAuth(readCtx, a.token()), &pb.StreamCommandOutputRequest{
		CommandTargetId: commandTargetID,
		FromSeq:         fromSeq,
	})
	if err != nil {
		if status.Code(err) == codes.DeadlineExceeded {
			return nil, nil
		}
		return nil, err
	}

	chunks := make([]OutputChunkView, 0)
	for len(chunks) < maxChunks {
		chunk, err := stream.Recv()
		if err != nil {
			if code := status.Code(err); code == codes.DeadlineExceeded || code == codes.Canceled {
				return chunks, nil
			}
			break
		}
		chunks = append(chunks, OutputChunkView{Seq: chunk.Seq, Stream: chunk.Stream, Payload: string(chunk.Payload)})
	}
	return chunks, nil
}

func (a *App) newClient(ctx context.Context) (pb.ControlAPIClient, func(), error) {
	a.mu.RLock()
	apiURL := a.apiURL
	caCert := a.caCert
	allowInsecure := a.insecure
	a.mu.RUnlock()

	if strings.TrimSpace(apiURL) == "" {
		return nil, nil, fmt.Errorf("control plane API URL is not configured")
	}

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	var dialOptions []grpc.DialOption
	if allowInsecure {
		dialOptions = append(dialOptions, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		tlsConfig, err := loadTLSConfig(caCert)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		dialOptions = append(dialOptions, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	}

	conn, err := grpc.DialContext(dialCtx, apiURL, dialOptions...)
	cancel()
	if err != nil {
		return nil, nil, fmt.Errorf("dial control plane: %w", err)
	}

	cleanup := func() {
		_ = conn.Close()
	}
	return pb.NewControlAPIClient(conn), cleanup, nil
}

func loadTLSConfig(caCertFile string) (*tls.Config, error) {
	if strings.TrimSpace(caCertFile) == "" {
		return &tls.Config{MinVersion: tls.VersionTLS13}, nil
	}
	caPEM, err := os.ReadFile(caCertFile)
	if err != nil {
		return nil, fmt.Errorf("read CA cert: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("parse CA cert")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool}, nil
}

func (a *App) token() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.bearer
}

func withAuth(ctx context.Context, token string) context.Context {
	if strings.TrimSpace(token) == "" {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
}

func commandFromPB(command *pb.Command) CommandView {
	if command == nil {
		return CommandView{}
	}
	targets := make([]CommandTargetView, 0, len(command.Targets))
	for _, target := range command.Targets {
		started := ""
		finished := ""
		if target.StartedAt != nil {
			started = target.StartedAt.AsTime().Format(time.RFC3339)
		}
		if target.FinishedAt != nil {
			finished = target.FinishedAt.AsTime().Format(time.RFC3339)
		}
		targets = append(targets, CommandTargetView{
			ID:         target.Id,
			AgentID:    target.AgentId,
			Status:     strings.TrimPrefix(target.Status.String(), "COMMAND_TARGET_STATUS_"),
			ExitCode:   target.ExitCode,
			Error:      target.ErrorReason,
			StartedAt:  started,
			FinishedAt: finished,
		})
	}
	sort.SliceStable(targets, func(i, j int) bool {
		return targets[i].ID < targets[j].ID
	})

	created := ""
	updated := ""
	if command.CreatedAt != nil {
		created = command.CreatedAt.AsTime().Format(time.RFC3339)
	}
	if command.UpdatedAt != nil {
		updated = command.UpdatedAt.AsTime().Format(time.RFC3339)
	}
	return CommandView{
		ID:             command.Id,
		IdempotencyKey: command.IdempotencyKey,
		CreatedBy:      command.CreatedBy,
		Status:         strings.TrimPrefix(command.Status.String(), "COMMAND_STATUS_"),
		CreatedAt:      created,
		UpdatedAt:      updated,
		Targets:        targets,
	}
}
