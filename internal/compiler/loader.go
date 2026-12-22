package compiler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type loadedPackage struct {
	pkg          *types.Package
	pkgName      string
	pkgDir       string
	moduleDir    string
	fset         *token.FileSet
	importedPkgs map[string]*types.Package // importPath -> *types.Package
	aliasToPaths map[string][]string       // import alias -> unique import paths across files
	recvName     string                    // e.g. "t" when -recv "t *templates"
	recvType     types.Type
	recvTypeExpr string // original receiver type syntax (e.g. "*templates")
}

type goListPkg struct {
	Dir        string
	ImportPath string
	Name       string
	GoFiles    []string
	Export     string
	ImportMap  map[string]string
	Module     *struct {
		Path string
		Dir  string
	}
	Error *struct {
		Err string
	}
}

func loadTargetPackage(outPath, pkgOverride, recvSpec string) (*loadedPackage, error) {
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return nil, err
	}
	outDir := filepath.Dir(absOut)

	fset := token.NewFileSet()
	lp := &loadedPackage{
		pkgDir:       outDir,
		fset:         fset,
		importedPkgs: map[string]*types.Package{},
		aliasToPaths: map[string][]string{},
	}

	if _, dirErr := os.Stat(outDir); os.IsNotExist(dirErr) {
		if pkgOverride == "" {
			return nil, fmt.Errorf("output directory %s does not exist; create it or pass -pkg explicitly", outDir)
		}
		if recvSpec != "" {
			return nil, fmt.Errorf("-recv %q requires Go source files defining the receiver type in %s", recvSpec, outDir)
		}
		lp.pkgName = pkgOverride
		lp.pkg = types.NewPackage(pkgOverride, pkgOverride)
		return lp, nil
	}

	// Create overlay only if the target output file currently exists on disk.
	var overlayPath string
	if _, statErr := os.Stat(absOut); statErr == nil {
		tmp, err := os.CreateTemp("", "tplgen-overlay-*.json")
		if err != nil {
			return nil, fmt.Errorf("create overlay: %w", err)
		}
		overlayPath = tmp.Name()
		defer func() { _ = os.Remove(overlayPath) }()

		payload := struct {
			Replace map[string]string `json:"Replace"`
		}{
			Replace: map[string]string{absOut: ""},
		}
		if err := json.NewEncoder(tmp).Encode(payload); err != nil {
			_ = tmp.Close()
			return nil, fmt.Errorf("write overlay: %w", err)
		}
		if err := tmp.Close(); err != nil {
			return nil, fmt.Errorf("close overlay: %w", err)
		}
	}

	args := []string{"list", "-json"}
	if overlayPath != "" {
		args = append(args, "-overlay", overlayPath)
	}
	args = append(args, ".")

	listPkg, noGoFiles, err := runGoListSingle(outDir, args)
	if err != nil {
		return nil, err
	}

	if noGoFiles {
		pkgName := pkgOverride
		if pkgName == "" {
			return nil, fmt.Errorf("no Go files in %s; pass -pkg explicitly", outDir)
		}
		lp.pkgName = pkgName
		lp.pkg = types.NewPackage(pkgName, pkgName)
		if recvSpec != "" {
			return nil, fmt.Errorf("-recv %q requires Go source files defining the receiver type in %s", recvSpec, outDir)
		}
		return lp, nil
	}

	lp.pkgName = listPkg.Name
	if pkgOverride != "" {
		lp.pkgName = pkgOverride
	}
	if listPkg.Module != nil {
		lp.moduleDir = listPkg.Module.Dir
	}

	// Parse only the GoFiles selected by Go (respecting build tags, excluding -out via overlay).
	var astFiles []*ast.File
	importSet := map[string]bool{}
	aliasSet := map[string]map[string]bool{}

	for _, name := range listPkg.GoFiles {
		full := filepath.Join(listPkg.Dir, name)
		if full == absOut {
			continue
		}
		file, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", full, err)
		}
		astFiles = append(astFiles, file)

		for _, imp := range file.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil || impPath == "" {
				continue
			}
			importSet[impPath] = true

			var alias string
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "_" || alias == "." {
				continue
			}
			if alias != "" {
				if aliasSet[alias] == nil {
					aliasSet[alias] = map[string]bool{}
				}
				aliasSet[alias][impPath] = true
			}
		}
	}

	// Build export data for all imported packages (NOT the target package itself,
	// so unfinished handler bodies do not break codegen).
	exportFiles := map[string]string{}
	importNames := map[string]string{} // importPath -> actual Go package name
	if len(importSet) > 0 {
		imports := make([]string, 0, len(importSet))
		for p := range importSet {
			if p == "unsafe" || p == "C" {
				continue
			}
			imports = append(imports, p)
		}
		slices.Sort(imports)

		if len(imports) > 0 {
			depArgs := []string{"list", "-deps", "-export", "-json"}
			if overlayPath != "" {
				depArgs = append(depArgs, "-overlay", overlayPath)
			}
			depArgs = append(depArgs, imports...)
			deps, err := runGoListMulti(outDir, depArgs)
			if err != nil {
				return nil, fmt.Errorf("load imported packages: %w", err)
			}
			for _, d := range deps {
				if d.Export != "" {
					exportFiles[d.ImportPath] = d.Export
				}
				if d.Name != "" {
					importNames[d.ImportPath] = d.Name
				}
			}
			for _, d := range deps {
				for orig, mapped := range d.ImportMap {
					if exp, ok := exportFiles[mapped]; ok {
						exportFiles[orig] = exp
					}
					if name, ok := importNames[mapped]; ok {
						importNames[orig] = name
					}
				}
			}
		}
	}

	// Record default (unaliased) import names using actual Go package names.
	for _, file := range astFiles {
		for _, imp := range file.Imports {
			if imp.Name != nil {
				continue
			}
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil || impPath == "" {
				continue
			}
			name := importNames[impPath]
			if name == "" {
				name = filepath.Base(impPath)
			}
			if aliasSet[name] == nil {
				aliasSet[name] = map[string]bool{}
			}
			aliasSet[name][impPath] = true
		}
	}
	for alias, paths := range aliasSet {
		list := make([]string, 0, len(paths))
		for p := range paths {
			list = append(list, p)
		}
		slices.Sort(list)
		lp.aliasToPaths[alias] = list
	}

	lookup := func(path string) (io.ReadCloser, error) {
		exp, ok := exportFiles[path]
		if !ok {
			return nil, fmt.Errorf("export data not found for %q", path)
		}
		return os.Open(exp)
	}
	imp := importer.ForCompiler(fset, "gc", lookup)

	var typeErrs []error
	conf := types.Config{
		Importer:         imp,
		IgnoreFuncBodies: true,
		Error: func(err error) {
			typeErrs = append(typeErrs, err)
		},
	}

	pkgPath := listPkg.ImportPath
	if pkgPath == "" {
		pkgPath = lp.pkgName
	}
	pkg, err := conf.Check(pkgPath, fset, astFiles, nil)
	if err != nil {
		if len(typeErrs) > 0 {
			var b strings.Builder
			hasUndefined := false
			for i, te := range typeErrs {
				if i > 0 {
					b.WriteByte('\n')
				}
				msg := te.Error()
				if strings.Contains(msg, "undefined:") {
					hasUndefined = true
				}
				b.WriteString(msg)
			}
			if hasUndefined {
				b.WriteString("\nhint: if a package-level variable references a generated template function, move the reference inside a function body or keep generated templates in a separate package")
			}
			return nil, fmt.Errorf("type-check target package %s:\n%s", lp.pkgName, b.String())
		}
		return nil, fmt.Errorf("type-check target package %s: %w", lp.pkgName, err)
	}
	lp.pkg = pkg
	for _, p := range pkg.Imports() {
		lp.importedPkgs[p.Path()] = p
	}

	if recvSpec != "" {
		if err := lp.parseReceiver(recvSpec); err != nil {
			return nil, err
		}
	}

	return lp, nil
}

