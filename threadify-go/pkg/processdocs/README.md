# Process document extraction

`Extract(name, data)` returns source-labelled sections and their combined text.
Supported files are UTF-8 TXT/Markdown, DOCX, and PDF. Oversized input is rejected,
never silently truncated. The Engine stores a document ID alongside this result.

Limits: 10 MiB upload, 2 MiB extracted text, 400 PDF pages, 10,000 sections,
2,048 ZIP entries, 32 MiB expanded content, and 8 MiB DOCX body XML. DOCX parsing
also caps XML nesting and reads compressed body content through a size limiter.
Images, embedded objects, notes and table-layout omissions are returned as
warnings with `status: partial`. External hyperlinks and macros are never run.

PDFs are parsed in a short-lived copy of the Engine executable using a fixed
internal argument. `cmd/server` must invoke `RunWorker` before normal startup.
The subprocess receives no Engine credentials/configuration, has an eight-second
wall deadline, bounded input/output, two concurrent worker slots, source-read and
decoded-stream budgets, and a 128 MiB Go heap target with a 256 MiB allocation
watchdog. Linux and Windows add OS memory limits; macOS provides an OS CPU limit
but relies on the heap target/watchdog for memory because its data/address-space
rlimits are not usable for Go. The parent terminates a stuck child rather than
leaving an uninterruptible parser goroutine in the Engine.

PDF extraction is text-only and reports that limitation. Pages without readable
text are listed as gaps; a document without any readable text is rejected with
an OCR/text-export instruction. OCR, image/diagram interpretation and faithful
PDF table layout are not implemented. Unsupported PDF encodings or corruption
can require exporting the source as text. No external `pdftotext` installation
or platform-specific executable download is needed.

Tests dispatch the same worker using `TestMain`, generate small PDF/DOCX fixtures,
and cover source locations, omissions, archive/content expansion, malformed input,
page limits, cyclic page trees, and scanned-only documents.
