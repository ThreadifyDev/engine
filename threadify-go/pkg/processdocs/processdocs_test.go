package processdocs

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The production Engine dispatches this worker before normal startup. The test
// binary implements the same entrypoint so PDF tests exercise real isolation.
func TestMain(m *testing.M) {
	if handled, err := RunWorker(os.Args[1:], os.Stdin, os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestTextPreservesSourcesAndRejectsBinary(t *testing.T) {
	doc, err := Extract("company.md", []byte("\xef\xbb\xbf# Sales\r\nCheck registration.\r\n\r\n# Finance\r\nCreate account."))
	if err != nil {
		t.Fatal(err)
	}
	if doc.MediaType != "text/markdown" || doc.Status != "ready" || len(doc.Sections) != 2 || doc.Sections[1].Label != "paragraph 2" || !strings.Contains(doc.Text, "Create account.") {
		t.Fatalf("unexpected extraction: %#v", doc)
	}
	for _, data := range [][]byte{{0xff}, []byte("bad\x00text"), []byte("bad\x01text"), []byte("  \n\t")} {
		if _, err := Extract("process.txt", data); err == nil {
			t.Fatalf("accepted invalid text %q", data)
		}
	}
}

func TestLimitsNeverSilentlyTruncate(t *testing.T) {
	for _, data := range [][]byte{bytes.Repeat([]byte("x"), MaxUploadBytes+1), bytes.Repeat([]byte("x"), MaxTextBytes+1), bytes.Repeat([]byte("a\n\n"), MaxSections+1)} {
		doc, err := Extract("process.txt", data)
		if !errors.Is(err, ErrTooLarge) || doc.Text != "" {
			t.Fatalf("expected rejected extraction, got text length %d and %v", len(doc.Text), err)
		}
	}
	if _, err := Extract("workflow.exe", []byte("process")); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}

func docx(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, content := range entries {
		writer, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func wordXML(body string) string {
	return `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body + `</w:body></w:document>`
}

func TestDOCXPreservesBodyOrderAndReportsOmissions(t *testing.T) {
	data := docx(t, map[string]string{
		"word/document.xml":            wordXML(`<w:p><w:r><w:t>Verify </w:t></w:r><w:r><w:t>supplier</w:t></w:r></w:p><w:tbl><w:tr><w:tc><w:p><w:r><w:t>Finance</w:t></w:r></w:p></w:tc></w:tr></w:tbl><w:p><w:del><w:r><w:delText>obsolete policy</w:delText></w:r></w:del><w:ins><w:r><w:t>Require approval</w:t></w:r></w:ins></w:p>`),
		"word/media/diagram.png":       "uninterpreted image",
		"word/header1.xml":             `<w:t>Header is omitted</w:t>`,
		"word/_rels/document.xml.rels": `<Relationships><Relationship Target="https://example.invalid/never-fetched" TargetMode="External"/></Relationships>`,
	})
	doc, err := Extract("process.docx", data)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Text != "Verify supplier\n\nFinance\n\nRequire approval" || doc.Status != "partial" || len(doc.Warnings) != 4 {
		t.Fatalf("unexpected doc: %#v", doc)
	}
	if doc.Sections[2].Label != "paragraph 3" {
		t.Fatalf("missing paragraph provenance: %#v", doc.Sections)
	}
}

func TestDOCXRejectsUnsafeOrMalformedContent(t *testing.T) {
	cases := map[string]map[string]string{
		"missing body":  {"word/document.xml": `<document/>`},
		"truncated XML": {"word/document.xml": wordXML(`<w:p>`)},
		"directives":    {"word/document.xml": `<!DOCTYPE document [<!ENTITY test "test">]>` + wordXML(`<w:p><w:r><w:t>&test;</w:t></w:r></w:p>`)},
		"deep XML":      {"word/document.xml": wordXML(strings.Repeat(`<w:p>`, 130) + strings.Repeat(`</w:p>`, 130))},
		"macro":         {"word/document.xml": wordXML(`<w:p><w:r><w:t>Hello</w:t></w:r></w:p>`), "word/vbaProject.bin": "not executed"},
		"expansion":     {"word/document.xml": strings.Repeat("x", maxXMLBytes+1)},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract("process.docx", docx(t, entries)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if _, err := Extract("broken.docx", []byte("not a zip")); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestDOCXRejectsArchiveExpansionOutsideBody(t *testing.T) {
	data := docx(t, map[string]string{
		"word/document.xml":    wordXML(`<w:p><w:r><w:t>Valid body</w:t></w:r></w:p>`),
		"word/media/large.bin": strings.Repeat("x", MaxUncompressedBytes+1),
	})
	if len(data) > MaxUploadBytes {
		t.Fatal("fixture must be small compressed input")
	}
	if _, err := Extract("process.docx", data); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func pdfFixture(streams []string, compressed bool) []byte {
	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}
	var children []string
	for i, content := range streams {
		pageID := 4 + 2*i
		children = append(children, fmt.Sprintf("%d 0 R", pageID))
		objects = append(objects, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", pageID+1))
		filter := ""
		if compressed {
			var out bytes.Buffer
			writer := zlib.NewWriter(&out)
			_, _ = writer.Write([]byte(content))
			_ = writer.Close()
			content, filter = out.String(), " /Filter /FlateDecode"
		}
		objects = append(objects, fmt.Sprintf("<< /Length %d%s >>\nstream\n%s\nendstream", len(content), filter, content))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(children, " "), len(streams))
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects)+1)
	for i, object := range objects {
		offsets[i+1] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&out, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return out.Bytes()
}

func TestPDFWorkerExtractsPageSourcesAndReportsUnreadablePages(t *testing.T) {
	data := pdfFixture([]string{"BT /F1 12 Tf 72 700 Td (Verify supplier registration) Tj ET", "", "BT /F1 12 Tf 72 700 Td (Finance approves) Tj ET"}, true)
	doc, err := Extract("process.pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Sections) != 2 || doc.Sections[0].Label != "page 1" || doc.Sections[1].Label != "page 3" || !strings.Contains(doc.Text, "Verify supplier registration") || !strings.Contains(doc.Text, "Finance approves") {
		t.Fatalf("unexpected PDF extraction: %#v", doc)
	}
	if doc.Status != "partial" || len(doc.Warnings) != 2 || !strings.Contains(doc.Warnings[0], "Page 2") {
		t.Fatalf("missing extraction gaps: %#v", doc.Warnings)
	}
}

func TestPDFRejectsScansCorruptionAndPageLimit(t *testing.T) {
	if _, err := Extract("scan.pdf", pdfFixture([]string{""}, false)); !errors.Is(err, ErrNoText) {
		t.Fatalf("expected OCR/no text error, got %v", err)
	}
	if _, err := Extract("broken.pdf", []byte("%PDF-1.4\nnot a pdf")); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := Extract("large.pdf", pdfFixture(make([]string, MaxPages+1), false)); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	compressedBomb := pdfFixture([]string{strings.Repeat(" ", 5<<20)}, true)
	if len(compressedBomb) > 100000 {
		t.Fatal("fixture should have high expansion from a small upload")
	}
	if _, err := Extract("expanded.pdf", compressedBomb); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected bounded decoded stream, got %v", err)
	}
}

func TestPDFCyclicPageTreeCannotKeepWorkerAlive(t *testing.T) {
	data := pdfFixture([]string{""}, false)
	// Keep the same byte length so the xref offsets remain valid.
	data = bytes.Replace(data, []byte("/Kids [4 0 R]"), []byte("/Kids [2 0 R]"), 1)
	if _, err := Extract("cycle.pdf", data); err == nil {
		t.Fatal("cyclic page tree was accepted")
	}
}

func TestWorkerRejectsPublicInvocationAndBoundsOutput(t *testing.T) {
	if handled, _ := RunWorker([]string{"serve"}, strings.NewReader(""), &bytes.Buffer{}); handled {
		t.Fatal("worker intercepted normal engine startup")
	}
	if handled, err := RunWorker([]string{WorkerArgument}, strings.NewReader("{}"), &bytes.Buffer{}); !handled || err == nil {
		t.Fatal("worker accepted invocation without private marker")
	}
	var out cappedBuffer
	out.limit = 4
	if _, err := out.Write([]byte("12345")); !errors.Is(err, ErrTooLarge) || out.Len() != 0 {
		t.Fatal("worker output was not bounded")
	}
}
