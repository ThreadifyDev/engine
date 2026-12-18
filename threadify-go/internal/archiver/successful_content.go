package archiver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

type successfulContextKey struct{ thread, step string }

type successfulContextEntry struct {
	event StreamEvent
	order int64
}

// writeSuccessfulContexts retains the newest validated success independently of
// retry-state deduplication. Late delivery and replay cannot roll a reference back.
func (w *PostgresWriter) writeSuccessfulContexts(ctx context.Context, events []StreamEvent) error {
	newest, err := collectNewestSuccessfulContexts(events)
	if err != nil {
		return err
	}
	if len(newest) == 0 {
		return nil
	}
	keys := sortedSuccessfulContextKeys(newest)
	rb := newRowBuilder(5)
	for _, k := range keys {
		s := newest[k]
		rb.add(k.thread, k.step, s.event.Data["stepId"], s.order, s.event.Data["successContext"])
	}
	return w.batchExec(ctx, "write successful step contexts", `INSERT INTO thread_successful_contexts(thread_id,step_name,step_id,validation_order,context) VALUES `+rb.placeholders()+`
 ON CONFLICT(thread_id,step_name) DO UPDATE SET step_id=EXCLUDED.step_id, validation_order=EXCLUDED.validation_order, context=EXCLUDED.context
 WHERE (EXCLUDED.validation_order,EXCLUDED.step_id) > (thread_successful_contexts.validation_order,thread_successful_contexts.step_id)`, rb.Values)
}

func collectNewestSuccessfulContexts(events []StreamEvent) (map[successfulContextKey]successfulContextEntry, error) {
	newest := map[successfulContextKey]successfulContextEntry{}
	for _, event := range events {
		if event.Data["successOrder"] == "" {
			continue
		}
		order, err := parseValidatedSuccessOrder(event.Data["successOrder"], event.Data["status"], event.Data["successContext"])
		if err != nil {
			return nil, err
		}
		k := successfulContextKey{event.Data["threadId"], event.Data["stepName"]}
		prior, ok := newest[k]
		if !ok || order > prior.order || (order == prior.order && event.Data["stepId"] > prior.event.Data["stepId"]) {
			newest[k] = successfulContextEntry{event, order}
		}
	}
	return newest, nil
}

func sortedSuccessfulContextKeys(newest map[successfulContextKey]successfulContextEntry) []successfulContextKey {
	keys := make([]successfulContextKey, 0, len(newest))
	for k := range newest {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].thread != keys[j].thread {
			return keys[i].thread < keys[j].thread
		}
		return keys[i].step < keys[j].step
	})
	return keys
}

func parseValidatedSuccessOrder(orderStr, status, contextJSON string) (int64, error) {
	order, err := strconv.ParseInt(orderStr, 10, 64)
	if err != nil || order <= 0 || status != "success" {
		return 0, fmt.Errorf("invalid successful context order/status")
	}
	var parsedCtx map[string]string
	if err := json.Unmarshal([]byte(contextJSON), &parsedCtx); err != nil {
		return 0, fmt.Errorf("invalid successful context: %w", err)
	}
	return order, nil
}
