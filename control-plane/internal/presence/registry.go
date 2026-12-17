package presence

import (
	"errors"
	"sync"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

var ErrAgentOffline = errors.New("agent is not connected")
var ErrSendQueueFull = errors.New("agent send queue is full")

type Connection struct {
	AgentID   string
	SessionID string
	SendCh    chan *pb.ServerEnvelope
	// Capabilities lists the optional features the agent announced.
	Capabilities []string

	mu     sync.RWMutex
	closed bool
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
		old.close()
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
	conn.close()
}

func (r *Registry) Send(agentID string, envelope *pb.ServerEnvelope) error {
	r.mu.RLock()
	conn := r.connections[agentID]
	r.mu.RUnlock()
	if conn == nil {
		return ErrAgentOffline
	}

	return conn.send(envelope)
}

// SetCapabilities records the features announced by the agent's current
// connection.
func (r *Registry) SetCapabilities(agentID, sessionID string, capabilities []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if conn := r.connections[agentID]; conn != nil && conn.SessionID == sessionID {
		conn.Capabilities = append([]string(nil), capabilities...)
	}
}

// Capabilities returns the features of a connected agent, or nil.
func (r *Registry) Capabilities(agentID string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if conn := r.connections[agentID]; conn != nil {
		return append([]string(nil), conn.Capabilities...)
	}
	return nil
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

func (c *Connection) send(envelope *pb.ServerEnvelope) error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.closed {
		return ErrAgentOffline
	}

	select {
	case c.SendCh <- envelope:
		return nil
	default:
		return ErrSendQueueFull
	}
}

func (c *Connection) close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return
	}
	c.closed = true
	close(c.SendCh)
}
