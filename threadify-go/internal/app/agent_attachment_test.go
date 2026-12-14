package app

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAgentAttachment(t *testing.T) {
	r := gin.New()
	r.POST("/attachments", agentAttachment())
	upload := func(name, contents string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", name)
		require.NoError(t, err)
		_, err = part.Write([]byte(contents))
		require.NoError(t, err)
		require.NoError(t, form.Close())
		req := httptest.NewRequest(http.MethodPost, "/attachments", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		return res
	}
	res := upload("notes.md", "Example order\n\nCheck stock")
	require.Equal(t, http.StatusOK, res.Code)
	var doc struct{ Name, Text string }
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &doc))
	require.Equal(t, "notes.md", doc.Name)
	require.Contains(t, doc.Text, "Check stock")
	require.Equal(t, http.StatusOK, upload("notes.txt", strings.Repeat("é", 10000)).Code)
	require.Equal(t, http.StatusRequestEntityTooLarge, upload("notes.txt", strings.Repeat("x", 10001)).Code)
	require.Equal(t, http.StatusUnprocessableEntity, upload("notes.txt", "").Code)
	require.Equal(t, http.StatusUnprocessableEntity, upload("notes.exe", "text").Code)
	require.Equal(t, http.StatusBadRequest, upload("", "text").Code)
}
