package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	gqlresolver "github.com/threadify/engine/internal/graphql"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/rulebook"
)

type stubWorkflowStore struct {
	mu       sync.Mutex
	wfs      map[string]*domain.Workflow
	versions map[string]map[int]*domain.WorkflowVersion
	runs     []domain.WorkflowRun
}

func newStubWorkflowStore() *stubWorkflowStore {
	return &stubWorkflowStore{
		wfs:      map[string]*domain.Workflow{},
		versions: map[string]map[int]*domain.WorkflowVersion{},
	}
}

func (s *stubWorkflowStore) CreateWithVersion(_ context.Context, wf *domain.Workflow, ver *domain.WorkflowVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf.TeamID == "" {
		wf.TeamID = "team-1"
	}
	cp, vp := *wf, *ver
	s.wfs[wf.ID] = &cp
	s.versions[wf.ID] = map[int]*domain.WorkflowVersion{ver.Version: &vp}
	return nil
}

func (s *stubWorkflowStore) UpdateAndCreateVersion(_ context.Context, wfID string, expectedLatest int, desc string, nextVer int, liveVer *int, ver *domain.WorkflowVersion, replacePrevLive bool) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.wfs[wfID]
	if wf == nil || wf.LatestVersion != expectedLatest {
		return nil, nil, fmt.Errorf("concurrent update detected")
	}
	wf.Description = desc
	wf.LatestVersion = nextVer
	if liveVer != nil {
		lv := *liveVer
		wf.LiveVersion = &lv
	}
	if replacePrevLive {
		for _, v := range s.versions[wfID] {
			if v.Status == domain.WorkflowVersionStatusLive {
				v.Status = domain.WorkflowVersionStatusReplaced
			}
		}
	}
	vp := *ver
	s.versions[wfID][ver.Version] = &vp
	cp := *wf
	return &cp, &vp, nil
}

func (s *stubWorkflowStore) SetVersionStatus(_ context.Context, wfID string, version int, status string, pubBy *string, pubAt *time.Time, setLive bool, _ *int) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.wfs[wfID]
	v := s.versions[wfID][version]
	if wf == nil || v == nil {
		return nil, nil, domain.ErrWorkflowNotFound
	}
	if setLive {
		for _, prev := range s.versions[wfID] {
			if prev.Status == domain.WorkflowVersionStatusLive && prev.Version != version {
				prev.Status = domain.WorkflowVersionStatusReplaced
			}
		}
		lv := version
		wf.LiveVersion = &lv
	}
	v.Status = status
	v.PublishedBy = pubBy
	v.PublishedAt = pubAt
	cp, vp := *wf, *v
	return &cp, &vp, nil
}

func (s *stubWorkflowStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.wfs {
		if wf.Name == name && wf.CompanyID == companyID {
			cp := *wf
			return &cp, nil
		}
	}
	return nil, domain.ErrWorkflowNotFound
}

func (s *stubWorkflowStore) GetWorkflowAndVersionByName(_ context.Context, name, companyID string, ver int) (*domain.Workflow, *domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.wfs {
		if wf.Name == name && wf.CompanyID == companyID {
			cp := *wf
			vNum := ver
			if vNum == -1 {
				vNum = wf.LatestVersion
			} else if vNum == 0 {
				if wf.LiveVersion != nil && *wf.LiveVersion > 0 {
					vNum = *wf.LiveVersion
				} else {
					vNum = wf.LatestVersion
				}
			}
			v, ok := s.versions[wf.ID][vNum]
			if !ok {
				return &cp, nil, domain.ErrWorkflowNotFound
			}
			vp := *v
			return &cp, &vp, nil
		}
	}
	return nil, nil, domain.ErrWorkflowNotFound
}

func (s *stubWorkflowStore) ListWorkflowsByCompany(_ context.Context, companyID string, opts domain.WorkflowListOptions) ([]*domain.Workflow, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := strings.ToLower(strings.TrimSpace(opts.Search))
	var out []*domain.Workflow
	for _, wf := range s.wfs {
		if wf.CompanyID != companyID {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(wf.Name), q) && !strings.Contains(strings.ToLower(wf.Description), q) {
			continue
		}
		cp := *wf
		out = append(out, &cp)
	}
	total := len(out)
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	if opts.Limit > 0 && offset+opts.Limit < end {
		end = offset + opts.Limit
	}
	return out[offset:end], total, nil
}

func (s *stubWorkflowStore) GetByNamesAndCompany(_ context.Context, companyID string, names []string) (map[string]*domain.Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	res := make(map[string]*domain.Workflow, len(names))
	for _, wf := range s.wfs {
		if wf.CompanyID == companyID {
			if _, ok := want[wf.Name]; ok {
				cp := *wf
				res[wf.Name] = &cp
			}
		}
	}
	return res, nil
}

