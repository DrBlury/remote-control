// Package sessions brokers interactive sessions (terminals, remote desktops
// and file transfers) and file-system requests between operators and agents.
//
// A session starts when the control plane sends OpenSession on an agent's
// control stream. The agent then opens a dedicated SessionStream whose first
// frame attaches it to the waiting session. From then on the operator side
// (a WebSocket or an HTTP transfer) and the agent exchange frames directly.
package sessions

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var (
	// ErrAgentOffline means the agent has no live control stream.
	ErrAgentOffline = errors.New("agent is not connected")
	// ErrAttachTimeout means the agent did not open the session in time.
	ErrAttachTimeout = errors.New("agent did not open the session in time")
	// ErrTooManySessions means the per-agent session limit was reached.
	ErrTooManySessions = errors.New("too many open sessions for this agent")
	// ErrInvalidReservation means a reservation is unknown, expired, already
	// used or presented with the wrong ticket.
	ErrInvalidReservation = errors.New("session ticket is invalid or expired")
	// ErrRequestTimeout means the agent did not answer a file request in time.
	ErrRequestTimeout = errors.New("agent did not answer in time")
)

// AgentError is an error reported by the agent, such as a missing path.
type AgentError struct {
	Code    string
	Message string
}

func (e *AgentError) Error() string { return e.Message }

// Sender delivers control messages to connected agents.
type Sender interface {
	Send(agentID string, envelope *pb.ServerEnvelope) error
}

// AgentStream is the agent's side of one session.
type AgentStream interface {
	Send(*pb.SessionFrame) error
	Recv() (*pb.SessionFrame, error)
	Context() context.Context
	// SendHeader releases the agent's call: gRPC clients wait for response
	// headers, and the server may have nothing else to send for a while.
	SendHeader(metadata.MD) error
}