func (lp *loadedPackage) parseReceiver(spec string) error {
	fields := strings.Fields(spec)
	if len(fields) != 2 {
		return fmt.Errorf("invalid -recv %q: expected \"name *Type\" (e.g. \"t *templates\")", spec)
	}
	name, typeStr := fields[0], fields[1]
	if !token.IsIdentifier(name) || token.IsKeyword(name) || name == "_" {
		return fmt.Errorf("invalid receiver variable name %q in -recv %q", name, spec)
	}
	typ, err := lp.resolveTypeExpr(typeStr)
	if err != nil {
		return fmt.Errorf("invalid receiver type in -recv %q: %w", spec, err)
	}
	base := types.Unalias(typ)
	if ptr, ok := base.(*types.Pointer); ok {
		base = types.Unalias(ptr.Elem())
	}
	named, ok := base.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() != lp.pkg {
		return fmt.Errorf("invalid receiver type in -recv %q: must be a defined type (or pointer to one) in package %s", spec, lp.pkgName)
	}
	if _, isPtr := named.Underlying().(*types.Pointer); isPtr {
		return fmt.Errorf("invalid receiver type in -recv %q: base type cannot be a pointer type", spec)
	}
	if _, isIface := named.Underlying().(*types.Interface); isIface {
		return fmt.Errorf("invalid receiver type in -recv %q: base type cannot be an interface type", spec)
	}
	lp.recvName = name
	lp.recvType = typ
	lp.recvTypeExpr = typeStr
	return nil
}

