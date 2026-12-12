package processdocs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

const (
	WorkerArgument = "--threadify-process-document-worker"
	workerMarker   = "THREADIFY_PROCESS_DOCUMENT_WORKER"
	workerTimeout  = 8 * time.Second
	workerMaxBytes = 16 << 20
)

// A PDF parser cannot be cancelled safely inside a goroutine. Bound concurrent
// child processes, wall time, heap/address-space budget, source reads and output.
var pdfWorkers = make(chan struct{}, 2)

type workerRequest struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type workerResponse struct {
	Document Document `json:"document"`
	Error    string   `json:"error,omitempty"`
}

// RunWorker handles only the reserved internal invocation. Call it at the start
// of main, before reading Engine configuration or opening database connections.
// It never invokes a shell or any document-provided command.
func RunWorker(args []string, input io.Reader, output io.Writer) (bool, error) {
	if len(args) != 1 || args[0] != WorkerArgument {
		return false, nil
	}
	if os.Getenv(workerMarker) != "1" {
		return true, ErrInvalid
	}
	debug.SetMemoryLimit(128 << 20)
	if err := limitWorkerResources(); err != nil {
		return true, fmt.Errorf("document worker could not establish resource limits: %w", err)
	}
	stopWatchdog := make(chan struct{})
	defer close(stopWatchdog)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatchdog:
				return
			case <-ticker.C:
				var memory runtime.MemStats
				runtime.ReadMemStats(&memory)
				if memory.Sys-memory.HeapReleased > 256<<20 {
					os.Exit(1)
				}
			}
		}
	}()
	decoder := json.NewDecoder(io.LimitReader(input, 2*MaxUploadBytes))
	decoder.DisallowUnknownFields()
	var request workerRequest
	if err := decoder.Decode(&request); err != nil {
		return true, ErrInvalid
	}
	if decoder.Decode(&struct{}{}) != io.EOF || len(request.Data) > MaxUploadBytes {
		return true, ErrTooLarge
	}
	doc, err := extractPDF(request.Name, request.Data)
	response := workerResponse{Document: doc}
	if err != nil {
		response.Error = err.Error()
	}
	return true, json.NewEncoder(output).Encode(response)
}

func extractPDFIsolated(name string, data []byte) (Document, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return Document{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(context.Background(), workerTimeout)
	defer cancel()
	select {
	case pdfWorkers <- struct{}{}:
		defer func() { <-pdfWorkers }()
	case <-ctx.Done():
		return Document{}, errors.New("document extraction is busy; try again")
	}
	executable, err := os.Executable()
	if err != nil {
		return Document{}, errors.New("PDF extraction worker is unavailable")
	}
	request, err := json.Marshal(workerRequest{Name: name, Data: data})
	if err != nil {
		return Document{}, ErrInvalid
	}
	cmd := exec.CommandContext(ctx, executable, WorkerArgument)
	cmd.Env = []string{workerMarker + "=1", "GOMEMLIMIT=128MiB", "GOMAXPROCS=1"}
	// Windows needs its OS paths to locate system libraries. No Engine config,
	// gateway secrets or application credentials are passed to the worker.
	for _, key := range []string{"SystemRoot", "WINDIR", "TMP", "TEMP"} {
		if value := os.Getenv(key); value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdin = bytes.NewReader(request)
	var stdout cappedBuffer
	stdout.limit = workerMaxBytes
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Document{}, errors.New("PDF extraction exceeded its time limit; split the document or export it as text")
		}
		return Document{}, errors.New("PDF extraction could not complete within its resource limits; export the document as text")
	}
	var response workerResponse
	if json.Unmarshal(stdout.Bytes(), &response) != nil {
		return Document{}, errors.New("PDF extraction worker returned an invalid response")
	}
	if response.Error != "" {
		switch response.Error {
		case ErrTooLarge.Error():
			return Document{}, ErrTooLarge
		case ErrNoText.Error():
			return Document{}, ErrNoText
		default:
			return Document{}, ErrInvalid
		}
	}
	if len(response.Document.Text) > MaxTextBytes || len(response.Document.Sections) > MaxPages || response.Document.Name != name {
		return Document{}, ErrInvalid
	}
	return response.Document, nil
}

