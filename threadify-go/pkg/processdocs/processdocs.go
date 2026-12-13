// Package processdocs extracts bounded, source-labelled text from process documents.
// Documents are data: extraction never follows links, runs macros, or renders HTML.
package processdocs

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxUploadBytes       = 10 << 20
	MaxTextBytes         = 2 << 20
	MaxPages             = 400
	MaxSections          = 10000
	MaxArchiveEntries    = 2048
	MaxUncompressedBytes = 32 << 20
)

var (
	ErrUnsupported = errors.New("supported process documents are PDF, DOCX, Markdown and UTF-8 plain text")
	ErrTooLarge    = errors.New("document exceeds the extraction limits; split it into smaller documents")
	ErrNoText      = errors.New("no readable text was found; provide a text document or an OCR-converted PDF")
	ErrInvalid     = errors.New("document is invalid or could not be read")
)

type Section struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

type Document struct {
	Name      string    `json:"name"`
	MediaType string    `json:"mediaType"`
	Size      int       `json:"size"`
	Text      string    `json:"text"`
	Sections  []Section `json:"sections"`
	Warnings  []string  `json:"warnings"`
	Status    string    `json:"status"`
	textBytes int
}

// Extract returns all text within the documented bounds, or an error. It never
// silently returns a truncated document. PDF parsing runs in an isolated worker.
func Extract(name string, data []byte) (Document, error) {
	cleanName, err := sanitizeDocumentName(name)
	if err != nil {
		return Document{}, err
	}
	if len(data) > MaxUploadBytes {
		return Document{}, ErrTooLarge
	}
	if len(data) == 0 {
		return Document{}, ErrNoText
	}
	ext := strings.ToLower(path.Ext(cleanName))
	if ext == ".pdf" {
		return extractPDFIsolated(cleanName, data)
	}
	doc := Document{Name: cleanName, Size: len(data), Sections: []Section{}, Warnings: []string{}, Status: "ready"}
	if err := extractDocumentBody(&doc, ext, data); err != nil {
		return Document{}, err
	}
	return finish(doc)
}

func sanitizeDocumentName(name string) (string, error) {
	clean := path.Base(strings.ReplaceAll(name, "\\", "/"))
	if clean == "." || clean == "/" || len(clean) > 255 || strings.IndexFunc(clean, unicode.IsControl) >= 0 {
		return "", ErrInvalid
	}
	return clean, nil
}

func extractDocumentBody(doc *Document, ext string, data []byte) error {
	switch ext {
	case ".txt":
		doc.MediaType = "text/plain"
		return extractText(doc, data)
	case ".md", ".markdown":
		doc.MediaType = "text/markdown"
		return extractText(doc, data)
	case ".docx":
		doc.MediaType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
		return extractDOCX(doc, data)
	default:
		return ErrUnsupported
	}
}

func finish(doc Document) (Document, error) {
	if len(doc.Sections) == 0 {
		return Document{}, ErrNoText
	}
	parts := make([]string, len(doc.Sections))
	for i, section := range doc.Sections {
		parts[i] = section.Text
	}
	doc.Text = strings.Join(parts, "\n\n")
	if len(doc.Text) > MaxTextBytes {
		return Document{}, ErrTooLarge
	}
	if len(doc.Warnings) != 0 {
		doc.Status = "partial"
	}
	return doc, nil
}

func addSection(doc *Document, label, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if !utf8.ValidString(text) {
		return ErrInvalid
	}
	if len(doc.Sections) >= MaxSections {
		return ErrTooLarge
	}
	// Size tracks upload bytes; text is counted separately while accumulating.
	textBytes := doc.textBytes + len(text)
	if len(doc.Sections) != 0 {
		textBytes += 2
	}
	if textBytes > MaxTextBytes {
		return ErrTooLarge
	}
	doc.Sections = append(doc.Sections, Section{Label: label, Text: text})
	doc.textBytes = textBytes
	return nil
}

func warn(doc *Document, text string) {
	for _, previous := range doc.Warnings {
		if previous == text {
			return
		}
	}
	doc.Warnings = append(doc.Warnings, text)
}

func extractText(doc *Document, data []byte) error {
	if len(data) > MaxTextBytes {
		return ErrTooLarge
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return errors.New("plain text documents must contain valid UTF-8 text")
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if strings.IndexFunc(text, isDisallowedTextControl) >= 0 {
		return errors.New("plain text document contains binary control characters")
	}
	for i, paragraph := range strings.Split(text, "\n\n") {
		if err := addSection(doc, fmt.Sprintf("paragraph %d", i+1), paragraph); err != nil {
			return err
		}
	}
	return nil
}

func isDisallowedTextControl(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\f'
}
