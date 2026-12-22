package compiler

import (
	"bytes"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"

	"github.com/levmv/tpl/internal/htmlctx"
)

type compiledFunc struct {
	def       *templateDef
	paramType types.Type // nil for @data none / no-arg partial
	isLayout  bool       // true for layout templates taking an extra body func()
	body      string     // formatted indented body statements
}

type partialBinding struct {
	paramType   types.Type // locked parameter type (nil if no-arg)
	hasParam    bool
	firstSite   CallSite
	fromDataDir bool
	invalid     bool // explicit @data failed to resolve; suppress cascade errors
}

type checker struct {
	lp            *loadedPackage
	runtimeImport string
	byName        map[string]*templateDef
	order         []*templateDef
	diags         *diagCollector

	bindings      map[string]*partialBinding // locked type for every reachable template
	callSites     map[string][]CallSite      // all recorded call sites per template name
	cyclicLayouts map[string]bool            // templates whose @layout edge closes a cycle
	queue         []*templateDef
	enqueued      map[string]bool
	compiled      map[string]*compiledFunc

	// External packages referenced in generated function signatures.
	extImports   map[string]string // importPath -> local alias
	usedAlias    map[string]string // local alias -> importPath
	genFuncNames map[string]bool   // all generated template func names (when no -recv)

	runtimeAlias string
	writerVar    string
	rootVar      string
	bodyVar      string
}

func newChecker(lp *loadedPackage, runtimeImport string, byName map[string]*templateDef, order []*templateDef, diags *diagCollector) *checker {
	pkgAvoid := map[string]bool{}
	if lp.recvName != "" {
		pkgAvoid[lp.recvName] = true
	}
	for _, name := range lp.pkg.Scope().Names() {
		pkgAvoid[name] = true
	}
	genFuncNames := map[string]bool{}
	if lp.recvName == "" {
		for _, def := range order {
			if def.GoFuncName != "" {
				genFuncNames[def.GoFuncName] = true
				pkgAvoid[def.GoFuncName] = true
			}
		}
	}
	runtimeAlias := pickParamName("tpl", pkgAvoid)

	paramAvoid := maps.Clone(pkgAvoid)
	for alias := range lp.aliasToPaths {
		paramAvoid[alias] = true
	}
	writerVar := pickParamName("tw", paramAvoid)
	rootVar := pickParamName("p", paramAvoid)
	bodyVar := pickParamName("body", paramAvoid)
	return &checker{
		lp:            lp,
		runtimeImport: runtimeImport,
		byName:        byName,
		order:         order,
		diags:         diags,
		bindings:      make(map[string]*partialBinding),
		callSites:     make(map[string][]CallSite),
		cyclicLayouts: make(map[string]bool),
		enqueued:      make(map[string]bool),
		compiled:      make(map[string]*compiledFunc),
		extImports:    make(map[string]string),
		usedAlias:     map[string]string{runtimeAlias: runtimeImport},
		genFuncNames:  genFuncNames,
		runtimeAlias:  runtimeAlias,
		writerVar:     writerVar,
		rootVar:       rootVar,
		bodyVar:       bodyVar,
	}
}

func pickParamName(base string, avoid map[string]bool) string {
	if !avoid[base] {
		avoid[base] = true
		return base
	}
	cand := "_" + base
	if !avoid[cand] {
		avoid[cand] = true
		return cand
	}
	for i := 1; ; i++ {
		cand = fmt.Sprintf("_%s%d", base, i)
		if !avoid[cand] {
			avoid[cand] = true
			return cand
		}
	}
}

func (c *checker) run() []*compiledFunc {
	// Step 1: resolve and lock all entrypoint @data types (and explicit @data
	// on layout templates) and enqueue entrypoints.
	entryCount := 0
	for _, def := range c.order {
		if def.HasContent {
			if def.HasDataDir {
				paramType, hasParam, ok := c.resolveEntryDataType(def)
				if !ok {
					c.bindings[def.Name] = &partialBinding{
						fromDataDir: true,
						invalid:     true,
					}
					continue
				}
				c.bindings[def.Name] = &partialBinding{
					paramType:   paramType,
					hasParam:    hasParam,
					fromDataDir: true,
				}
			}
			continue
		}
		if !def.IsEntry {
			continue
		}
		entryCount++
		c.checkGoNameCollision(def)
		paramType, hasParam, ok := c.resolveEntryDataType(def)
		if !ok {
			continue
		}
		c.bindings[def.Name] = &partialBinding{
			paramType:   paramType,
			hasParam:    hasParam,
			fromDataDir: true,
		}
		c.enqueue(def)
	}
	c.checkLayoutCycles()

	if entryCount == 0 && len(c.diags.diags) == 0 {
		c.diags.add(nil, 0, 1, "no entrypoint templates found", "add {{/* @data *YourType */}} to {{define}} blocks or provide a page template file")
		return nil
	}

	// Step 2: drain worklist; each reachable template is checked and lowered ONCE.
	for len(c.queue) > 0 {
		def := c.queue[0]
		c.queue = c.queue[1:]
		if !def.IsEntry {
			c.checkGoNameCollision(def)
		}
		c.checkTemplate(def)
	}

	// Check Go function name collisions across ALL reachable templates (including
	// internal partials like {{define "item_card"}} vs {{define "item-card"}}).
	seenGoFuncs := map[string]*templateDef{}
	var compiledList []*compiledFunc
	for _, cf := range c.compiled {
		compiledList = append(compiledList, cf)
	}
	slices.SortFunc(compiledList, func(a, b *compiledFunc) int {
		if a.def.IsEntry != b.def.IsEntry {
			if a.def.IsEntry {
				return -1
			}
			return 1
		}
		if cmp := strings.Compare(a.def.GoFuncName, b.def.GoFuncName); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.def.Name, b.def.Name)
	})
	for _, cf := range compiledList {
		if prev, exists := seenGoFuncs[cf.def.GoFuncName]; exists {
			var hint string
			if cf.def.HasContent || prev.HasContent {
				hint = "rename one of the templates and update its @layout references"
			} else if cf.def.IsEntry || prev.IsEntry {
				hint = "rename one of the templates or use {{/* @func UniqueName */}}"
			} else {
				hint = "rename one of the templates"
			}
			c.diags.add(cf.def, cf.def.Root.Position(), 1,
				fmt.Sprintf("generated function name %q conflicts with template %q in %s", cf.def.GoFuncName, prev.Name, c.diags.relPath(prev.File)),
				hint)
			continue
		}
		seenGoFuncs[cf.def.GoFuncName] = cf.def
	}

	// Attach call sites (and call chains up to entrypoints) to errors inside partials.
	isEntry := make(map[string]bool, len(c.byName))
	for name, def := range c.byName {
		if def.IsEntry {
			isEntry[name] = true
		}
	}
	c.diags.attachCallSites(c.callSites, isEntry)

	return compiledList
}

func (c *checker) checkGoNameCollision(def *templateDef) {
	if c.lp.recvType != nil {
		if _, ok := types.LookupSelection(c.lp.recvType, true, c.lp.pkg, def.GoFuncName); ok {
			hint := fmt.Sprintf("use {{/* @func Render%s */}} to choose another name", def.GoFuncName)
			if def.HasContent {
				hint = fmt.Sprintf("rename layout %q (and update @layout references) or rename %s", def.Name, def.GoFuncName)
			} else if !def.IsEntry {
				hint = fmt.Sprintf("rename template %q or rename %s", def.Name, def.GoFuncName)
			}
			c.diags.add(def, def.Root.Position(), 1,
				fmt.Sprintf("generated method %q conflicts with existing member on %s", def.GoFuncName, c.displayType(c.lp.recvType)),
				hint)
		}
		return
	}
	if def.GoFuncName == "init" {
		c.diags.add(def, def.Root.Position(), 1,
			`generated function name "init" is reserved in Go`,
			"use {{/* @func RenderInit */}} to choose another name")
		return
	}
	if def.GoFuncName == "main" && c.lp.pkgName == "main" {
		c.diags.add(def, def.Root.Position(), 1,
			`generated function name "main" is reserved in package main`,
			"use {{/* @func RenderMain */}} to choose another name")
		return
	}
	if types.Universe.Lookup(def.GoFuncName) != nil {
		c.diags.add(def, def.Root.Position(), 1,
			fmt.Sprintf("generated function name %q conflicts with predeclared Go identifier", def.GoFuncName),
			"use {{/* @func CustomName */}} with an exported name instead")
		return
	}
	if obj := c.lp.pkg.Scope().Lookup(def.GoFuncName); obj != nil {
		hint := fmt.Sprintf("rename the declaration (e.g. %sData) or add {{/* @func Render%s */}}", def.GoFuncName, def.GoFuncName)
		if def.HasContent {
			hint = fmt.Sprintf("rename layout %q (and update @layout references) or rename %s", def.Name, def.GoFuncName)
		} else if !def.IsEntry {
			hint = fmt.Sprintf("rename template %q or rename %s", def.Name, def.GoFuncName)
		}
		c.diags.add(def, def.Root.Position(), 1,
			fmt.Sprintf("generated function %q conflicts with existing declaration in package %s", def.GoFuncName, c.lp.pkgName),
			hint)
	}
}

func (c *checker) checkLayoutCycles() {
	// 0 = unvisited, 1 = visiting (on current DFS stack), 2 = done.
	visitState := make(map[string]uint8, len(c.order))
	var stack []string

	walk := func(start *templateDef) {
		stack = stack[:0]
		cur := start
		for cur != nil {
			if visitState[cur.Name] != 0 {
				break
			}
			visitState[cur.Name] = 1
			stack = append(stack, cur.Name)
			if cur.LayoutName == "" {
				break
			}
			next, exists := c.byName[cur.LayoutName]
			if !exists || !next.HasContent || next.Mode != cur.Mode {
				break
			}
			if visitState[next.Name] == 1 {
				idx := slices.Index(stack, next.Name)
				chain := append(slices.Clone(stack[idx:]), next.Name)
				c.cyclicLayouts[cur.Name] = true
				c.diags.add(cur, cur.LayoutPos, 7,
					fmt.Sprintf("cyclic @layout reference: %s", strings.Join(chain, " -> ")),
					"remove one of the @layout directives to break the cycle")
				break
			}
			cur = next
		}
		for _, name := range stack {
			visitState[name] = 2
		}
	}

	// Start from entrypoints first so cycle chains and closing directives follow
	// page rendering order, then check any remaining templates.
	for _, def := range c.order {
		if def.IsEntry && visitState[def.Name] == 0 {
			walk(def)
		}
	}
	for _, def := range c.order {
		if visitState[def.Name] == 0 {
			walk(def)
		}
	}
}

func (c *checker) enqueue(def *templateDef) {
	if c.enqueued[def.Name] {
		return
	}
	c.enqueued[def.Name] = true
	c.queue = append(c.queue, def)
}

func (c *checker) resolveEntryDataType(def *templateDef) (types.Type, bool, bool) {
	if def.HasDataDir {
		if def.DataExpr == "none" {
			return nil, false, true
		}
		typ, err := c.lp.resolveTypeExpr(def.DataExpr)
		if err != nil {
			c.diags.add(def, def.DataPos, len(def.DataExpr), err.Error(), "")
			return nil, false, false
		}
		return typ, true, true
	}

	// File-level page without @data: try *<FuncName>Page by convention.
	if !token.IsIdentifier(def.GoFuncName) {
		return nil, false, false
	}
	defaultName := def.GoFuncName + "Page"
	typ, err := c.lp.resolveTypeExpr("*" + defaultName)
	if err != nil {
		c.diags.add(def, def.Root.Position(), 1,
			fmt.Sprintf("page %q has no @data directive and type %q was not found in package %s", def.Name, defaultName, c.lp.pkgName),
			fmt.Sprintf("add {{/* @data *YourType */}} (or {{/* @data none */}}) at the top of %s", c.diags.relPath(def.File)))
		return nil, false, false
	}
	return typ, true, true
}

func (c *checker) checkTemplate(def *templateDef) {
	var actionKinds map[*parse.ActionNode]htmlctx.ActionKind
	if def.Mode == modeHTML {
		htmlRes := htmlctx.Analyze(def.Root)
		for _, he := range htmlRes.Errors {
			c.diags.add(def, he.Pos, 1, he.Message, he.Hint)
		}
		actionKinds = htmlRes.Actions
	}

	bind := c.bindings[def.Name]
	var rootVal exprVal
	if bind.hasParam {
		rootVal = exprVal{
			goExpr:      c.rootVar,
			typ:         bind.paramType,
			addressable: true,
		}
	}

	usedNames := map[string]bool{
		c.runtimeAlias: true,
		c.writerVar:    true,
		c.rootVar:      true,
		c.lp.recvName:  true,
	}
	if def.HasContent {
		usedNames[c.bodyVar] = true
	}
	// Reserve all package-level names, generated template function names, and
	// known import aliases so generated loop/temp variables never shadow helpers,
	// sibling template renderers, or imported packages.
	for _, name := range c.lp.pkg.Scope().Names() {
		usedNames[name] = true
	}
	for name := range c.genFuncNames {
		usedNames[name] = true
	}
	for alias := range c.lp.aliasToPaths {
		usedNames[alias] = true
	}

	fb := &funcBuilder{
		c:           c,
		def:         def,
		actionKinds: actionKinds,
		indent:      1,
		usedNames:   usedNames,
	}

	sc := newScope(rootVal, rootVal)
	if def.LayoutName != "" {
		fb.emitLayoutWrapper(sc)
	} else {
		fb.emitList(def.Root, sc)
	}

	c.compiled[def.Name] = &compiledFunc{
		def:       def,
		paramType: bind.paramType,
		isLayout:  def.HasContent,
		body:      fb.buf.String(),
	}
}

func (c *checker) typeString(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string {
		if p == nil || p == c.lp.pkg {
			return ""
		}
		if p.Path() == c.runtimeImport {
			return c.runtimeAlias
		}
		if alias, ok := c.extImports[p.Path()]; ok {
			return alias
		}
		base := p.Name()
		alias := base
		for n := 2; ; n++ {
			existing, taken := c.usedAlias[alias]
			scopeConflict := c.lp.pkg.Scope().Lookup(alias) != nil ||
				types.Universe.Lookup(alias) != nil ||
				c.genFuncNames[alias] ||
				alias == c.runtimeAlias || alias == c.writerVar || alias == c.rootVar || alias == c.bodyVar || alias == c.lp.recvName
			if (!taken || existing == p.Path()) && !scopeConflict {
				break
			}
			alias = fmt.Sprintf("%s%d", base, n)
		}
		c.extImports[p.Path()] = alias
		c.usedAlias[alias] = p.Path()
		return alias
	})
}