// Reservation is an authorised, not yet opened session. Its ID is
// unguessable, so it may appear in URLs; the ticket, when set, must also be
// presented, out of band of the URL.
type Reservation struct {
	ID         string
	Ticket     string
	AgentID    string
	OperatorID string
	Kind       pb.SessionKind
	Params     json.RawMessage
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// Options tunes a Broker. Zero values select the defaults.
type Options struct {
	// AttachTimeout bounds how long Open waits for the agent (default 15s).
	AttachTimeout time.Duration
	// ReservationTTL is how long a reservation stays claimable (default 60s).
	ReservationTTL time.Duration
	// MaxSessionsPerAgent bounds concurrent sessions per agent (default 16).
	MaxSessionsPerAgent int
	// FileRequestTimeout bounds file requests without a context deadline
	// (default 60s).
	FileRequestTimeout time.Duration
}

type Broker struct {
	sender Sender
	opts   Options

	mu           sync.Mutex
	reservations map[string]Reservation
	waiting      map[string]*waiter
	files        map[string]*fileWaiter
	active       map[string]int
}

type waiter struct {
	agentID string
	ch      chan attachment
}

type attachment struct {
	stream AgentStream
	err    string
	done   chan struct{}
	// sendMu serialises sends; Attach takes it before returning so no send
	// is in flight once the gRPC handler has returned.
	sendMu *sync.Mutex
}

type fileWaiter struct {
	agentID string
	ch      chan *pb.FileResponse
}

func NewBroker(sender Sender, opts Options) *Broker {
	if opts.AttachTimeout <= 0 {
		opts.AttachTimeout = 15 * time.Second
	}
	if opts.ReservationTTL <= 0 {
		opts.ReservationTTL = 60 * time.Second
	}
	if opts.MaxSessionsPerAgent <= 0 {
		opts.MaxSessionsPerAgent = 16
	}
	if opts.FileRequestTimeout <= 0 {
		opts.FileRequestTimeout = 60 * time.Second
	}
	return &Broker{
		sender:       sender,
		opts:         opts,
		reservations: make(map[string]Reservation),
		waiting:      make(map[string]*waiter),
		files:        make(map[string]*fileWaiter),
		active:       make(map[string]int),
	}
}

// Reserve stores a reservation and returns it with its ID, expiry and, when
// withTicket is set, a ticket.
func (b *Broker) Reserve(r Reservation, withTicket bool) Reservation {
	now := time.Now()
	r.ID = randomToken()
	r.Ticket = ""
	if withTicket {
		r.Ticket = randomToken()
	}
	r.CreatedAt = now
	r.ExpiresAt = now.Add(b.opts.ReservationTTL)

	b.mu.Lock()
	defer b.mu.Unlock()
	for id, existing := range b.reservations {
		if now.After(existing.ExpiresAt) {
			delete(b.reservations, id)
		}
	}
	b.reservations[r.ID] = r
	return r
}

// Claim consumes a reservation of one of the given kinds. A reservation is
// usable once, and a wrong ticket also consumes it.
func (b *Broker) Claim(id, ticket string, kinds ...pb.SessionKind) (Reservation, error) {
	b.mu.Lock()
	r, ok := b.reservations[id]
	delete(b.reservations, id)
	b.mu.Unlock()
	if !ok || time.Now().After(r.ExpiresAt) || !slices.Contains(kinds, r.Kind) {
		return Reservation{}, ErrInvalidReservation
	}
	if subtle.ConstantTimeCompare([]byte(r.Ticket), []byte(ticket)) != 1 {
		return Reservation{}, ErrInvalidReservation
	}
	return r, nil
}

// Open asks the agent to open the session and waits until it attaches.
func (b *Broker) Open(ctx context.Context, r Reservation) (*Session, error) {
	sessionID := uuid.NewString()
	w := &waiter{agentID: r.AgentID, ch: make(chan attachment, 1)}

	b.mu.Lock()
	if b.active[r.AgentID] >= b.opts.MaxSessionsPerAgent {
		b.mu.Unlock()
		return nil, ErrTooManySessions
	}
	b.active[r.AgentID]++
	b.waiting[sessionID] = w
	b.mu.Unlock()

	release := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.active[r.AgentID] <= 1 {
			delete(b.active, r.AgentID)
		} else {
			b.active[r.AgentID]--
		}
	}
	// abandon gives up waiting. If the agent attached in the meantime, its
	// attachment is returned so the caller can use or release it.
	abandon := func() (attachment, bool) {
		b.mu.Lock()
		if b.waiting[sessionID] == w {
			delete(b.waiting, sessionID)
			b.mu.Unlock()
			return attachment{}, false
		}
		b.mu.Unlock()
		return <-w.ch, true
	}

	params := string(r.Params)
	if params == "" {
		params = "{}"
	}
	err := b.sender.Send(r.AgentID, &pb.ServerEnvelope{Payload: &pb.ServerEnvelope_OpenSession{OpenSession: &pb.OpenSession{
		SessionId:  sessionID,
		Kind:       r.Kind,
		ParamsJson: params,
		OperatorId: r.OperatorID,
	}}})
	if err != nil {
		abandon()
		release()
		return nil, fmt.Errorf("%w: %v", ErrAgentOffline, err)
	}

	timer := time.NewTimer(b.opts.AttachTimeout)
	defer timer.Stop()
	var a attachment
	select {
	case a = <-w.ch:
	case <-timer.C:
		late, ok := abandon()
		if !ok {
			release()
			return nil, ErrAttachTimeout
		}
		a = late
	case <-ctx.Done():
		if late, ok := abandon(); ok && late.done != nil {
			close(late.done)
		}
		release()
		return nil, ctx.Err()
	}

	if a.err != "" {
		release()
		return nil, &AgentError{Code: "unavailable", Message: a.err}
	}
	return &Session{ID: sessionID, Reservation: r, stream: a.stream, done: a.done, sendMu: a.sendMu, release: release}, nil
}

// Attach serves an agent's SessionStream: it binds the stream to the waiting
// session and blocks until the session is closed. verify checks that the
// caller is the agent the session was opened on.
func (b *Broker) Attach(stream AgentStream, verify func(agentID string) error) error {
	first, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "expected attach frame: %v", err)
	}
	att := first.GetAttach()
	if att == nil || att.SessionId == "" {
		return status.Error(codes.InvalidArgument, "first frame must attach to a session")
	}

	b.mu.Lock()
	w := b.waiting[att.SessionId]
	b.mu.Unlock()
	if w == nil {
		return status.Error(codes.NotFound, "unknown or expired session")
	}
	if err := verify(w.agentID); err != nil {
		return err
	}
	b.mu.Lock()
	if b.waiting[att.SessionId] != w {
		b.mu.Unlock()
		return status.Error(codes.NotFound, "unknown or expired session")
	}
	delete(b.waiting, att.SessionId)
	b.mu.Unlock()

	if att.Error != "" {
		w.ch <- attachment{err: att.Error}
		return nil
	}
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		w.ch <- attachment{err: "the agent's session stream failed"}
		return err
	}
	done := make(chan struct{})
	sendMu := &sync.Mutex{}
	w.ch <- attachment{stream: stream, done: done, sendMu: sendMu}
	select {
	case <-done:
	case <-stream.Context().Done():
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	return nil
}

