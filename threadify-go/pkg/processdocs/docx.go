package processdocs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

const maxXMLBytes = 8 << 20

func extractDOCX(doc *Document, data []byte) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ErrInvalid
	}
	if len(archive.File) > MaxArchiveEntries {
		return ErrTooLarge
	}
	var body *zip.File
	var expanded uint64
	for _, file := range archive.File {
		if file.UncompressedSize64 > MaxUncompressedBytes || expanded > MaxUncompressedBytes-file.UncompressedSize64 {
			return ErrTooLarge
		}
		expanded += file.UncompressedSize64
		if file.Name == "word/document.xml" {
			if body != nil {
				return ErrInvalid
			}
			body = file
		}
		if strings.HasPrefix(file.Name, "word/media/") || strings.HasPrefix(file.Name, "word/embeddings/") {
			warn(doc, "Images, diagrams and embedded files were not interpreted. Describe any process information they contain.")
		}
		if strings.HasPrefix(file.Name, "word/header") || strings.HasPrefix(file.Name, "word/footer") || file.Name == "word/comments.xml" || file.Name == "word/footnotes.xml" || file.Name == "word/endnotes.xml" {
			warn(doc, "Headers, footers, comments and notes are not included; extraction covers the document body.")
		}
		if strings.Contains(strings.ToLower(file.Name), "vbaproject") {
			return errors.New("macro-enabled documents are not supported; export to standard DOCX or plain text")
		}
	}
	if body == nil {
		return ErrInvalid
	}
	if body.UncompressedSize64 > maxXMLBytes {
		return ErrTooLarge
	}
	stream, err := body.Open()
	if err != nil {
		return ErrInvalid
	}
	defer stream.Close()
	content, err := io.ReadAll(io.LimitReader(stream, maxXMLBytes+1))
	if err != nil {
		return ErrInvalid
	}
	if len(content) > maxXMLBytes {
		return ErrTooLarge
	}
	decoder := xml.NewDecoder(bytes.NewReader(content))
	var paragraph strings.Builder
	depth, paragraphNumber, deletedDepth, textDepth, bodyDepth := 0, 0, 0, 0, 0
	foundBody := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ErrInvalid
		}
		switch t := token.(type) {
		case xml.Directive:
			return errors.New("document XML directives are not supported")
		case xml.StartElement:
			depth++
			if depth > 128 {
				return ErrTooLarge
			}
			if !wordNamespace(t.Name.Space) {
				continue
			}
			switch t.Name.Local {
			case "body":
				foundBody, bodyDepth = true, depth
			case "del":
				if deletedDepth == 0 {
					deletedDepth = depth
				}
				warn(doc, "Tracked changes are present. Inserted text is included and deleted text is excluded; confirm the current policy.")
			case "ins":
				warn(doc, "Tracked changes are present. Inserted text is included and deleted text is excluded; confirm the current policy.")
			case "p":
				if bodyDepth != 0 && deletedDepth == 0 {
					paragraphNumber++
					if paragraphNumber > MaxSections {
						return ErrTooLarge
					}
				}
			case "t":
				if bodyDepth != 0 && deletedDepth == 0 {
					textDepth = depth
				}
			case "tab":
				if bodyDepth != 0 && deletedDepth == 0 {
					paragraph.WriteByte('\t')
				}
			case "br", "cr":
				if bodyDepth != 0 && deletedDepth == 0 {
					paragraph.WriteByte('\n')
				}
			case "tbl":
				warn(doc, "Table text is included in document order; table layout and cell relationships need review.")
			case "drawing", "pict", "object", "altChunk":
				warn(doc, "Images, diagrams and embedded files were not interpreted. Describe any process information they contain.")
			}
		case xml.CharData:
			if textDepth != 0 && bodyDepth != 0 && deletedDepth == 0 {
				if paragraph.Len()+len(t) > MaxTextBytes {
					return ErrTooLarge
				}
				paragraph.Write(t)
			}
		case xml.EndElement:
			if wordNamespace(t.Name.Space) && t.Name.Local == "p" && bodyDepth != 0 && deletedDepth == 0 {
				if err := addSection(doc, fmt.Sprintf("paragraph %d", paragraphNumber), paragraph.String()); err != nil {
					return err
				}
				paragraph.Reset()
			}
			if depth == deletedDepth {
				deletedDepth = 0
			}
			if depth == textDepth {
				textDepth = 0
			}
			if depth == bodyDepth {
				bodyDepth = 0
			}
			depth--
		}
	}
	if !foundBody || depth != 0 {
		return ErrInvalid
	}
	return nil
}

func wordNamespace(namespace string) bool {
	return namespace == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" || namespace == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}
