package presence

import (
	"errors"
	"sync"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

var ErrAgentOffline = errors.New("agent is not connected")

type Connection struct {
	AgentID   string
	SessionID string
	SendCh    chan *pb.ServerEnvelope
}

type Registry struct {
	mu          sync.RWMutex
	connections map[string]*Connection
}

func NewRegistry() *Registry {
	return &Registry{
		connections: make(map[string]*Connection),
	}
}

func (r *Registry) Register(agentID, sessionID string) *Connection {
	r.mu.Lock()
	defer r.mu.Unlock()

	conn := &Connection{
		AgentID:   agentID,
		SessionID: sessionID,
		SendCh:    make(chan *pb.ServerEnvelope, 64),
	}

	if old, exists := r.connections[agentID]; exists {
		close(old.SendCh)
	}
	r.connections[agentID] = conn
	return conn
}

func (r *Registry) Unregister(agentID, sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	conn, exists := r.connections[agentID]
	if !exists {
		return
	}
	if conn.SessionID != sessionID {
		return
	}
	delete(r.connections, agentID)
	close(conn.SendCh)
}

func (r *Registry) Send(agentID string, envelope *pb.ServerEnvelope) error {
	r.mu.RLock()
	conn := r.connections[agentID]
	r.mu.RUnlock()
	if conn == nil {
		return ErrAgentOffline
	}

	select {
	case conn.SendCh <- envelope:
		return nil
	default:
		return errors.New("agent send queue is full")
	}
}

func (r *Registry) IsOnline(agentID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.connections[agentID]
	return ok
}

func (r *Registry) AgentIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.connections))
	for agentID := range r.connections {
		ids = append(ids, agentID)
	}
	return ids
}
