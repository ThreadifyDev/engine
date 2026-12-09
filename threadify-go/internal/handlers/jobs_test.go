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

type stubJobStore struct {
	mu       sync.Mutex
	wfs      map[string]*domain.Job
	versions map[string]map[int]*domain.JobVersion
	runs     []domain.JobRun
}

func newStubJobStore() *stubJobStore {
	return &stubJobStore{
		wfs:      map[string]*domain.Job{},
		versions: map[string]map[int]*domain.JobVersion{},
	}
}

func (s *stubJobStore) CreateWithVersion(_ context.Context, wf *domain.Job, ver *domain.JobVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wf.TeamID == "" {
		wf.TeamID = "team-1"
	}
	cp, vp := *wf, *ver
	s.wfs[wf.ID] = &cp
	s.versions[wf.ID] = map[int]*domain.JobVersion{ver.Version: &vp}
	return nil
}

func (s *stubJobStore) UpdateAndCreateVersion(_ context.Context, wfID string, expectedLatest int, desc string, nextVer int, liveVer *int, ver *domain.JobVersion, replacePrevLive bool) (*domain.Job, *domain.JobVersion, error) {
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
			if v.Status == domain.JobVersionStatusLive {
				v.Status = domain.JobVersionStatusReplaced
			}
		}
	}
	vp := *ver
	s.versions[wfID][ver.Version] = &vp
	cp := *wf
	return &cp, &vp, nil
}

