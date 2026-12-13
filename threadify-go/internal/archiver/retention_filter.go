package archiver

import (
	"context"

	"github.com/threadify/engine/internal/retention"
)

func streamEventThreadID(event StreamEvent) string {
	if id := event.Data["threadId"]; id != "" {
		return id
	}
	return event.Data["threadID"]
}

func filterNonDeletedEvents(events []StreamEvent, deleted map[string]bool) []StreamEvent {
	kept := events[:0]
	for _, event := range events {
		if !deleted[streamEventThreadID(event)] {
			kept = append(kept, event)
		}
	}
	return kept
}

func filterNonDeletedSubSteps(subSteps []map[string]interface{}, deleted map[string]bool) []map[string]interface{} {
	kept := subSteps[:0]
	for _, step := range subSteps {
		id, _ := step["threadId"].(string)
		if !deleted[id] {
			kept = append(kept, step)
		}
	}
	return kept
}

func collectActivityThreadIDs(events []StreamEvent, subSteps []map[string]interface{}) []string {
	ids := make([]string, 0, len(events)+len(subSteps))
	for _, event := range events {
		if id := streamEventThreadID(event); id != "" {
			ids = append(ids, id)
		}
	}
	for _, step := range subSteps {
		if id, _ := step["threadId"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *NATSConsumer) excludeRetainedEvents(ctx context.Context, events []StreamEvent) ([]StreamEvent, error) {
	if !c.retentionGuard || len(events) == 0 {
		return events, nil
	}
	ids := collectActivityThreadIDs(events, nil)
	deleted, err := retention.DeletedIDs(ctx, c.db, ids)
	if err != nil {
		return nil, err
	}
	return filterNonDeletedEvents(events, deleted), nil
}

func (c *NATSConsumer) excludeRetainedActivityBatch(
	ctx context.Context,
	events []StreamEvent,
	subSteps []map[string]interface{},
) ([]StreamEvent, []map[string]interface{}, error) {
	if !c.retentionGuard || (len(events) == 0 && len(subSteps) == 0) {
		return events, subSteps, nil
	}
	ids := collectActivityThreadIDs(events, subSteps)
	if len(ids) == 0 {
		return events, subSteps, nil
	}
	deleted, err := retention.DeletedIDs(ctx, c.db, ids)
	if err != nil {
		return nil, nil, err
	}
	if len(deleted) == 0 {
		return events, subSteps, nil
	}
	if len(events) > 0 {
		events = filterNonDeletedEvents(events, deleted)
	}
	if len(subSteps) > 0 {
		subSteps = filterNonDeletedSubSteps(subSteps, deleted)
	}
	return events, subSteps, nil
}
