package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/middleware"
	"github.com/threadify/engine/internal/processdesign"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/processdocs"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	"threadify-go/shared/registry"
)

// The optional held HTTP harness is a real server test executable, so document
// extraction needs the same explicit worker dispatch as cmd/server/main.go.
func TestMain(m *testing.M) {
	if handled, err := processdocs.RunWorker(os.Args[1:], os.Stdin, os.Stdout); handled {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type processHTTPRegistry struct {
	sharedauth.BrowserRegistry
	origin, bootstrap string
	key               []byte
}

func (*processHTTPRegistry) Snapshot() (registry.Snapshot, error) { return registry.Snapshot{}, nil }
func (*processHTTPRegistry) CompanyID() string                    { return "company" }
func (*processHTTPRegistry) AccountID() string                    { return "process-test-account" }
func (*processHTTPRegistry) OwnerEmail() string                   { return "onboarding-http@example.test" }
func (*processHTTPRegistry) InstallationID() string               { return "process-test-installation" }
func (r *processHTTPRegistry) BrowserKey() []byte                 { return r.key }
func (r *processHTTPRegistry) BrowserOrigin() string              { return r.origin }
func (r *processHTTPRegistry) IsLicenseKey(key string) bool       { return key == r.bootstrap }
func (*processHTTPRegistry) CheckCompany(_ context.Context, company string) error {
	if company != "company" {
		return fmt.Errorf("company outside isolated test installation")
	}
	return nil
}

// TestProcessDesignBrowserHTTPPostgres crosses the actual cookie/CSRF/session,
// AuthDual, RBAC, PostgreSQL store and production resource-service boundaries.
// Only the external Registry authority is a fixture. No model or connector is
// called: completed specialist outputs are explicit, synthetic test inputs.
func TestProcessDesignBrowserHTTPPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL for the browser HTTP integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	schema := "process_http_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
	require.NoError(t, err)
	poolConfig, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	poolConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		admin.Close()
	})
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	_, err = pool.Exec(ctx, `INSERT INTO companies(id,name) VALUES('company','Isolated onboarding HTTP test')`)
	require.NoError(t, err)
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	server := httptest.NewUnstartedServer(nil)
	origin := os.Getenv("THREADIFY_PROCESS_HTTP_ORIGIN")
	if origin == "" {
		origin = "http://" + server.Listener.Addr().String()
	}
	key := make([]byte, 32)
	_, err = rand.Read(key)
	require.NoError(t, err)
	installation := &processHTTPRegistry{origin: origin, bootstrap: uuid.NewString(), key: key}
	browser, err := sharedauth.NewBrowserService(ctx, pool, installation)
	require.NoError(t, err)
	sharedauth.SetBrowserService(browser)
	t.Cleanup(func() { sharedauth.SetBrowserService(nil) })
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	auth := service.NewAuthService(postgres.NewAuthRepository(pool), 60)
	t.Cleanup(auth.Stop)
	writer := &processdesign.EngineWriter{
		Pool:      pool,
		Rulebooks: service.NewRulebookAPIService(postgres.NewRulebookRepository(pool), installation, nil, nil, nil),
		Jobs:      service.NewJobService(postgres.NewJobRepository(pool), nil, nil, installation, nil, config.JobsConfig{}, nil),
		Profiles:  service.NewProfileCodeService(pool, nil, nil, nil),
		Webhooks:  service.NewWebhookService(postgres.NewWebhookHandlerRepository(pool), nil),
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	if endpoint := os.Getenv("THREADIFY_PROCESS_HTTP_AGENT_URL"); endpoint != "" {
		router.Any("/api/harnest/*path", middleware.AuthMiddleware(auth, middleware.AuthJWT),
			managementPermission(loader, "agent.use"), middleware.CreditUsageMiddleware(installation, zap.NewNop()),
			gin.WrapH(configuredAgentProxy(endpoint, nil)))
	}
	v1 := router.Group("/v1", middleware.AuthMiddleware(auth, middleware.AuthDual))
	v1.GET("/agent/identity", agentIdentity(loader))
	processHandler := &processdesign.Handler{Store: &processdesign.PGStore{Pool: pool}, Writer: writer, Permissions: loader}
	processHandler.Register(v1.Group("/process-designs", middleware.RulebookRBACMiddleware(loader, "agent.use")), middleware.CreditUsageMiddleware(installation, zap.NewNop()))
	browserHandler := browser.Wrap(router)
	var bootstrapped atomic.Bool
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Opt-in, loopback-only, single-use test convenience for an in-app
		// browser. The real exchange issues its cookies; no credential appears
		// in the navigation URL or page. Never mounted by production startup.
		if r.URL.Path == "/__process_test__/bootstrap" && os.Getenv("THREADIFY_PROCESS_HTTP_HANDOFF") != "" {
			if r.Method != http.MethodGet || bootstrapped.Swap(true) {
				http.NotFound(w, r)
				return
			}
			body, _ := json.Marshal(map[string]string{"api_key": installation.bootstrap})
			exchange := httptest.NewRequest(http.MethodPost, "http://"+r.Host+"/auth/api-key/exchange", bytes.NewReader(body))
			exchange.Header.Set("Origin", origin)
			exchange.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			browserHandler.ServeHTTP(response, exchange)
			if response.Code != http.StatusOK {
				http.Error(w, "Isolated test sign-in failed", http.StatusInternalServerError)
				return
			}
			for _, cookie := range response.Result().Cookies() {
				http.SetCookie(w, cookie)
			}
			http.Redirect(w, r, origin+"/u/processes", http.StatusSeeOther)
			return
		}
		browserHandler.ServeHTTP(w, r)
	})
	server.Start()
	t.Cleanup(server.Close)
	client := server.Client()
	var cookies []*http.Cookie
	var csrf, bearer string
	request := func(method, path string, body []byte, contentType, mode string) (int, []byte, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Origin", origin)
		if strings.HasPrefix(mode, "browser") {
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			if mode != "browser-no-csrf" {
				req.Header.Set(sharedauth.BrowserCSRFHeader, csrf)
			}
			if mode == "browser-wrong-origin" {
				req.Header.Set("Origin", "http://127.0.0.1:1")
			}
		} else if mode == "bearer" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, data, resp.Cookies()
	}
	call := func(method, path string, input any, mode string, want int, out any) {
		t.Helper()
		data, err := json.Marshal(input)
		require.NoError(t, err)
		status, body, _ := request(method, path, data, "application/json", mode)
		require.Equal(t, want, status, "%s %s: %s", method, path, string(body))
		if out != nil {
			require.NoError(t, json.Unmarshal(body, out))
		}
	}
	login, _ := json.Marshal(map[string]string{"api_key": installation.bootstrap})
	status, _, issued := request("POST", "/auth/api-key/exchange", login, "application/json", "")
	require.Equal(t, 200, status, "real browser bootstrap exchange")
	cookies = issued
	for _, cookie := range cookies {
		if strings.Contains(cookie.Name, "csrf") {
			csrf = cookie.Value
		}
		if strings.Contains(cookie.Name, "session") {
			bearer = cookie.Value
		}
	}
	require.NotEmpty(t, csrf)
	require.NotEmpty(t, bearer)
	var identity map[string]any
	call("GET", "/v1/agent/identity", nil, "bearer", 200, &identity)
	require.Equal(t, "company", identity["company_id"])
	call("GET", "/v1/process-designs", nil, "", 401, nil)
	var p processdesign.Process
	call("POST", "/v1/process-designs", map[string]string{"title": "Supplier onboarding HTTP test", "description": "Operations verifies suppliers; finance approves their accounts."}, "browser", 201, &p)
	path := "/v1/process-designs/" + p.ID
	var upload bytes.Buffer
	multi := multipart.NewWriter(&upload)
	require.NoError(t, multi.WriteField("revision", strconv.Itoa(p.Revision)))
	file, err := multi.CreateFormFile("file", "supplier-process.txt")
	require.NoError(t, err)
	_, err = io.WriteString(file, "Operations verifies supplier registration. Finance approves verified suppliers before activation.")
	require.NoError(t, err)
	require.NoError(t, multi.Close())
	status, body, _ := request("POST", path+"/documents", upload.Bytes(), multi.FormDataContentType(), "browser")
	require.Equal(t, 200, status, string(body))
	require.NoError(t, json.Unmarshal(body, &p))
	require.Len(t, p.Documents, 1)
	require.Contains(t, p.Documents[0].Text, "Finance approves")
	u := &processdesign.Understanding{Summary: "Verify and approve suppliers", Process: "Operations verifies supplier registration before finance approval.", Contracts: "supplier_id is the canonical supplier reference; verified is the verification event.", Requirements: []processdesign.Requirement{{ID: "verify", Text: "Verify registration before account approval.", Sources: []string{"description", p.Documents[0].ID + ":section-1"}}}, Questions: []string{}, Gaps: []string{}}
	sources := map[string]string{
		"job":      `import {job} from "@threadify/jobs"; export default job("http_supplier_job",{run(){throw new Error("must never execute")}});`,
		"rulebook": `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("http_supplier_rulebook",[buildRule("verify",{on:"started",check(ctx){ctx.triggerJob("http_supplier_job")}})]);`,
		"profile":  `import {profile} from "@threadify/profiles"; export default profile("http_supplier_profile",{name:"Suppliers",refs:["supplier_id"],metrics:{}});`,
		"webhook":  `import {webhook} from "@threadify/webhooks"; export default webhook("http_supplier_webhook",{on:["supplier.verified"],handle(){throw new Error("must never execute")}});`,
	}
	for _, kind := range []string{"job", "rulebook", "profile", "webhook"} {
		deps := []string{}
		if kind == "rulebook" {
			deps = []string{"job"}
		}
		u.Artifacts = append(u.Artifacts, processdesign.ArtifactPlan{ID: kind, Kind: kind, Name: "http_supplier_" + kind, Area: "Operations", Purpose: "Supplier verification " + kind, RequirementIDs: []string{"verify"}, DependsOn: deps})
	}
	call("POST", path+"/runs", processdesign.Start{Revision: p.Revision, Phase: "analysis", Tasks: []processdesign.Task{{ID: "source", Role: "analysis", Label: "Read source"}, {ID: "synthesis", Role: "synthesis", Label: "Assemble understanding"}}}, "bearer", 200, &p)
	finishTask := func(id string, result any) {
		t.Helper()
		claim := uuid.NewString()
		taskPath := path + "/runs/" + p.Run.ID + "/tasks/" + id + "?progress=1"
		call("PATCH", taskPath, map[string]any{"status": "running", "claim": claim}, "bearer", 200, nil)
		call("PATCH", taskPath, map[string]any{"status": "completed", "claim": claim, "result": result}, "bearer", 200, nil)
	}
	finishTask("source", map[string]string{"summary": "Verification precedes approval"})
	finishTask("synthesis", map[string]any{"understanding": u})
	call("POST", path+"/runs/"+p.Run.ID+"/complete", processdesign.Complete{Understanding: u}, "bearer", 200, &p)
	require.NotNil(t, p.Understanding)
	revision := map[string]int{"revision": p.Revision}
	call("POST", path+"/approve", revision, "bearer", 403, nil)
	call("POST", path+"/approve", revision, "browser-no-csrf", 403, nil)
	call("POST", path+"/approve", revision, "browser-wrong-origin", 403, nil)
	call("POST", path+"/approve", revision, "browser", 200, &p)
	require.NotNil(t, p.Approval)
	tasks := []processdesign.Task{}
	artifacts := []processdesign.Artifact{}
	for _, plan := range u.Artifacts {
		tasks = append(tasks, processdesign.Task{ID: plan.ID, Role: plan.Kind, Label: plan.Name})
		artifacts = append(artifacts, processdesign.Artifact{ArtifactPlan: plan, Source: sources[plan.Kind]})
	}
	tasks = append(tasks, processdesign.Task{ID: "review", Role: "review", Label: "Review resource set"})
	call("POST", path+"/runs", processdesign.Start{Revision: p.Revision - 1, Phase: "generation", Tasks: tasks}, "bearer", 409, nil)
	call("POST", path+"/runs", processdesign.Start{Revision: p.Revision, Phase: "generation", Tasks: tasks}, "bearer", 200, &p)
	for _, a := range artifacts {
		finishTask(a.ID, map[string]any{"artifact": a})
	}
	finishTask("review", map[string]string{"review": "Synthetic definitions only; external work is not executed."})
	call("POST", path+"/runs/"+p.Run.ID+"/complete", processdesign.Complete{Artifacts: artifacts, Review: "Synthetic HTTP test resources"}, "bearer", 200, &p)
	revision = map[string]int{"revision": p.Revision}
	var validation processdesign.Validation
	call("POST", path+"/validate", revision, "bearer", 200, &validation)
	require.True(t, validation.Valid, "%+v", validation)
	call("POST", path+"/apply", revision, "bearer", 403, nil)
	call("POST", path+"/apply", revision, "browser-no-csrf", 403, nil)
	call("POST", path+"/apply", revision, "browser", 200, &p)
	require.Len(t, p.Receipts, 4)
	firstReceipts := append([]processdesign.Receipt(nil), p.Receipts...)
	call("POST", path+"/apply", revision, "browser", 200, &p)
	require.Equal(t, firstReceipts, p.Receipts, "repeat approval must not create another version")
	queries := map[string]string{
		"rulebook": `SELECT r.live_version IS NULL AND r.latest_version=1 AND v.status='draft' FROM rulebooks r JOIN rulebook_versions v ON v.rulebook_id=r.id WHERE r.id::text=$1`,
		"job":      `SELECT r.live_version IS NULL AND r.latest_version=1 AND v.status='draft' FROM jobs r JOIN job_versions v ON v.job_id=r.id WHERE r.id::text=$1`,
		"profile":  `SELECT r.live_version IS NULL AND r.latest_version=1 AND v.status='draft' FROM entity_profile_type r JOIN entity_profile_type_versions v ON v.profile_type_id=r.id WHERE r.id::text=$1`,
		"webhook":  `SELECT r.live_version IS NULL AND r.latest_version=1 AND v.status='draft' FROM webhook_handlers r JOIN webhook_handler_versions v ON v.handler_id=r.id WHERE r.id::text=$1`,
	}
	for _, receipt := range p.Receipts {
		var draft bool
		require.NoError(t, pool.QueryRow(ctx, queries[receipt.Kind], receipt.ID).Scan(&draft))
		require.True(t, draft, receipt.Kind)
	}
	t.Log("HTTP flow passed: upload, durable analysis, browser approval, generation, validation, four drafts, retry, bearer/CSRF rejections")
	if handoff := os.Getenv("THREADIFY_PROCESS_HTTP_HANDOFF"); handoff != "" {
		payload, err := json.Marshal(map[string]any{"baseURL": server.URL, "origin": origin, "bootstrapKey": installation.bootstrap, "bearer": bearer, "csrf": csrf, "cookies": cookies, "userID": identity["user_id"], "companyID": "company", "completedProcessID": p.ID})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(handoff, payload, 0600))
		t.Log("Isolated HTTP harness ready; credentials written to the requested private handoff file")
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		// Live multi-document model runs can take longer than the assertions.
		// The private stop file lets the browser driver finish promptly.
		deadline := time.NewTimer(time.Hour)
		defer deadline.Stop()
		for {
			select {
			case <-ticker.C:
				if _, err := os.Stat(handoff + ".stop"); err == nil {
					return
				}
			case <-deadline.C:
				return
			}
		}
	}
}
