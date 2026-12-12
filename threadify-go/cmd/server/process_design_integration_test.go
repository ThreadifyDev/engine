package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"testing"
	"time"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/testutil/registryfixture"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/processdesign"
)

// Exercise the shipped router: handler-only tests cannot catch a missing mount.
func TestStandaloneProcessDesignRoutes(t *testing.T) {
	runStandaloneWorkload(t, false, func(t *testing.T, baseURL, apiKey string, _ *pgxpool.Pool) {
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		origin, err := url.Parse(baseURL)
		require.NoError(t, err)
		client := &http.Client{Timeout: 10 * time.Second, Jar: jar}
		request := func(method, path, body, key string, expected int) []byte {
			t.Helper()
			req, err := http.NewRequest(method, baseURL+path, bytes.NewBufferString(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", baseURL)
			for _, cookie := range jar.Cookies(origin) {
				if cookie.Name == "threadify_csrf_dev" {
					req.Header.Set(sharedauth.BrowserCSRFHeader, cookie.Value)
				}
			}
			if key != "" {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			response, err := client.Do(req)
			require.NoError(t, err)
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.Equal(t, expected, response.StatusCode, string(data))
			return data
		}
		request("GET", "/v1/process-designs", "", "", http.StatusUnauthorized)
		request("GET", "/v1/process-designs", "", apiKey, http.StatusUnauthorized)
		exchange, err := json.Marshal(map[string]string{"api_key": registryfixture.License})
		require.NoError(t, err)
		request("POST", "/auth/api-key/exchange", string(exchange), "", http.StatusOK)
		body := `{"title":"Support lookup","description":"Check Jira first; missing data falls back to Confluence, then GCP. A Jira document without a solution skips Confluence."}`
		var created processdesign.Process
		require.NoError(t, json.Unmarshal(request("POST", "/v1/process-designs", body, "", http.StatusCreated), &created))
		require.NotEmpty(t, created.ID)
		var saved processdesign.Process
		require.NoError(t, json.Unmarshal(request("GET", "/v1/process-designs/"+created.ID, "", "", http.StatusOK), &saved))
		require.Equal(t, created.Title, saved.Title)
		require.Equal(t, created.Description, saved.Description)
		var listed struct {
			Items []processdesign.Process `json:"items"`
		}
		require.NoError(t, json.Unmarshal(request("GET", "/v1/process-designs", "", "", http.StatusOK), &listed))
		found := false
		for _, item := range listed.Items {
			if item.ID == created.ID {
				found = true
			}
		}
		require.True(t, found, "saved draft must be discoverable through the production route")
	})
}
