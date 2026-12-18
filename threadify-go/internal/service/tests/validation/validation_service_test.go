package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
)

func TestValidationService_CheckStepTimeout_Table(t *testing.T) {
	svc := &service.ValidationService{}

	tests := []struct {
		name       string
		node       domain.GraphNode
		startedAt  string
		finishedAt string
		wantViol   bool
		wantMsg    string
	}{
		{name: "no timeout defined returns nil", node: domain.GraphNode{Timeout: ""}},
		{name: "invalid timeout format returns nil", node: domain.GraphNode{Timeout: "invalid"}},
		{name: "invalid startedAt returns nil", node: domain.GraphNode{Timeout: "10s"}, startedAt: "bad-time"},
		{name: "invalid finishedAt returns nil", node: domain.GraphNode{Timeout: "10s"}, startedAt: time.Now().Format(time.RFC3339), finishedAt: "bad-time"},
		{
			name:       "duration within limit returns nil",
			node:       domain.GraphNode{Timeout: "10s"},
			startedAt:  "2026-04-13T10:00:00Z",
			finishedAt: "2026-04-13T10:00:05Z",
		},
		{
			name:       "duration exceeding limit returns violation",
			node:       domain.GraphNode{Timeout: "1s"},
			startedAt:  "2026-04-13T10:00:00Z",
			finishedAt: "2026-04-13T10:00:05Z",
			wantViol:   true,
			wantMsg:    "Step exceeded timeout of 1s",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := svc.CheckStepTimeout(tc.node, tc.startedAt, tc.finishedAt)
			if tc.wantViol {
				require.NotNil(t, got)
				assert.Contains(t, got.Message, tc.wantMsg)
				assert.Equal(t, tc.node.Timeout, got.Limit)
			} else {
				assert.Nil(t, got)
			}
		})
	}
}

func TestValidationService_CheckMaxDuration_Table(t *testing.T) {
	svc := &service.ValidationService{}

	tests := []struct {
		name     string
		thread   *domain.Thread
		graph    *domain.RulebookGraph
		wantViol bool
		wantMsg  string
	}{
		{name: "no validation defined returns nil", thread: &domain.Thread{}, graph: &domain.RulebookGraph{Validation: nil}},
		{name: "no max duration defined returns nil", thread: &domain.Thread{}, graph: &domain.RulebookGraph{Validation: &domain.Validation{MaxDuration: ""}}},
		{name: "invalid max duration format returns nil", thread: &domain.Thread{}, graph: &domain.RulebookGraph{Validation: &domain.Validation{MaxDuration: "invalid"}}},
		{
			name:   "duration within limit returns nil",
			thread: &domain.Thread{StartedAt: time.Now().Add(-10 * time.Minute)},
			graph:  &domain.RulebookGraph{Validation: &domain.Validation{MaxDuration: "1h"}},
		},
		{
			name:     "duration exceeding limit returns violation",
			thread:   &domain.Thread{StartedAt: time.Now().Add(-2 * time.Hour)},
			graph:    &domain.RulebookGraph{Validation: &domain.Validation{MaxDuration: "1h"}},
			wantViol: true,
			wantMsg:  "Thread exceeded maximum duration of 1h",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := svc.CheckMaxDuration(tc.thread, tc.graph)
			if tc.wantViol {
				require.NotNil(t, got)
				assert.Contains(t, got.Message, tc.wantMsg)
				assert.Equal(t, tc.graph.Validation.MaxDuration, got.Limit)
			} else {
				assert.Nil(t, got)
			}
		})
	}
}

func TestValidationService_CheckMaxDurationUsesSourceTime(t *testing.T) {
	svc := &service.ValidationService{}
	startedAt := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	thread := &domain.Thread{StartedAt: startedAt}
	graph := &domain.RulebookGraph{Validation: &domain.Validation{MaxDuration: "1h"}}

	assert.Nil(t, svc.CheckMaxDuration(thread, graph, startedAt.Add(30*time.Minute)))
	require.NotNil(t, svc.CheckMaxDuration(thread, graph, startedAt.Add(2*time.Hour)))
}
