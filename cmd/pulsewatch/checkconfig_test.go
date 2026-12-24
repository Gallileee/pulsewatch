package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pulsewatch.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("data_file: " + filepath.ToSlash(filepath.Join(dir, "history.json")) + `
alerts:
  - url: https://hooks.example.com/S3CRET
targets:
  - {name: Web, url: "https://example.com/?token=S3CRET"}
  - {name: Database, type: tcp, host: "db.internal:5432", interval: 30s}
`)
	var out bytes.Buffer
	if err := describeConfig(&out, path); err != nil {
		t.Fatal(err)
	}
	want := path + " is valid: 2 targets, 1 alert, 0 maintenance windows\n" +
		"  Web       http  every 1m\n" +
		"  Database  tcp   every 30s\n"
	if out.String() != want {
		t.Errorf("got:\n%swant:\n%s", out.String(), want)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Errorf("it wrote files: %v", files)
	}

	write("targets:\n  - name: Web\n    ulr: https://example.com/?token=S3CRET\n")
	out.Reset()
	err := describeConfig(&out, path)
	if err == nil || !strings.Contains(err.Error(), `did you mean "url"?`) || strings.Contains(err.Error(), "S3CRET") || out.Len() > 0 {
		t.Errorf("%v, output %q", err, out.String())
	}
}
