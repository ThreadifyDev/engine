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

const (
	docxWarnMedia   = "Images, diagrams and embedded files were not interpreted. Describe any process information they contain."
	docxWarnNonBody = "Headers, footers, comments and notes are not included; extraction covers the document body."
	docxWarnChanges = "Tracked changes are present. Inserted text is included and deleted text is excluded; confirm the current policy."
	docxWarnTables  = "Table text is included in document order; table layout and cell relationships need review."
)

var docxElementWarnings = map[string]string{
	"del":      docxWarnChanges,
	"ins":      docxWarnChanges,
	"tbl":      docxWarnTables,
	"drawing":  docxWarnMedia,
	"pict":     docxWarnMedia,
	"object":   docxWarnMedia,
	"altChunk": docxWarnMedia,
}

func extractDOCX(doc *Document, data []byte) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ErrInvalid
	}
	if len(archive.File) > MaxArchiveEntries {
		return ErrTooLarge
	}
	body, err := findDOCXBodyFile(doc, archive)
	if err != nil {
		return err
	}
	content, err := readDOCXBodyXML(body)
	if err != nil {
		return err
	}
	parser := &docxXMLParser{doc: doc}
	return parser.parse(content)
}

func findDOCXBodyFile(doc *Document, archive *zip.Reader) (*zip.File, error) {
	var body *zip.File
	var expanded uint64
	for _, file := range archive.File {
		if file.UncompressedSize64 > MaxUncompressedBytes || expanded > MaxUncompressedBytes-file.UncompressedSize64 {
			return nil, ErrTooLarge
		}
		expanded += file.UncompressedSize64
		if file.Name == "word/document.xml" {
			if body != nil {
				return nil, ErrInvalid
			}
			body = file
		}
		if err := inspectDOCXEntry(doc, file.Name); err != nil {
			return nil, err
		}
	}
	if body == nil {
		return nil, ErrInvalid
	}
	return body, nil
}

func inspectDOCXEntry(doc *Document, name string) error {
	if strings.HasPrefix(name, "word/media/") || strings.HasPrefix(name, "word/embeddings/") {
		warn(doc, docxWarnMedia)
	}
	if isDOCXNonBodyEntry(name) {
		warn(doc, docxWarnNonBody)
	}
	if strings.Contains(strings.ToLower(name), "vbaproject") {
		return errors.New("macro-enabled documents are not supported; export to standard DOCX or plain text")
	}
	return nil
}

func isDOCXNonBodyEntry(name string) bool {
	return strings.HasPrefix(name, "word/header") ||
		strings.HasPrefix(name, "word/footer") ||
		name == "word/comments.xml" ||
		name == "word/footnotes.xml" ||
		name == "word/endnotes.xml"
}

func readDOCXBodyXML(body *zip.File) ([]byte, error) {
	if body.UncompressedSize64 > maxXMLBytes {
		return nil, ErrTooLarge
	}
	stream, err := body.Open()
	if err != nil {
		return nil, ErrInvalid
	}
	defer stream.Close()
	content, err := io.ReadAll(io.LimitReader(stream, maxXMLBytes+1))
	if err != nil {
		return nil, ErrInvalid
	}
	if len(content) > maxXMLBytes {
		return nil, ErrTooLarge
	}
	return content, nil
}

type docxXMLParser struct {
	doc             *Document
	paragraph       strings.Builder
	depth           int
	paragraphNumber int
	deletedDepth    int
	textDepth       int
	bodyDepth       int
	foundBody       bool
}

func (p *docxXMLParser) inActiveBody() bool {
	return p.bodyDepth != 0 && p.deletedDepth == 0
}

func (p *docxXMLParser) parse(content []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(content))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ErrInvalid
		}
		if err := p.handleToken(token); err != nil {
			return err
		}
	}
	if !p.foundBody || p.depth != 0 {
		return ErrInvalid
	}
	return nil
}

func (p *docxXMLParser) handleToken(token xml.Token) error {
	switch t := token.(type) {
	case xml.Directive:
		return errors.New("document XML directives are not supported")
	case xml.StartElement:
		return p.handleStart(t)
	case xml.CharData:
		return p.handleCharData(t)
	case xml.EndElement:
		return p.handleEnd(t)
	default:
		return nil
	}
}

func (p *docxXMLParser) handleStart(t xml.StartElement) error {
	p.depth++
	if p.depth > 128 {
		return ErrTooLarge
	}
	if !wordNamespace(t.Name.Space) {
		return nil
	}
	return p.handleWordStart(t.Name.Local)
}

func (p *docxXMLParser) handleWordStart(local string) error {
	if msg, ok := docxElementWarnings[local]; ok {
		warn(p.doc, msg)
	}
	if local == "body" {
		p.foundBody, p.bodyDepth = true, p.depth
		return nil
	}
	if local == "del" {
		if p.deletedDepth == 0 {
			p.deletedDepth = p.depth
		}
		return nil
	}
	if !p.inActiveBody() {
		return nil
	}
	return p.handleActiveBodyStart(local)
}

func (p *docxXMLParser) handleActiveBodyStart(local string) error {
	switch local {
	case "p":
		p.paragraphNumber++
		if p.paragraphNumber > MaxSections {
			return ErrTooLarge
		}
	case "t":
		p.textDepth = p.depth
	case "tab":
		p.paragraph.WriteByte('\t')
	case "br", "cr":
		p.paragraph.WriteByte('\n')
	}
	return nil
}

func (p *docxXMLParser) handleCharData(t xml.CharData) error {
	if p.textDepth == 0 || !p.inActiveBody() {
		return nil
	}
	if p.paragraph.Len()+len(t) > MaxTextBytes {
		return ErrTooLarge
	}
	p.paragraph.Write(t)
	return nil
}

func (p *docxXMLParser) handleEnd(t xml.EndElement) error {
	if wordNamespace(t.Name.Space) && t.Name.Local == "p" && p.inActiveBody() {
		if err := addSection(p.doc, fmt.Sprintf("paragraph %d", p.paragraphNumber), p.paragraph.String()); err != nil {
			return err
		}
		p.paragraph.Reset()
	}
	if p.depth == p.deletedDepth {
		p.deletedDepth = 0
	}
	if p.depth == p.textDepth {
		p.textDepth = 0
	}
	if p.depth == p.bodyDepth {
		p.bodyDepth = 0
	}
	p.depth--
	return nil
}

func wordNamespace(namespace string) bool {
	return namespace == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" || namespace == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}