func (c *checker) displayType(t types.Type) string {
	if t == nil {
		return "none"
	}
	return types.TypeString(t, func(p *types.Package) string {
		if p == nil || p == c.lp.pkg {
			return ""
		}
		return p.Name()
	})
}

type exprVal struct {
	goExpr      string
	typ         types.Type
	isPtrVar    bool // goExpr is *T holding semantic value T (e.g. from range &s[i])
	addressable bool
	isScratch   bool
	scratchName string
	isUntyped   bool
	isNil       bool
	isCompound  bool           // binary operator expression needing parens when nested
	constVal    constant.Value // exact value for untyped literals
	used        *bool          // optional usage tracker (e.g. range loop var)
}

func (v exprVal) markUsed() {
	if v.used != nil {
		*v.used = true
	}
}

func (v exprVal) valid() bool {
	return v.typ != nil
}

// valExpr returns a Go expression evaluating to v's semantic type v.typ.
func (v exprVal) valExpr() string {
	if v.isPtrVar {
		return "*" + v.goExpr
	}
	return v.goExpr
}

// operandExpr returns valExpr parenthesized when v is a compound binary expression.
func (v exprVal) operandExpr() string {
	if v.isCompound {
		return "(" + v.valExpr() + ")"
	}
	return v.valExpr()
}

// selectExpr returns a Go expression suitable for `.Field` or `.Method(...)`.
func (v exprVal) selectExpr() string {
	if v.isCompound || strings.HasPrefix(v.goExpr, "*") || strings.HasPrefix(v.goExpr, "&") || strings.ContainsAny(v.goExpr, " +-*/") {
		return "(" + v.goExpr + ")"
	}
	return v.goExpr
}

type varEntry struct {
	val  exprVal
	used *bool
}

type scope struct {
	root exprVal
	dot  exprVal
	vars map[string]varEntry
}

func newScope(root, dot exprVal) scope {
	return scope{
		root: root,
		dot:  dot,
		vars: map[string]varEntry{},
	}
}

func (s scope) withDot(dot exprVal) scope {
	next := scope{
		root: s.root,
		dot:  dot,
		vars: make(map[string]varEntry, len(s.vars)),
	}
	maps.Copy(next.vars, s.vars)
	return next
}

func (s scope) withVar(name string, val exprVal) (scope, *bool) {
	next := scope{
		root: s.root,
		dot:  s.dot,
		vars: make(map[string]varEntry, len(s.vars)+1),
	}
	maps.Copy(next.vars, s.vars)
	used := new(bool)
	next.vars[name] = varEntry{val: val, used: used}
	return next, used
}

type funcBuilder struct {
	c           *checker
	def         *templateDef
	actionKinds map[*parse.ActionNode]htmlctx.ActionKind
	buf         bytes.Buffer
	indent      int
	usedNames   map[string]bool
}

func (fb *funcBuilder) freshName(base string) string {
	name := cleanIdent(base)
	if name == "" || name == "_" {
		name = "v"
	}
	if !fb.isReservedLocal(name) {
		fb.usedNames[name] = true
		return name
	}
	for i := 1; ; i++ {
		cand := fmt.Sprintf("%s%d", name, i)
		if !fb.isReservedLocal(cand) {
			fb.usedNames[cand] = true
			return cand
		}
	}
}

func (fb *funcBuilder) isReservedLocal(name string) bool {
	return name == "_" || fb.usedNames[name] || token.IsKeyword(name) || types.Universe.Lookup(name) != nil
}

func (fb *funcBuilder) line(format string, args ...any) {
	for i := 0; i < fb.indent; i++ {
		fb.buf.WriteByte('\t')
	}
	fmt.Fprintf(&fb.buf, format, args...)
	fb.buf.WriteByte('\n')
}

func (fb *funcBuilder) emitList(list *parse.ListNode, sc scope) {
	if list == nil {
		return
	}
	// Track variables declared directly in this block so we can emit `_ = x`
	// if any template-declared variable is unused.
	type blockVar struct {
		goName string
		used   *bool
	}
	var declared []blockVar

	for _, node := range list.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
			if len(n.Text) > 0 {
				fb.line("%s.Raw(%q)", fb.c.writerVar, string(n.Text))
			}
		case *parse.CommentNode:
			if fb.def.HasContent && n == fb.def.ContentNode {
				fb.line("%s()", fb.c.bodyVar)
			}
		case *parse.ActionNode:
			if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
				var goName string
				var used *bool
				sc, goName, used = fb.emitVarDecl(n.Pipe, sc)
				if goName != "" && used != nil {
					declared = append(declared, blockVar{goName: goName, used: used})
				}
			} else {
				fb.emitAction(n, sc)
			}
		case *parse.IfNode:
			fb.emitIf(n, sc, false)
		case *parse.WithNode:
			fb.emitWith(n, sc)
		case *parse.RangeNode:
			fb.emitRange(n, sc)
		case *parse.TemplateNode:
			fb.emitTemplateCall(n, sc)
		default:
			fb.c.diags.add(fb.def, node.Position(), 1, fmt.Sprintf("unsupported template node %T", node), "")
		}
	}

	for _, dv := range declared {
		if !*dv.used {
			fb.line("_ = %s", dv.goName)
		}
	}
}

func (fb *funcBuilder) materializeLocal(pos parse.Pos, val exprVal) (exprVal, bool) {
	if val.isNil {
		fb.c.diags.add(fb.def, pos, 1, "cannot use untyped nil in variable declaration", "use a typed expression instead")
		return exprVal{}, false
	}
	if val.isUntyped {
		defType := types.Default(val.typ)
		if val.constVal != nil && !constRepresentable(val.constVal, defType) {
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("constant %s overflows %s", val.goExpr, fb.c.displayType(defType)), "")
			return exprVal{}, false
		}
		val.typ = defType
		val.isUntyped = false
		val.constVal = nil
	}
	return val, true
}

func (fb *funcBuilder) newExpr(pos parse.Pos, expr string) (string, bool) {
	if fb.c.lp.recvName == "new" {
		fb.c.diags.add(fb.def, pos, 1,
			`cannot take address of non-addressable expression: builtin "new" is shadowed by receiver name "new"`,
			fmt.Sprintf("choose a different receiver name in -recv (e.g. -recv \"r %s\") or assign the value to a local variable first", fb.c.lp.recvTypeExpr))
		return "", false
	}
	if fb.c.lp.pkg.Scope().Lookup("new") != nil || fb.c.genFuncNames["new"] || fb.c.usedAlias["new"] != "" || fb.c.runtimeAlias == "new" || fb.c.writerVar == "new" || fb.c.rootVar == "new" {
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf(`cannot take address of non-addressable expression: builtin "new" is shadowed in package %s`, fb.c.lp.pkgName),
			"assign the value to a local variable first (e.g. {{$v := ...}}) or rename \"new\"")
		return "", false
	}
	return "new(" + expr + ")", true
}

func (fb *funcBuilder) assignStmt(pos parse.Pos, target, val exprVal) (string, bool) {
	if target.isPtrVar {
		if val.isPtrVar {
			return fmt.Sprintf("%s = %s", target.goExpr, val.goExpr), true
		}
		if val.addressable {
			return fmt.Sprintf("%s = &%s", target.goExpr, val.goExpr), true
		}
		rhs, ok := fb.newExpr(pos, val.valExpr())
		if !ok {
			return "", false
		}
		return fmt.Sprintf("%s = %s", target.goExpr, rhs), true
	}
	return fmt.Sprintf("%s = %s", target.goExpr, val.valExpr()), true
}

func (fb *funcBuilder) emitAssign(pos parse.Pos, target, val exprVal) {
	if stmt, ok := fb.assignStmt(pos, target, val); ok {
		fb.line("%s", stmt)
	}
}

func (fb *funcBuilder) checkVarDeclName(pos parse.Pos, rawIdent string) (string, bool) {
	if rawIdent == "$" {
		fb.c.diags.add(fb.def, pos, 1,
			"cannot declare or assign root variable $",
			"use a named variable such as $v instead")
		return "", false
	}
	return cleanVarName(rawIdent), true
}

func (fb *funcBuilder) emitVarDecl(pipe *parse.PipeNode, sc scope) (scope, string, *bool) {
	if len(pipe.Decl) != 1 {
		fb.c.diags.add(fb.def, pipe.Position(), 1, "variable declaration must declare a single variable", "")
		return sc, "", nil
	}
	varName, ok := fb.checkVarDeclName(pipe.Position(), pipe.Decl[0].Ident[0])
	if !ok {
		return sc, "", nil
	}
	val, ok := fb.evalValuePipe(pipe, sc, false)
	if !ok {
		return sc, "", nil
	}
	if pipe.IsAssign {
		existing, exists := sc.vars[varName]
		if !exists {
			fb.c.diags.add(fb.def, pipe.Position(), len(varName)+1, fmt.Sprintf("cannot assign to undeclared variable $%s", varName), "use := to declare a new variable")
			return sc, "", nil
		}
		if !fb.c.canAssignValue(val, existing.val.typ) {
			fb.c.diags.add(fb.def, pipe.Position(), len(varName)+1,
				fb.assignErrorMsg(val, existing.val.typ, fmt.Sprintf("cannot assign %s to $%s (type %s)", fb.c.displayType(val.typ), varName, fb.c.displayType(existing.val.typ))), "")
			return sc, "", nil
		}
		fb.emitAssign(pipe.Position(), existing.val, val)
		return sc, "", nil
	}

	val, ok = fb.materializeLocal(pipe.Position(), val)
	if !ok {
		return sc, "", nil
	}
	goName := fb.freshName(varName)
	var stored exprVal
	if val.isPtrVar {
		fb.line("%s := %s", goName, val.goExpr)
		stored = exprVal{goExpr: goName, typ: val.typ, isPtrVar: true, addressable: true}
	} else {
		fb.line("%s := %s", goName, val.valExpr())
		stored = exprVal{goExpr: goName, typ: val.typ, addressable: true}
	}
	nextScope, used := sc.withVar(varName, stored)
	return nextScope, goName, used
}

func (fb *funcBuilder) emitAction(n *parse.ActionNode, sc scope) {
	if n.Pipe == nil || len(n.Pipe.Cmds) == 0 {
		return
	}
	if fb.def.Mode == modeText {
		val, ok := fb.evalValuePipe(n.Pipe, sc, true)
		if !ok {
			return
		}
		fb.emitTextWrite(n.Position(), val)
		return
	}
	kind, hasKind := fb.actionKinds[n]
	if !hasKind {
		// HTML scanner already reported an error for this action; still type-check
		// the expression so all independent errors are surfaced in one run.
		fb.evalValuePipe(n.Pipe, sc, true)
		return
	}
	val, ok := fb.evalValuePipe(n.Pipe, sc, true)
	if !ok {
		return
	}
	fb.emitTypedWrite(n.Position(), kind, val)
}

func (fb *funcBuilder) emitIf(n *parse.IfNode, sc scope, isElseIf bool) {
	inner := sc
	var declPreamble string
	var cond string
	var ok bool
	if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
		if len(n.Pipe.Decl) != 1 {
			fb.c.diags.add(fb.def, n.Pipe.Position(), 1, "if declaration must declare a single variable", "")
			return
		}
		varName, declOK := fb.checkVarDeclName(n.Pipe.Position(), n.Pipe.Decl[0].Ident[0])
		if declOK {
			val, valOK := fb.evalValuePipe(n.Pipe, sc, false)
			if valOK {
				if n.Pipe.IsAssign {
					existing, exists := sc.vars[varName]
					if !exists {
						fb.c.diags.add(fb.def, n.Pipe.Position(), len(varName)+1,
							fmt.Sprintf("cannot assign to undeclared variable $%s", varName), "use := to declare a new variable")
					} else if !fb.c.canAssignValue(val, existing.val.typ) {
						fb.c.diags.add(fb.def, n.Pipe.Position(), len(varName)+1,
							fb.assignErrorMsg(val, existing.val.typ, fmt.Sprintf("cannot assign %s to $%s (type %s)", fb.c.displayType(val.typ), varName, fb.c.displayType(existing.val.typ))), "")
					} else {
						cond, ok = fb.truthinessExpr(n.Pipe.Position(), existing.val)
						if ok {
							*existing.used = true
							existing.val.markUsed()
							if stmt, assignOK := fb.assignStmt(n.Pipe.Position(), existing.val, val); assignOK {
								declPreamble = stmt + "; "
							} else {
								ok = false
							}
						}
					}
				} else if val, valOK = fb.materializeLocal(n.Pipe.Position(), val); valOK {
					goName := fb.freshName(varName)
					tmp := exprVal{goExpr: goName, typ: val.typ, isPtrVar: val.isPtrVar, addressable: true}
					cond, ok = fb.truthinessExpr(n.Pipe.Position(), tmp)
					if val.isPtrVar {
						declPreamble = fmt.Sprintf("%s := %s; ", goName, val.goExpr)
					} else {
						declPreamble = fmt.Sprintf("%s := %s; ", goName, val.valExpr())
					}
					inner, _ = sc.withVar(varName, tmp)
				}
			}
		}
	} else {
		cond, ok = fb.evalBoolPipe(n.Pipe, sc)
	}
	if !ok {
		cond = "false"
		declPreamble = ""
	}
	if isElseIf {
		fb.line("} else if %s%s {", declPreamble, cond)
	} else {
		fb.line("if %s%s {", declPreamble, cond)
	}
	fb.indent++
	fb.emitList(n.List, inner)
	fb.indent--

	if n.ElseList != nil && len(n.ElseList.Nodes) > 0 {
		if len(n.ElseList.Nodes) == 1 {
			if elseIf, ok := n.ElseList.Nodes[0].(*parse.IfNode); ok {
				fb.emitIf(elseIf, inner, true)
				return
			}
		}
		fb.line("} else {")
		fb.indent++
		fb.emitList(n.ElseList, inner)
		fb.indent--
	}
	fb.line("}")
}

