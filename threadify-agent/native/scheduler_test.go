package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchRenewsOnlyOwnedTasksAndHonorsCancellation(t *testing.T) {
	var renewals atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "progress=1" {
			t.Error("full process polled")
		}
		if r.Method == "PATCH" {
			var data object
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
			}
			if data["claim"] != "mine" || data["status"] != "running" || !strings.HasSuffix(r.URL.Path, "/tasks/owned") {
				t.Errorf("unexpected claim: %v", data)
			}
			renewals.Add(1)
			fmt.Fprint(w, "{}")
			return
		}
		status := "running"
		if renewals.Load() > 0 {
			status = "cancelled"
		}
		fmt.Fprintf(w, `{"run":{"id":"run","status":"%s","tasks":[{"id":"other","claim":"theirs","status":"running"}]}}`, status)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	group := wave{engine: &engine{ctx: ctx, path: "/process", settings: connection{Engine: server.URL}}, runID: "run"}
	group.owned.Store("owned", "mine")
	err := group.watch(time.Millisecond, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "cancelled") || renewals.Load() != 1 {
		t.Fatal(err, renewals.Load())
	}
}
func TestCancelledSpecialistClosesPrivateSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := make(chan struct{})
	var started atomic.Bool
	e := engine{ctx: ctx, host: func(method string, args object, out any) error {
		switch method {
		case "run_specialist":
			started.Store(true)
			cancel()
			<-closed
		case "finish":
			close(closed)
		}
		return nil
	}}
	_, err := e.specialist(assignment{role: "author", payload: object{}, validate: artifactOutput})
	if !errors.Is(err, context.Canceled) || !started.Load() {
		t.Fatal(err)
	}
	select {
	case <-closed:
	default:
		t.Fatal("child session left open")
	}
}
func TestClaimConflictDoesNotCancelSibling(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/lost") {
			w.WriteHeader(409)
		}
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	group := wave{engine: &engine{ctx: context.Background(), path: "/p", settings: connection{Engine: server.URL}}, runID: "run"}
	var calls []string
	run := func(_ *engine, w work, _ results) (object, error) { calls = append(calls, w.id); return object{}, nil }
	for _, id := range []string{"lost", "mine"} {
		if err := group.one(work{id: id}, nil, run); err != nil {
			t.Fatal(err)
		}
	}
	if encoded(calls) != `["mine"]` {
		t.Fatal(calls)
	}
}
func TestReadyTasksContinueWhilePeersAreClaimed(t *testing.T) {
	state := object{"tasks": []any{
		object{"id": "a", "status": "running", "leaseExpiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)},
		object{"id": "b", "status": "queued"},
	}}
	p := object{"run": state}
	plan := []work{{id: "a"}, {id: "b"}}
	if progress(p, "analyze_process", plan)["status"] != "in_progress" {
		t.Fatal("independent task blocked")
	}
	plan[1].deps = []string{"a"}
	if progress(p, "analyze_process", plan)["status"] != "running_elsewhere" {
		t.Fatal("active task redispatched")
	}
}
func TestResourceContextAndRepairLimits(t *testing.T) {
	calls := 0
	e := engine{ctx: context.Background(), host: func(method string, args object, out any) error {
		if method == "run_specialist" {
			calls++
			out.(*reply).Output = encoded(object{"source": strings.Repeat("x", 80000), "summary": "Draft"})
		}
		return nil
	}}
	a := assignment{role: "author", payload: object{"input": strings.Repeat("x", 180001)}, validate: artifactOutput,
		check: func(object, int) (object, error) { return object{"valid": false}, nil }}
	if _, err := e.specialist(a); err == nil || calls > 0 {
		t.Fatal("sent oversized input")
	}
	a.payload["input"] = strings.Repeat("x", 110000)
	out, err := e.specialist(a)
	if err != nil || calls != 1 || out["repairBlocked"] == nil {
		t.Fatal("oversized correction discarded draft", err)
	}
}

func TestMonitorShutdownDuringProgressRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	defer server.Close()
	group := wave{engine: &engine{ctx: ctx, path: "/p", settings: connection{Engine: server.URL}}, runID: "run"}
	if err := group.watch(time.Millisecond, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
