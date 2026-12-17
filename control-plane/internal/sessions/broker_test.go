package sessions

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

type recordingSender struct {
	mu        sync.Mutex
	envelopes []*pb.ServerEnvelope
	offline   bool
}

func (s *recordingSender) Send(_ string, envelope *pb.ServerEnvelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline {
		return errors.New("offline")
	}
	s.envelopes = append(s.envelopes, envelope)
	return nil
}

func (s *recordingSender) last() *pb.ServerEnvelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.envelopes) == 0 {
		return nil
	}
	return s.envelopes[len(s.envelopes)-1]
}

type pipeStream struct {
	ctx    context.Context
	frames chan *pb.SessionFrame
}

func (p *pipeStream) Recv() (*pb.SessionFrame, error) {
	select {
	case frame, ok := <-p.frames:
		if !ok {
			return nil, io.EOF
		}
		return frame, nil
	case <-p.ctx.Done():
		return nil, p.ctx.Err()
	}
}
func (p *pipeStream) Send(*pb.SessionFrame) error  { return nil }
func (p *pipeStream) SendHeader(metadata.MD) error { return nil }
func (p *pipeStream) Context() context.Context     { return p.ctx }

func attachFrame(sessionID, errText string) *pb.SessionFrame {
	return &pb.SessionFrame{Payload: &pb.SessionFrame_Attach{Attach: &pb.SessionAttach{SessionId: sessionID, Error: errText}}}
}

// waitForOpen returns the session ID of the next OpenSession sent.
func waitForOpen(t *testing.T, sender *recordingSender) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if env := sender.last(); env != nil && env.GetOpenSession() != nil {
			return env.GetOpenSession().SessionId
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no OpenSession sent")
	return ""
}

func TestReservationsAreSingleUseAndKindBound(t *testing.T) {
	b := NewBroker(&recordingSender{}, Options{})
	r := b.Reserve(Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}, true)
	if r.ID == "" || r.Ticket == "" || r.ID == r.Ticket {
		t.Fatalf("expected distinct random id and ticket: %+v", r)
	}
	if _, err := b.Claim(r.ID, r.Ticket, pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("kind mismatch must fail, got %v", err)
	}
	if _, err := b.Claim(r.ID, r.Ticket, pb.SessionKind_SESSION_KIND_TERMINAL); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("a failed claim must consume the reservation, got %v", err)
	}

	r = b.Reserve(Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}, true)
	if _, err := b.Claim(r.ID, "", pb.SessionKind_SESSION_KIND_TERMINAL); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("a missing ticket must fail, got %v", err)
	}

	r = b.Reserve(Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD}, false)
	if _, err := b.Claim(r.ID, "", pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD); err != nil {
		t.Fatalf("download claim: %v", err)
	}
	if _, err := b.Claim(r.ID, "", pb.SessionKind_SESSION_KIND_FILE_DOWNLOAD); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("second claim must fail, got %v", err)
	}

	expiring := NewBroker(&recordingSender{}, Options{ReservationTTL: time.Millisecond})
	r = expiring.Reserve(Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}, true)
	time.Sleep(5 * time.Millisecond)
	if _, err := expiring.Claim(r.ID, r.Ticket, pb.SessionKind_SESSION_KIND_TERMINAL); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("expired claim must fail, got %v", err)
	}
}

func TestOpenAttachAndClose(t *testing.T) {
	sender := &recordingSender{}
	b := NewBroker(sender, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opened := make(chan *Session, 1)
	go func() {
		s, err := b.Open(ctx, Reservation{AgentID: "agent-1", OperatorID: "otto", Kind: pb.SessionKind_SESSION_KIND_TERMINAL})
		if err != nil {
			t.Errorf("open: %v", err)
		}
		opened <- s
	}()
	sessionID := waitForOpen(t, sender)
	if got := sender.last().GetOpenSession(); got.OperatorId != "otto" || got.ParamsJson != "{}" {
		t.Fatalf("unexpected OpenSession %+v", got)
	}

	stream := &pipeStream{ctx: ctx, frames: make(chan *pb.SessionFrame, 1)}
	stream.frames <- attachFrame(sessionID, "")
	attachDone := make(chan error, 1)
	go func() { attachDone <- b.Attach(stream, func(string) error { return nil }) }()

	session := <-opened
	if session == nil || b.ActiveSessions("agent-1") != 1 {
		t.Fatalf("expected an open session")
	}
	select {
	case <-attachDone:
		t.Fatal("Attach must block while the session is open")
	case <-time.After(20 * time.Millisecond):
	}
	session.Close()
	if err := <-attachDone; err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := session.SendData([]byte("x")); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("send after close: %v", err)
	}
	if b.ActiveSessions("agent-1") != 0 {
		t.Fatal("closing must release the slot")
	}
}