func (fb *funcBuilder) emitWith(n *parse.WithNode, sc scope) {
	val, ok := fb.evalValuePipe(n.Pipe, sc, false)
	if !ok {
		fb.emitList(n.List, sc)
		fb.emitList(n.ElseList, sc)
		return
	}

	varNameHint := "v"
	var declVarName string
	isAssign := n.Pipe != nil && n.Pipe.IsAssign
	if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
		if len(n.Pipe.Decl) != 1 {
			fb.c.diags.add(fb.def, n.Pipe.Position(), 1, "with declaration must declare a single variable", "")
			return
		}
		var declOK bool
		declVarName, declOK = fb.checkVarDeclName(n.Pipe.Position(), n.Pipe.Decl[0].Ident[0])
		if !declOK {
			return
		}
		varNameHint = declVarName
	}

	if isAssign && declVarName != "" {
		existing, exists := sc.vars[declVarName]
		if !exists {
			fb.c.diags.add(fb.def, n.Pipe.Position(), len(declVarName)+1,
				fmt.Sprintf("cannot assign to undeclared variable $%s", declVarName), "use := to declare a new variable")
			fb.emitList(n.List, sc)
			fb.emitList(n.ElseList, sc)
			return
		}
		if !fb.c.canAssignValue(val, existing.val.typ) {
			fb.c.diags.add(fb.def, n.Pipe.Position(), len(declVarName)+1,
				fb.assignErrorMsg(val, existing.val.typ, fmt.Sprintf("cannot assign %s to $%s (type %s)", fb.c.displayType(val.typ), declVarName, fb.c.displayType(existing.val.typ))), "")
			fb.emitList(n.List, sc)
			fb.emitList(n.ElseList, sc)
			return
		}
		cond, condOK := fb.truthinessExprHint(n.Pipe.Position(), existing.val, withStructHint(n.Pipe))
		if !condOK {
			fb.emitList(n.List, sc.withDot(existing.val))
			fb.emitList(n.ElseList, sc)
			return
		}
		*existing.used = true
		existing.val.markUsed()
		assignStmt, assignOK := fb.assignStmt(n.Pipe.Position(), existing.val, val)
		if !assignOK {
			fb.emitList(n.List, sc.withDot(existing.val))
			fb.emitList(n.ElseList, sc)
			return
		}
		fb.line("if %s; %s {", assignStmt, cond)
		fb.indent++
		dotVal := existing.val
		if listAssignsVar(n.List, declVarName) && listUsesDot(n.List) {
			dotName := fb.freshName("v")
			fb.line("%s := %s", dotName, existing.val.goExpr)
			dotVal = exprVal{goExpr: dotName, typ: existing.val.typ, isPtrVar: existing.val.isPtrVar, addressable: true}
		}
		fb.emitList(n.List, sc.withDot(dotVal))
		fb.indent--
		if n.ElseList != nil && len(n.ElseList.Nodes) > 0 {
			fb.line("} else {")
			fb.indent++
			fb.emitList(n.ElseList, sc)
			fb.indent--
		}
		fb.line("}")
		return
	}

	val, ok = fb.materializeLocal(n.Pipe.Position(), val)
	if !ok {
		fb.emitList(n.List, sc)
		fb.emitList(n.ElseList, sc)
		return
	}

	varName := fb.freshName(varNameHint)
	tmpVal := exprVal{
		goExpr:      varName,
		typ:         val.typ,
		isPtrVar:    val.isPtrVar,
		addressable: true,
	}
	cond, condOK := fb.truthinessExprHint(n.Pipe.Position(), tmpVal, withStructHint(n.Pipe))
	if !condOK {
		fb.emitList(n.List, sc.withDot(val))
		fb.emitList(n.ElseList, sc)
		return
	}

	if val.isPtrVar {
		fb.line("if %s := %s; %s {", varName, val.goExpr, cond)
	} else {
		fb.line("if %s := %s; %s {", varName, val.valExpr(), cond)
	}
	fb.indent++
	dotVal := tmpVal
	if declVarName != "" && listAssignsVar(n.List, declVarName) && listUsesDot(n.List) {
		dotName := fb.freshName("v")
		fb.line("%s := %s", dotName, varName)
		dotVal = exprVal{goExpr: dotName, typ: tmpVal.typ, isPtrVar: tmpVal.isPtrVar, addressable: true}
	}
	inner := sc.withDot(dotVal)
	if declVarName != "" {
		inner, _ = inner.withVar(declVarName, tmpVal)
	}
	fb.emitList(n.List, inner)
	fb.indent--

	if n.ElseList != nil && len(n.ElseList.Nodes) > 0 {
		fb.line("} else {")
		fb.indent++
		elseScope := sc
		if declVarName != "" {
			elseScope, _ = elseScope.withVar(declVarName, tmpVal)
		}
		fb.emitList(n.ElseList, elseScope)
		fb.indent--
	}
	fb.line("}")
}

func (fb *funcBuilder) emitRange(n *parse.RangeNode, sc scope) {
	val, ok := fb.evalValuePipe(n.Pipe, sc, false)
	if !ok {
		return
	}

	var elemType types.Type
	isSlice := false
	switch u := val.typ.Underlying().(type) {
	case *types.Slice:
		elemType = u.Elem()
		isSlice = true
	case *types.Array:
		elemType = u.Elem()
	case *types.Map:
		fb.c.diags.add(fb.def, n.Pipe.Position(), 5,
			fmt.Sprintf("range over map (%s) is not supported", fb.c.displayType(val.typ)),
			"convert the map to a deterministically sorted slice in Go")
		return
	default:
		fb.c.diags.add(fb.def, n.Pipe.Position(), 5,
			fmt.Sprintf("cannot range over %s (expected slice or array)", fb.c.displayType(val.typ)), "")
		return
	}

	var keyTplName, valTplName string
	switch len(n.Pipe.Decl) {
	case 0:
	case 1:
		var declOK bool
		valTplName, declOK = fb.checkVarDeclName(n.Pipe.Position(), n.Pipe.Decl[0].Ident[0])
		if !declOK {
			return
		}
	case 2:
		var kOK, vOK bool
		keyTplName, kOK = fb.checkVarDeclName(n.Pipe.Position(), n.Pipe.Decl[0].Ident[0])
		valTplName, vOK = fb.checkVarDeclName(n.Pipe.Position(), n.Pipe.Decl[1].Ident[0])
		if !kOK || !vOK {
			return
		}
	default:
		fb.c.diags.add(fb.def, n.Pipe.Position(), 5, "unsupported range variable declaration", "")
		return
	}

	hasElse := n.ElseList != nil && len(n.ElseList.Nodes) > 0
	_, elemIsStruct := elemType.Underlying().(*types.Struct)

	// Handle assignment-form range: {{range $v = .Rows}} or {{range $i, $v = .Rows}}.
	if n.Pipe.IsAssign && len(n.Pipe.Decl) > 0 {
		var keyExisting, valExisting varEntry
		var exists bool
		if keyTplName != "" {
			keyExisting, exists = sc.vars[keyTplName]
			if !exists {
				fb.c.diags.add(fb.def, n.Pipe.Position(), len(keyTplName)+1,
					fmt.Sprintf("cannot assign to undeclared variable $%s", keyTplName), "use := to declare a new variable")
				return
			}
			keySynth := exprVal{typ: types.Typ[types.Int]}
			if !fb.c.canAssignValue(keySynth, keyExisting.val.typ) {
				fb.c.diags.add(fb.def, n.Pipe.Position(), len(keyTplName)+1,
					fb.assignErrorMsg(keySynth, keyExisting.val.typ, fmt.Sprintf("cannot assign int to $%s (type %s)", keyTplName, fb.c.displayType(keyExisting.val.typ))), "")
				return
			}
		}
		if valTplName != "" {
			valExisting, exists = sc.vars[valTplName]
			if !exists {
				fb.c.diags.add(fb.def, n.Pipe.Position(), len(valTplName)+1,
					fmt.Sprintf("cannot assign to undeclared variable $%s", valTplName), "use := to declare a new variable")
				return
			}
			elemSynth := exprVal{typ: elemType}
			if !fb.c.canAssignValue(elemSynth, valExisting.val.typ) {
				fb.c.diags.add(fb.def, n.Pipe.Position(), len(valTplName)+1,
					fb.assignErrorMsg(elemSynth, valExisting.val.typ, fmt.Sprintf("cannot assign %s to $%s (type %s)", fb.c.displayType(elemType), valTplName, fb.c.displayType(valExisting.val.typ))), "")
				return
			}
		}

		iterExpr := val.valExpr()
		// Snapshot the slice header (or local array variable) before indexed struct
		// iteration so reassigning the iterated variable inside the loop never
		// redirects &items[i] to a different slice.
		needBindIter := hasElse || !isSimpleExpr(iterExpr) || (elemIsStruct && (isSlice || !strings.Contains(iterExpr, ".")))
		if hasElse {
			iterVar := fb.freshName("items")
			fb.line("if %s := %s; len(%s) > 0 {", iterVar, iterExpr, iterVar)
			fb.indent++
			iterExpr = iterVar
		} else if needBindIter {
			iterVar := fb.freshName("items")
			fb.line("%s := %s", iterVar, iterExpr)
			iterExpr = iterVar
		}

		var dotVal exprVal
		if elemIsStruct {
			idxVar := fb.freshName("i")
			fb.line("for %s := range %s {", idxVar, iterExpr)
			fb.indent++
			if keyTplName != "" {
				fb.emitAssign(n.Pipe.Position(), keyExisting.val, exprVal{goExpr: idxVar, typ: types.Typ[types.Int], addressable: true})
			}
			dotVar := fb.freshName("v")
			fb.line("%s := &%s[%s]", dotVar, iterExpr, idxVar)
			dotVal = exprVal{goExpr: dotVar, typ: elemType, isPtrVar: true, addressable: true}
			if valTplName != "" {
				fb.emitAssign(n.Pipe.Position(), valExisting.val, dotVal)
			}
		} else {
			idxVar := "_"
			if keyTplName != "" {
				idxVar = fb.freshName("i")
			}
			dotVar := fb.freshName("v")
			fb.line("for %s, %s := range %s {", idxVar, dotVar, iterExpr)
			fb.indent++
			if keyTplName != "" {
				fb.emitAssign(n.Pipe.Position(), keyExisting.val, exprVal{goExpr: idxVar, typ: types.Typ[types.Int], addressable: true})
			}
			dotVal = exprVal{goExpr: dotVar, typ: elemType, addressable: true}
			if valTplName != "" {
				fb.emitAssign(n.Pipe.Position(), valExisting.val, dotVal)
			}
		}
		fb.emitList(n.List, sc.withDot(dotVal))
		fb.indent--
		fb.line("}")
		if hasElse {
			fb.indent--
			fb.line("} else {")
			fb.indent++
			fb.emitList(n.ElseList, sc)
			fb.indent--
			fb.line("}")
		}
		return
	}

	// Evaluate range expression once and snapshot slice headers (or local arrays)
	// before indexed struct loops so loop-body reassignments cannot redirect &items[i].
	iterExpr := val.valExpr()
	needBindIter := hasElse || !isSimpleExpr(iterExpr) || (elemIsStruct && (isSlice || !strings.Contains(iterExpr, ".")))
	if hasElse {
		iterVar := fb.freshName("items")
		fb.line("if %s := %s; len(%s) > 0 {", iterVar, iterExpr, iterVar)
		fb.indent++
		iterExpr = iterVar
	} else if needBindIter {
		iterVar := fb.freshName("items")
		fb.line("%s := %s", iterVar, iterExpr)
		iterExpr = iterVar
	}

	usesKey := keyTplName != "" && (listUsesVar(n.List, keyTplName) || listAssignsVar(n.List, keyTplName))
	usesValVar := valTplName != "" && (listUsesVar(n.List, valTplName) || listAssignsVar(n.List, valTplName))
	usesDot := listUsesDot(n.List)
	usesVal := usesValVar || usesDot
	needSepVal := usesValVar && usesDot && listAssignsVar(n.List, valTplName)

	idxHint := keyTplName
	if idxHint == "" || idxHint == "_" {
		idxHint = "i"
	}
	valHint := valTplName
	if valHint == "" || valHint == "_" {
		valHint = "v"
	}

	var dotVal, valVarVal, keyVal exprVal
	var dotUsed, valVarUsed, keyUsed *bool
	var emittedDotGo, emittedValVarGo, emittedKeyGo string
	if elemIsStruct {
		idxVar := fb.freshName(idxHint)
		if usesKey || usesVal {
			fb.line("for %s := range %s {", idxVar, iterExpr)
		} else {
			fb.line("for range %s {", iterExpr)
		}
		fb.indent++
		if usesKey {
			keyUsed = new(bool)
			emittedKeyGo = idxVar
		}
		keyVal = exprVal{goExpr: idxVar, typ: types.Typ[types.Int], addressable: true, used: keyUsed}
		if needSepVal {
			dotName := fb.freshName("v")
			fb.line("%s := &%s[%s]", dotName, iterExpr, idxVar)
			valName := fb.freshName(valHint)
			fb.line("%s := %s", valName, dotName)
			dotUsed = new(bool)
			valVarUsed = new(bool)
			emittedDotGo = dotName
			emittedValVarGo = valName
			dotVal = exprVal{goExpr: dotName, typ: elemType, isPtrVar: true, addressable: true, used: dotUsed}
			valVarVal = exprVal{goExpr: valName, typ: elemType, isPtrVar: true, addressable: true, used: valVarUsed}
		} else if usesVal {
			vName := fb.freshName(valHint)
			fb.line("%s := &%s[%s]", vName, iterExpr, idxVar)
			dotUsed = new(bool)
			emittedDotGo = vName
			dotVal = exprVal{goExpr: vName, typ: elemType, isPtrVar: true, addressable: true, used: dotUsed}
			valVarVal = dotVal
		} else {
			dotVal = exprVal{goExpr: iterExpr + "[" + idxVar + "]", typ: elemType, addressable: true}
			valVarVal = dotVal
		}
	} else {
		var idxVar string
		if usesKey {
			idxVar = fb.freshName(idxHint)
		} else {
			idxVar = "_"
		}
		if needSepVal {
			dotName := fb.freshName("v")
			fb.line("for %s, %s := range %s {", idxVar, dotName, iterExpr)
			fb.indent++
			valName := fb.freshName(valHint)
			fb.line("%s := %s", valName, dotName)
			dotUsed = new(bool)
			valVarUsed = new(bool)
			emittedDotGo = dotName
			emittedValVarGo = valName
			dotVal = exprVal{goExpr: dotName, typ: elemType, addressable: true, used: dotUsed}
			valVarVal = exprVal{goExpr: valName, typ: elemType, addressable: true, used: valVarUsed}
		} else if usesVal {
			vName := fb.freshName(valHint)
			fb.line("for %s, %s := range %s {", idxVar, vName, iterExpr)
			fb.indent++
			dotUsed = new(bool)
			emittedDotGo = vName
			dotVal = exprVal{goExpr: vName, typ: elemType, addressable: true, used: dotUsed}
			valVarVal = dotVal
		} else if usesKey {
			fb.line("for %s := range %s {", idxVar, iterExpr)
			fb.indent++
			dotVal = exprVal{goExpr: "_", typ: elemType}
			valVarVal = dotVal
		} else {
			fb.line("for range %s {", iterExpr)
			fb.indent++
			dotVal = exprVal{goExpr: "_", typ: elemType}
			valVarVal = dotVal
		}
		if usesKey {
			keyUsed = new(bool)
			emittedKeyGo = idxVar
			keyVal = exprVal{goExpr: idxVar, typ: types.Typ[types.Int], addressable: true, used: keyUsed}
		}
	}

	inner := sc.withDot(dotVal)
	if keyTplName != "" {
		inner, _ = inner.withVar(keyTplName, keyVal)
	}
	if valTplName != "" {
		inner, _ = inner.withVar(valTplName, valVarVal)
	}
	fb.emitList(n.List, inner)
	if needSepVal {
		if emittedValVarGo != "" && valVarUsed != nil && !*valVarUsed {
			fb.line("_ = %s", emittedValVarGo)
		}
	} else if emittedDotGo != "" && dotUsed != nil && !*dotUsed {
		fb.line("_ = %s", emittedDotGo)
	}
	if emittedKeyGo != "" && keyUsed != nil && !*keyUsed && (!elemIsStruct || emittedDotGo == "") {
		fb.line("_ = %s", emittedKeyGo)
	}
	fb.indent--
	fb.line("}")

	if hasElse {
		fb.indent--
		fb.line("} else {")
		fb.indent++
		// In Go text/template, range header := variables remain in scope in else
		// bound to the (empty) iterated collection while dot stays the outer dot.
		// Give any reassigned header variable its own Go local so reassigning one
		// (e.g. $i = .More) cannot alias the other ($v).
		elseScope := sc
		iterVal := exprVal{goExpr: iterExpr, typ: val.typ, addressable: true}
		type elseCopy struct {
			goName string
			used   *bool
		}
		var copies []elseCopy
		bindElseHeaderVar := func(tplName string) {
			if tplName == "" {
				return
			}
			if listAssignsVar(n.ElseList, tplName) {
				hint := tplName
				if hint == "_" {
					hint = "v"
				}
				goName := fb.freshName(hint)
				fb.line("%s := %s", goName, iterExpr)
				used := new(bool)
				v := exprVal{goExpr: goName, typ: val.typ, addressable: true, used: used}
				elseScope, _ = elseScope.withVar(tplName, v)
				copies = append(copies, elseCopy{goName: goName, used: used})
				return
			}
			elseScope, _ = elseScope.withVar(tplName, iterVal)
		}
		bindElseHeaderVar(keyTplName)
		bindElseHeaderVar(valTplName)
		fb.emitList(n.ElseList, elseScope)
		for _, cp := range copies {
			if !*cp.used {
				fb.line("_ = %s", cp.goName)
			}
		}
		fb.indent--
		fb.line("}")
	}
}

