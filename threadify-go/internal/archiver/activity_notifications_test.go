package archiver

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type notificationArchiveDB struct {
	DBExecer
	exec func(string, []any) (pgconn.CommandTag, error)
}

func (d notificationArchiveDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return d.exec(query, args)
}

func TestValidationActivityPopulatesNotificationProjection(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "retry on projection failure"}[fail], func(t *testing.T) {
			event := StreamEvent{Data: map[string]string{
				"type": "validation_result", "threadId": "thread", "stepId": "refund:attempt",
				"notificationStepId": "step-uuid", "notificationId": "notification-uuid", "notificationType": "rule.violated",
				"source": "rule", "status": "violated", "stepStatus": "success", "severity": "critical",
				"message": "Missing approval", "timestamp": "2026-09-20T00:00:00Z", "details": `{"violations":[]}`,
			}}
			failure := errors.New("database unavailable")
			calls := 0
			db := notificationArchiveDB{exec: func(query string, args []any) (pgconn.CommandTag, error) {
				calls++
				if calls == 1 {
					require.Contains(t, query, "INSERT INTO thread_notifications")
					require.Contains(t, query, "ON CONFLICT (notification_id) DO NOTHING")
					require.Equal(t, []any{"notification-uuid", "thread", "step-uuid", "refund", "attempt"}, args[:5])
					require.Equal(t, "rule.violated", args[6])
					require.JSONEq(t, `{"violations":[]}`, args[12].(string))
					if fail {
						return pgconn.CommandTag{}, failure
					}
				} else {
					require.Contains(t, query, "INSERT INTO thread_activities")
				}
				return pgconn.NewCommandTag("INSERT 0 1"), nil
			}}
			err := NewPostgresWriter(db, zap.NewNop()).WriteActivityLog(context.Background(), []StreamEvent{event})
			if fail {
				require.ErrorIs(t, err, failure)
				require.Equal(t, 1, calls)
			} else {
				require.NoError(t, err)
				require.Equal(t, 2, calls)
			}
		})
	}
}

func TestWriteThreadValidationsParsesTypedValues(t *testing.T) {
	event := StreamEvent{Data: map[string]string{
		"validationID":         "val-1",
		"threadID":             "thread-1",
		"stepID":               "dispatch:k1",
		"stepName":             "dispatch",
		"idempotencyKey":       "k1",
		"timestamp":            "2026-11-28T00:00:00Z",
		"validations":          `[{"Type":"critical","Message":"Blocked","Rule":"Sanctions"}]`,
		"overallStatus":        "violated",
		"hasCriticalViolation": "true",
		"criticalCount":        "1",
		"warningCount":         "2",
		"minorCount":           "0",
		"infoCount":            "0",
		"totalValidations":     "3",
	}}
	calls := 0
	db := notificationArchiveDB{exec: func(query string, args []any) (pgconn.CommandTag, error) {
		calls++
		require.Contains(t, query, "INSERT INTO thread_validations")
		require.Len(t, args, 14)
		require.Equal(t, "val-1", args[0])
		require.Equal(t, "thread-1", args[1])
		require.Equal(t, "dispatch:k1", args[2])
		require.Equal(t, "violated", args[7])
		require.Equal(t, true, args[8])
		require.Equal(t, 1, args[9])
		require.Equal(t, 2, args[10])
		require.Equal(t, 0, args[11])
		require.Equal(t, 0, args[12])
		require.Equal(t, 3, args[13])
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}}
	err := NewPostgresWriter(db, zap.NewNop()).WriteThreadValidations(context.Background(), []StreamEvent{event})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}