func TestAttachVerifiesTheAgent(t *testing.T) {
	sender := &recordingSender{}
	b := NewBroker(sender, Options{AttachTimeout: 200 * time.Millisecond})
	ctx := context.Background()

	result := make(chan error, 1)
	go func() {
		_, err := b.Open(ctx, Reservation{AgentID: "agent-1", Kind: pb.SessionKind_SESSION_KIND_TERMINAL})
		result <- err
	}()
	sessionID := waitForOpen(t, sender)

	impostor := &pipeStream{ctx: ctx, frames: make(chan *pb.SessionFrame, 1)}
	impostor.frames <- attachFrame(sessionID, "")
	denied := errors.New("wrong agent")
	if err := b.Attach(impostor, func(agentID string) error {
		if agentID != "agent-2" {
			return denied
		}
		return nil
	}); !errors.Is(err, denied) {
		t.Fatalf("expected verification failure, got %v", err)
	}
	// The rightful agent can still attach after a rejected attempt.
	real := &pipeStream{ctx: ctx, frames: make(chan *pb.SessionFrame, 1)}
	real.frames <- attachFrame(sessionID, "no display available")
	if err := b.Attach(real, func(string) error { return nil }); err != nil {
		t.Fatalf("attach: %v", err)
	}
	var agentErr *AgentError
	if err := <-result; !errors.As(err, &agentErr) || agentErr.Message != "no display available" {
		t.Fatalf("expected the agent's error, got %v", err)
	}
	if b.ActiveSessions("agent-1") != 0 {
		t.Fatal("a refused session must release its slot")
	}
}

func TestOpenTimesOutAndEnforcesLimits(t *testing.T) {
	sender := &recordingSender{}
	b := NewBroker(sender, Options{AttachTimeout: 30 * time.Millisecond, MaxSessionsPerAgent: 1})
	if _, err := b.Open(context.Background(), Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}); !errors.Is(err, ErrAttachTimeout) {
		t.Fatalf("expected timeout, got %v", err)
	}
	stale := &pipeStream{ctx: context.Background(), frames: make(chan *pb.SessionFrame, 1)}
	stale.frames <- attachFrame(sender.last().GetOpenSession().SessionId, "")
	if err := b.Attach(stale, func(string) error { return nil }); err == nil {
		t.Fatal("attaching to a timed-out session must fail")
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _, _ = b.Open(ctx, Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}) }()
	waitForOpen(t, sender)
	deadline := time.Now().Add(time.Second)
	for b.ActiveSessions("a") != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if _, err := b.Open(context.Background(), Reservation{AgentID: "a", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("expected the per-agent limit, got %v", err)
	}
	cancel()

	sender.offline = true
	if _, err := b.Open(context.Background(), Reservation{AgentID: "b", Kind: pb.SessionKind_SESSION_KIND_TERMINAL}); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("expected offline, got %v", err)
	}
	if b.ActiveSessions("b") != 0 {
		t.Fatal("a failed open must release its slot")
	}
}

func TestFileRequestsOnlyAcceptAnswersFromTheAskedAgent(t *testing.T) {
	sender := &recordingSender{}
	b := NewBroker(sender, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	type answer struct {
		result string
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		result, err := b.FileRequest(ctx, "agent-1", "otto", "list", map[string]any{"path": "/"})
		done <- answer{string(result), err}
	}()
	var requestID string
	for requestID == "" {
		if env := sender.last(); env != nil && env.GetFileRequest() != nil {
			requestID = env.GetFileRequest().RequestId
		}
		time.Sleep(2 * time.Millisecond)
	}
	b.DeliverFileResponse("agent-2", &pb.FileResponse{RequestId: requestID, Ok: true, ResultJson: `{"forged":true}`})
	b.DeliverFileResponse("agent-1", &pb.FileResponse{RequestId: requestID, Ok: false, ErrorCode: "not_found", Error: "gone"})
	got := <-done
	var agentErr *AgentError
	if !errors.As(got.err, &agentErr) || agentErr.Code != "not_found" {
		t.Fatalf("expected the asked agent's error, got %+v", got)
	}

	short, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	if _, err := b.FileRequest(short, "agent-1", "otto", "list", nil); !errors.Is(err, ErrRequestTimeout) {
		t.Fatalf("expected timeout, got %v", err)
	}
}
