package compiler

import (
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"
	"unicode"
	"unicode/utf8"
)

type templateMode uint8

const (
	modeHTML templateMode = iota
	modeText
)

func (m templateMode) String() string {
	if m == modeText {
		return "text"
	}
	return "html"
}

type templateInput struct {
	Path string
	Mode templateMode
}

type templateDef struct {
	Name       string       // template lookup name (e.g. "article_body" or "item.html")
	Mode       templateMode // HTML (with HTML5 context escaping) or plain text
	File       string       // absolute path to source file
	Source     string       // full file source (for line/col diagnostics)
	Root       *parse.ListNode
	IsFileRoot bool   // true for top-level page file (not {{define}})
	HasDataDir bool   // explicit {{/* @data ... */}}
	DataExpr   string // raw expression after @data (or "none")
	DataPos    parse.Pos
	FuncDir    string // explicit {{/* @func ... */}}
	FuncPos    parse.Pos
	GoFuncName string // generated Go function/method name
	IsEntry    bool   // exported entrypoint (has @data or non-empty page file)
}

func resolveTemplateInputs(workDir string, htmlInputs, textInputs []string) ([]templateInput, error) {
	if len(htmlInputs) == 0 && len(textInputs) == 0 {
		// Default: ./templates if it exists, otherwise *.html and *.tmpl in workDir.
		defaultDir := filepath.Join(workDir, "templates")
		if info, err := os.Stat(defaultDir); err == nil && info.IsDir() {
			htmlInputs = []string{defaultDir}
		} else {
			htmlInputs = []string{workDir}
		}
	}

	seen := map[string]templateMode{}
	var files []templateInput
	addFile := func(path string, mode templateMode) error {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if prevMode, exists := seen[abs]; exists {
			if prevMode != mode {
				return fmt.Errorf("template file %q is matched by both -templates (HTML) and -text", abs)
			}
			return nil
		}
		seen[abs] = mode
		files = append(files, templateInput{Path: abs, Mode: mode})
		return nil
	}

	resolveGroup := func(inputs []string, mode templateMode) error {
		for _, raw := range inputs {
			pattern := raw
			if !filepath.IsAbs(pattern) {
				pattern = filepath.Join(workDir, pattern)
			}
			clean := filepath.Clean(pattern)
			info, err := os.Stat(clean)
			if err == nil {
				if info.IsDir() {
					entries, readErr := os.ReadDir(clean)
					if readErr != nil {
						return readErr
					}
					matched := 0
					for _, e := range entries {
						if e.IsDir() {
							continue
						}
						ext := strings.ToLower(filepath.Ext(e.Name()))
						if !matchesDirExt(ext, mode) {
							continue
						}
						if err := addFile(filepath.Join(clean, e.Name()), mode); err != nil {
							return err
						}
						matched++
					}
					if matched == 0 {
						if mode == modeText {
							return fmt.Errorf("no .txt, .tmpl, or .xml text templates found in %q", raw)
						}
						return fmt.Errorf("no .html or .tmpl templates found in %q", raw)
					}
					continue
				}
				if err := addFile(clean, mode); err != nil {
					return err
				}
				continue
			}
			if !os.IsNotExist(err) {
				return err
			}

			matches, globErr := filepath.Glob(clean)
			if globErr != nil {
				return fmt.Errorf("invalid template glob %q: %w", raw, globErr)
			}
			if len(matches) == 0 {
				return fmt.Errorf("no templates matched %q", raw)
			}
			slices.Sort(matches)
			for _, m := range matches {
				if err := addFile(m, mode); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := resolveGroup(htmlInputs, modeHTML); err != nil {
		return nil, err
	}
	if err := resolveGroup(textInputs, modeText); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no template files found")
	}
	slices.SortFunc(files, func(a, b templateInput) int {
		return strings.Compare(a.Path, b.Path)
	})
	return files, nil
}

func matchesDirExt(ext string, mode templateMode) bool {
	if mode == modeText {
		return ext == ".txt" || ext == ".tmpl" || ext == ".xml"
	}
	return ext == ".html" || ext == ".tmpl"
}

func parseTemplateFiles(files []templateInput, diags *diagCollector) (map[string]*templateDef, []*templateDef) {
	byName := map[string]*templateDef{}
	var order []*templateDef

	for _, in := range files {
		path := in.Path
		raw, err := os.ReadFile(path)
		if err != nil {
			diags.addFile(path, "", 0, fmt.Sprintf("read template: %v", err), "")
			continue
		}
		src := string(raw)
		baseName := filepath.Base(path)

		treeSet := map[string]*parse.Tree{}
		rootName := "\x00root:" + baseName
		rootTree := parse.New(rootName)
		rootTree.Mode = parse.ParseComments | parse.SkipFuncCheck
		if _, err := rootTree.Parse(src, "", "", treeSet); err != nil {
			line, msg := parseTemplateError(err, rootName, baseName)
			pos := parse.Pos(lineStartOffset(src, line))
			diags.addFile(path, src, pos, msg, "")
			continue
		}

		// Collect defined templates in deterministic order, skipping only the
		// file root tree itself so {{define "<baseName>"}} is preserved.
		var defNames []string
		for name, t := range treeSet {
			if t == rootTree {
				continue
			}
			defNames = append(defNames, name)
		}
		slices.Sort(defNames)

		for _, name := range defNames {
			t := treeSet[name]
			def := &templateDef{
				Name:   name,
				Mode:   in.Mode,
				File:   path,
				Source: src,
				Root:   t.Root,
			}
			extractDirectives(def, diags)
			if def.HasDataDir {
				def.IsEntry = true
				if def.FuncDir != "" {
					def.GoFuncName = def.FuncDir
				} else {
					def.GoFuncName = exportedName(name)
					validateDerivedFuncName(def, diags)
				}
			} else {
				if def.FuncDir != "" {
					diags.add(def, def.FuncPos, 5, "@func directive requires @data directive", "add {{/* @data *YourType */}} or remove @func")
				}
				def.GoFuncName = "render" + exportedName(name)
				validateDerivedFuncName(def, diags)
			}
			if prev, exists := byName[name]; exists {
				diags.add(def, def.Root.Position(), 1,
					fmt.Sprintf("duplicate template definition %q (already defined in %s)", name, diags.relPath(prev.File)),
					"rename one of the templates or narrow -templates inputs")
				continue
			}
			byName[name] = def
			order = append(order, def)
		}

		// Inspect file root tree (outside {{define}} blocks).
		rootDef := &templateDef{
			Name:       baseName,
			Mode:       in.Mode,
			File:       path,
			Source:     src,
			Root:       rootTree.Root,
			IsFileRoot: true,
		}
		extractDirectives(rootDef, diags)

		isPartialOnlyFile := strings.HasPrefix(baseName, "_")
		isEmptyRoot := parse.IsEmptyTree(rootTree.Root)
		if isEmptyRoot && !rootDef.HasDataDir && rootDef.FuncDir == "" {
			continue
		}
		if isPartialOnlyFile && !rootDef.HasDataDir {
			if !isEmptyRoot {
				diags.add(rootDef, rootDef.Root.Position(), 1,
					fmt.Sprintf("partial file %q has top-level content outside {{define}}", baseName),
					"wrap the content in {{define \"...\"}} or remove the leading '_' from the filename")
			}
			continue
		}

		rootDef.IsEntry = true
		if rootDef.FuncDir != "" {
			rootDef.GoFuncName = rootDef.FuncDir
		} else {
			rootDef.GoFuncName = exportedName(baseName)
			validateDerivedFuncName(rootDef, diags)
		}
		if prev, exists := byName[baseName]; exists {
			diags.add(rootDef, rootDef.Root.Position(), 1,
				fmt.Sprintf("duplicate page template %q (already defined in %s)", baseName, diags.relPath(prev.File)),
				"rename one of the files or narrow -templates inputs")
			continue
		}
		byName[baseName] = rootDef
		order = append(order, rootDef)
	}

	// Detect Go function name collisions among entrypoints.
	entryFuncs := map[string]*templateDef{}
	for _, def := range order {
		if !def.IsEntry {
			continue
		}
		if prev, exists := entryFuncs[def.GoFuncName]; exists {
			diags.add(def, def.Root.Position(), 1,
				fmt.Sprintf("generated function name %q conflicts with template %q in %s", def.GoFuncName, prev.Name, diags.relPath(prev.File)),
				"use {{/* @func UniqueName */}} to disambiguate")
			continue
		}
		entryFuncs[def.GoFuncName] = def
	}

	return byName, order
}

// extractDirectives scans leading comment nodes (skipping whitespace text nodes
// without removing them from the AST) for @data and @func directives.
func extractDirectives(def *templateDef, diags *diagCollector) {
	if def.Root == nil {
		return
	}
	for _, node := range def.Root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
			if strings.TrimSpace(string(n.Text)) != "" {
				return
			}
		case *parse.CommentNode:
			body := strings.TrimSpace(n.Text)
			body = strings.TrimPrefix(body, "/*")
			body = strings.TrimSuffix(body, "*/")
			for line := range strings.SplitSeq(body, "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "@") {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) == 0 {
					continue
				}
				dir := fields[0]
				rest := strings.TrimSpace(strings.TrimPrefix(line, dir))
				switch dir {
				case "@data":
					if rest == "" {
						diags.add(def, n.Position(), 5, "@data directive requires a Go type or \"none\"", "example: {{/* @data *PageView */}}")
						continue
					}
					if def.HasDataDir {
						diags.add(def, n.Position(), 5, "duplicate @data directive", "keep a single @data directive per template")
						continue
					}
					def.HasDataDir = true
					def.DataExpr = rest
					def.DataPos = n.Position()
				case "@func":
					if rest == "" || len(fields) != 2 || !token.IsIdentifier(fields[1]) || token.IsKeyword(fields[1]) || fields[1] == "_" {
						diags.add(def, n.Position(), 5, "@func directive requires a single valid Go identifier", "example: {{/* @func RenderItem */}}")
						continue
					}
					if def.FuncDir != "" {
						diags.add(def, n.Position(), 5, "duplicate @func directive", "keep a single @func directive per template")
						continue
					}
					def.FuncDir = fields[1]
					def.FuncPos = n.Position()
				default:
					diags.add(def, n.Position(), len(dir), fmt.Sprintf("unknown directive %q", dir), "supported directives are @data and @func")
				}
			}
		default:
			return
		}
	}
}