func (s *stubWorkflowStore) GetVersion(_ context.Context, wfID string, ver int) (*domain.WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.versions[wfID][ver]
	if !ok {
		return nil, domain.ErrWorkflowNotFound
	}
	vp := *v
	return &vp, nil
}

func (s *stubWorkflowStore) ListActiveVersions(_ context.Context, companyID string, includeDrafts bool) ([]domain.LiveWorkflowRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.LiveWorkflowRecord
	for _, wf := range s.wfs {
		if wf.CompanyID != companyID {
			continue
		}
		var ver *domain.WorkflowVersion
		if includeDrafts {
			ver = s.versions[wf.ID][wf.LatestVersion]
		} else if wf.LiveVersion != nil {
			ver = s.versions[wf.ID][*wf.LiveVersion]
		}
		if ver != nil {
			out = append(out, domain.LiveWorkflowRecord{Workflow: *wf, Version: *ver})
		}
	}
	return out, nil
}

func (s *stubWorkflowStore) CreateRunsIfAbsentBatch(_ context.Context, runs []domain.WorkflowRun) (map[string]bool, error) {
	out := make(map[string]bool, len(runs))
	for _, r := range runs {
		out[r.ID] = true
	}
	return out, nil
}
func (s *stubWorkflowStore) SetRunTargetThread(context.Context, string, string) error { return nil }
func (s *stubWorkflowStore) MarkRunCompleted(context.Context, string, string, string) error {
	return nil
}
func (s *stubWorkflowStore) ListRuns(_ context.Context, companyID string, _ domain.WorkflowRunFilter) ([]domain.WorkflowRun, error) {
	return s.runs, nil
}
func (s *stubWorkflowStore) GetRun(_ context.Context, runID string) (*domain.WorkflowRun, error) {
	for _, r := range s.runs {
		if r.ID == runID {
			cp := r
			return &cp, nil
		}
	}
	return nil, domain.ErrWorkflowRunNotFound
}
func (s *stubWorkflowStore) ClaimRun(context.Context, string, time.Duration) (*domain.WorkflowRun, error) {
	return nil, nil
}
func (s *stubWorkflowStore) ClaimDueRuns(context.Context, int, time.Duration) ([]domain.WorkflowRun, error) {
	return nil, nil
}
func (s *stubWorkflowStore) ScheduleRunRetry(context.Context, string, string, time.Time) error {
	return nil
}
func (s *stubWorkflowStore) RequeueFailedRunScoped(context.Context, string, string) (*domain.WorkflowRun, string, error) {
	return nil, "", domain.ErrWorkflowRunNotFound
}
func (s *stubWorkflowStore) MaxCausationDepthForThread(context.Context, string) (int, bool, error) {
	return 0, false, nil
}
func (s *stubWorkflowStore) DefaultTeamID(context.Context) (string, error) {
	return "team-1", nil
}
func (s *stubWorkflowStore) GetRunStep(context.Context, string, int) (*domain.WorkflowRunStep, error) {
	return nil, nil
}
func (s *stubWorkflowStore) UpsertRunStep(context.Context, domain.WorkflowRunStep) error {
	return nil
}

type stubTestLedger struct {
	recordedSteps int
	thread        *domain.Thread
}

func (l *stubTestLedger) GetThread(_ context.Context, threadID string) (*domain.Thread, error) {
	if l.thread != nil && l.thread.ID == threadID {
		return l.thread, nil
	}
	return nil, fmt.Errorf("not found")
}
func (l *stubTestLedger) ListThreadSteps(context.Context, string) ([]rulebook.Step, error) {
	return []rulebook.Step{{Name: "order_paid", Status: "success", Context: map[string]any{"amount": 99}}}, nil
}
func (l *stubTestLedger) ThreadTeamIDs(context.Context, string) ([]string, error) {
	return []string{"team-1"}, nil
}
func (l *stubTestLedger) CreateLinkedChildThread(context.Context, *domain.Thread, string, string) (string, error) {
	l.recordedSteps++
	return "child-unexpected", nil
}
func (l *stubTestLedger) RecordWorkflowStep(context.Context, string, string, string, string, string, string, map[string]string, map[string]string, map[string]any, time.Time) (string, error) {
	l.recordedSteps++
	return "step-unexpected", nil
}
func (l *stubTestLedger) LoadWorkflowStepFromLedger(context.Context, string, string, string) (bool, json.RawMessage, bool, error) {
	return false, nil, false, nil
}

func TestWorkflowHandlersAndGraphQLReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newStubWorkflowStore()
	ledger := &stubTestLedger{
		thread: &domain.Thread{
			ID: "th-real-1", CompanyID: "co-1", ContractName: "orders",
			Status: domain.ThreadStatusActive, Refs: map[string]string{"order_id": "ord_123"},
		},
	}
	store.runs = []domain.WorkflowRun{
		{
			ID: "run-1", CompanyID: "co-1", TeamID: "team-1", WorkflowID: "wf-1",
			WorkflowName: "notify_slack", WorkflowVersion: 1,
			TriggerThreadID: "th-real-1", TriggerType: "step.success", TriggerEventID: "ev-1",
			Status: domain.WorkflowRunStatusCompleted, CreatedAt: time.Now().UTC(),
		},
	}

	svc := service.NewWorkflowService(store, ledger, nil, nil, nil, nil, config.WorkflowsConfig{}, zap.NewNop())
	h := NewWorkflowHandler(svc, zap.NewNop())
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	resolver := &gqlresolver.Resolver{}
	resolver.SetWorkflows(svc, loader)
	gql := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))

	r := gin.New()
	r.GET("/workflows/sdk", h.WorkflowsSDK)
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Set(sharedauth.CtxRoles, []string{"member"})
		c.Set(sharedauth.CtxTeamID, "team-1")
		ctx := context.WithValue(c.Request.Context(), sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"member"})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	r.POST("/v1/workflows/sync", h.SyncWorkflow)
	r.POST("/v1/workflows/:name/versions/:version/status", h.TransitionStatus)
	r.POST("/v1/workflows/test", h.TestWorkflow)
	r.POST("/graphql", func(c *gin.Context) {
		gql.ServeHTTP(c.Writer, c.Request)
	})

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(body))
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. GET /workflows/sdk
	w := do("GET", "/workflows/sdk", nil)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `declare module "@threadify/workflows"`)
	require.NotEmpty(t, w.Header().Get("ETag"))

	// 2. Sync draft -> 409 on stale baseVersion -> publish
	compiled := `const { workflow } = require("@threadify/workflows");
module.exports = workflow("notify_slack", {
  async run(ctx) {
    await ctx.step("post_slack", async () => {
      const res = await ctx.http("https://hooks.slack.com/services/T/B", {
        method: "POST",
        body: { order: ctx.thread.refs.order_id, channel: ctx.input.channel }
      });
      return { ok: res.ok, msgId: res.data.id };
    }, {
      refs: (r) => ({ slack_msg: r.msgId })
    });
  }
});`

	w = do("POST", "/v1/workflows/sync", map[string]any{"source": "// ts\n" + compiled, "compiled": compiled})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"draft"`)

	staleVer := 0
	w = do("POST", "/v1/workflows/sync", map[string]any{"source": "// ts v2\n" + compiled, "compiled": compiled, "baseVersion": &staleVer})
	require.Equal(t, 409, w.Code)

	w = do("POST", "/v1/workflows/notify_slack/versions/1/status", map[string]any{"status": "live"})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"live"`)

	// 3. Dry-run POST /v1/workflows/test with zero live thread writes!
	w = do("POST", "/v1/workflows/test", map[string]any{
		"compiled": compiled,
		"threadId": "th-real-1",
		"input":    map[string]any{"channel": "#orders"},
		"mockHttp": map[string]any{
			"https://hooks.slack.com/services/T/B": map[string]any{
				"status": 200,
				"body":   map[string]any{"id": "msg_777"},
			},
		},
	})
	require.Equal(t, 200, w.Code, w.Body.String())
	var testResp service.TestWorkflowResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &testResp))
	require.Empty(t, testResp.Error)
	require.Len(t, testResp.Steps, 1)
	require.Equal(t, "post_slack", testResp.Steps[0].StepName)
	require.Len(t, testResp.HTTPCalls, 1)
	require.True(t, testResp.HTTPCalls[0].Mocked)
	require.Equal(t, map[string]string{"slack_msg": "msg_777"}, testResp.ExtractedRefs)
	require.Equal(t, 0, ledger.recordedSteps, "workflow test dry-run must never mutate live threads")

	// 4. GraphQL reads: workflowsSdk, workflows, workflow, workflowRuns, workflowFlowGraph
	type gqlResult struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	query := func(q string, vars map[string]any) gqlResult {
		resp := do("POST", "/graphql", map[string]any{"query": q, "variables": vars})
		require.Equal(t, 200, resp.Code, resp.Body.String())
		var res gqlResult
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &res))
		return res
	}

	res := query(`{ workflowsSdk { etag types } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["workflowsSdk"]), "WorkflowContext")

	res = query(`{ workflows { totalCount items { name latestVersion liveVersion } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["workflows"]), `"totalCount":1`)

	res = query(`{ workflow(name: "notify_slack", status: "live") { workflow { name } version { version status declaredSteps } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["workflow"]), `"post_slack"`)

	res = query(`{ workflowRuns(workflow: "notify_slack") { id workflowName status } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["workflowRuns"]), `"notify_slack"`)

	res = query(`{ workflowFlowGraph { summary { workflows steps } warnings { code } nodes { id kind } edges { from to kind } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["workflowFlowGraph"]), `"workflow:notify_slack"`)
	require.Contains(t, string(res.Data["workflowFlowGraph"]), `"unused_workflow"`)
}