func (fb *funcBuilder) emitLayoutWrapper(sc scope) {
	if fb.c.cyclicLayouts[fb.def.Name] {
		fb.emitList(fb.def.Root, sc)
		return
	}
	layout, exists := fb.c.byName[fb.def.LayoutName]
	if !exists {
		fb.c.diags.add(fb.def, fb.def.LayoutPos, 7,
			fmt.Sprintf("layout template %q is not defined", fb.def.LayoutName),
			"define a layout template containing {{/* @content */}}")
		fb.emitList(fb.def.Root, sc)
		return
	}
	if !layout.HasContent {
		fb.c.diags.add(fb.def, fb.def.LayoutPos, 7,
			fmt.Sprintf("template %q is not a layout (missing {{/* @content */}} marker)", fb.def.LayoutName),
			"add {{/* @content */}} to the layout template or call it with {{template}}")
		fb.emitList(fb.def.Root, sc)
		return
	}
	if layout.Mode != fb.def.Mode {
		fb.c.diags.add(fb.def, fb.def.LayoutPos, 7,
			fmt.Sprintf("cannot use %s layout %q from %s template %q", layout.Mode, fb.def.LayoutName, fb.def.Mode, fb.def.Name),
			"keep HTML and text templates separate; only use layouts of the same mode")
		fb.emitList(fb.def.Root, sc)
		return
	}

	line, col, _ := posToLineCol(fb.def.Source, int(fb.def.LayoutPos))
	site := CallSite{
		File:       fb.c.diags.relPath(fb.def.File),
		Line:       line,
		Col:        col,
		CallerName: fb.def.Name,
	}
	fb.c.callSites[layout.Name] = append(fb.c.callSites[layout.Name], site)

	hasArg := fb.def.LayoutArg != ""
	var argVal exprVal
	if hasArg {
		pipe, err := parseLayoutArgPipe(fb.def.LayoutArg)
		if err != nil {
			fb.c.diags.add(fb.def, fb.def.LayoutArgPos, len(fb.def.LayoutArg),
				fmt.Sprintf("invalid @layout argument %q: %v", fb.def.LayoutArg, err),
				"example: {{/* @layout base .BaseData */}}")
			fb.emitList(fb.def.Root, sc)
			return
		}
		fb.c.diags.hasPosMap = true
		fb.c.diags.posBase = fb.def.LayoutArgPos
		fb.c.diags.posSub = parse.Pos(len(layoutArgPrefix))
		var ok bool
		argVal, ok = fb.evalValuePipe(pipe, sc, false)
		fb.c.diags.hasPosMap = false
		if !ok {
			fb.emitList(fb.def.Root, sc)
			return
		}
	}

	bind, locked := fb.c.bindings[layout.Name]
	if locked && bind.invalid {
		fb.emitList(fb.def.Root, sc)
		return
	}
	if !locked {
		var paramType types.Type
		if hasArg {
			if argVal.isNil {
				fb.c.diags.add(fb.def, fb.def.LayoutArgPos, len(fb.def.LayoutArg),
					fmt.Sprintf("cannot infer parameter type for layout %q from untyped nil", layout.Name),
					fmt.Sprintf("add {{/* @data *YourType */}} to layout %q or pass a typed value", layout.Name))
				fb.emitList(fb.def.Root, sc)
				return
			}
			paramType = defaultPartialParamType(argVal.typ)
			if argVal.constVal != nil && !constRepresentable(argVal.constVal, paramType) {
				fb.c.diags.add(fb.def, fb.def.LayoutArgPos, len(fb.def.LayoutArg),
					fmt.Sprintf("constant %s overflows %s", argVal.goExpr, fb.c.displayType(paramType)), "")
				fb.emitList(fb.def.Root, sc)
				return
			}
		}
		bind = &partialBinding{
			paramType: paramType,
			hasParam:  hasArg,
			firstSite: site,
		}
		fb.c.bindings[layout.Name] = bind
	}
	fb.c.enqueue(layout)

	callPrefix := layout.GoFuncName
	if fb.c.lp.recvName != "" {
		callPrefix = fb.c.lp.recvName + "." + layout.GoFuncName
	}

	if !bind.hasParam {
		if hasArg {
			fb.c.diags.add(fb.def, fb.def.LayoutArgPos, len(fb.def.LayoutArg),
				fmt.Sprintf("layout %q expects no data argument, got %s", layout.Name, fb.c.displayType(argVal.typ)),
				fmt.Sprintf("use {{/* @layout %s */}} without an argument", formatLayoutNameHint(layout.Name)))
			fb.emitList(fb.def.Root, sc)
			return
		}
		fb.line("%s(%s, func() {", callPrefix, fb.c.writerVar)
		fb.indent++
		fb.emitList(fb.def.Root, sc)
		fb.indent--
		fb.line("})")
		return
	}

	if !hasArg {
		fb.c.diags.add(fb.def, fb.def.LayoutPos, 7,
			fmt.Sprintf("layout %q requires data of type %s", layout.Name, fb.c.displayType(bind.paramType)),
			fmt.Sprintf("pass a value of type %s, e.g. {{/* @layout %s .Field */}}", fb.c.displayType(bind.paramType), formatLayoutNameHint(layout.Name)))
		fb.emitList(fb.def.Root, sc)
		return
	}

	argExpr, ok := fb.adaptTargetArg(fb.def.LayoutArgPos, len(fb.def.LayoutArg), "layout", layout, bind, argVal)
	if !ok {
		fb.emitList(fb.def.Root, sc)
		return
	}
	fb.line("%s(%s, %s, func() {", callPrefix, fb.c.writerVar, argExpr)
	fb.indent++
	fb.emitList(fb.def.Root, sc)
	fb.indent--
	fb.line("})")
}

const layoutArgPrefix = "{{ "

func parseLayoutArgPipe(arg string) (*parse.PipeNode, error) {
	t := parse.New("layout-arg")
	t.Mode = parse.SkipFuncCheck
	treeSet := map[string]*parse.Tree{}
	if _, err := t.Parse(layoutArgPrefix+arg+" }}", "{{", "}}", treeSet); err != nil {
		return nil, err
	}
	if t.Root == nil || len(t.Root.Nodes) != 1 {
		return nil, fmt.Errorf("expected a single template expression")
	}
	act, ok := t.Root.Nodes[0].(*parse.ActionNode)
	if !ok || act.Pipe == nil || len(act.Pipe.Cmds) == 0 {
		return nil, fmt.Errorf("expected a single template expression")
	}
	if len(act.Pipe.Decl) > 0 {
		return nil, fmt.Errorf("variable declaration or assignment is not supported in @layout argument")
	}
	return act.Pipe, nil
}

func formatLayoutNameHint(name string) string {
	if strings.ContainsAny(name, " \t\n\r\"") {
		return strconv.Quote(name)
	}
	return name
}

func (fb *funcBuilder) emitTemplateCall(n *parse.TemplateNode, sc scope) {
	callee, exists := fb.c.byName[n.Name]
	if !exists {
		fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2, fmt.Sprintf("template %q is not defined", n.Name), "")
		return
	}
	if callee.HasContent {
		fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
			fmt.Sprintf("layout %q cannot be called with {{template}}", n.Name),
			fmt.Sprintf("use {{/* @layout %s ... */}} at the top of the page template instead", formatLayoutNameHint(n.Name)))
		return
	}
	if callee.Mode != fb.def.Mode {
		fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
			fmt.Sprintf("cannot call %s template %q from %s template %q", callee.Mode, n.Name, fb.def.Mode, fb.def.Name),
			"keep HTML and text templates separate; only call templates of the same mode")
		return
	}

	line, col, _ := posToLineCol(fb.def.Source, int(n.Position()))
	site := CallSite{
		File:       fb.c.diags.relPath(fb.def.File),
		Line:       line,
		Col:        col,
		CallerName: fb.def.Name,
	}
	fb.c.callSites[n.Name] = append(fb.c.callSites[n.Name], site)

	if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
		fb.c.diags.add(fb.def, n.Pipe.Position(), 1,
			"variable declaration or assignment is not supported in {{template}} argument",
			"move the variable declaration or assignment to a separate action before {{template}}")
		return
	}

	hasArg := n.Pipe != nil && len(n.Pipe.Cmds) > 0
	var argVal exprVal
	if hasArg {
		var ok bool
		argVal, ok = fb.evalValuePipe(n.Pipe, sc, false)
		if !ok {
			return
		}
	}

	bind, locked := fb.c.bindings[n.Name]
	if !locked {
		// First call to an internal partial: infer and lock its parameter type
		// BEFORE checking its body (supports recursive partials naturally).
		var paramType types.Type
		if hasArg {
			if argVal.isNil {
				fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
					fmt.Sprintf("cannot infer parameter type for template %q from untyped nil", n.Name),
					fmt.Sprintf("add {{/* @data *YourType */}} to template %q or pass a typed value", n.Name))
				return
			}
			paramType = defaultPartialParamType(argVal.typ)
			if argVal.constVal != nil && !constRepresentable(argVal.constVal, paramType) {
				fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
					fmt.Sprintf("constant %s overflows %s", argVal.goExpr, fb.c.displayType(paramType)), "")
				return
			}
		}
		bind = &partialBinding{
			paramType: paramType,
			hasParam:  hasArg,
			firstSite: site,
		}
		fb.c.bindings[n.Name] = bind
		fb.c.enqueue(callee)
	}

	callPrefix := callee.GoFuncName
	if fb.c.lp.recvName != "" {
		callPrefix = fb.c.lp.recvName + "." + callee.GoFuncName
	}

	if !bind.hasParam {
		if hasArg {
			fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
				fmt.Sprintf("template %q expects no data argument, got %s", n.Name, fb.c.displayType(argVal.typ)),
				fmt.Sprintf("call {{template %q}} without an argument", n.Name))
			return
		}
		fb.line("%s(%s)", callPrefix, fb.c.writerVar)
		return
	}

	if !hasArg {
		fb.c.diags.add(fb.def, n.Position(), len(n.Name)+2,
			fmt.Sprintf("template %q requires data of type %s", n.Name, fb.c.displayType(bind.paramType)),
			fmt.Sprintf("pass a value of type %s, e.g. {{template %q .Field}}", fb.c.displayType(bind.paramType), n.Name))
		return
	}

	// Enforce T / *T call-site conversion rules.
	argExpr, ok := fb.adaptTargetArg(n.Position(), len(n.Name)+2, "template", callee, bind, argVal)
	if !ok {
		return
	}
	fb.line("%s(%s, %s)", callPrefix, fb.c.writerVar, argExpr)
}

