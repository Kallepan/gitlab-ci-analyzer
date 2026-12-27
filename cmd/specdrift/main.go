package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

type fixture struct {
	Name        string            `json:"name"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Status      int               `json:"status"`
	ContentType string            `json:"contentType"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body"`
}

func init() {
	openapi3filter.RegisterBodyDecoder("text/plain", func(r io.Reader, _ http.Header, _ *openapi3.SchemaRef, _ openapi3filter.EncodingFn) (any, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	})
}

func main() {
	specPath := flag.String("spec", "testdata/gitlab-openapi.yaml", "Path to OpenAPI 3.0.x spec YAML")
	fixturesPath := flag.String("fixtures", "testdata/fixtures/gitlab-19-sample.json", "Path to captured response fixtures JSON")
	flag.Parse()

	absSpec, err := filepath.Abs(*specPath)
	if err != nil {
		fatalf("resolve spec path: %v", err)
	}
	doc, err := openapi3.NewLoader().LoadFromFile(absSpec)
	if err != nil {
		fatalf("load OpenAPI spec: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		fatalf("invalid OpenAPI spec: %v", err)
	}
	doc.Servers = nil

	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		fatalf("build OpenAPI router: %v", err)
	}

	rawFixtures, err := os.ReadFile(*fixturesPath)
	if err != nil {
		fatalf("read fixtures %s: %v", *fixturesPath, err)
	}
	var fixtures []fixture
	if err := json.Unmarshal(rawFixtures, &fixtures); err != nil {
		fatalf("parse fixtures JSON: %v", err)
	}

	failures := 0
	for _, f := range fixtures {
		req, err := http.NewRequest(f.Method, "http://localhost"+f.Path, bytes.NewReader(nil))
		if err != nil {
			fmt.Printf("FAIL  %s: build request: %v\n", f.Name, err)
			failures++
			continue
		}
		route, pathParams, err := router.FindRoute(req)
		if err != nil {
			fmt.Printf("FAIL  %s: no matching OpenAPI route for %s %s: %v\n", f.Name, f.Method, f.Path, err)
			failures++
			continue
		}

		headers := make(http.Header)
		if f.ContentType != "" {
			headers.Set("Content-Type", f.ContentType)
		}
		for k, v := range f.Headers {
			headers.Set(k, v)
		}

		respInput := &openapi3filter.ResponseValidationInput{
			RequestValidationInput: &openapi3filter.RequestValidationInput{
				Request:    req,
				PathParams: pathParams,
				Route:      route,
			},
			Status: f.Status,
			Header: headers,
			Options: &openapi3filter.Options{
				IncludeResponseStatus: true,
				MultiError:            true,
			},
		}
		respInput.SetBodyBytes([]byte(f.Body))
		if err := openapi3filter.ValidateResponse(context.Background(), respInput); err != nil {
			fmt.Printf("FAIL  %s (%s %s -> %d): %v\n", f.Name, f.Method, f.Path, f.Status, err)
			failures++
			continue
		}
		fmt.Printf("PASS  %s (%s %s -> %d)\n", f.Name, f.Method, f.Path, f.Status)
	}

	if failures > 0 {
		fatalf("%d fixture(s) drifted from %s", failures, *specPath)
	}
	fmt.Printf("All %d fixture(s) validated cleanly against %s\n", len(fixtures), *specPath)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "specdrift: "+format+"\n", args...)
	os.Exit(1)
}
