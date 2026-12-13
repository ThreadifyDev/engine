package processdesign

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	sharedauth "threadify-go/shared/auth"
)

func TestProcessDocumentCharacterLimitPreservesRejectedDraft(t *testing.T) {
	for _, count := range []int{9999, 10000, 10001} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s := newMemoryStore()
			p := approved(t)
			require.NoError(t, s.Create(context.Background(), "company", "owner", p))
			before, err := json.Marshal(p)
			require.NoError(t, err)
			var content bytes.Buffer
			form := multipart.NewWriter(&content)
			require.NoError(t, form.WriteField("revision", fmt.Sprint(p.Revision)))
			file, err := form.CreateFormFile("file", "policy.txt")
			require.NoError(t, err)
			_, err = file.Write([]byte(strings.Repeat("界", count)))
			require.NoError(t, err)
			require.NoError(t, form.Close())
			req := httptest.NewRequest("POST", "/v1/process-designs/"+p.ID+"/documents", &content)
			req.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			router(&Handler{Store: s}, "company", "owner").ServeHTTP(w, req)
			after, err := s.Get(context.Background(), "company", "owner", p.ID)
			require.NoError(t, err)
			if count <= MaxDocumentCharacters {
				require.Equal(t, 200, w.Code, w.Body.String())
				require.Len(t, after.Documents, 1)
				require.Equal(t, count, utf8.RuneCountInString(after.Documents[0].Text))
			} else {
				require.Equal(t, 400, w.Code)
				require.Contains(t, w.Body.String(), "10,000 characters")
				require.Contains(t, w.Body.String(), "Split the policy")
				unchanged, err := json.Marshal(after)
				require.NoError(t, err)
				require.JSONEq(t, string(before), string(unchanged))
			}
		})
	}
}

func TestCandidateValidationUsesApprovedPlanWithoutSavingOrExecuting(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	r := router(&Handler{Store: s}, "company", "owner")
	validate := func(revision int, a Artifact) *httptest.ResponseRecorder {
		b, err := json.Marshal(map[string]any{"revision": revision, "artifact": a})
		require.NoError(t, err)
		return request(r, "POST", "/v1/process-designs/"+p.ID+"/validate", string(b))
	}
	a := jobArtifact(p)
	a.Source = `import {job} from "@threadify/jobs"; export default job("wrong_name", {run() {throw new Error("must never execute")}});`
	w := validate(p.Revision, a)
	require.Equal(t, 200, w.Code)
	var result Validation
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.False(t, result.Valid)
	require.Contains(t, result.Artifacts[0].Errors[0], "Source declares")
	a.Source = strings.Replace(a.Source, "wrong_name", a.Name, 1)
	w = validate(p.Revision, a)
	require.Equal(t, 200, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.True(t, result.Valid, w.Body.String())
	require.Equal(t, 409, validate(p.Revision-1, a).Code)
	a.Area = "Unapproved area"
	require.Equal(t, 400, validate(p.Revision, a).Code)
	after, err := s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	require.Equal(t, p, after)
	other := router(&Handler{Store: s}, "company", "other")
	w = request(other, "POST", "/v1/process-designs/"+p.ID+"/validate", fmt.Sprintf(`{"revision":%d}`, p.Revision))
	require.Equal(t, 404, w.Code)
}

type memoryStore struct {
	mu              sync.Mutex
	rows            map[string][]byte
	failReceiptOnce bool
}

func newMemoryStore() *memoryStore        { return &memoryStore{rows: map[string][]byte{}} }
func key(company, user, id string) string { return company + "/" + user + "/" + id }
func (s *memoryStore) Create(_ context.Context, c, u string, p *Process) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := encode(p)
	s.rows[key(c, u, p.ID)] = b
	return err
}
func (s *memoryStore) Get(_ context.Context, c, u, id string) (*Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.rows[key(c, u, id)]
	if !ok {
		return nil, ErrNotFound
	}
	var p Process
	err := json.Unmarshal(b, &p)
	return &p, err
}
func (s *memoryStore) Progress(ctx context.Context, c, u, id string) (*Progress, error) {
	p, err := s.Get(ctx, c, u, id)
	if err != nil {
		return nil, err
	}
	return ProgressOf(p), nil
}
func (s *memoryStore) List(_ context.Context, c, u string) ([]Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Process{}
	for k, b := range s.rows {
		if strings.HasPrefix(k, c+"/"+u+"/") {
			var p Process
			_ = json.Unmarshal(b, &p)
			out = append(out, p)
		}
	}
	return out, nil
}
func (s *memoryStore) Mutate(_ context.Context, c, u, id string, fn func(*Process) error) (*Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.rows[key(c, u, id)]
	if !ok {
		return nil, ErrNotFound
	}
	var p Process
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if err := fn(&p); err != nil {
		return nil, err
	}
	if s.failReceiptOnce && len(p.Receipts) > 0 {
		s.failReceiptOnce = false
		return nil, fmt.Errorf("simulated lost receipt commit after resource creation")
	}
	b, err := encode(&p)
	if err != nil {
		return nil, err
	}
	s.rows[key(c, u, id)] = b
	return &p, nil
}