func (s *stubJobStore) SetVersionStatus(_ context.Context, wfID string, version int, status string, pubBy *string, pubAt *time.Time, setLive bool, _ *int) (*domain.Job, *domain.JobVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.wfs[wfID]
	v := s.versions[wfID][version]
	if wf == nil || v == nil {
		return nil, nil, domain.ErrJobNotFound
	}
	if setLive {
		for _, prev := range s.versions[wfID] {
			if prev.Status == domain.JobVersionStatusLive && prev.Version != version {
				prev.Status = domain.JobVersionStatusReplaced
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

func (s *stubJobStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wf := range s.wfs {
		if wf.Name == name && wf.CompanyID == companyID {
			cp := *wf
			return &cp, nil
		}
	}
	return nil, domain.ErrJobNotFound
}

func (s *stubJobStore) GetJobAndVersionByName(_ context.Context, name, companyID string, ver int) (*domain.Job, *domain.JobVersion, error) {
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
				return &cp, nil, domain.ErrJobNotFound
			}
			vp := *v
			return &cp, &vp, nil
		}
	}
	return nil, nil, domain.ErrJobNotFound
}

func (s *stubJobStore) ListJobsByCompany(_ context.Context, companyID string, opts domain.JobListOptions) ([]*domain.Job, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := strings.ToLower(strings.TrimSpace(opts.Search))
	var out []*domain.Job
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

func (s *stubJobStore) GetByNamesAndCompany(_ context.Context, companyID string, names []string) (map[string]*domain.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	res := make(map[string]*domain.Job, len(names))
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

func (s *stubJobStore) GetVersion(_ context.Context, wfID string, ver int) (*domain.JobVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.versions[wfID][ver]
	if !ok {
		return nil, domain.ErrJobNotFound
	}
	vp := *v
	return &vp, nil
}

func (s *stubJobStore) ListActiveVersions(_ context.Context, companyID string, includeDrafts bool) ([]domain.LiveJobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.LiveJobRecord
	for _, wf := range s.wfs {
		if wf.CompanyID != companyID {
			continue
		}
		var ver *domain.JobVersion
		if includeDrafts {
			ver = s.versions[wf.ID][wf.LatestVersion]
		} else if wf.LiveVersion != nil {
			ver = s.versions[wf.ID][*wf.LiveVersion]
		}
		if ver != nil {
			out = append(out, domain.LiveJobRecord{Job: *wf, Version: *ver})
		}
	}
	return out, nil
}

func (s *stubJobStore) CreateRunsIfAbsentBatch(_ context.Context, runs []domain.JobRun) (map[string]bool, error) {
	out := make(map[string]bool, len(runs))
	for _, r := range runs {
		out[r.ID] = true
	}
	return out, nil
}
func (s *stubJobStore) SetRunTargetThread(context.Context, string, string) error { return nil }
func (s *stubJobStore) MarkRunCompleted(context.Context, string, string, string) error {
	return nil
}
func (s *stubJobStore) ListRuns(_ context.Context, companyID string, _ domain.JobRunFilter) ([]domain.JobRun, error) {
	return s.runs, nil
}
func (s *stubJobStore) GetRun(_ context.Context, runID string) (*domain.JobRun, error) {
	for _, r := range s.runs {
		if r.ID == runID {
			cp := r
			return &cp, nil
		}
	}
	return nil, domain.ErrJobRunNotFound
}
func (s *stubJobStore) ClaimRun(context.Context, string, time.Duration) (*domain.JobRun, error) {
	return nil, nil
}
func (s *stubJobStore) ClaimDueRuns(context.Context, int, time.Duration) ([]domain.JobRun, error) {
	return nil, nil
}
func (s *stubJobStore) ScheduleRunRetry(context.Context, string, string, time.Time) error {
	return nil
}
func (s *stubJobStore) RequeueFailedRunScoped(context.Context, string, string) (*domain.JobRun, string, error) {
	return nil, "", domain.ErrJobRunNotFound
}
func (s *stubJobStore) MaxCausationDepthForThread(context.Context, string) (int, bool, error) {
	return 0, false, nil
}
func (s *stubJobStore) DefaultTeamID(context.Context) (string, error) {
	return "team-1", nil
}
func (s *stubJobStore) GetRunStep(context.Context, string, int) (*domain.JobRunStep, error) {
	return nil, nil
}
func (s *stubJobStore) UpsertRunStep(context.Context, domain.JobRunStep) error {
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
func (l *stubTestLedger) RecordJobStep(context.Context, string, string, string, string, string, string, map[string]string, map[string]string, map[string]any, time.Time) (string, error) {
	l.recordedSteps++
	return "step-unexpected", nil
}
func (l *stubTestLedger) LoadJobStepFromLedger(context.Context, string, string, string) (bool, json.RawMessage, bool, error) {
	return false, nil, false, nil
}

func TestJobHandlersAndGraphQLReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newStubJobStore()
	ledger := &stubTestLedger{
		thread: &domain.Thread{
			ID: "th-real-1", CompanyID: "co-1", ContractName: "orders",
			Status: domain.ThreadStatusActive, Refs: map[string]string{"order_id": "ord_123"},
		},
	}
	store.runs = []domain.JobRun{
		{
			ID: "run-1", CompanyID: "co-1", TeamID: "team-1", JobID: "wf-1",
			JobName: "notify_slack", JobVersion: 1,
			TriggerThreadID: "th-real-1", TriggerType: "step.success", TriggerEventID: "ev-1",
			Status: domain.JobRunStatusCompleted, CreatedAt: time.Now().UTC(),
		},
	}

	svc := service.NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())
	h := NewJobHandler(svc, zap.NewNop())
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	resolver := &gqlresolver.Resolver{}
	resolver.SetJobs(svc, loader)
	gql := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))

	r := gin.New()
	r.GET("/jobs/sdk", h.JobsSDK)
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
	r.POST("/v1/jobs/sync", h.SyncJob)
	r.POST("/v1/jobs/:name/versions/:version/status", h.TransitionStatus)
	r.POST("/v1/jobs/test", h.TestJob)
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

	// 1. GET /jobs/sdk
	w := do("GET", "/jobs/sdk", nil)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `declare module "@threadify/jobs"`)
	require.NotEmpty(t, w.Header().Get("ETag"))

	// 2. Sync draft -> 409 on stale baseVersion -> publish
	compiled := `const { job } = require("@threadify/jobs");
module.exports = job("notify_slack", {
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

	w = do("POST", "/v1/jobs/sync", map[string]any{"source": "// ts\n" + compiled, "compiled": compiled})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"draft"`)

	staleVer := 0
	w = do("POST", "/v1/jobs/sync", map[string]any{"source": "// ts v2\n" + compiled, "compiled": compiled, "baseVersion": &staleVer})
	require.Equal(t, 409, w.Code)

	w = do("POST", "/v1/jobs/notify_slack/versions/1/status", map[string]any{"status": "live"})
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"live"`)

	// 3. Dry-run POST /v1/jobs/test with zero live thread writes!
	w = do("POST", "/v1/jobs/test", map[string]any{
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
	var testResp service.TestJobResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &testResp))
	require.Empty(t, testResp.Error)
	require.Len(t, testResp.Steps, 1)
	require.Equal(t, "post_slack", testResp.Steps[0].StepName)
	require.Len(t, testResp.HTTPCalls, 1)
	require.True(t, testResp.HTTPCalls[0].Mocked)
	require.Equal(t, map[string]string{"slack_msg": "msg_777"}, testResp.ExtractedRefs)
	require.Equal(t, 0, ledger.recordedSteps, "job test dry-run must never mutate live threads")

	// 4. GraphQL reads: jobsSdk, jobs, job, jobRuns, jobFlowGraph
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

	res := query(`{ jobsSdk { etag types } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["jobsSdk"]), "JobContext")

	res = query(`{ jobs { totalCount items { name latestVersion liveVersion } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["jobs"]), `"totalCount":1`)

	res = query(`{ job(name: "notify_slack", status: "live") { job { name } version { version status declaredSteps } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["job"]), `"post_slack"`)

	res = query(`{ jobRuns(job: "notify_slack") { id jobName status } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["jobRuns"]), `"notify_slack"`)

	res = query(`{ jobFlowGraph { summary { jobs steps } warnings { code } nodes { id kind } edges { from to kind } } }`, nil)
	require.Empty(t, res.Errors)
	require.Contains(t, string(res.Data["jobFlowGraph"]), `"job:notify_slack"`)
	require.Contains(t, string(res.Data["jobFlowGraph"]), `"unused_job"`)
}