func validateDerivedFuncName(def *templateDef, diags *diagCollector) {
	if token.IsIdentifier(def.GoFuncName) && !token.IsKeyword(def.GoFuncName) && def.GoFuncName != "_" {
		return
	}
	diags.add(def, def.Root.Position(), 1,
		fmt.Sprintf("cannot derive valid Go identifier %q from template name %q", def.GoFuncName, def.Name),
		fmt.Sprintf("add {{/* @func Page%s */}} to choose a valid Go identifier", def.GoFuncName))
}

func exportedName(name string) string {
	base := filepath.Base(name)
	ext := strings.ToLower(filepath.Ext(base))
	if ext == ".html" || ext == ".tmpl" || ext == ".txt" || ext == ".xml" {
		base = strings.TrimSuffix(base, filepath.Ext(base))
	}
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(part)
		b.WriteRune(unicode.ToUpper(r))
		if size < len(part) {
			b.WriteString(part[size:])
		}
	}
	if b.Len() == 0 {
		return "Template"
	}
	return b.String()
}

func parseTemplateError(err error, rootName, baseName string) (line int, msg string) {
	raw := strings.ReplaceAll(err.Error(), rootName, baseName)
	const prefix = "template: "
	if rest, ok := strings.CutPrefix(raw, prefix); ok {
		afterName := ""
		if s, ok := strings.CutPrefix(rest, baseName+":"); ok {
			afterName = s
		} else if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			afterName = rest[idx+1:]
		}
		if colon := strings.IndexByte(afterName, ':'); colon > 0 {
			if n, convErr := strconv.Atoi(afterName[:colon]); convErr == nil && n > 0 {
				detail := strings.TrimSpace(afterName[colon+1:])
				if detail != "" {
					return n, "parse template: " + detail
				}
				return n, "parse template: " + raw
			}
		}
	}
	return 0, "parse template: " + raw
}

func lineStartOffset(src string, line int) int {
	if line <= 1 || src == "" {
		return 0
	}
	cur := 1
	lastStart := 0
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			cur++
			if i+1 < len(src) {
				lastStart = i + 1
			}
			if cur == line {
				if i+1 < len(src) {
					return i + 1
				}
				return lastStart
			}
		}
	}
	return lastStart
}
