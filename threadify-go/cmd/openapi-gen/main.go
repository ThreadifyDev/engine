package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/threadify/engine/internal/openapi"
)

func main() {
	outPath := flag.String("out", "../openapi.yml", "output path for generated OpenAPI YAML")
	engineRoot := flag.String("root", ".", "path to threadify-go module root")
	flag.Parse()

	absRoot, err := filepath.Abs(*engineRoot)
	if err != nil {
		fatal(err)
	}
	data, err := openapi.Generate(absRoot)
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(*outPath, data, 0644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "openapi-gen: %v\n", err)
	os.Exit(1)
}
