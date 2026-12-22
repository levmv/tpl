package compiler

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"text/template/parse"
	"unicode/utf8"
)

// CallSite records where a template fragment is invoked.
type CallSite struct {
	File       string
	Line       int
	Col        int
	CallerName string
}

// Diagnostic represents a single compiler error located in a template source file.
type Diagnostic struct {
	File         string // project-relative or cleaned path
	Line         int    // 1-based line number
	Col          int    // 1-based column number
	SourceLine   string // full text of the source line
	CaretLen     int    // highlight width (>= 1)
	Message      string
	Hint         string
	TemplateName string
	CallSites    []CallSite
	CallChain    []CallSite // path from direct caller up to an entrypoint
}

func (d Diagnostic) Error() string {
	var b strings.Builder
	if d.File != "" && d.Line > 0 {
		if d.Col > 0 {
			fmt.Fprintf(&b, "%s:%d:%d: %s", d.File, d.Line, d.Col, d.Message)
		} else {
			fmt.Fprintf(&b, "%s:%d: %s", d.File, d.Line, d.Message)
		}
	} else if d.File != "" {
		fmt.Fprintf(&b, "%s: %s", d.File, d.Message)
	} else {
		b.WriteString(d.Message)
	}
	if d.SourceLine != "" && d.Col > 0 {
		trimmed := strings.TrimRight(d.SourceLine, "\r\n")
		b.WriteString("\n    ")
		b.WriteString(trimmed)
		b.WriteString("\n    ")
		col := 1
		for _, r := range trimmed {
			if col >= d.Col {
				break
			}
			if r == '\t' {
				b.WriteByte('\t')
			} else {
				b.WriteByte(' ')
			}
			col++
		}
		width := max(d.CaretLen, 1)
		b.WriteString(strings.Repeat("^", width))
	}
	if d.Hint != "" {
		b.WriteString("\n    hint: ")
		b.WriteString(d.Hint)
	}
	if len(d.CallSites) > 0 && d.TemplateName != "" {
		chain := d.CallChain
		if len(chain) == 0 {
			chain = d.CallSites[:1]
		}
		fmt.Fprintf(&b, "\n    template %q called from %s:%d", d.TemplateName, chain[0].File, chain[0].Line)
		if len(d.CallSites) > 1 {
			fmt.Fprintf(&b, " (and %d more)", len(d.CallSites)-1)
		}
		for _, hop := range chain[1:] {
			fmt.Fprintf(&b, " <- %s:%d", hop.File, hop.Line)
		}
	}
	return b.String()
}

// Diagnostics is a slice of compiler errors implementing error.
type Diagnostics []Diagnostic

func (ds Diagnostics) Error() string {
	if len(ds) == 0 {
		return ""
	}
	var b strings.Builder
	for i, d := range ds {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(d.Error())
	}
	return b.String()
}

type diagCollector struct {
	rootDir   string
	diags     []Diagnostic
	seen      map[diagKey]bool
	hasPosMap bool
	posBase   parse.Pos
	posSub    parse.Pos
}

type diagKey struct {
	file    string
	line    int
	col     int
	message string
}

func newDiagCollector(rootDir string) *diagCollector {
	return &diagCollector{
		rootDir: rootDir,
		seen:    make(map[diagKey]bool),
	}
}

func (c *diagCollector) relPath(path string) string {
	if c.rootDir != "" && path != "" {
		if rel, err := filepath.Rel(c.rootDir, path); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}

func (c *diagCollector) add(tpl *templateDef, pos parse.Pos, caretLen int, msg, hint string) {
	if c.hasPosMap {
		if pos >= c.posSub {
			pos = c.posBase + (pos - c.posSub)
		} else {
			pos = c.posBase
		}
	}
	var file, srcLine string
	var line, col int
	tplName := ""
	if tpl != nil {
		file = c.relPath(tpl.File)
		tplName = tpl.Name
		line, col, srcLine = posToLineCol(tpl.Source, int(pos))
	}
	key := diagKey{file: file, line: line, col: col, message: msg}
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.diags = append(c.diags, Diagnostic{
		File:         file,
		Line:         line,
		Col:          col,
		SourceLine:   srcLine,
		CaretLen:     caretLen,
		Message:      msg,
		Hint:         hint,
		TemplateName: tplName,
	})
}

func (c *diagCollector) addFile(path string, src string, pos parse.Pos, msg, hint string) {
	file := c.relPath(path)
	line, col, srcLine := posToLineCol(src, int(pos))
	key := diagKey{file: file, line: line, col: col, message: msg}
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.diags = append(c.diags, Diagnostic{
		File:       file,
		Line:       line,
		Col:        col,
		SourceLine: srcLine,
		CaretLen:   1,
		Message:    msg,
		Hint:       hint,
	})
}

func (c *diagCollector) attachCallSites(sites map[string][]CallSite, isEntry map[string]bool) {
	for i := range c.diags {
		name := c.diags[i].TemplateName
		if name == "" {
			continue
		}
		if cs := sites[name]; len(cs) > 0 {
			c.diags[i].CallSites = cs
			c.diags[i].CallChain = buildCallChain(name, sites, isEntry)
		}
	}
}

func buildCallChain(tplName string, sites map[string][]CallSite, isEntry map[string]bool) []CallSite {
	visited := map[string]bool{tplName: true}
	var chain []CallSite
	cur := tplName
	for {
		cs := sites[cur]
		if len(cs) == 0 {
			break
		}
		var picked *CallSite
		for i := range cs {
			if !visited[cs[i].CallerName] {
				picked = &cs[i]
				break
			}
		}
		if picked == nil {
			if len(chain) == 0 {
				chain = append(chain, cs[0])
			}
			break
		}
		chain = append(chain, *picked)
		visited[picked.CallerName] = true
		if isEntry[picked.CallerName] {
			break
		}
		cur = picked.CallerName
	}
	return chain
}

func (c *diagCollector) sorted() Diagnostics {
	out := slices.Clone(c.diags)
	slices.SortFunc(out, func(a, b Diagnostic) int {
		if cmp := strings.Compare(a.File, b.File); cmp != 0 {
			return cmp
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		if a.Col != b.Col {
			return a.Col - b.Col
		}
		return strings.Compare(a.Message, b.Message)
	})
	return out
}

func posToLineCol(src string, offset int) (line, col int, lineText string) {
	if src == "" {
		return 0, 0, ""
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(src) {
		offset = len(src)
	}
	line = 1
	lineStart := 0
	for i := 0; i < offset; i++ {
		if src[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	col = utf8.RuneCountInString(src[lineStart:offset]) + 1
	lineEnd := strings.IndexByte(src[lineStart:], '\n')
	if lineEnd < 0 {
		lineText = src[lineStart:]
	} else {
		lineText = src[lineStart : lineStart+lineEnd]
	}
	return line, col, lineText
}
