package webapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/events"
	"github.com/drblury/remote-controller/control-plane/internal/store"
)

// reauthInterval bounds how long a long-lived stream keeps running on a token
// that may since have been revoked or expired.
const reauthInterval = 5 * time.Minute

type sseWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	s := &sseWriter{w: w, rc: http.NewResponseController(w)}
	_ = s.rc.Flush()
	return s
}

func (s *sseWriter) send(event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sseWriter) keepAlive() error {
	if _, err := fmt.Fprint(s.w, ": keep-alive\n\n"); err != nil {
		return err
	}
	return s.rc.Flush()
}

// handleEvents streams fleet-wide change notifications (agent presence and
// command/target status). Clients refetch the affected resources.
func (a *API) handleEvents(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.authorize(w, r, "viewer", "operator", "admin"); !ok {
		return
	}
	sub := a.events.Subscribe(256)
	defer sub.Close()

	stream := newSSEWriter(w)
	if err := stream.send("ready", map[string]any{"server_time": time.Now().UTC()}); err != nil {
		return
	}

	keepAlive := time.NewTicker(a.keepAlive)
	defer keepAlive.Stop()
	reauth := time.NewTicker(reauthInterval)
	defer reauth.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-reauth.C:
			if !a.stillAuthorized(r) {
				_ = stream.send("unauthorized", map[string]string{"message": "credentials expired"})
				return
			}
		case <-keepAlive.C:
			if err := stream.keepAlive(); err != nil {
				return
			}
		case event, open := <-sub.C:
			if !open {
				return
			}
			if sub.Lagged() {
				if err := stream.send("resync", map[string]string{"reason": "client fell behind"}); err != nil {
					return
				}
			}
			if event.Type == events.TypeOutput {
				continue
			}
			if err := stream.send(event.Type, event); err != nil {
				return
			}
		}
	}
}

// handleStreamOutput replays persisted output for a command target from
// from_seq and then pushes new chunks live until the target reaches a terminal
// status, at which point an "end" event is sent and the stream closes.
func (a *API) handleStreamOutput(w http.ResponseWriter, r *http.Request) {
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

	// Subscribe before replaying so no chunk persisted in between is missed.
	sub := a.events.Subscribe(2048)
	defer sub.Close()

	stream := newSSEWriter(w)
	tail := &outputTail{api: a, stream: stream, targetID: targetID, seen: map[uint64]struct{}{}}
	// Chunks below from_seq are already held by the client.
	tail.floor = parseUint(r.URL.Query().Get("from_seq"), 0)
	tail.cursor = tail.floor

	if err := tail.catchUp(r.Context(), tail.cursor); err != nil {
		return
	}
	if err := stream.send("status", targetFromRecord(target)); err != nil {
		return
	}
	if isTerminal(target.Status) {
		_ = stream.send("end", targetFromRecord(target))
		return
	}

	keepAlive := time.NewTicker(a.keepAlive)
	defer keepAlive.Stop()
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	reauth := time.NewTicker(reauthInterval)
	defer reauth.Stop()

	finish := func() {
		// Final catch-up from slightly before the cursor to pick up chunks
		// that arrived out of order, then report the terminal state.
		from := tail.floor
		if tail.cursor > from+256 {
			from = tail.cursor - 256
		}
		if err := tail.catchUp(r.Context(), from); err != nil {
			return
		}
		latest, err := a.store.GetTarget(r.Context(), targetID)
		if err != nil {
			return
		}
		_ = stream.send("status", targetFromRecord(latest))
		_ = stream.send("end", targetFromRecord(latest))
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-reauth.C:
			if !a.stillAuthorized(r) {
				_ = stream.send("unauthorized", map[string]string{"message": "credentials expired"})
				return
			}
		case <-keepAlive.C:
			if err := stream.keepAlive(); err != nil {
				return
			}
		case <-poll.C:
			if sub.Lagged() {
				if err := tail.catchUp(r.Context(), 0); err != nil {
					return
				}
			}
			latest, err := a.store.GetTarget(r.Context(), targetID)
			if err != nil {
				continue
			}
			if isTerminal(latest.Status) {
				finish()
				return
			}
		case event, open := <-sub.C:
			if !open {
				return
			}
			if event.TargetID != targetID {
				// Command-wide changes (for example cancellation) carry no
				// target id: re-check this target's state.
				if event.Type == events.TypeCommand && event.TargetID == "" && event.CommandID == target.CommandID {
					latest, err := a.store.GetTarget(r.Context(), targetID)
					if err == nil && isTerminal(latest.Status) {
						finish()
						return
					}
				}
				continue
			}
			switch event.Type {
			case events.TypeOutput:
				if event.Chunk == nil {
					continue
				}
				if err := tail.emit([]outputChunkView{{
					Seq:       event.Chunk.Seq,
					Stream:    event.Chunk.Stream,
					Data:      string(event.Chunk.Data),
					CreatedAt: event.Chunk.CreatedAt,
				}}); err != nil {
					return
				}
			case events.TypeCommand:
				if isTerminal(event.Status) {
					finish()
					return
				}
				latest, err := a.store.GetTarget(r.Context(), targetID)
				if err == nil {
					if err := stream.send("status", targetFromRecord(latest)); err != nil {
						return
					}
				}
			}
		}
	}
}

type outputTail struct {
	api      *API
	stream   *sseWriter
	targetID string
	seen     map[uint64]struct{}
	floor    uint64
	cursor   uint64
}

// catchUp sends every persisted chunk at or after from that was not yet sent.
func (t *outputTail) catchUp(ctx context.Context, from uint64) error {
	const pageSize = 1000
	for {
		chunks, err := t.api.store.ListOutputChunks(ctx, t.targetID, from, pageSize)
		if err != nil {
			return err
		}
		views := make([]outputChunkView, 0, len(chunks))
		for _, chunk := range chunks {
			views = append(views, chunkFromRecord(chunk))
		}
		if err := t.emit(views); err != nil {
			return err
		}
		if len(chunks) < pageSize {
			return nil
		}
		from = chunks[len(chunks)-1].Seq + 1
	}
}

func (t *outputTail) emit(chunks []outputChunkView) error {
	fresh := make([]outputChunkView, 0, len(chunks))
	for _, chunk := range chunks {
		if chunk.Seq < t.floor {
			continue
		}
		if _, ok := t.seen[chunk.Seq]; ok {
			continue
		}
		t.seen[chunk.Seq] = struct{}{}
		if chunk.Seq >= t.cursor {
			t.cursor = chunk.Seq + 1
		}
		fresh = append(fresh, chunk)
	}
	if len(fresh) == 0 {
		return nil
	}
	return t.stream.send("chunks", fresh)
}

func (a *API) stillAuthorized(r *http.Request) bool {
	_, err := a.auth.Authenticate(r.Context(), r.Header.Get("Authorization"))
	return err == nil
}

func isTerminal(status string) bool {
	switch status {
	case store.TargetStatusSucceeded, store.TargetStatusFailed, store.TargetStatusTimedOut, store.TargetStatusCancelled:
		return true
	default:
		return false
	}
}