// FileRequest performs a file-system operation on the agent and returns its
// JSON result.
func (b *Broker) FileRequest(ctx context.Context, agentID, operatorID, op string, params any) (json.RawMessage, error) {
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal file request: %w", err)
	}
	requestID := uuid.NewString()
	w := &fileWaiter{agentID: agentID, ch: make(chan *pb.FileResponse, 1)}
	b.mu.Lock()
	b.files[requestID] = w
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.files, requestID)
		b.mu.Unlock()
	}()

	if err := b.sender.Send(agentID, &pb.ServerEnvelope{Payload: &pb.ServerEnvelope_FileRequest{FileRequest: &pb.FileRequest{
		RequestId:  requestID,
		Op:         op,
		ParamsJson: string(paramsJSON),
		OperatorId: operatorID,
	}}}); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAgentOffline, err)
	}

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.opts.FileRequestTimeout)
		defer cancel()
	}
	select {
	case resp := <-w.ch:
		if !resp.Ok {
			code := resp.ErrorCode
			if code == "" {
				code = "io"
			}
			return nil, &AgentError{Code: code, Message: resp.Error}
		}
		if resp.ResultJson == "" {
			return json.RawMessage("{}"), nil
		}
		return json.RawMessage(resp.ResultJson), nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ErrRequestTimeout
		}
		return nil, ctx.Err()
	}
}

// DeliverFileResponse routes an agent's answer to the waiting request. Answers
// from any other agent than the one asked are dropped.
func (b *Broker) DeliverFileResponse(agentID string, resp *pb.FileResponse) {
	if resp == nil {
		return
	}
	b.mu.Lock()
	w := b.files[resp.RequestId]
	if w == nil || w.agentID != agentID {
		b.mu.Unlock()
		return
	}
	delete(b.files, resp.RequestId)
	b.mu.Unlock()
	w.ch <- resp
}

// ActiveSessions reports the number of open sessions for an agent.
func (b *Broker) ActiveSessions(agentID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active[agentID]
}

// Session is an attached session. Send may be called from one goroutine at
// a time and Recv from another.
type Session struct {
	ID string
	Reservation

	stream    AgentStream
	sendMu    *sync.Mutex
	done      chan struct{}
	closed    atomic.Bool
	release   func()
	closeOnce sync.Once
}

// ErrSessionClosed is returned by Send after Close.
var ErrSessionClosed = errors.New("session closed")

func (s *Session) Send(frame *pb.SessionFrame) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed.Load() {
		return ErrSessionClosed
	}
	return s.stream.Send(frame)
}

func (s *Session) Recv() (*pb.SessionFrame, error) {
	return s.stream.Recv()
}

// Context is done when the agent's stream ends.
func (s *Session) Context() context.Context {
	return s.stream.Context()
}

// SendData sends raw bytes to the agent.
func (s *Session) SendData(data []byte) error {
	return s.Send(&pb.SessionFrame{Payload: &pb.SessionFrame_Data{Data: data}})
}

// SendControl sends a JSON control message to the agent.
func (s *Session) SendControl(message string) error {
	return s.Send(&pb.SessionFrame{Payload: &pb.SessionFrame_Control{Control: message}})
}

// SendEnd tells the agent the operator side is finished.
func (s *Session) SendEnd(reason string) error {
	return s.Send(&pb.SessionFrame{Payload: &pb.SessionFrame_End{End: &pb.SessionEnd{Reason: reason}}})
}

// Close ends the session and releases the agent's stream. It does not wait
// for a send that is blocked on flow control; that send fails once the
// stream is torn down.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.done)
		s.release()
	})
}

func randomToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}