func (fb *funcBuilder) adaptTargetArg(pos parse.Pos, caretLen int, targetKind string, target *templateDef, bind *partialBinding, arg exprVal) (string, bool) {
	want := bind.paramType
	got := arg.typ
	name := target.Name

	// Case 1: exact match or Go assignability (with trusted-type and constant checks).
	if fb.c.canAssignValue(arg, want) {
		return arg.valExpr(), true
	}

	// Case 2: target expects *T and caller passed semantic T.
	if wantPtr, ok := types.Unalias(want).(*types.Pointer); ok && types.Identical(got, wantPtr.Elem()) {
		if arg.isPtrVar {
			return arg.goExpr, true
		}
		if arg.addressable {
			return "&" + arg.goExpr, true
		}
		return fb.newExpr(pos, arg.valExpr())
	}

	// Case 3: explicit @data T and caller passed real *T -> reject.
	if gotPtr, ok := types.Unalias(got).(*types.Pointer); ok && types.Identical(gotPtr.Elem(), want) {
		fb.c.diags.add(fb.def, pos, caretLen,
			fmt.Sprintf("%s %q expects value %s, got pointer %s", targetKind, name, fb.c.displayType(want), fb.c.displayType(got)),
			fmt.Sprintf("align the %s @data type to a pointer or pass a value", targetKind))
		return "", false
	}

	var hint string
	if bind.fromDataDir {
		hint = fmt.Sprintf("%s %q declares @data %s; pass a matching field explicitly", targetKind, name, fb.c.displayType(want))
	} else if !templateUsesData(target) {
		if targetKind == "layout" {
			hint = fmt.Sprintf("layout %q does not use its data; use {{/* @layout %s */}} without an argument at all call sites",
				name, formatLayoutNameHint(name))
		} else {
			hint = fmt.Sprintf("template %q does not use its data; call {{template %q}} without an argument at all call sites",
				name, name)
		}
	} else {
		hint = fmt.Sprintf("first called with %s at %s:%d; pass a common field (e.g. .Page or .Base) explicitly",
			fb.c.displayType(want), bind.firstSite.File, bind.firstSite.Line)
	}
	fb.c.diags.add(fb.def, pos, caretLen,
		fb.assignErrorMsg(arg, want, fmt.Sprintf("%s %q expects %s, got %s", targetKind, name, fb.c.displayType(want), fb.c.displayType(got))),
		hint)
	return "", false
}

// defaultPartialParamType applies the convention for inferred internal
// partials: structs by pointer (*T), slices/scalars/interfaces by value.
func defaultPartialParamType(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	t = types.Default(t)
	if _, isStruct := t.Underlying().(*types.Struct); isStruct {
		return types.NewPointer(t)
	}
	return t
}

// --- Expression evaluation ---

func (fb *funcBuilder) evalValuePipe(pipe *parse.PipeNode, sc scope, allowFinalScratch bool) (exprVal, bool) {
	if pipe == nil || len(pipe.Cmds) == 0 {
		fb.c.diags.add(fb.def, pipe.Position(), 1, "empty pipeline", "")
		return exprVal{}, false
	}

	var cur exprVal
	var ok bool
	for i, cmd := range pipe.Cmds {
		isFinal := i == len(pipe.Cmds)-1
		allowScratch := allowFinalScratch && isFinal
		if i == 0 {
			cur, ok = fb.evalCommand(cmd, sc, nil, allowScratch)
		} else {
			cur, ok = fb.evalCommand(cmd, sc, &cur, allowScratch)
		}
		if !ok {
			return exprVal{}, false
		}
		if cur.isScratch && !allowScratch {
			fb.c.diags.add(fb.def, cmd.Position(), len(cur.scratchName),
				fmt.Sprintf("scratch helper %q may only be used as the final output expression of an action", cur.scratchName),
				"use a regular string-returning helper to store or pass the value")
			return exprVal{}, false
		}
	}
	return cur, true
}

func (fb *funcBuilder) evalCommand(cmd *parse.CommandNode, sc scope, pipedArg *exprVal, allowScratch bool) (exprVal, bool) {
	if len(cmd.Args) == 0 {
		fb.c.diags.add(fb.def, cmd.Position(), 1, "empty command", "")
		return exprVal{}, false
	}

	head := cmd.Args[0]
	extraNodes := cmd.Args[1:]

	switch h := head.(type) {
	case *parse.IdentifierNode:
		return fb.evalIdentCall(h, extraNodes, sc, pipedArg, allowScratch)

	case *parse.FieldNode:
		return fb.evalFieldOrMethodCall(h.Position(), sc.dot, h.Ident, extraNodes, sc, pipedArg)

	case *parse.VariableNode:
		base, ok := fb.resolveVarBase(h, sc)
		if !ok {
			return exprVal{}, false
		}
		if len(h.Ident) == 1 {
			if len(extraNodes) == 0 && pipedArg == nil {
				return base, true
			}
			if sig, ok := base.typ.Underlying().(*types.Signature); ok {
				return fb.callSignature(h.Position(), h.Ident[0], base.valExpr(), sig, extraNodes, sc, pipedArg, allowScratch)
			}
			fb.c.diags.add(fb.def, h.Position(), len(h.Ident[0]),
				fmt.Sprintf("cannot call non-function %s (type %s)", h.Ident[0], fb.c.displayType(base.typ)), "")
			return exprVal{}, false
		}
		return fb.evalFieldOrMethodCall(h.Position(), base, h.Ident[1:], extraNodes, sc, pipedArg)

	case *parse.ChainNode:
		base, ok := fb.evalArgNode(h.Node, sc)
		if !ok {
			return exprVal{}, false
		}
		return fb.evalFieldOrMethodCall(h.Position(), base, h.Field, extraNodes, sc, pipedArg)

	default:
		if len(extraNodes) > 0 || pipedArg != nil {
			fb.c.diags.add(fb.def, cmd.Position(), 1, fmt.Sprintf("cannot call non-function expression %s", head.String()), "")
			return exprVal{}, false
		}
		return fb.evalArgNode(head, sc)
	}
}

func (fb *funcBuilder) evalArgNode(node parse.Node, sc scope) (exprVal, bool) {
	switch n := node.(type) {
	case *parse.DotNode:
		if !sc.dot.valid() {
			fb.c.diags.add(fb.def, n.Position(), 1, "template has no data (@data none)", "")
			return exprVal{}, false
		}
		sc.dot.markUsed()
		return sc.dot, true
	case *parse.NilNode:
		return exprVal{goExpr: "nil", typ: types.Typ[types.UntypedNil], isUntyped: true, isNil: true}, true
	case *parse.FieldNode:
		return fb.evalFieldOrMethodCall(n.Position(), sc.dot, n.Ident, nil, sc, nil)
	case *parse.VariableNode:
		base, ok := fb.resolveVarBase(n, sc)
		if !ok {
			return exprVal{}, false
		}
		if len(n.Ident) == 1 {
			return base, true
		}
		return fb.evalFieldOrMethodCall(n.Position(), base, n.Ident[1:], nil, sc, nil)
	case *parse.ChainNode:
		base, ok := fb.evalArgNode(n.Node, sc)
		if !ok {
			return exprVal{}, false
		}
		return fb.evalFieldOrMethodCall(n.Position(), base, n.Field, nil, sc, nil)
	case *parse.PipeNode:
		if len(n.Decl) > 0 {
			fb.c.diags.add(fb.def, n.Position(), 1,
				"variable declaration or assignment is not supported inside a parenthesized expression",
				"move the variable declaration or assignment to a separate action before this expression")
			return exprVal{}, false
		}
		return fb.evalValuePipe(n, sc, false)
	case *parse.IdentifierNode:
		return fb.evalIdentCall(n, nil, sc, nil, false)
	case *parse.StringNode:
		return exprVal{
			goExpr:    strconv.Quote(n.Text),
			typ:       types.Typ[types.UntypedString],
			isUntyped: true,
			constVal:  constant.MakeString(n.Text),
		}, true
	case *parse.BoolNode:
		return exprVal{
			goExpr:    strconv.FormatBool(n.True),
			typ:       types.Typ[types.UntypedBool],
			isUntyped: true,
			constVal:  constant.MakeBool(n.True),
		}, true
	case *parse.NumberNode:
		if kind, cv, ok := parseNumberLiteral(n.Text); ok {
			return exprVal{
				goExpr:    n.Text,
				typ:       types.Typ[kind],
				isUntyped: true,
				constVal:  cv,
			}, true
		}
		fb.c.diags.add(fb.def, n.Position(), len(n.Text), fmt.Sprintf("unsupported numeric literal %q", n.Text), "")
		return exprVal{}, false
	default:
		fb.c.diags.add(fb.def, node.Position(), 1, fmt.Sprintf("unsupported expression %T", node), "")
		return exprVal{}, false
	}
}

func (fb *funcBuilder) resolveVarBase(v *parse.VariableNode, sc scope) (exprVal, bool) {
	if len(v.Ident) == 0 {
		fb.c.diags.add(fb.def, v.Position(), 1, "empty variable reference", "")
		return exprVal{}, false
	}
	first := v.Ident[0]
	if first == "$" {
		if !sc.root.valid() {
			fb.c.diags.add(fb.def, v.Position(), 1, "template has no root data ($)", "")
			return exprVal{}, false
		}
		return sc.root, true
	}
	name := cleanVarName(first)
	entry, ok := sc.vars[name]
	if !ok {
		fb.c.diags.add(fb.def, v.Position(), len(first), fmt.Sprintf("undefined variable %s", first), "")
		return exprVal{}, false
	}
	*entry.used = true
	entry.val.markUsed()
	return entry.val, true
}

func (fb *funcBuilder) evalFieldOrMethodCall(pos parse.Pos, base exprVal, idents []string, argNodes []parse.Node, sc scope, pipedArg *exprVal) (exprVal, bool) {
	if !base.valid() {
		fb.c.diags.add(fb.def, pos, 1, "cannot access field on template with @data none", "")
		return exprVal{}, false
	}
	base.markUsed()

	cur := base
	for idx, field := range idents {
		isLast := idx == len(idents)-1
		addressable := cur.addressable || cur.isPtrVar
		sel, ok := types.LookupSelection(cur.typ, addressable, fb.c.lp.pkg, field)
		if !ok {
			if !addressable {
				if _, isPtr := types.Unalias(cur.typ).(*types.Pointer); !isPtr {
					if _, ptrOK := types.LookupSelection(cur.typ, true, fb.c.lp.pkg, field); ptrOK {
						fb.c.diags.add(fb.def, pos, len(field)+1,
							fmt.Sprintf("cannot call pointer-receiver method %s on non-addressable %s", field, fb.c.displayType(cur.typ)),
							"assign the value to a local variable first (e.g. {{$v := ...}}) or use a value receiver")
						return exprVal{}, false
					}
				}
			}
			fb.c.diags.add(fb.def, pos, len(field)+1,
				fmt.Sprintf("type %s has no field or method %s", fb.c.displayType(cur.typ), field), "")
			return exprVal{}, false
		}
		obj := sel.Obj()

		switch o := obj.(type) {
		case *types.Var:
			if isLast && (len(argNodes) > 0 || pipedArg != nil) {
				if sig, ok := o.Type().Underlying().(*types.Signature); ok {
					return fb.callSignature(pos, field, cur.selectExpr()+"."+field, sig, argNodes, sc, pipedArg, false)
				}
				fb.c.diags.add(fb.def, pos, len(field), fmt.Sprintf("field %s on %s is not callable", field, fb.c.displayType(cur.typ)), "")
				return exprVal{}, false
			}
			cur = exprVal{
				goExpr:      cur.selectExpr() + "." + field,
				typ:         o.Type(),
				addressable: cur.addressable || cur.isPtrVar || sel.Indirect(),
			}

		case *types.Func:
			sig := o.Type().(*types.Signature)
			var callArgs []parse.Node
			var callPiped *exprVal
			if isLast {
				callArgs = argNodes
				callPiped = pipedArg
			}
			var ok bool
			cur, ok = fb.callSignature(pos, field, cur.selectExpr()+"."+field, sig, callArgs, sc, callPiped, false)
			if !ok {
				return exprVal{}, false
			}
		}
	}
	return cur, true
}

func (fb *funcBuilder) evalIdentCall(id *parse.IdentifierNode, argNodes []parse.Node, sc scope, pipedArg *exprVal, allowScratch bool) (exprVal, bool) {
	name := id.Ident

	// Builtins.
	switch name {
	case "and", "or":
		fb.c.diags.add(fb.def, id.Position(), len(name),
			fmt.Sprintf("builtin %q is only supported as a boolean condition in if/else if", name),
			"compute fallback values in Go or use {{if ...}}...{{else}}...{{end}}")
		return exprVal{}, false
	case "not":
		args, ok := fb.evalArgsList(argNodes, sc, pipedArg)
		if !ok {
			return exprVal{}, false
		}
		if len(args) != 1 {
			fb.c.diags.add(fb.def, id.Position(), 3, "not expects exactly 1 argument", "")
			return exprVal{}, false
		}
		cond, ok := fb.truthinessExpr(id.Position(), args[0])
		if !ok {
			return exprVal{}, false
		}
		return exprVal{goExpr: "!(" + cond + ")", typ: types.Typ[types.Bool]}, true
	case "eq", "ne", "lt", "le", "gt", "ge":
		return fb.evalCompare(id, argNodes, sc, pipedArg)
	case "len":
		return fb.evalLen(id, argNodes, sc, pipedArg)
	case "index":
		return fb.evalIndex(id, argNodes, sc, pipedArg)
	case "raw":
		fb.c.diags.add(fb.def, id.Position(), 3,
			"builtin \"raw\" is not supported; trust boundaries belong in Go types",
			"use tpl.HTML, tpl.HTMLBytes, or html/template.HTML in your Go model or helper")
		return exprVal{}, false
	}

	// Lookup helper: first on receiver (-recv), then in target package scope.
	if fb.c.lp.recvType != nil {
		if sel, ok := types.LookupSelection(fb.c.lp.recvType, true, fb.c.lp.pkg, name); ok {
			switch o := sel.Obj().(type) {
			case *types.Func:
				sig := o.Type().(*types.Signature)
				return fb.callSignature(id.Position(), name, fb.c.lp.recvName+"."+name, sig, argNodes, sc, pipedArg, allowScratch)
			case *types.Var:
				if sig, ok := o.Type().Underlying().(*types.Signature); ok {
					return fb.callSignature(id.Position(), name, fb.c.lp.recvName+"."+name, sig, argNodes, sc, pipedArg, allowScratch)
				}
			}
		}
	}

	if obj := fb.c.lp.pkg.Scope().Lookup(name); obj != nil {
		if fb.c.lp.recvName != "" && name == fb.c.lp.recvName {
			fb.c.diags.add(fb.def, id.Position(), len(name),
				fmt.Sprintf("package helper %q is shadowed by receiver name %q", name, fb.c.lp.recvName),
				fmt.Sprintf("choose a different receiver name in -recv (e.g. -recv \"r %s\")", fb.c.lp.recvTypeExpr))
			return exprVal{}, false
		}
		switch o := obj.(type) {
		case *types.Func:
			sig := o.Type().(*types.Signature)
			return fb.callSignature(id.Position(), name, name, sig, argNodes, sc, pipedArg, allowScratch)
		case *types.Var:
			if sig, ok := o.Type().Underlying().(*types.Signature); ok {
				return fb.callSignature(id.Position(), name, name, sig, argNodes, sc, pipedArg, allowScratch)
			}
		}
	}

	fb.c.diags.add(fb.def, id.Position(), len(name),
		fmt.Sprintf("unknown function %q", name),
		"define it on the receiver or in package "+fb.c.lp.pkgName)
	return exprVal{}, false
}

