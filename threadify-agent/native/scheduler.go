package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
)

type work struct {
	id, role, label               string
	deps                          []string
	passages                      []passage
	specialty, instruction, claim string
}
type results map[string]object
type execute func(*engine, work, results) (object, error)

func saved(run object) results {
	found := results{}
	for _, item := range list(run["tasks"]) {
		t := obj(item)
		if t["status"] == "completed" {
			found[str(t["id"])] = obj(t["result"])
		}
	}
	return found
}

func claimed(run object) set {
	active := set{}
	for _, item := range list(run["tasks"]) {
		t := obj(item)
		expires, err := time.Parse(time.RFC3339Nano, str(t["leaseExpiresAt"]))
		if t["status"] == "running" && err == nil && expires.After(time.Now()) {
			active[str(t["id"])] = true
		}
	}
	return active
}

func ready(plan []work, done results, active set) []work {
	var pending []work
	for _, w := range plan {
		if _, ok := done[w.id]; ok || active[w.id] {
			continue
		}
		available := true
		for _, id := range w.deps {
			if _, ok := done[id]; !ok {
				available = false
				break
			}
		}
		if available {
			pending = append(pending, w)
		}
	}
	return pending
}

func samePlan(run object, plan []work) bool {
	ids := set{}
	for _, item := range list(run["tasks"]) {
		ids[str(obj(item)["id"])] = true
	}
	if len(ids) != len(plan) {
		return false
	}
	for _, w := range plan {
		if !ids[w.id] {
			return false
		}
	}
	return true
}

func (e *engine) start(p object, phase string, plan []work) (object, error) {
	if obj(p["run"])["status"] == "running" {
		return p, nil
	}
	tasks := make([]object, 0, len(plan))
	for _, w := range plan {
		tasks = append(tasks, object{"id": w.id, "role": w.role, "label": w.label})
	}
	return e.send("POST", e.path+"/runs", object{"revision": p["revision"], "phase": phase, "tasks": tasks})
}

type wave struct {
	*engine
	runID string
	owned sync.Map
}

func (w *wave) one(item work, done results, run execute) error {
	item.claim = uuid.NewString()
	err := w.task(w.runID, item.id, "running", item.claim, nil)
	if conflict(err) {
		return nil
	}
	if err != nil {
		return err
	}
	w.owned.Store(item.id, item.claim)
	defer w.owned.Delete(item.id)
	result, err := run(w.engine, item, done)
	if err == nil {
		err = w.task(w.runID, item.id, "completed", item.claim, object{"result": result})
	}
	if err == nil || conflict(err) {
		return nil
	}
	if w.ctx.Err() != nil {
		cleanup := *w.engine
		ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 5*time.Second)
		defer cancel()
		cleanup.ctx = ctx
		_ = cleanup.task(w.runID, item.id, "failed", item.claim, object{"error": "Task interrupted; continue to retry."})
		return w.ctx.Err()
	}
	err = w.task(w.runID, item.id, "failed", item.claim, object{"error": cut(err.Error(), 500)})
	if conflict(err) {
		return nil
	}
	return err
}

func (w *wave) watch(interval, renew time.Duration) error {
	timer := time.NewTicker(interval)
	defer timer.Stop()
	next := time.Now().Add(renew)
	for {
		select {
		case <-w.ctx.Done():
			return w.ctx.Err()
		case <-timer.C:
			p, err := w.get(w.path + "?progress=1")
			if err != nil {
				return err
			}
			run := obj(p["run"])
			if run["id"] != w.runID || run["status"] != "running" {
				return errors.New("This process run was cancelled or superseded.")
			}
			if time.Now().Before(next) {
				continue
			}

			if err := w.renew(); err != nil {
				return err
			}
			next = time.Now().Add(renew)
		}
	}
}

// Execute one bounded wave. Later calls rebuild readiness from durable results.
func (e *engine) wave(p object, plan []work, run execute) (object, error) {
	state := obj(p["run"])
	done := saved(state)
	pending := ready(plan, done, claimed(state))
	if len(pending) == 0 {
		return p, nil
	}

	pending = pending[:min(len(pending), e.concurrency())]
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	scoped := *e
	scoped.ctx = ctx
	group := wave{engine: &scoped, runID: str(state["id"])}
	monitor := make(chan error, 1)
	go func() {
		monitor <- group.watch(2*time.Second, 60*time.Second)
		cancel()
	}()
	finished := make(chan error, len(pending))
	for _, item := range pending {
		go func() { finished <- group.one(item, done, run) }()
	}
	var first error
	for range pending {
		if err := <-finished; err != nil && first == nil {
			first = err
		}
	}
	cancel()
	if err := <-monitor; !errors.Is(err, context.Canceled) {
		return nil, err
	}
	if first != nil {
		return nil, first
	}
	latest, err := e.get(e.path)
	if err != nil {
		return nil, err
	}
	if obj(latest["run"])["id"] != group.runID {
		return nil, errors.New("This process run was cancelled or superseded.")
	}
	return latest, nil
}

func progress(p object, tool string, plan []work) object {
	state := obj(p["run"])
	done := saved(state)
	active := claimed(state)
	failed := []any{}
	for _, raw := range list(state["tasks"]) {
		t := obj(raw)
		if t["status"] == "failed" {
			failed = append(failed, object{"id": t["id"], "message": t["error"]})
		}
	}
	status := "in_progress"
	next := fmt.Sprintf("Call %s with this design_id to continue the same saved run. Do not restart completed tasks.", tool)
	if len(failed) > 0 {
		status = "needs_retry"
	} else if len(active) > 0 && len(ready(plan, done, active)) == 0 {
		status = "running_elsewhere"
		next = "Another invocation holds the remaining ready tasks. Show saved progress; continue after it completes or its task leases expire."
	}
	return object{
		"status":    status,
		"design_id": p["id"],
		"completed": len(done),
		"total":     len(list(state["tasks"])),
		"failed":    failed,
		"next":      next,
	}
}

func (w *wave) renew() error {
	var err error
	w.owned.Range(func(id, claim any) bool {
		err = w.task(w.runID, str(id), "running", str(claim), nil)
		return err == nil || conflict(err)
	})
	if err != nil && !conflict(err) {
		return err
	}

	return nil
}

func (e *engine) concurrency() int {
	n, err := strconv.Atoi(e.settings.Concurrency)
	if err != nil {
		n = 3
	}

	return max(1, min(8, n))
}
