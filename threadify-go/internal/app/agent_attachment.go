package app

import (
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/processdesign"
	"github.com/threadify/engine/pkg/processdocs"
)

// Extract a chat attachment without creating a process or persisting a file.
func agentAttachment() gin.HandlerFunc {
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "Document extraction is busy. Try again shortly."})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, processdocs.MaxUploadBytes+(1<<20))
		if err := c.Request.ParseMultipartForm(1 << 20); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Choose a valid document up to 10 MB."})
			return
		}
		defer c.Request.MultipartForm.RemoveAll()
		file, header, err := c.Request.FormFile("file")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Choose a document."})
			return
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, processdocs.MaxUploadBytes+1))
		if err != nil || len(data) > processdocs.MaxUploadBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "Choose a file up to 10 MB."})
			return
		}
		doc, err := processdocs.Extract(header.Filename, data)
		if err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}
		if utf8.RuneCountInString(doc.Text) > processdesign.MaxDocumentCharacters {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "Split this document into files of up to 10,000 characters each."})
			return
		}
		c.JSON(http.StatusOK, gin.H{"name": doc.Name, "text": doc.Text, "warnings": doc.Warnings})
	}
}
