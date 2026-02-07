package audit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/drblury/remote-controller/control-plane/internal/store"
)

type Recorder struct {
	store *store.Store
}

func NewRecorder(st *store.Store) *Recorder {
	return &Recorder{store: st}
}

func (r *Recorder) Record(ctx context.Context, actorType, actorID, action, subjectType, subjectID string, metadata map[string]any) error {
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("marshal audit metadata: %w", err)
	}

	return r.store.InsertAuditEvent(ctx, store.AuditEventRecord{
		ActorType:   actorType,
		ActorID:     actorID,
		Action:      action,
		SubjectType: subjectType,
		SubjectID:   subjectID,
		Metadata:    metadataJSON,
	})
}
