package enginetest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type TestResponse struct {
	StatusCode int
	Body       []byte
}

type HTTPClient struct {
	BaseURL string
	Client  *http.Client
}

func NewHTTPClient(baseURL string, client *http.Client) *HTTPClient {
	return &HTTPClient{
		BaseURL: baseURL,
		Client:  client,
	}
}

func (c *HTTPClient) DialGRPC(t testing.TB) *GRPCClient {
	t.Helper()
	return DialGRPC(t, c.BaseURL)
}

func (c *HTTPClient) DoRaw(t *testing.T, method, path string, body []byte, contentType string) *TestResponse {
	t.Helper()
	req, err := http.NewRequest(method, c.BaseURL+path, bytes.NewReader(body))
	require.NoError(t, err)

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.Client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return &TestResponse{StatusCode: resp.StatusCode, Body: respBody}
}

func (c *HTTPClient) DoJSON(t *testing.T, method, path string, body interface{}) *TestResponse {
	t.Helper()
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		require.NoError(t, err)
	}
	return c.DoRaw(t, method, path, bodyBytes, "application/json")
}

func (c *HTTPClient) DoWithAuth(t *testing.T, method, path string, body []byte, contentType, token string) *TestResponse {
	t.Helper()
	req, err := http.NewRequest(method, c.BaseURL+path, bytes.NewReader(body))
	require.NoError(t, err)

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.Client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return &TestResponse{StatusCode: resp.StatusCode, Body: respBody}
}

func DecodeJSONBody(t *testing.T, resp *TestResponse) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	err := json.Unmarshal(resp.Body, &body)
	require.NoError(t, err, "failed to decode JSON body: %s", string(resp.Body))
	return body
}
