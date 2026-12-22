// Package compiler implements the tpl template compiler: template discovery,
// Go type resolution via go/types, HTML5 context checking, and Go codegen.
package compiler

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultRuntimeImport is the default import path for the tpl runtime package.
const DefaultRuntimeImport = "github.com/levmv/tpl"

// ErrOutOfDate is returned by Run when Check is true and the generated file on
// disk is missing or differs from the freshly compiled output.
var ErrOutOfDate = errors.New("generated templates are out of date")

// Config configures a single tplgen compilation run.
type Config struct {
	WorkDir       string   // base directory for relative paths (defaults to cwd)
	Templates     []string // repeatable HTML template dirs, files, or globs
	Text          []string // repeatable plain-text template dirs, files, or globs (no HTML escaping)
	Out           string   // output Go file path (default "templates_gen.go")
	Package       string   // optional package name override
	Recv          string   // optional method receiver, e.g. "t *templates"
	RuntimeImport string   // runtime import path (default github.com/levmv/tpl)
	GeneratedBy   string   // comment header tool name (default "tplgen")
	Check         bool     // verify -out on disk without modifying files
}

// Output holds the result of Compile.
type Output struct {
	OutPath string
	Source  []byte
}

// Compile loads target package types, parses and checks all templates, and
// returns the formatted generated Go source without touching disk.
func Compile(cfg Config) (*Output, error) {
	if cfg.WorkDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		cfg.WorkDir = cwd
	}
	if cfg.Out == "" {
		cfg.Out = "templates_gen.go"
	}
	if cfg.RuntimeImport == "" {
		cfg.RuntimeImport = DefaultRuntimeImport
	}

	outPath := cfg.Out
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(cfg.WorkDir, outPath)
	}
	outPath = filepath.Clean(outPath)
	if !strings.EqualFold(filepath.Ext(outPath), ".go") {
		return nil, fmt.Errorf("output path %q must have a .go extension", cfg.Out)
	}

	lp, err := loadTargetPackage(outPath, cfg.Package, cfg.Recv)
	if err != nil {
		return nil, err
	}

	rootDir := lp.moduleDir
	if rootDir == "" {
		rootDir = cfg.WorkDir
	}
	diags := newDiagCollector(rootDir)

	files, err := resolveTemplateInputs(cfg.WorkDir, cfg.Templates, cfg.Text)
	if err != nil {
		return nil, err
	}
	absOut, absErr := filepath.Abs(outPath)
	if absErr != nil {
		return nil, absErr
	}
	for _, in := range files {
		if in.Path == absOut {
			return nil, fmt.Errorf("output path %q conflicts with input template file", cfg.Out)
		}
	}

	byName, order := parseTemplateFiles(files, diags)
	chk := newChecker(lp, cfg.RuntimeImport, byName, order, diags)
	funcs := chk.run()

	if len(diags.diags) > 0 {
		return nil, diags.sorted()
	}

	src, err := generateSource(chk, funcs, cfg.GeneratedBy)
	if err != nil {
		return nil, err
	}
	return &Output{
		OutPath: outPath,
		Source:  src,
	}, nil
}

// Run compiles templates and either writes Out (Check == false) or verifies
// that Out on disk matches the compiled output (Check == true).
func Run(cfg Config) (*Output, error) {
	out, err := Compile(cfg)
	if err != nil {
		return nil, err
	}

	if cfg.Check {
		existing, readErr := os.ReadFile(out.OutPath)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				return out, fmt.Errorf("%w: %s does not exist; run `go generate ./...`", ErrOutOfDate, out.OutPath)
			}
			return out, fmt.Errorf("read %s: %w", out.OutPath, readErr)
		}
		if !bytes.Equal(existing, out.Source) {
			return out, fmt.Errorf("%w: %s differs from templates; run `go generate ./...`", ErrOutOfDate, out.OutPath)
		}
		return out, nil
	}

	if existing, readErr := os.ReadFile(out.OutPath); readErr == nil {
		if len(bytes.TrimSpace(existing)) > 0 && !isGeneratedGoFile(existing) {
			return nil, fmt.Errorf("refusing to overwrite non-generated file %s (missing \"// Code generated ... DO NOT EDIT.\" header)", out.OutPath)
		}
	} else if !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("read %s: %w", out.OutPath, readErr)
	}

	if err := os.MkdirAll(filepath.Dir(out.OutPath), 0o755); err != nil {
		return nil, fmt.Errorf("create output dir: %w", err)
	}
	if err := os.WriteFile(out.OutPath, out.Source, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", out.OutPath, err)
	}
	return out, nil
}

func isGeneratedGoFile(src []byte) bool {
	for line := range bytes.SplitSeq(src, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if !bytes.HasPrefix(trimmed, []byte("//")) {
			return false
		}
		if bytes.HasPrefix(trimmed, []byte("// Code generated ")) && bytes.HasSuffix(trimmed, []byte("DO NOT EDIT.")) {
			return true
		}
	}
	return false
}
