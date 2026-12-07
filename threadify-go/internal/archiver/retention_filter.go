package archiver

import (
	"context"

	"github.com/threadify/engine/internal/retention"
)

func (c *NATSConsumer) excludeRetainedEvents(ctx context.Context, events []StreamEvent) ([]StreamEvent, error) {
	if !c.retentionGuard || len(events) == 0 {
		return events, nil
	}
	ids := make([]string, 0, len(events))
	for _, event := range events {
		id := event.Data["threadId"]
		if id == "" {
			id = event.Data["threadID"]
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	deleted, err := retention.DeletedIDs(ctx, c.db, ids)
	if err != nil {
		return nil, err
	}
	kept := events[:0]
	for _, event := range events {
		id := event.Data["threadId"]
		if id == "" {
			id = event.Data["threadID"]
		}
		if !deleted[id] {
			kept = append(kept, event)
		}
	}
	return kept, nil
}

func (c *NATSConsumer) excludeRetainedActivityBatch(
	ctx context.Context,
	events []StreamEvent,
	subSteps []map[string]interface{},
) ([]StreamEvent, []map[string]interface{}, error) {
	if !c.retentionGuard || (len(events) == 0 && len(subSteps) == 0) {
		return events, subSteps, nil
	}
	ids := make([]string, 0, len(events)+len(subSteps))
	for _, event := range events {
		id := event.Data["threadId"]
		if id == "" {
			id = event.Data["threadID"]
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	for _, step := range subSteps {
		if id, _ := step["threadId"].(string); id != "" {
			ids = append(ids, id)
		}
	}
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
		keptEvents := events[:0]
		for _, event := range events {
			id := event.Data["threadId"]
			if id == "" {
				id = event.Data["threadID"]
			}
			if !deleted[id] {
				keptEvents = append(keptEvents, event)
			}
		}
		events = keptEvents
	}
	if len(subSteps) > 0 {
		keptSubSteps := subSteps[:0]
		for _, step := range subSteps {
			id, _ := step["threadId"].(string)
			if !deleted[id] {
				keptSubSteps = append(keptSubSteps, step)
			}
		}
		subSteps = keptSubSteps
	}
	return events, subSteps, nil
}