type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.Len() {
		return 0, ErrTooLarge
	}
	return b.Buffer.Write(data)
}

type budgetReader struct {
	reader    *bytes.Reader
	remaining int
	deadline  time.Time
}

func (r *budgetReader) ReadAt(p []byte, off int64) (int, error) {
	if len(p) > r.remaining || time.Now().After(r.deadline) {
		// The PDF Value API suppresses some I/O errors. Panic unwinds the parser
		// immediately instead of allowing a corrupt cyclic graph to keep reading.
		panic(ErrTooLarge)
	}
	r.remaining -= len(p)
	return r.reader.ReadAt(p, off)
}

func extractPDF(name string, data []byte) (doc Document, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			doc = Document{}
			err = ErrInvalid
			if errors.Is(asError(recovered), ErrTooLarge) {
				err = ErrTooLarge
			}
		}
	}()
	if !bytes.HasPrefix(data, []byte("%PDF-")) || len(data) > MaxUploadBytes {
		return Document{}, ErrInvalid
	}
	reader, err := pdf.NewReader(&budgetReader{reader: bytes.NewReader(data), remaining: 256 << 20, deadline: time.Now().Add(6 * time.Second)}, int64(len(data)))
	if err != nil {
		return Document{}, ErrInvalid
	}
	pages := reader.NumPage()
	if pages > MaxPages {
		return Document{}, ErrTooLarge
	}
	if pages < 1 {
		return Document{}, ErrNoText
	}
	doc = Document{Name: name, MediaType: "application/pdf", Size: len(data), Sections: []Section{}, Warnings: []string{}, Status: "ready"}
	decodedBytes := int64(0)
	for i := 1; i <= pages; i++ {
		page := reader.Page(i)
		if page.V.IsNull() {
			warn(&doc, fmt.Sprintf("Page %d could not be read.", i))
			continue
		}
		if err := checkPageStreams(page, &decodedBytes); err != nil {
			return Document{}, err
		}
		text, pageErr := page.GetPlainText(nil)
		if pageErr != nil {
			warn(&doc, fmt.Sprintf("Page %d could not be extracted; provide its text separately.", i))
			continue
		}
		if strings.TrimSpace(text) == "" {
			warn(&doc, fmt.Sprintf("Page %d has no extractable text. Scanned pages and images require OCR or a separate description.", i))
			continue
		}
		if err := addSection(&doc, fmt.Sprintf("page %d", i), text); err != nil {
			return Document{}, err
		}
	}
	warn(&doc, "PDF extraction includes text only. Images, diagrams and table layout are not interpreted; review the extracted reading order.")
	return finish(doc)
}

// Bound decompressed streams before text interpretation, including font maps.
// The worker remains necessary because malformed object graphs can fail before
// these page-level checks, and library-internal decoding is not cancellable.
func checkPageStreams(page pdf.Page, total *int64) error {
	contents := page.V.Key("Contents")
	if contents.Kind() == pdf.Array {
		if contents.Len() > 256 {
			return ErrTooLarge
		}
		for i := 0; i < contents.Len(); i++ {
			if err := checkPDFStream(contents.Index(i), 4<<20, total); err != nil {
				return err
			}
		}
	} else if err := checkPDFStream(contents, 4<<20, total); err != nil {
		return err
	}
	fonts := page.Fonts()
	if len(fonts) > 256 {
		return ErrTooLarge
	}
	for _, name := range fonts {
		if err := checkPDFStream(page.Font(name).V.Key("ToUnicode"), 512<<10, total); err != nil {
			return err
		}
	}
	return nil
}

func checkPDFStream(value pdf.Value, limit int64, total *int64) error {
	if value.Kind() == pdf.Null {
		return nil
	}
	if value.Kind() != pdf.Stream {
		return ErrInvalid
	}
	stream := value.Reader()
	defer stream.Close()
	n, err := io.Copy(io.Discard, io.LimitReader(stream, limit+1))
	if err != nil {
		return ErrInvalid
	}
	*total += n
	if n > limit || *total > MaxUncompressedBytes {
		return ErrTooLarge
	}
	return nil
}

func asError(value any) error {
	err, _ := value.(error)
	return err
}