type allowPermissions bool

func (a allowPermissions) HasPermission([]string, string) bool { return bool(a) }

type exactPermission string

func (p exactPermission) HasPermission(_ []string, permission string) bool {
	return string(p) == permission
}

type fakeWriter struct {
	calls     []string
	fail      string
	persisted map[string]CompiledArtifact
}

func (w *fakeWriter) Exists(_ context.Context, _ string, a Artifact) (bool, error) {
	for _, existing := range w.persisted {
		if existing.Artifact.Kind == a.Kind && existing.Artifact.Name == a.Name {
			return true, nil
		}
	}
	return false, nil
}
func (w *fakeWriter) Recover(_ context.Context, _, _ string, c CompiledArtifact) (*Receipt, error) {
	existing, ok := w.persisted[c.CreationID]
	if !ok || existing.Artifact.Source != c.Artifact.Source || existing.JavaScript != c.JavaScript {
		return nil, nil
	}
	return &Receipt{ID: c.CreationID, Version: 1}, nil
}
func (w *fakeWriter) Write(_ context.Context, _, _ string, a CompiledArtifact) (Receipt, error) {
	w.calls = append(w.calls, a.Artifact.ID)
	if w.fail == a.Artifact.ID {
		return Receipt{}, &Error{503, "Temporary save failure"}
	}
	if w.persisted == nil {
		w.persisted = map[string]CompiledArtifact{}
	}
	w.persisted[a.CreationID] = a
	return Receipt{ID: a.CreationID, Version: 1}, nil
}
func router(h *Handler, company, user string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, company)
		c.Set(sharedauth.CtxUserID, user)
		c.Set(sharedauth.CtxRoles, []string{"member"})
	})
	h.Register(r.Group("/v1/process-designs"))
	return r
}
func request(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestProcessEndpointsAreUserAndCompanyScoped(t *testing.T) {
	s := newMemoryStore()
	h := &Handler{Store: s}
	owner := router(h, "company", "owner")
	w := request(owner, "POST", "/v1/process-designs", `{"title":"Private process","description":"Sensitive process"}`)
	require.Equal(t, 201, w.Code)
	var p Process
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	for _, scope := range [][2]string{{"company", "other"}, {"other-company", "owner"}} {
		r := router(h, scope[0], scope[1])
		w = request(r, "GET", "/v1/process-designs/"+p.ID, "")
		require.Equal(t, 404, w.Code)
		w = request(r, "PUT", "/v1/process-designs/"+p.ID, `{"revision":1,"title":"Overwrite"}`)
		require.Equal(t, 404, w.Code)
		w = request(r, "GET", "/v1/process-designs", "")
		require.JSONEq(t, `{"items":[]}`, w.Body.String())
	}
	w = request(owner, "PUT", "/v1/process-designs/"+p.ID, `{"revision":0,"title":"Stale"}`)
	require.Equal(t, 409, w.Code)
}
func TestAgentBearerCannotApproveOrApply(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	r := router(&Handler{Store: s}, "company", "owner")
	for _, action := range []string{"approve", "apply"} {
		w := request(r, "POST", "/v1/process-designs/"+p.ID+"/"+action, fmt.Sprintf(`{"revision":%d}`, p.Revision))
		require.Equal(t, 403, w.Code)
		require.Contains(t, w.Body.String(), "dashboard")
	}
}
func TestParallelTaskUpdatesAreDurableAndCancellationRejectsLateResults(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	tasks := []Task{}
	for i := 0; i < 20; i++ {
		tasks = append(tasks, Task{ID: fmt.Sprint("task", i), Role: "analysis"})
	}
	require.NoError(t, p.Start(Start{Revision: p.Revision, Phase: "analysis", Tasks: tasks}))
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	run := p.Run.ID
	var wg sync.WaitGroup
	errors := make(chan error, 20)
	for _, task := range tasks {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := s.Mutate(context.Background(), "company", "owner", p.ID, func(d *Process) error {
				if err := d.UpdateTask(run, id, TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "running"}); err != nil {
					return err
				}
				return d.UpdateTask(run, id, TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{}`)})
			})
			errors <- err
		}(task.ID)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	loaded, err := s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	for _, task := range loaded.Run.Tasks {
		require.Equal(t, "completed", task.Status)
	}
	_, err = s.Mutate(context.Background(), "company", "owner", p.ID, func(d *Process) error { return d.Cancel(run) })
	require.NoError(t, err)
	_, err = s.Mutate(context.Background(), "company", "owner", p.ID, func(d *Process) error {
		return d.UpdateTask(run, tasks[0].ID, TaskUpdate{Claim: "a8cbadbc-96cc-4fa1-9310-35d4f885bc99", Status: "completed", Result: json.RawMessage(`{}`)})
	})
	require.ErrorContains(t, err, "no longer active")
}
func TestApplyResumesReceiptsAndChecksPermissions(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	second := p.Understanding.Artifacts[0]
	second.ID = "second"
	second.Name = "another_job"
	p.Understanding.Artifacts = append(p.Understanding.Artifacts, second)
	require.NoError(t, p.Approve(p.Revision))
	a := jobArtifact(p)
	b := Artifact{ArtifactPlan: second, Source: strings.ReplaceAll(a.Source, "verify_supplier", "another_job")}
	p.Artifacts = []Artifact{a, b}
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	w := &fakeWriter{fail: "second"}
	h := &Handler{Store: s, Writer: w, Permissions: allowPermissions(true)}
	// Directly exercise the apply handler; the registered route separately tests
	// the non-forgeable browser-session guard.
	r := gin.New()
	r.POST("/:designID", func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "company")
		c.Set(sharedauth.CtxUserID, "owner")
		c.Set(sharedauth.CtxRoles, []string{"member"})
	}, h.apply)
	payload := fmt.Sprintf(`{"revision":%d}`, p.Revision)
	response := request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 503, response.Code)
	stored, err := s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	require.Len(t, stored.Receipts, 1)
	w.fail = ""
	response = request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Equal(t, []string{"verification", "second", "second"}, w.calls)
	response = request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 200, response.Code)
	require.Len(t, w.calls, 3, "repeated approval never repeats a successful save")
	h.Permissions = allowPermissions(false)
	response = request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 403, response.Code)
}

func TestApplyRecoversCrashAfterResourceCommitBeforeReceipt(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	p.Artifacts = []Artifact{jobArtifact(p)}
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	s.failReceiptOnce = true
	w := &fakeWriter{}
	h := &Handler{Store: s, Writer: w, Permissions: allowPermissions(true)}
	r := gin.New()
	r.POST("/:designID", func(c *gin.Context) {
		c.Set(sharedauth.CtxCompanyID, "company")
		c.Set(sharedauth.CtxUserID, "owner")
		c.Set(sharedauth.CtxRoles, []string{"member"})
	}, h.apply)
	payload := fmt.Sprintf(`{"revision":%d}`, p.Revision)
	response := request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 500, response.Code)
	stored, err := s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	require.Empty(t, stored.Receipts)
	require.Len(t, w.persisted, 1, "resource commit survived the lost receipt")
	response = request(r, "POST", "/"+p.ID, payload)
	require.Equal(t, 200, response.Code, response.Body.String())
	stored, err = s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	require.Len(t, stored.Receipts, 1)
	require.Len(t, w.calls, 1, "resume recovered the original creation without another write")
}

func TestProgressPollingOmitsDocumentAndTaskContents(t *testing.T) {
	s := newMemoryStore()
	p := approved(t)
	p.Description = "large private source description"
	p.Run = &Run{ID: "run", Phase: "analysis", Status: "running", Tasks: []Task{
		{ID: "leaf", Role: "analysis", Status: "completed", Result: json.RawMessage(`{"summary":"large private task analysis"}`)},
		{ID: "review", Role: "reviewer", Status: "completed", Result: json.RawMessage(`{"review":"Reviewable result","source":"private code"}`)},
	}}
	require.NoError(t, s.Create(context.Background(), "company", "owner", p))
	r := router(&Handler{Store: s}, "company", "owner")
	w := request(r, "GET", "/v1/process-designs/"+p.ID+"?progress=1", "")
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), "private")
	require.NotContains(t, w.Body.String(), "description")
	require.Contains(t, w.Body.String(), "Reviewable result")
	w = request(r, "POST", "/v1/process-designs/"+p.ID+"/runs/run/cancel?progress=1", "")
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), "private")
	require.NotContains(t, w.Body.String(), "description")
	require.Contains(t, w.Body.String(), `"status":"cancelled"`)
	other := router(&Handler{Store: s}, "company", "other")
	require.Equal(t, 404, request(other, "GET", "/v1/process-designs/"+p.ID+"?progress=1", "").Code)
	loaded, err := s.Get(context.Background(), "company", "owner", p.ID)
	require.NoError(t, err)
	require.Contains(t, string(loaded.Run.Tasks[0].Result), "large private task analysis", "progress filtering must not mutate saved results")
}

func TestApplyRulebookCreationPermissionDoesNotGrantJobCreation(t *testing.T) {
	for _, test := range []struct {
		kind, permission string
		want             int
	}{
		{"rulebook", "rulebook.create", 200},
		{"rulebook", "rulebook.update.*", 200},
		{"job", "rulebook.create", 403},
		{"job", "rulebook.update.*", 200},
	} {
		t.Run(test.kind+"/"+test.permission, func(t *testing.T) {
			p := approved(t)
			p.Understanding.Artifacts[0].Kind = test.kind
			require.NoError(t, p.Approve(p.Revision))
			a := jobArtifact(p)
			if test.kind == "rulebook" {
				a.Source = `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("verify_supplier",[buildRule("verify",{on:"verified",check(){}})]);`
			}
			p.Artifacts = []Artifact{a}
			s := newMemoryStore()
			require.NoError(t, s.Create(context.Background(), "company", "owner", p))
			writer := &fakeWriter{}
			h := &Handler{Store: s, Writer: writer, Permissions: exactPermission(test.permission)}
			r := gin.New()
			r.POST("/:designID", func(c *gin.Context) {
				c.Set(sharedauth.CtxCompanyID, "company")
				c.Set(sharedauth.CtxUserID, "owner")
				c.Set(sharedauth.CtxRoles, []string{"member"})
			}, h.apply)
			response := request(r, "POST", "/"+p.ID, fmt.Sprintf(`{"revision":%d}`, p.Revision))
			require.Equal(t, test.want, response.Code, response.Body.String())
			if test.want == 403 {
				require.Empty(t, writer.calls)
			} else {
				require.Len(t, writer.calls, 1)
			}
		})
	}
}

func TestProcessIntakeSurvivesASecondBrowserSession(t *testing.T) {
	h := &Handler{Store: newMemoryStore()}
	first := router(h, "company", "owner")
	w := request(first, "POST", "/v1/process-designs", `{"title":"Returns","description":"A customer requests a return."}`)
	require.Equal(t, 201, w.Code)
	var p Process
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	path := "/v1/process-designs/" + p.ID
	w = request(first, "PUT", path, `{"revision":1,"intakeQuestion":{"question":"Who reviews returns?","options":["Finance","Support"],"multiple":false}}`)
	require.Equal(t, 200, w.Code, w.Body.String())

	second := router(h, "company", "owner")
	w = request(second, "GET", path, "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "Who reviews returns?")
	answer := `{"revision":2,"intakeAnswer":"Support"}`
	require.Equal(t, 404, request(router(h, "company", "other"), "PUT", path, answer).Code)
	w = request(second, "PUT", path, answer)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, 409, request(first, "PUT", path, answer).Code)
	w = request(second, "GET", path, "")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Nil(t, p.IntakeQuestion)
	require.Equal(t, 3, p.Revision)
	require.Contains(t, p.Description, "A customer requests a return.")
	require.Contains(t, p.Description, "Who reviews returns?")
	require.Contains(t, p.Description, "Support")
	require.Nil(t, p.Run)
}
