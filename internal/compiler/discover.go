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
	Name         string       // template lookup name (e.g. "article_body" or "item.html")
	Mode         templateMode // HTML (with HTML5 context escaping) or plain text
	File         string       // absolute path to source file
	Source       string       // full file source (for line/col diagnostics)
	Root         *parse.ListNode
	IsFileRoot   bool   // true for top-level page file (not {{define}})
	HasDataDir   bool   // explicit {{/* @data ... */}}
	DataExpr     string // raw expression after @data (or "none")
	DataPos      parse.Pos
	FuncDir      string // explicit {{/* @func ... */}}
	FuncPos      parse.Pos
	LayoutName   string // explicit {{/* @layout <name> [arg] */}}
	LayoutArg    string // optional Go template pipeline expr after layout name
	LayoutPos    parse.Pos
	LayoutArgPos parse.Pos
	HasContent   bool // template contains {{/* @content */}} (layout template)
	ContentNode  *parse.CommentNode
	ContentPos   parse.Pos
	GoFuncName   string // generated Go function/method name
	IsEntry      bool   // exported entrypoint (has @data or non-empty page file)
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
			if def.HasContent {
				if def.FuncDir != "" {
					diags.add(def, def.FuncPos, 5, "@func directive cannot be used on a layout template", "remove @func from the layout")
				}
				if def.LayoutName != "" {
					diags.add(def, def.LayoutPos, 7, "layout template cannot itself use @layout", "compose shared blocks via {{template}} inside the layout")
				}
				def.GoFuncName = "render" + exportedName(name)
				validateDerivedFuncName(def, diags)
			} else if def.HasDataDir {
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
				if def.LayoutName != "" {
					diags.add(def, def.LayoutPos, 7, "@layout directive requires @data directive", "add {{/* @data *YourType */}} or remove @layout")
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
		if isEmptyRoot && !rootDef.HasDataDir && rootDef.FuncDir == "" && rootDef.LayoutName == "" && !rootDef.HasContent {
			continue
		}
		if rootDef.HasContent {
			if rootDef.FuncDir != "" {
				diags.add(rootDef, rootDef.FuncPos, 5, "@func directive cannot be used on a layout template", "remove @func from the layout")
			}
			if rootDef.LayoutName != "" {
				diags.add(rootDef, rootDef.LayoutPos, 7, "layout template cannot itself use @layout", "compose shared blocks via {{template}} inside the layout")
			}
			rootDef.GoFuncName = "render" + exportedName(baseName)
			validateDerivedFuncName(rootDef, diags)
			if prev, exists := byName[baseName]; exists {
				diags.add(rootDef, rootDef.Root.Position(), 1,
					fmt.Sprintf("duplicate template definition %q (already defined in %s)", baseName, diags.relPath(prev.File)),
					"rename one of the files or narrow -templates inputs")
				continue
			}
			byName[baseName] = rootDef
			order = append(order, rootDef)
			continue
		}
		if isPartialOnlyFile && !rootDef.HasDataDir {
			if !isEmptyRoot || rootDef.LayoutName != "" || rootDef.FuncDir != "" {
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

// extractDirectives scans leading comment nodes for @data, @func, and @layout
// directives, then walks the entire template AST for @content markers and any
// misplaced or unknown @-directives.
func extractDirectives(def *templateDef, diags *diagCollector) {
	if def.Root == nil {
		return
	}
	leadingComments := map[*parse.CommentNode]bool{}
leadingLoop:
	for _, node := range def.Root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
			if strings.TrimSpace(string(n.Text)) != "" {
				break leadingLoop
			}
		case *parse.CommentNode:
			if commentContainsDirective(n.Text, "@content") {
				// @content marks the start of layout body; stop leading-directive scan.
				break leadingLoop
			}
			leadingComments[n] = true
			lines := commentLines(n)
			allDirectiveLines := len(lines) > 0
			hasKnownDirective := false
			for _, ln := range lines {
				if !strings.HasPrefix(ln.text, "@") {
					allDirectiveLines = false
					continue
				}
				if fields := strings.Fields(ln.text); len(fields) > 0 {
					switch fields[0] {
					case "@data", "@func", "@layout":
						hasKnownDirective = true
					}
				}
			}
			for _, ln := range lines {
				if !strings.HasPrefix(ln.text, "@") {
					continue
				}
				fields := strings.Fields(ln.text)
				if len(fields) == 0 {
					continue
				}
				dir := fields[0]
				afterDir := ln.text[len(dir):]
				trimmedAfterDir := strings.TrimLeftFunc(afterDir, unicode.IsSpace)
				restPos := ln.pos + parse.Pos(len(dir)+len(afterDir)-len(trimmedAfterDir))
				rest := strings.TrimSpace(trimmedAfterDir)
				switch dir {
				case "@data":
					if rest == "" {
						diags.add(def, ln.pos, 5, "@data directive requires a Go type or \"none\"", "example: {{/* @data *PageView */}}")
						continue
					}
					if def.HasDataDir {
						diags.add(def, ln.pos, 5, "duplicate @data directive", "keep a single @data directive per template")
						continue
					}
					def.HasDataDir = true
					def.DataExpr = rest
					def.DataPos = restPos
				case "@func":
					if rest == "" || len(fields) != 2 || !token.IsIdentifier(fields[1]) || token.IsKeyword(fields[1]) || fields[1] == "_" {
						diags.add(def, ln.pos, 5, "@func directive requires a single valid Go identifier", "example: {{/* @func RenderItem */}}")
						continue
					}
					if def.FuncDir != "" {
						diags.add(def, ln.pos, 5, "duplicate @func directive", "keep a single @func directive per template")
						continue
					}
					def.FuncDir = fields[1]
					def.FuncPos = ln.pos
				case "@layout":
					layoutName, layoutArg, argOffset, ok := parseLayoutDirective(rest)
					if !ok {
						diags.add(def, ln.pos, 7, "@layout directive requires a layout template name", "example: {{/* @layout base .BaseData */}}")
						continue
					}
					if def.LayoutName != "" {
						diags.add(def, ln.pos, 7, "duplicate @layout directive", "keep a single @layout directive per template")
						continue
					}
					def.LayoutName = layoutName
					def.LayoutArg = layoutArg
					def.LayoutPos = ln.pos
					if layoutArg != "" {
						def.LayoutArgPos = restPos + parse.Pos(argOffset)
					} else {
						def.LayoutArgPos = ln.pos
					}
				default:
					if (allDirectiveLines || hasKnownDirective) && !strings.ContainsAny(ln.text, "{};") {
						diags.add(def, ln.pos, len(dir), fmt.Sprintf("unknown directive %q", dir), "supported directives are @data, @func, @layout, and @content")
					}
				}
			}
		default:
			break leadingLoop
		}
	}

	scanBodyDirectives(def, def.Root, false, leadingComments, diags)
}

func scanBodyDirectives(def *templateDef, list *parse.ListNode, inRange bool, leadingComments map[*parse.CommentNode]bool, diags *diagCollector) {
	if list == nil {
		return
	}
	for _, node := range list.Nodes {
		switch n := node.(type) {
		case *parse.CommentNode:
			if leadingComments[n] {
				continue
			}
			lines := commentLines(n)
			for _, ln := range lines {
				if !strings.HasPrefix(ln.text, "@") {
					continue
				}
				fields := strings.Fields(ln.text)
				if len(fields) == 0 {
					continue
				}
				dir := fields[0]
				switch dir {
				case "@content":
					if len(fields) != 1 || len(lines) > 1 {
						diags.add(def, ln.pos, 8, "@content directive takes no arguments and must be in its own comment", "write {{/* @content */}}")
						def.HasContent = true
						continue
					}
					if inRange {
						diags.add(def, ln.pos, 8, "@content cannot be used inside range", "move {{/* @content */}} outside range (allowed at top level or inside if/with)")
						def.HasContent = true
						continue
					}
					if def.HasContent {
						diags.add(def, ln.pos, 8, "duplicate @content marker in layout", "keep a single {{/* @content */}} marker per layout")
						continue
					}
					def.HasContent = true
					def.ContentNode = n
					def.ContentPos = ln.pos
				case "@data", "@func", "@layout":
					diags.add(def, ln.pos, len(dir),
						fmt.Sprintf("%s directive must appear at the top of the template", dir),
						"move the directive before any markup or template actions")
				default:
					if len(lines) == 1 && len(fields) == 1 {
						diags.add(def, ln.pos, len(dir),
							fmt.Sprintf("unknown directive %q", dir),
							"supported directives are @data, @func, @layout, and @content")
					}
				}
			}
		case *parse.IfNode:
			scanBodyDirectives(def, n.List, inRange, leadingComments, diags)
			scanBodyDirectives(def, n.ElseList, inRange, leadingComments, diags)
		case *parse.WithNode:
			scanBodyDirectives(def, n.List, inRange, leadingComments, diags)
			scanBodyDirectives(def, n.ElseList, inRange, leadingComments, diags)
		case *parse.RangeNode:
			scanBodyDirectives(def, n.List, true, leadingComments, diags)
			scanBodyDirectives(def, n.ElseList, true, leadingComments, diags)
		}
	}
}

type commentLine struct {
	text string
	pos  parse.Pos
}

func commentLines(n *parse.CommentNode) []commentLine {
	raw := n.Text
	bodyStart := 0
	if idx := strings.Index(raw, "/*"); idx >= 0 {
		bodyStart = idx + 2
	}
	bodyEnd := len(raw)
	if idx := strings.LastIndex(raw[bodyStart:], "*/"); idx >= 0 {
		bodyEnd = bodyStart + idx
	}
	var out []commentLine
	for i := bodyStart; i < bodyEnd; {
		nl := strings.IndexByte(raw[i:bodyEnd], '\n')
		segEnd := bodyEnd
		if nl >= 0 {
			segEnd = i + nl
		}
		seg := raw[i:segEnd]
		trimmedLeft := strings.TrimLeftFunc(seg, unicode.IsSpace)
		leadWS := len(seg) - len(trimmedLeft)
		trimmed := strings.TrimSpace(trimmedLeft)
		if trimmed != "" {
			out = append(out, commentLine{
				text: trimmed,
				pos:  n.Position() + parse.Pos(i+leadWS),
			})
		}
		if nl < 0 {
			break
		}
		i = segEnd + 1
	}
	return out
}

func unwrapComment(text string) string {
	body := strings.TrimSpace(text)
	body = strings.TrimPrefix(body, "/*")
	body = strings.TrimSuffix(body, "*/")
	return body
}

func commentContainsDirective(text, target string) bool {
	for line := range strings.SplitSeq(unwrapComment(text), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) > 0 && fields[0] == target {
			return true
		}
	}
	return false
}

func parseLayoutDirective(rest string) (name, arg string, argOffset int, ok bool) {
	if rest == "" {
		return "", "", 0, false
	}
	if rest[0] == '"' {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", "", 0, false
		}
		unquoted, err := strconv.Unquote(quoted)
		if err != nil || unquoted == "" {
			return "", "", 0, false
		}
		after := rest[len(quoted):]
		if after == "" {
			return unquoted, "", 0, true
		}
		r, _ := utf8.DecodeRuneInString(after)
		if !unicode.IsSpace(r) {
			return "", "", 0, false
		}
		trimmedAfter := strings.TrimLeftFunc(after, unicode.IsSpace)
		ws := len(after) - len(trimmedAfter)
		arg = strings.TrimSpace(trimmedAfter)
		if arg == "" {
			return unquoted, "", 0, true
		}
		return unquoted, arg, len(quoted) + ws, true
	}
	idx := strings.IndexFunc(rest, unicode.IsSpace)
	if idx < 0 {
		return rest, "", 0, true
	}
	after := rest[idx:]
	trimmedAfter := strings.TrimLeftFunc(after, unicode.IsSpace)
	ws := len(after) - len(trimmedAfter)
	arg = strings.TrimSpace(trimmedAfter)
	if arg == "" {
		return rest[:idx], "", 0, true
	}
	return rest[:idx], arg, idx + ws, true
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