func (fb *funcBuilder) callSignature(pos parse.Pos, name, callExpr string, sig *types.Signature, argNodes []parse.Node, sc scope, pipedArg *exprVal, allowScratch bool) (exprVal, bool) {
	if sig.TypeParams().Len() > 0 {
		fb.c.diags.add(fb.def, pos, len(name),
			fmt.Sprintf("generic function %q cannot be called from templates", name),
			"wrap it in a non-generic helper function in Go")
		return exprVal{}, false
	}
	if sig.Results().Len() != 1 {
		fb.c.diags.add(fb.def, pos, len(name),
			fmt.Sprintf("function %q must return exactly 1 value (returns %d)", name, sig.Results().Len()),
			"compute error-returning logic in Go before rendering")
		return exprVal{}, false
	}

	isScratch := sig.Params().Len() >= 1 && fb.c.isScratchType(sig.Params().At(0).Type())
	if isScratch {
		resType := sig.Results().At(0).Type()
		if !isByteSliceAssignable(resType) {
			fb.c.diags.add(fb.def, pos, len(name),
				fmt.Sprintf("scratch helper %q must return []byte or a named []byte type (got %s)", name, fb.c.displayType(resType)), "")
			return exprVal{}, false
		}
		if !allowScratch {
			fb.c.diags.add(fb.def, pos, len(name),
				fmt.Sprintf("scratch helper %q may only be used as the final output expression of an action", name),
				"use a regular string-returning helper to store or pass the value")
			return exprVal{}, false
		}
	}

	args, ok := fb.evalArgsList(argNodes, sc, pipedArg)
	if !ok {
		return exprVal{}, false
	}

	paramOffset := 0
	if isScratch {
		paramOffset = 1
	}
	wantParams := sig.Params().Len() - paramOffset
	if sig.Variadic() {
		if len(args) < wantParams-1 {
			fb.c.diags.add(fb.def, pos, len(name),
				fmt.Sprintf("function %q expects at least %d argument(s), got %d", name, wantParams-1, len(args)), "")
			return exprVal{}, false
		}
	} else if len(args) != wantParams {
		fb.c.diags.add(fb.def, pos, len(name),
			fmt.Sprintf("function %q expects %d argument(s), got %d", name, wantParams, len(args)), "")
		return exprVal{}, false
	}

	var goArgs []string
	if isScratch {
		goArgs = append(goArgs, fb.c.writerVar+".Scratch()")
	}
	for i, arg := range args {
		var pType types.Type
		if sig.Variadic() && i >= wantParams-1 {
			pType = sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice).Elem()
		} else {
			pType = sig.Params().At(paramOffset + i).Type()
		}
		adapted, ok := fb.adaptCallArg(pos, name, i+1, arg, pType)
		if !ok {
			return exprVal{}, false
		}
		goArgs = append(goArgs, adapted)
	}

	return exprVal{
		goExpr:      fmt.Sprintf("%s(%s)", callExpr, strings.Join(goArgs, ", ")),
		typ:         sig.Results().At(0).Type(),
		isScratch:   isScratch,
		scratchName: name,
	}, true
}

func (fb *funcBuilder) adaptCallArg(pos parse.Pos, fnName string, idx int, arg exprVal, want types.Type) (string, bool) {
	if fb.c.canAssignValue(arg, want) {
		return arg.valExpr(), true
	}
	if wantPtr, ok := types.Unalias(want).(*types.Pointer); ok && types.Identical(arg.typ, wantPtr.Elem()) {
		if arg.isPtrVar {
			return arg.goExpr, true
		}
		if arg.addressable {
			return "&" + arg.goExpr, true
		}
		return fb.newExpr(pos, arg.valExpr())
	}
	fb.c.diags.add(fb.def, pos, len(fnName),
		fb.assignErrorMsg(arg, want, fmt.Sprintf("argument %d to %q has type %s, want %s", idx, fnName, fb.c.displayType(arg.typ), fb.c.displayType(want))), "")
	return "", false
}

func (fb *funcBuilder) evalArgsList(argNodes []parse.Node, sc scope, pipedArg *exprVal) ([]exprVal, bool) {
	args := make([]exprVal, 0, len(argNodes)+1)
	for _, an := range argNodes {
		v, ok := fb.evalArgNode(an, sc)
		if !ok {
			return nil, false
		}
		if v.isScratch {
			fb.c.diags.add(fb.def, an.Position(), len(v.scratchName),
				fmt.Sprintf("scratch helper %q may only be used as the final output expression of an action", v.scratchName), "")
			return nil, false
		}
		args = append(args, v)
	}
	if pipedArg != nil {
		args = append(args, *pipedArg)
	}
	return args, true
}

func (fb *funcBuilder) evalCompare(id *parse.IdentifierNode, argNodes []parse.Node, sc scope, pipedArg *exprVal) (exprVal, bool) {
	args, ok := fb.evalArgsList(argNodes, sc, pipedArg)
	if !ok {
		return exprVal{}, false
	}
	if len(args) != 2 {
		fb.c.diags.add(fb.def, id.Position(), len(id.Ident), fmt.Sprintf("%s expects exactly 2 arguments, got %d", id.Ident, len(args)), "")
		return exprVal{}, false
	}
	a, b := args[0], args[1]
	op := map[string]string{
		"eq": "==", "ne": "!=", "lt": "<", "le": "<=", "gt": ">", "ge": ">=",
	}[id.Ident]

	// Handle nil comparisons (eq/ne with nil against nilable types).
	if a.isNil || b.isNil {
		if id.Ident != "eq" && id.Ident != "ne" {
			fb.c.diags.add(fb.def, id.Position(), len(id.Ident), fmt.Sprintf("cannot use %s with nil", id.Ident), "")
			return exprVal{}, false
		}
		other := a
		if a.isNil {
			other = b
		}
		if other.isNil || !isNilableType(other.typ) {
			fb.c.diags.add(fb.def, id.Position(), len(id.Ident),
				fmt.Sprintf("cannot compare %s with nil", fb.c.displayType(other.typ)), "")
			return exprVal{}, false
		}
		return exprVal{
			goExpr:     fmt.Sprintf("%s %s %s", a.operandExpr(), op, b.operandExpr()),
			typ:        types.Typ[types.Bool],
			isCompound: true,
		}, true
	}

	if !canAssign(a, b.typ) && !canAssign(b, a.typ) {
		msg := fmt.Sprintf("cannot compare %s and %s with %s", fb.c.displayType(a.typ), fb.c.displayType(b.typ), id.Ident)
		if a.isUntyped && a.constVal != nil && !b.isUntyped {
			msg = fb.assignErrorMsg(a, b.typ, msg)
		} else if b.isUntyped && b.constVal != nil && !a.isUntyped {
			msg = fb.assignErrorMsg(b, a.typ, msg)
		}
		fb.c.diags.add(fb.def, id.Position(), len(id.Ident), msg, "")
		return exprVal{}, false
	}

	if id.Ident == "eq" || id.Ident == "ne" {
		if !a.isUntyped && !types.Comparable(a.typ) {
			fb.c.diags.add(fb.def, id.Position(), 2, fmt.Sprintf("type %s is not comparable", fb.c.displayType(a.typ)), "")
			return exprVal{}, false
		}
		if !b.isUntyped && !types.Comparable(b.typ) {
			fb.c.diags.add(fb.def, id.Position(), 2, fmt.Sprintf("type %s is not comparable", fb.c.displayType(b.typ)), "")
			return exprVal{}, false
		}
	} else {
		checkType := a.typ
		if a.isUntyped {
			checkType = b.typ
		}
		if !isOrderedType(checkType) {
			fb.c.diags.add(fb.def, id.Position(), 2, fmt.Sprintf("type %s is not ordered for %s", fb.c.displayType(checkType), id.Ident), "")
			return exprVal{}, false
		}
	}

	return exprVal{
		goExpr:     fmt.Sprintf("%s %s %s", a.operandExpr(), op, b.operandExpr()),
		typ:        types.Typ[types.Bool],
		isCompound: true,
	}, true
}

func (fb *funcBuilder) evalLen(id *parse.IdentifierNode, argNodes []parse.Node, sc scope, pipedArg *exprVal) (exprVal, bool) {
	args, ok := fb.evalArgsList(argNodes, sc, pipedArg)
	if !ok {
		return exprVal{}, false
	}
	if len(args) != 1 {
		fb.c.diags.add(fb.def, id.Position(), 3, fmt.Sprintf("len expects 1 argument, got %d", len(args)), "")
		return exprVal{}, false
	}
	t := args[0].typ.Underlying()
	switch u := t.(type) {
	case *types.Slice, *types.Array, *types.Map:
	case *types.Basic:
		if u.Info()&types.IsString == 0 {
			fb.c.diags.add(fb.def, id.Position(), 3, fmt.Sprintf("cannot take len of %s", fb.c.displayType(args[0].typ)), "")
			return exprVal{}, false
		}
	default:
		fb.c.diags.add(fb.def, id.Position(), 3, fmt.Sprintf("cannot take len of %s", fb.c.displayType(args[0].typ)), "")
		return exprVal{}, false
	}
	return exprVal{goExpr: "len(" + args[0].valExpr() + ")", typ: types.Typ[types.Int]}, true
}

func (fb *funcBuilder) evalIndex(id *parse.IdentifierNode, argNodes []parse.Node, sc scope, pipedArg *exprVal) (exprVal, bool) {
	args, ok := fb.evalArgsList(argNodes, sc, pipedArg)
	if !ok {
		return exprVal{}, false
	}
	if len(args) < 2 {
		fb.c.diags.add(fb.def, id.Position(), 5, "index expects a collection and at least 1 key/index", "")
		return exprVal{}, false
	}
	cur := args[0]
	for _, key := range args[1:] {
		switch u := cur.typ.Underlying().(type) {
		case *types.Slice:
			if !isIntegerType(key.typ) {
				fb.c.diags.add(fb.def, id.Position(), 5, fmt.Sprintf("slice index must be integer, got %s", fb.c.displayType(key.typ)), "")
				return exprVal{}, false
			}
			if !fb.checkConstIndex(id.Position(), key, -1, cur.typ) {
				return exprVal{}, false
			}
			cur = exprVal{
				goExpr:      fmt.Sprintf("%s[%s]", cur.valExpr(), key.valExpr()),
				typ:         u.Elem(),
				addressable: true,
			}
		case *types.Array:
			if !isIntegerType(key.typ) {
				fb.c.diags.add(fb.def, id.Position(), 5, fmt.Sprintf("array index must be integer, got %s", fb.c.displayType(key.typ)), "")
				return exprVal{}, false
			}
			if !fb.checkConstIndex(id.Position(), key, u.Len(), cur.typ) {
				return exprVal{}, false
			}
			cur = exprVal{
				goExpr:      fmt.Sprintf("%s[%s]", cur.valExpr(), key.valExpr()),
				typ:         u.Elem(),
				addressable: cur.addressable,
			}
		case *types.Map:
			if !canAssign(key, u.Key()) {
				fb.c.diags.add(fb.def, id.Position(), 5,
					fb.assignErrorMsg(key, u.Key(), fmt.Sprintf("cannot use %s as map key of type %s", fb.c.displayType(key.typ), fb.c.displayType(u.Key()))), "")
				return exprVal{}, false
			}
			cur = exprVal{
				goExpr:      fmt.Sprintf("%s[%s]", cur.valExpr(), key.valExpr()),
				typ:         u.Elem(),
				addressable: false,
			}
		default:
			fb.c.diags.add(fb.def, id.Position(), 5, fmt.Sprintf("cannot index value of type %s", fb.c.displayType(cur.typ)), "")
			return exprVal{}, false
		}
	}
	return cur, true
}

// --- Boolean condition evaluation (if / else if) ---

func (fb *funcBuilder) evalBoolPipe(pipe *parse.PipeNode, sc scope) (string, bool) {
	if pipe == nil || len(pipe.Cmds) == 0 {
		fb.c.diags.add(fb.def, pipe.Position(), 1, "empty condition", "")
		return "", false
	}
	if len(pipe.Decl) > 0 {
		fb.c.diags.add(fb.def, pipe.Position(), 1,
			"variable declaration or assignment is not supported inside a parenthesized expression",
			"move the variable declaration or assignment to a separate action before this condition")
		return "", false
	}
	if len(pipe.Cmds) == 1 {
		cmd := pipe.Cmds[0]
		if len(cmd.Args) == 1 {
			if inner, ok := cmd.Args[0].(*parse.PipeNode); ok {
				return fb.evalBoolPipe(inner, sc)
			}
		}
		if len(cmd.Args) > 0 {
			if id, ok := cmd.Args[0].(*parse.IdentifierNode); ok {
				switch id.Ident {
				case "and", "or":
					if len(cmd.Args) < 2 {
						fb.c.diags.add(fb.def, id.Position(), len(id.Ident), fmt.Sprintf("%s expects at least 1 argument", id.Ident), "")
						return "", false
					}
					op := " && "
					if id.Ident == "or" {
						op = " || "
					}
					parts := make([]string, 0, len(cmd.Args)-1)
					for _, arg := range cmd.Args[1:] {
						cExpr, ok := fb.evalBoolArg(arg, sc)
						if !ok {
							return "", false
						}
						parts = append(parts, wrapIfCompound(cExpr))
					}
					return strings.Join(parts, op), true
				case "not":
					if len(cmd.Args) != 2 {
						fb.c.diags.add(fb.def, id.Position(), 3, "not expects 1 argument", "")
						return "", false
					}
					cExpr, ok := fb.evalBoolArg(cmd.Args[1], sc)
					if !ok {
						return "", false
					}
					if isSimpleExpr(cExpr) {
						return "!" + cExpr, true
					}
					return "!(" + cExpr + ")", true
				}
			}
		}
	}
	val, ok := fb.evalValuePipe(pipe, sc, false)
	if !ok {
		return "", false
	}
	return fb.truthinessExpr(pipe.Position(), val)
}

