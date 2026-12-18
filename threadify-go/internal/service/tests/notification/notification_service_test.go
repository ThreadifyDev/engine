package service_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/threadify/engine/internal/service"
)

func TestNotificationService_ShouldReceiveNotification(t *testing.T) {
	svc := &service.NotificationService{}

	tests := []struct {
		name        string
		userPerms   []string
		required    []string
		userID      string
		stepOwnerID string
		want        bool
	}{
		{
			name:      "exact match",
			userPerms: []string{"notification.step.success.*"},
			required:  []string{"notification.step.success.*"},
			want:      true,
		},
		{
			name:      "wildcard match",
			userPerms: []string{"notification.*"},
			required:  []string{"notification.step.success.*"},
			want:      true,
		},
		{
			name:      "thread wildcard matches thread.closed",
			userPerms: []string{"notification.thread.*"},
			required:  []string{"notification.thread.closed.*"},
			want:      true,
		},
		{
			name:        "own match success",
			userPerms:   []string{"notification.step.success.own"},
			required:    []string{"notification.step.success.own"},
			userID:      "u1",
			stepOwnerID: "u1",
			want:        true,
		},
		{
			name:        "own match failure (different user)",
			userPerms:   []string{"notification.step.success.own"},
			required:    []string{"notification.step.success.own"},
			userID:      "u1",
			stepOwnerID: "u2",
			want:        false,
		},
		{
			name:      "no match",
			userPerms: []string{"thread.read"},
			required:  []string{"notification.step.success.*"},
			want:      false,
		},
		{
			name:      "empty perms",
			userPerms: []string{},
			required:  []string{"a.b"},
			want:      false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := svc.ShouldReceiveNotification(tc.userPerms, tc.required, tc.userID, tc.stepOwnerID)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestGetRequiredPermissionsForNotification(t *testing.T) {
	tests := []struct {
		name      string
		status    string
		stepSt    string
		severity  string
		violType  string
		wantCount int
		wantExact []string
	}{
		{"none success", "none", "success", "", "", 2, nil},
		{"none failed", "none", "failed", "", "", 2, nil},
		{"none completed", "none", "completed", "", "", 1, []string{"notification.thread.completed.*"}},
		{"none cancelled", "none", "cancelled", "", "", 1, []string{"notification.thread.cancelled.*"}},
		{"none closed", "none", "closed", "", "", 1, []string{"notification.thread.closed.*"}},
		{"violated generic", "violated", "", "warning", "", 2, nil},
		{"violated critical", "violated", "", "critical", "", 3, nil},
		{"violated timeout", "violated", "", "", "step_timeout_exceeded", 4, nil},
		{"passed", "passed", "", "", "", 2, nil},
		{"unknown", "other", "", "", "", 0, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			perms := service.GetRequiredPermissionsForNotification(tc.status, tc.stepSt, tc.severity, tc.violType)
			assert.Len(t, perms, tc.wantCount)
			if tc.wantExact != nil {
				assert.Equal(t, tc.wantExact, perms)
			}
		})
	}
}
