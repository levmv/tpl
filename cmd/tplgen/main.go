// Command tplgen compiles typed HTML and plain-text templates into Go source
// code that renders through github.com/levmv/tpl.
//
// Typical usage via go:generate:
//
//	//go:generate go tool tplgen -templates templates -templates "mail/*.html.tmpl" -text "mail/*.text.tmpl"
//
// In CI, verify generated output stays in sync with templates without writing
// to disk:
//
//	TPLGEN_CHECK=1 go generate -run '^//go:generate go tool tplgen([[:space:]]|$)' ./...
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"github.com/levmv/tpl/internal/compiler"
)

type stringSlice []string

func (s *stringSlice) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSlice) Set(v string) error {
	if v == "" {
		return fmt.Errorf("empty template path")
	}
	*s = append(*s, v)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, showVersion, err := parseFlags(args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if showVersion {
		_, err = fmt.Fprintf(stdout, "tplgen %s\n", buildVersion())
		return err
	}
	_, err = compiler.Run(cfg)
	return err
}

func parseFlags(args []string, getenv func(string) string, stderr io.Writer) (compiler.Config, bool, error) {
	fs := flag.NewFlagSet("tplgen", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var templates stringSlice
	var textTemplates stringSlice
	var cfg compiler.Config
	var showVersion bool

	checkDefault := isTruthyEnv(getenv("TPLGEN_CHECK"))
	runtimeDefault := inferRuntimeImport()

	fs.Var(&templates, "templates", "HTML template directory, file, or glob (repeatable)")
	fs.Var(&textTemplates, "text", "plain-text template directory, file, or glob (repeatable, no HTML escaping)")
	fs.StringVar(&cfg.Out, "out", "templates_gen.go", "output Go file path")
	fs.StringVar(&cfg.Package, "pkg", "", "generated package name (default: inferred from target package)")
	fs.StringVar(&cfg.Recv, "recv", "", "optional method receiver, e.g. \"t *templates\"")
	fs.StringVar(&cfg.RuntimeImport, "runtime", runtimeDefault, "tpl runtime import path")
	fs.BoolVar(&cfg.Check, "check", checkDefault, "verify generated file is up to date without modifying disk (default from TPLGEN_CHECK=1)")
	fs.BoolVar(&showVersion, "version", false, "print tplgen version and exit")

	if err := fs.Parse(args); err != nil {
		return compiler.Config{}, false, err
	}
	if fs.NArg() > 0 {
		return compiler.Config{}, false, fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}

	cfg.Templates = templates
	cfg.Text = textTemplates
	cfg.GeneratedBy = "tplgen"
	return cfg, showVersion, nil
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "devel"
}

func inferRuntimeImport() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if path := inferRuntimeImportFromBuildInfo(info.Path, info.Main.Path); path != "" {
			return path
		}
	}
	return compiler.DefaultRuntimeImport
}

func inferRuntimeImportFromBuildInfo(pkgPath, modPath string) string {
	if strings.HasSuffix(pkgPath, "/cmd/tplgen") {
		return strings.TrimSuffix(pkgPath, "/cmd/tplgen")
	}
	if modPath != "" && modPath != "command-line-arguments" && strings.Contains(modPath, "/") {
		return modPath
	}
	return ""
}

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