func (fb *funcBuilder) evalBoolArg(node parse.Node, sc scope) (string, bool) {
	if pipe, ok := node.(*parse.PipeNode); ok {
		return fb.evalBoolPipe(pipe, sc)
	}
	val, ok := fb.evalArgNode(node, sc)
	if !ok {
		return "", false
	}
	return fb.truthinessExpr(node.Position(), val)
}

func (fb *funcBuilder) truthinessExpr(pos parse.Pos, val exprVal) (string, bool) {
	return fb.truthinessExprHint(pos, val, "")
}

func (fb *funcBuilder) truthinessExprHint(pos parse.Pos, val exprVal, structHint string) (string, bool) {
	if !val.valid() {
		return "", false
	}
	expr := val.valExpr()
	switch u := val.typ.Underlying().(type) {
	case *types.Basic:
		info := u.Info()
		switch {
		case info&types.IsBoolean != 0:
			if !val.isUntyped && !types.Identical(val.typ, types.Typ[types.Bool]) {
				return "bool(" + expr + ")", true
			}
			return expr, true
		case info&types.IsString != 0:
			return expr + ` != ""`, true
		case info&(types.IsInteger|types.IsFloat) != 0:
			return expr + " != 0", true
		}
	case *types.Slice, *types.Array, *types.Map:
		return "len(" + expr + ") > 0", true
	case *types.Pointer, *types.Interface, *types.Signature:
		return expr + " != nil", true
	case *types.Struct:
		hint := structHint
		if hint == "" {
			hint = "check a specific field (e.g. .Field.URL) or use a pointer"
		}
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("struct value of type %s cannot be used as a condition", fb.c.displayType(val.typ)),
			hint)
		return "", false
	}
	fb.c.diags.add(fb.def, pos, 1, fmt.Sprintf("type %s cannot be used as a boolean condition", fb.c.displayType(val.typ)), "")
	return "", false
}

func withStructHint(pipe *parse.PipeNode) string {
	varName := "$x"
	expr := "..."
	op := ":="
	if pipe != nil {
		if len(pipe.Decl) == 1 && len(pipe.Decl[0].Ident) > 0 {
			varName = pipe.Decl[0].Ident[0]
		}
		if pipe.IsAssign {
			op = "="
		}
		if len(pipe.Cmds) > 0 {
			parts := make([]string, 0, len(pipe.Cmds))
			for _, cmd := range pipe.Cmds {
				parts = append(parts, cmd.String())
			}
			cand := strings.TrimSpace(strings.Join(parts, " | "))
			if cand != "" && !strings.ContainsAny(cand, "\n\r") && len(cand) <= 60 {
				expr = cand
			}
		}
	}
	return fmt.Sprintf("to bind a value, use {{%s %s %s}} and refer to its fields as {{%s.Field}}", varName, op, expr, varName)
}

// --- Typed output writing (HTML5 ActionKind x Go type) ---

type valueClass uint8

const (
	clsUnsupported valueClass = iota
	clsTrustedHTML
	clsTrustedHTMLBytes
	clsJSON
	clsJSONPtr
	clsString
	clsBytes
	clsInt
	clsUint
	clsFloat
	clsBool
)

func (c *checker) classifyType(t types.Type) valueClass {
	// Always check trusted named types BEFORE inspecting .Underlying().
	if c.isNamedInPkg(t, c.runtimeImport, "HTML") || c.isNamedInPkg(t, "html/template", "HTML") {
		return clsTrustedHTML
	}
	if c.isNamedInPkg(t, c.runtimeImport, "HTMLBytes") {
		return clsTrustedHTMLBytes
	}
	if c.isNamedInPkg(t, c.runtimeImport, "JSON") {
		return clsJSON
	}
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok && c.isNamedInPkg(ptr.Elem(), c.runtimeImport, "JSON") {
		return clsJSONPtr
	}

	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.String, types.UntypedString:
			return clsString
		case types.Bool, types.UntypedBool:
			return clsBool
		case types.Int, types.Int8, types.Int16, types.Int32, types.Int64, types.UntypedInt, types.UntypedRune:
			return clsInt
		case types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64, types.Uintptr:
			return clsUint
		case types.Float32, types.Float64, types.UntypedFloat:
			return clsFloat
		}
	case *types.Slice:
		if isByteSliceAssignable(t) {
			return clsBytes
		}
	}
	return clsUnsupported
}

func (c *checker) scalarPtrElem(t types.Type) (types.Type, bool) {
	ptr, ok := t.Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	elem := ptr.Elem()
	switch c.classifyType(elem) {
	case clsString, clsInt, clsUint, clsFloat, clsBool:
		return elem, true
	}
	return nil, false
}

func (fb *funcBuilder) emitScalarPtr(val exprVal, elemType types.Type, writeNonNil func(exprVal), writeNil func()) {
	expr := val.valExpr()
	ptrExpr := expr
	if isBareIdent(expr) {
		fb.line("if %s != nil {", ptrExpr)
	} else {
		vName := fb.freshName("v")
		ptrExpr = vName
		fb.line("if %s := %s; %s != nil {", vName, expr, vName)
	}
	fb.indent++
	writeNonNil(exprVal{goExpr: "*" + ptrExpr, typ: elemType})
	fb.indent--
	if writeNil != nil {
		fb.line("} else {")
		fb.indent++
		writeNil()
		fb.indent--
	}
	fb.line("}")
}

func (fb *funcBuilder) emitTextWrite(pos parse.Pos, val exprVal) {
	if elemType, ok := fb.c.scalarPtrElem(val.typ); ok {
		fb.emitScalarPtr(val, elemType, func(deref exprVal) {
			fb.emitTextWrite(pos, deref)
		}, nil)
		return
	}
	cls := fb.c.classifyType(val.typ)
	if val.isUntyped && val.constVal != nil {
		var targetType types.Type
		switch cls {
		case clsInt:
			targetType = types.Typ[types.Int]
		case clsFloat:
			targetType = types.Typ[types.Float64]
		}
		if targetType != nil && !constRepresentable(val.constVal, targetType) {
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("constant %s overflows %s", val.goExpr, fb.c.displayType(targetType)), "")
			return
		}
	}

	expr := val.valExpr()
	tw := fb.c.writerVar

	switch cls {
	case clsUnsupported:
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("cannot render value of type %s directly", fb.c.displayType(val.typ)),
			"select a string, []byte, numeric, or bool field/method")
	case clsTrustedHTML, clsTrustedHTMLBytes:
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("HTML type %s cannot be rendered in a text template", fb.c.displayType(val.typ)),
			"use a plain string or []byte in text templates")
	case clsJSON, clsJSONPtr:
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("type %s may only be rendered inside <script type=\"application/json\"> in an HTML template", fb.c.displayType(val.typ)),
			"use a plain string or []byte in text templates")
	case clsString, clsBytes:
		fb.line("%s.Raw(%s)", tw, expr)
	case clsInt:
		fb.line("%s.Int(%s)", tw, expr)
	case clsUint:
		fb.line("%s.Uint(%s)", tw, expr)
	case clsFloat:
		fb.line("%s.Float(%s)", tw, expr)
	case clsBool:
		fb.line("%s.Bool(%s)", tw, expr)
	}
}

func (fb *funcBuilder) emitTypedWrite(pos parse.Pos, kind htmlctx.ActionKind, val exprVal) {
	if elemType, ok := fb.c.scalarPtrElem(val.typ); ok {
		var nilFallback func()
		if kind == htmlctx.ActionSrcSetURL {
			nilFallback = func() {
				fb.line(`%s.SrcSetURL("")`, fb.c.writerVar)
			}
		}
		fb.emitScalarPtr(val, elemType, func(deref exprVal) {
			fb.emitTypedValue(pos, kind, deref, val.typ)
		}, nilFallback)
		return
	}
	fb.emitTypedValue(pos, kind, val, val.typ)
}

func (fb *funcBuilder) emitTypedValue(pos parse.Pos, kind htmlctx.ActionKind, val exprVal, origType types.Type) {
	cls := fb.c.classifyType(val.typ)
	if val.isUntyped && val.constVal != nil {
		var targetType types.Type
		switch cls {
		case clsInt:
			targetType = types.Typ[types.Int]
		case clsFloat:
			targetType = types.Typ[types.Float64]
		}
		if targetType != nil && !constRepresentable(val.constVal, targetType) {
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("constant %s overflows %s", val.goExpr, fb.c.displayType(targetType)), "")
			return
		}
	}
	expr := val.valExpr()
	tw := fb.c.writerVar

	if cls == clsUnsupported {
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("cannot render value of type %s directly", fb.c.displayType(origType)),
			"select a string, []byte, numeric, bool, or trusted field/method")
		return
	}

	// JSON script block: ONLY tpl.JSON or *tpl.JSON.
	if kind == htmlctx.ActionScriptJSON {
		switch cls {
		case clsJSON:
			fb.line("%s.JSON(%s)", tw, expr)
		case clsJSONPtr:
			fb.line("%s.JSONPtr(%s)", tw, expr)
		default:
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("<script type=\"application/json\"> requires tpl.JSON or *tpl.JSON, got %s", fb.c.displayType(origType)),
				"serialize the data in Go with tpl.MarshalJSON or tpl.RawJSON")
		}
		return
	}

	// JSON values are forbidden outside <script type="application/json">.
	if cls == clsJSON || cls == clsJSONPtr {
		fb.c.diags.add(fb.def, pos, 1,
			fmt.Sprintf("type %s may only be rendered inside <script type=\"application/json\">", fb.c.displayType(origType)), "")
		return
	}

	// Trusted HTML is ONLY allowed in HTML text position (ActionHTML).
	if cls == clsTrustedHTML || cls == clsTrustedHTMLBytes {
		if kind != htmlctx.ActionHTML {
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("trusted HTML type %s is only allowed in HTML text context, not in %s", fb.c.displayType(origType), kind),
				"use a plain string or []byte for attributes, URLs, and RCDATA elements like <textarea>")
			return
		}
		fb.line("%s.Raw(%s)", tw, expr)
		return
	}

	// style="..." allows ONLY numeric Go types.
	if kind == htmlctx.ActionStyleAttr {
		switch cls {
		case clsInt:
			fb.line("%s.Int(%s)", tw, expr)
		case clsUint:
			fb.line("%s.Uint(%s)", tw, expr)
		case clsFloat:
			fb.line("%s.Float(%s)", tw, expr)
		default:
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("only numeric Go types are allowed inside style=\"...\", got %s", fb.c.displayType(origType)),
				"move dynamic styles to CSS classes instead")
		}
		return
	}

	// srcset URL candidate: string or []byte only.
	if kind == htmlctx.ActionSrcSetURL {
		switch cls {
		case clsString, clsBytes:
			fb.line("%s.SrcSetURL(%s)", tw, expr)
		default:
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("srcset URL requires string or []byte, got %s", fb.c.displayType(origType)), "")
		}
		return
	}

	// Whole URL attribute: string or []byte only.
	if kind == htmlctx.ActionURLWhole {
		switch cls {
		case clsString, clsBytes:
			fb.line("%s.URLAttr(%s)", tw, expr)
		default:
			fb.c.diags.add(fb.def, pos, 1,
				fmt.Sprintf("complete URL attribute requires string or []byte, got %s", fb.c.displayType(origType)), "")
		}
		return
	}

	// Primitives in HTML, RCDATA, Attr, URLPath, URLQuery, URLFrag.
	switch cls {
	case clsInt:
		fb.line("%s.Int(%s)", tw, expr)
		return
	case clsUint:
		fb.line("%s.Uint(%s)", tw, expr)
		return
	case clsBool:
		fb.line("%s.Bool(%s)", tw, expr)
		return
	case clsFloat:
		if kind == htmlctx.ActionURLQuery {
			fb.line("%s.FloatQuery(%s)", tw, expr)
		} else {
			fb.line("%s.Float(%s)", tw, expr)
		}
		return
	}

	// Strings and []byte by HTML context.
	var method string
	switch kind {
	case htmlctx.ActionHTML, htmlctx.ActionRCDATA:
		method = "HTML"
	case htmlctx.ActionAttr:
		method = "Attr"
	case htmlctx.ActionURLPath:
		method = "URLPath"
	case htmlctx.ActionURLQuery:
		method = "URLQuery"
	case htmlctx.ActionURLFrag:
		method = "URLFrag"
	default:
		fb.c.diags.add(fb.def, pos, 1, fmt.Sprintf("unsupported output context %s", kind), "")
		return
	}
	fb.line("%s.%s(%s)", tw, method, expr)
}

// --- Type and AST helpers ---

func (c *checker) isScratchType(t types.Type) bool {
	return c.isNamedInPkg(t, c.runtimeImport, "Scratch")
}

func (c *checker) isNamedInPkg(t types.Type, pkgPath, name string) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	return obj.Pkg().Path() == pkgPath && obj.Name() == name
}

func isNilableType(t types.Type) bool {
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Interface, *types.Signature, *types.Chan:
		return true
	}
	return false
}

var byteSliceType = types.NewSlice(types.Universe.Lookup("byte").Type())

func isByteSliceAssignable(t types.Type) bool {
	if _, isSlice := t.Underlying().(*types.Slice); !isSlice {
		return false
	}
	return types.AssignableTo(t, byteSliceType)
}

func parseNumberLiteral(text string) (types.BasicKind, constant.Value, bool) {
	neg := false
	hasPlus := false
	u := text
	if strings.HasPrefix(u, "-") {
		neg = true
		u = u[1:]
	} else if strings.HasPrefix(u, "+") {
		hasPlus = true
		u = u[1:]
	}
	if u == "" || strings.HasSuffix(u, "i") {
		return 0, nil, false
	}
	var tok token.Token
	var kind types.BasicKind
	switch {
	case strings.HasPrefix(u, "'"):
		if neg || hasPlus {
			return 0, nil, false
		}
		tok = token.CHAR
		kind = types.UntypedRune
	case strings.HasPrefix(u, "0x") || strings.HasPrefix(u, "0X"):
		if strings.ContainsAny(u, ".pP") {
			tok = token.FLOAT
			kind = types.UntypedFloat
		} else {
			tok = token.INT
			kind = types.UntypedInt
		}
	default:
		if strings.ContainsAny(u, ".eE") {
			tok = token.FLOAT
			kind = types.UntypedFloat
		} else {
			tok = token.INT
			kind = types.UntypedInt
		}
	}
	cv := constant.MakeFromLiteral(u, tok, 0)
	if cv.Kind() == constant.Unknown {
		return 0, nil, false
	}
	if neg {
		cv = constant.UnaryOp(token.SUB, cv, 0)
	}
	return kind, cv, true
}