func (lp *loadedPackage) resolveTypeExpr(exprStr string) (types.Type, error) {
	expr, err := parser.ParseExpr(exprStr)
	if err != nil {
		return nil, fmt.Errorf("invalid Go type expression %q: %w", exprStr, err)
	}
	return lp.evalTypeAST(expr)
}

func (lp *loadedPackage) evalTypeAST(expr ast.Expr) (types.Type, error) {
	switch x := expr.(type) {
	case *ast.Ident:
		if obj := lp.pkg.Scope().Lookup(x.Name); obj != nil {
			tn, ok := obj.(*types.TypeName)
			if !ok {
				return nil, fmt.Errorf("%q is not a type", x.Name)
			}
			return tn.Type(), nil
		}
		if obj := types.Universe.Lookup(x.Name); obj != nil {
			tn, ok := obj.(*types.TypeName)
			if !ok {
				return nil, fmt.Errorf("%q is not a type", x.Name)
			}
			return tn.Type(), nil
		}
		return nil, fmt.Errorf("type %q not found in package %s", x.Name, lp.pkgName)

	case *ast.StarExpr:
		elem, err := lp.evalTypeAST(x.X)
		if err != nil {
			return nil, err
		}
		return types.NewPointer(elem), nil

	case *ast.ArrayType:
		elem, err := lp.evalTypeAST(x.Elt)
		if err != nil {
			return nil, err
		}
		if x.Len == nil {
			return types.NewSlice(elem), nil
		}
		lit, ok := x.Len.(*ast.BasicLit)
		if !ok || lit.Kind != token.INT {
			return nil, fmt.Errorf("unsupported array length in type expression")
		}
		n, err := strconv.ParseInt(lit.Value, 0, 64)
		if err != nil {
			return nil, err
		}
		return types.NewArray(elem, n), nil

	case *ast.MapType:
		k, err := lp.evalTypeAST(x.Key)
		if err != nil {
			return nil, err
		}
		v, err := lp.evalTypeAST(x.Value)
		if err != nil {
			return nil, err
		}
		return types.NewMap(k, v), nil

	case *ast.SelectorExpr:
		pkgIdent, ok := x.X.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("unsupported selector in type expression")
		}
		alias := pkgIdent.Name
		paths := lp.aliasToPaths[alias]
		if len(paths) == 0 {
			return nil, fmt.Errorf("package %q is not imported in package %s (import it or define a local type alias)", alias, lp.pkgName)
		}
		if len(paths) > 1 {
			return nil, fmt.Errorf("ambiguous package name %q in package %s (maps to %s); define a local alias like `type %sData = %s.%s` and use `@data *%sData`",
				alias, lp.pkgName, strings.Join(paths, ", "), x.Sel.Name, alias, x.Sel.Name, x.Sel.Name)
		}
		impPkg := lp.importedPkgs[paths[0]]
		if impPkg == nil {
			return nil, fmt.Errorf("imported package %q not loaded", paths[0])
		}
		obj := impPkg.Scope().Lookup(x.Sel.Name)
		if obj == nil {
			return nil, fmt.Errorf("type %s.%s not found", alias, x.Sel.Name)
		}
		if !obj.Exported() {
			return nil, fmt.Errorf("type %s.%s is not exported", alias, x.Sel.Name)
		}
		tn, ok := obj.(*types.TypeName)
		if !ok {
			return nil, fmt.Errorf("%s.%s is not a type", alias, x.Sel.Name)
		}
		return tn.Type(), nil

	default:
		return nil, fmt.Errorf("unsupported Go type expression %T", expr)
	}
}

func runGoListSingle(dir string, args []string) (*goListPkg, bool, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		errText := strings.TrimSpace(stderr.String())
		if strings.Contains(errText, "no Go files") {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, errText)
	}
	var pkg goListPkg
	if err := json.Unmarshal(stdout.Bytes(), &pkg); err != nil {
		return nil, false, fmt.Errorf("decode go list output: %w", err)
	}
	if pkg.Error != nil && pkg.Error.Err != "" {
		if strings.Contains(pkg.Error.Err, "no Go files") {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("go list: %s", pkg.Error.Err)
	}
	return &pkg, false, nil
}

func runGoListMulti(dir string, args []string) ([]goListPkg, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	var out []goListPkg
	dec := json.NewDecoder(&stdout)
	for {
		var pkg goListPkg
		if err := dec.Decode(&pkg); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("decode go list -deps output: %w", err)
		}
		out = append(out, pkg)
	}
	return out, nil
}
