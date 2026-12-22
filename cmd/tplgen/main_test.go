package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestParseFlagsRepeatableAndCheckEnv(t *testing.T) {
	var stderr bytes.Buffer
	env := map[string]string{"TPLGEN_CHECK": "1"}
	cfg, showVersion, err := parseFlags([]string{
		"-templates", "web/public",
		"-templates", "web/layouts/base.tmpl",
		"-text", "mail/*.text.tmpl",
		"-text", "rss/feed.xml",
		"-recv", "t *templates",
		"-out", "views_gen.go",
	}, func(k string) string { return env[k] }, &stderr)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if showVersion {
		t.Fatal("showVersion = true, want false")
	}
	wantTpls := []string{"web/public", "web/layouts/base.tmpl"}
	if !reflect.DeepEqual(cfg.Templates, wantTpls) {
		t.Fatalf("Templates = %#v, want %#v", cfg.Templates, wantTpls)
	}
	wantText := []string{"mail/*.text.tmpl", "rss/feed.xml"}
	if !reflect.DeepEqual(cfg.Text, wantText) {
		t.Fatalf("Text = %#v, want %#v", cfg.Text, wantText)
	}
	if cfg.Recv != "t *templates" {
		t.Fatalf("Recv = %q", cfg.Recv)
	}
	if cfg.Out != "views_gen.go" {
		t.Fatalf("Out = %q", cfg.Out)
	}
	if !cfg.Check {
		t.Fatal("Check = false, want true from TPLGEN_CHECK=1")
	}

	// Explicit -check=false overrides TPLGEN_CHECK=1.
	cfg2, _, err := parseFlags([]string{"-check=false"}, func(k string) string { return env[k] }, &stderr)
	if err != nil {
		t.Fatalf("parseFlags override: %v", err)
	}
	if cfg2.Check {
		t.Fatal("Check = true, want false when -check=false passed")
	}

	// -version prints version and succeeds without running compiler.
	var stdout bytes.Buffer
	if err := run([]string{"-version"}, func(string) string { return "" }, &stdout, &stderr); err != nil {
		t.Fatalf("run -version: %v", err)
	}
	if !strings.HasPrefix(stdout.String(), "tplgen ") {
		t.Fatalf("unexpected -version output: %q", stdout.String())
	}

	// -h prints usage and exits cleanly (nil error), while unknown flags still fail.
	stderr.Reset()
	if err := run([]string{"-h"}, func(string) string { return "" }, &stdout, &stderr); err != nil {
		t.Fatalf("run -h returned error: %v", err)
	}
	if !strings.Contains(stderr.String(), "-templates") {
		t.Fatalf("expected usage text in stderr, got: %q", stderr.String())
	}
	if err := run([]string{"-no-such-flag"}, func(string) string { return "" }, &stdout, &stderr); err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestInferRuntimeImportFromBuildInfo(t *testing.T) {
	if got := inferRuntimeImportFromBuildInfo("github.com/levmv/tpl/cmd/tplgen", "github.com/levmv/tpl"); got != "github.com/levmv/tpl" {
		t.Fatalf("got %q, want github.com/levmv/tpl", got)
	}
	if got := inferRuntimeImportFromBuildInfo("example.com/fork/tpl/cmd/tplgen", "example.com/fork/tpl"); got != "example.com/fork/tpl" {
		t.Fatalf("got %q, want example.com/fork/tpl", got)
	}
	if got := inferRuntimeImportFromBuildInfo("main", "example.com/fork/tpl"); got != "example.com/fork/tpl" {
		t.Fatalf("got %q, want example.com/fork/tpl", got)
	}
	if got := inferRuntimeImportFromBuildInfo("command-line-arguments", "command-line-arguments"); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestGoToolGenerateAndCheckEnv(t *testing.T) {
	// Ensure an exported TPLGEN_CHECK=1 in the parent environment does not break step 1.
	t.Setenv("TPLGEN_CHECK", "")

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	dir := t.TempDir()
	goMod := "module example.test/toolcheck\n\ngo 1.27\n\ntool github.com/levmv/tpl/cmd/tplgen\n\nrequire github.com/levmv/tpl v0.0.0\n\nreplace github.com/levmv/tpl => " + strconv.Quote(filepath.ToSlash(repoRoot)) + "\n"
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", goMod)
	write("views/types.go", `package views

//go:generate go tool tplgen -templates "templates/*.html" -text "templates/*.txt" -recv "t *Templates" -out templates_gen.go

type Templates struct{}

type HomePage struct {
	Title string
}
`)
	write("views/templates/home.html", `<h1>{{.Title}}</h1>`)
	write("views/templates/home_text.txt", `{{/* @data *HomePage */}}Title: {{.Title}}`)

	runCmd := func(extraEnv []string, args ...string) (string, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), extraEnv...)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return out.String(), err
	}

	// 1. Run go generate -> creates views/templates_gen.go.
	if out, err := runCmd(nil, "generate", "./views"); err != nil {
		t.Fatalf("go generate failed: %v\n%s", err, out)
	}

	// 2. Run CI check via TPLGEN_CHECK=1 go generate -run ... -> succeeds.
	if out, err := runCmd([]string{"TPLGEN_CHECK=1"}, "generate", "-run", `^//go:generate go tool tplgen([[:space:]]|$)`, "./views"); err != nil {
		t.Fatalf("TPLGEN_CHECK=1 go generate failed: %v\n%s", err, out)
	}

	// 3. Edit template -> TPLGEN_CHECK=1 fails without modifying generated file.
	before, _ := os.ReadFile(filepath.Join(dir, "views/templates_gen.go"))
	write("views/templates/home.html", `<h2>{{.Title}}</h2>`)
	out, err := runCmd([]string{"TPLGEN_CHECK=1"}, "generate", "-run", `^//go:generate go tool tplgen([[:space:]]|$)`, "./views")
	if err == nil {
		t.Fatalf("expected TPLGEN_CHECK=1 to fail after template edit, got success:\n%s", out)
	}
	if !strings.Contains(out, "out of date") {
		t.Fatalf("unexpected check output:\n%s", out)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "views/templates_gen.go"))
	if !bytes.Equal(before, after) {
		t.Fatal("TPLGEN_CHECK=1 modified generated file on disk")
	}
}