func constRepresentable(v constant.Value, target types.Type) bool {
	if v == nil || v.Kind() == constant.Unknown {
		return false
	}
	b, ok := target.Underlying().(*types.Basic)
	if !ok {
		return false
	}
	switch b.Kind() {
	case types.Int8, types.Int16, types.Int32, types.Int64, types.Int:
		iv := constant.ToInt(v)
		if iv.Kind() != constant.Int {
			return false
		}
		i64, exact := constant.Int64Val(iv)
		if !exact {
			return false
		}
		switch b.Kind() {
		case types.Int8:
			return i64 >= math.MinInt8 && i64 <= math.MaxInt8
		case types.Int16:
			return i64 >= math.MinInt16 && i64 <= math.MaxInt16
		case types.Int32:
			return i64 >= math.MinInt32 && i64 <= math.MaxInt32
		case types.Int:
			if strconv.IntSize == 32 {
				return i64 >= math.MinInt32 && i64 <= math.MaxInt32
			}
			return true
		default:
			return true
		}
	case types.Uint8, types.Uint16, types.Uint32, types.Uint64, types.Uint, types.Uintptr:
		iv := constant.ToInt(v)
		if iv.Kind() != constant.Int {
			return false
		}
		u64, exact := constant.Uint64Val(iv)
		if !exact {
			return false
		}
		switch b.Kind() {
		case types.Uint8:
			return u64 <= math.MaxUint8
		case types.Uint16:
			return u64 <= math.MaxUint16
		case types.Uint32:
			return u64 <= math.MaxUint32
		case types.Uint, types.Uintptr:
			if strconv.IntSize == 32 {
				return u64 <= math.MaxUint32
			}
			return true
		default:
			return true
		}
	case types.Float32:
		fv := constant.ToFloat(v)
		if fv.Kind() != constant.Float {
			return false
		}
		f32, _ := constant.Float32Val(fv)
		return !math.IsInf(float64(f32), 0)
	case types.Float64:
		fv := constant.ToFloat(v)
		if fv.Kind() != constant.Float {
			return false
		}
		f64, _ := constant.Float64Val(fv)
		return !math.IsInf(f64, 0)
	case types.String:
		return v.Kind() == constant.String
	case types.Bool:
		return v.Kind() == constant.Bool
	}
	return false
}

func canAssign(val exprVal, target types.Type) bool {
	if val.isNil {
		return isNilableType(target)
	}
	if val.isUntyped && val.constVal != nil {
		if _, isIface := target.Underlying().(*types.Interface); isIface {
			defType := types.Default(val.typ)
			return types.AssignableTo(defType, target) && constRepresentable(val.constVal, defType)
		}
		tb, ok := target.Underlying().(*types.Basic)
		if !ok {
			return false
		}
		vb, vok := val.typ.(*types.Basic)
		if !vok {
			return false
		}
		if tb.Info()&types.IsUntyped != 0 {
			switch {
			case vb.Info()&types.IsNumeric != 0 && tb.Info()&types.IsNumeric != 0:
				return true
			case vb.Info()&types.IsString != 0 && tb.Info()&types.IsString != 0:
				return true
			case vb.Info()&types.IsBoolean != 0 && tb.Info()&types.IsBoolean != 0:
				return true
			default:
				return false
			}
		}
		switch {
		case tb.Info()&types.IsNumeric != 0:
			return vb.Info()&types.IsNumeric != 0 && constRepresentable(val.constVal, target)
		case tb.Info()&types.IsString != 0:
			return vb.Info()&types.IsString != 0
		case tb.Info()&types.IsBoolean != 0:
			return vb.Info()&types.IsBoolean != 0
		default:
			return false
		}
	}
	return types.AssignableTo(val.typ, target)
}

type trustKind uint8

const (
	trustNone trustKind = iota
	trustHTML
	trustHTMLBytes
	trustJSON
)

func (c *checker) trustKind(t types.Type) trustKind {
	if t == nil {
		return trustNone
	}
	if c.isNamedInPkg(t, c.runtimeImport, "HTML") || c.isNamedInPkg(t, "html/template", "HTML") {
		return trustHTML
	}
	if c.isNamedInPkg(t, c.runtimeImport, "HTMLBytes") {
		return trustHTMLBytes
	}
	if c.isNamedInPkg(t, c.runtimeImport, "JSON") {
		return trustJSON
	}
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok && c.isNamedInPkg(ptr.Elem(), c.runtimeImport, "JSON") {
		return trustJSON
	}
	return trustNone
}

// canAssignValue checks Go assignability plus trusted-type boundary isolation
// (preventing implicit []byte <-> tpl.HTMLBytes or untyped string -> tpl.HTML
// conversions across template calls, variable assignments, and helper arguments).
func (c *checker) canAssignValue(val exprVal, target types.Type) bool {
	if !val.isNil {
		srcTrust := c.trustKind(val.typ)
		dstTrust := c.trustKind(target)
		if srcTrust != dstTrust {
			// Allow passing a trusted value to an interface parameter (e.g. any),
			// but never implicitly add or strip trust between concrete types.
			if dstTrust != trustNone {
				return false
			}
			if _, isIface := target.Underlying().(*types.Interface); !isIface {
				return false
			}
		}
	}
	return canAssign(val, target)
}

func (fb *funcBuilder) assignErrorMsg(val exprVal, target types.Type, fallback string) string {
	if !val.isNil {
		srcTrust := fb.c.trustKind(val.typ)
		dstTrust := fb.c.trustKind(target)
		if srcTrust != dstTrust && canAssign(val, target) {
			return fmt.Sprintf("%s (cannot mix trusted type %s with %s; convert explicitly in Go)",
				fallback, fb.c.displayType(target), fb.c.displayType(val.typ))
		}
	}
	if val.isUntyped && val.constVal != nil {
		if vb, ok := val.typ.(*types.Basic); ok && vb.Info()&types.IsNumeric != 0 {
			if tb, ok := target.Underlying().(*types.Basic); ok && tb.Info()&types.IsNumeric != 0 && !constRepresentable(val.constVal, target) {
				return fmt.Sprintf("constant %s cannot be represented as %s", val.goExpr, fb.c.displayType(target))
			}
		}
	}
	return fallback
}

func (fb *funcBuilder) checkConstIndex(pos parse.Pos, key exprVal, arrLen int64, containerType types.Type) bool {
	if key.constVal == nil {
		return true
	}
	iv := constant.ToInt(key.constVal)
	if iv.Kind() != constant.Int {
		fb.c.diags.add(fb.def, pos, 5, fmt.Sprintf("index %s must be an integer", key.goExpr), "")
		return false
	}
	if constant.Sign(iv) < 0 {
		fb.c.diags.add(fb.def, pos, 5, fmt.Sprintf("index %s must be non-negative", key.goExpr), "")
		return false
	}
	if !constRepresentable(iv, types.Typ[types.Int]) {
		fb.c.diags.add(fb.def, pos, 5, fmt.Sprintf("index %s overflows int", key.goExpr), "")
		return false
	}
	if arrLen >= 0 {
		i64, _ := constant.Int64Val(iv)
		if i64 >= arrLen {
			fb.c.diags.add(fb.def, pos, 5,
				fmt.Sprintf("index %d out of bounds for %s (length %d)", i64, fb.c.displayType(containerType), arrLen), "")
			return false
		}
	}
	return true
}

func listAssignsVar(list *parse.ListNode, name string) bool {
	if list == nil || name == "" {
		return false
	}
	for _, n := range list.Nodes {
		if nodeAssignsVar(n, name) {
			return true
		}
	}
	return false
}

func nodeAssignsVar(node parse.Node, name string) bool {
	switch n := node.(type) {
	case *parse.ActionNode:
		return pipeAssignsVar(n.Pipe, name)
	case *parse.IfNode:
		return pipeAssignsVar(n.Pipe, name) || listAssignsVar(n.List, name) || listAssignsVar(n.ElseList, name)
	case *parse.WithNode:
		return pipeAssignsVar(n.Pipe, name) || listAssignsVar(n.List, name) || listAssignsVar(n.ElseList, name)
	case *parse.RangeNode:
		return pipeAssignsVar(n.Pipe, name) || listAssignsVar(n.List, name) || listAssignsVar(n.ElseList, name)
	default:
		return false
	}
}

func pipeAssignsVar(pipe *parse.PipeNode, name string) bool {
	if pipe == nil || !pipe.IsAssign {
		return false
	}
	for _, d := range pipe.Decl {
		if len(d.Ident) > 0 && cleanVarName(d.Ident[0]) == name {
			return true
		}
	}
	return false
}

func isOrderedType(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	if !ok {
		return false
	}
	return b.Info()&(types.IsInteger|types.IsFloat|types.IsString) != 0
}

func isIntegerType(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

func isBareIdent(expr string) bool {
	return token.IsIdentifier(expr)
}

func isSimpleExpr(expr string) bool {
	if expr == "" {
		return false
	}
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func wrapIfCompound(expr string) string {
	if strings.Contains(expr, " || ") || strings.Contains(expr, " && ") {
		return "(" + expr + ")"
	}
	return expr
}

func cleanVarName(s string) string {
	return strings.TrimPrefix(s, "$")
}

func cleanIdent(s string) string {
	s = strings.TrimPrefix(s, "$")
	var b strings.Builder
	for i, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func listUsesVar(list *parse.ListNode, name string) bool {
	if list == nil {
		return false
	}
	for _, n := range list.Nodes {
		if nodeUsesVar(n, name) {
			return true
		}
	}
	return false
}

func nodeUsesVar(node parse.Node, name string) bool {
	switch n := node.(type) {
	case *parse.ActionNode:
		return pipeUsesVar(n.Pipe, name)
	case *parse.IfNode:
		return pipeUsesVar(n.Pipe, name) || listUsesVar(n.List, name) || listUsesVar(n.ElseList, name)
	case *parse.WithNode:
		return pipeUsesVar(n.Pipe, name) || listUsesVar(n.List, name) || listUsesVar(n.ElseList, name)
	case *parse.RangeNode:
		return pipeUsesVar(n.Pipe, name) || listUsesVar(n.List, name) || listUsesVar(n.ElseList, name)
	case *parse.TemplateNode:
		return pipeUsesVar(n.Pipe, name)
	default:
		return false
	}
}

func pipeUsesVar(pipe *parse.PipeNode, name string) bool {
	if pipe == nil {
		return false
	}
	for _, cmd := range pipe.Cmds {
		for _, arg := range cmd.Args {
			if argUsesVar(arg, name) {
				return true
			}
		}
	}
	return false
}

func argUsesVar(node parse.Node, name string) bool {
	switch x := node.(type) {
	case *parse.VariableNode:
		return len(x.Ident) > 0 && cleanVarName(x.Ident[0]) == name
	case *parse.ChainNode:
		return argUsesVar(x.Node, name)
	case *parse.PipeNode:
		return pipeUsesVar(x, name)
	default:
		return false
	}
}

func listUsesDot(list *parse.ListNode) bool {
	if list == nil {
		return false
	}
	for _, n := range list.Nodes {
		if nodeUsesDot(n) {
			return true
		}
	}
	return false
}

func nodeUsesDot(node parse.Node) bool {
	switch n := node.(type) {
	case *parse.ActionNode:
		return pipeUsesDot(n.Pipe)
	case *parse.IfNode:
		return pipeUsesDot(n.Pipe) || listUsesDot(n.List) || listUsesDot(n.ElseList)
	case *parse.WithNode:
		// Only Pipe and ElseList see outer dot; n.List rebinds dot.
		return pipeUsesDot(n.Pipe) || listUsesDot(n.ElseList)
	case *parse.RangeNode:
		// Only Pipe and ElseList see outer dot; n.List rebinds dot.
		return pipeUsesDot(n.Pipe) || listUsesDot(n.ElseList)
	case *parse.TemplateNode:
		return pipeUsesDot(n.Pipe)
	default:
		return false
	}
}

func pipeUsesDot(pipe *parse.PipeNode) bool {
	if pipe == nil {
		return false
	}
	for _, cmd := range pipe.Cmds {
		for _, arg := range cmd.Args {
			if argUsesDot(arg) {
				return true
			}
		}
	}
	return false
}

func argUsesDot(node parse.Node) bool {
	switch x := node.(type) {
	case *parse.DotNode, *parse.FieldNode:
		return true
	case *parse.ChainNode:
		return argUsesDot(x.Node)
	case *parse.PipeNode:
		return pipeUsesDot(x)
	default:
		return false
	}
}

func templateUsesData(def *templateDef) bool {
	if treeUsesData(def.Root) {
		return true
	}
	if def.LayoutArg != "" {
		pipe, err := parseLayoutArgPipe(def.LayoutArg)
		if err != nil {
			return true
		}
		if pipeUsesDot(pipe) || pipeUsesRoot(pipe) {
			return true
		}
	}
	return false
}

func treeUsesData(list *parse.ListNode) bool {
	return listUsesDot(list) || listUsesRoot(list)
}

func listUsesRoot(list *parse.ListNode) bool {
	if list == nil {
		return false
	}
	for _, n := range list.Nodes {
		if nodeUsesRoot(n) {
			return true
		}
	}
	return false
}

func nodeUsesRoot(node parse.Node) bool {
	switch n := node.(type) {
	case *parse.ActionNode:
		return pipeUsesRoot(n.Pipe)
	case *parse.IfNode:
		return pipeUsesRoot(n.Pipe) || listUsesRoot(n.List) || listUsesRoot(n.ElseList)
	case *parse.WithNode:
		return pipeUsesRoot(n.Pipe) || listUsesRoot(n.List) || listUsesRoot(n.ElseList)
	case *parse.RangeNode:
		return pipeUsesRoot(n.Pipe) || listUsesRoot(n.List) || listUsesRoot(n.ElseList)
	case *parse.TemplateNode:
		return pipeUsesRoot(n.Pipe)
	default:
		return false
	}
}

func pipeUsesRoot(pipe *parse.PipeNode) bool {
	if pipe == nil {
		return false
	}
	for _, cmd := range pipe.Cmds {
		for _, arg := range cmd.Args {
			if argUsesRoot(arg) {
				return true
			}
		}
	}
	return false
}

func argUsesRoot(node parse.Node) bool {
	switch x := node.(type) {
	case *parse.VariableNode:
		return len(x.Ident) > 0 && x.Ident[0] == "$"
	case *parse.ChainNode:
		return argUsesRoot(x.Node)
	case *parse.PipeNode:
		return pipeUsesRoot(x)
	default:
		return false
	}
}
