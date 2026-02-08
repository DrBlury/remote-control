package presence

import (
	"fmt"
	"sync"
	"testing"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

func TestSendUnregisterRaceDoesNotPanic(t *testing.T) {
	registry := NewRegistry()

	panicCh := make(chan any, 1)
	safe := func(fn func()) {
		defer func() {
			if recovered := recover(); recovered != nil {
				select {
				case panicCh <- recovered:
				default:
				}
			}
		}()
		fn()
	}

	for i := 0; i < 500; i++ {
		sessionID := fmt.Sprintf("session-%d", i)
		conn := registry.Register("agent-race", sessionID)
		if conn == nil {
			t.Fatal("expected connection")
		}

		var wg sync.WaitGroup
		wg.Add(2)

		go safe(func() {
			defer wg.Done()
			for j := 0; j < 16; j++ {
				_ = registry.Send("agent-race", &pb.ServerEnvelope{
					Payload: &pb.ServerEnvelope_HelloAck{HelloAck: &pb.ServerHelloAck{SessionId: "ok"}},
				})
			}
		})

		go safe(func() {
			defer wg.Done()
			registry.Unregister("agent-race", sessionID)
		})

		wg.Wait()
	}

	select {
	case recovered := <-panicCh:
		t.Fatalf("unexpected panic: %v", recovered)
	default:
	}
}
