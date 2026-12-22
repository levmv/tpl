// Package htmlctx implements a fail-closed HTML5 context scanner over
// text/template/parse ASTs for tplgen.
package htmlctx

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"text/template/parse"
)

// ActionKind classifies how a template ActionNode must be escaped or validated
// by the compiler according to its surrounding HTML5 context.
type ActionKind uint8

const (
	ActionHTML       ActionKind = iota // normal HTML text (also permits tpl.HTML / tpl.HTMLBytes)
	ActionRCDATA                       // inside <textarea> or <title> (escaped text only; no raw HTML)
	ActionAttr                         // quoted regular HTML attribute
	ActionURLWhole                     // complete URL in href/src/action/... (URLAttr)
	ActionURLPath                      // single path segment in URL (URLPath / integer)
	ActionURLQuery                     // single query value in URL (URLQuery / integer / FloatQuery)
	ActionURLFrag                      // fragment after '#' in URL (URLFrag / integer)
	ActionSrcSetURL                    // single URL candidate before static descriptor in srcset
	ActionStyleAttr                    // inside style="..." (numeric Go types only)
	ActionScriptJSON                   // sole value inside <script type="application/json|ld+json">
)

func (k ActionKind) String() string {
	switch k {
	case ActionHTML:
		return "html"
	case ActionRCDATA:
		return "rcdata"
	case ActionAttr:
		return "attr"
	case ActionURLWhole:
		return "url"
	case ActionURLPath:
		return "url_path"
	case ActionURLQuery:
		return "url_query"
	case ActionURLFrag:
		return "url_frag"
	case ActionSrcSetURL:
		return "srcset_url"
	case ActionStyleAttr:
		return "style_attr"
	case ActionScriptJSON:
		return "script_json"
	default:
		return fmt.Sprintf("ActionKind(%d)", k)
	}
}

// Error records a context error at a specific byte offset in the template source.
type Error struct {
	Pos     parse.Pos
	Message string
	Hint    string
}

func (e Error) Error() string {
	if e.Hint != "" {
		return e.Message + "; " + e.Hint
	}
	return e.Message
}

// Result holds the classified context of every valid ActionNode plus all
// context errors discovered during analysis.
type Result struct {
	Actions map[*parse.ActionNode]ActionKind
	Errors  []Error
}

// Analyze walks root starting in HTML text state and classifies every action
// node, checking HTML5 context safety and control-flow boundary invariants.
func Analyze(root *parse.ListNode) Result {
	s := &scanner{
		actions: make(map[*parse.ActionNode]ActionKind),
	}
	end := s.walkList(root, state{kind: stateText})
	if end.kind != stateText {
		s.addError(root.Position(), fmt.Sprintf("template ends in incomplete HTML context (%s)", end.describe()), "")
	}
	return Result{
		Actions: s.actions,
		Errors:  s.errors,
	}
}

type stateKind uint8

const (
	stateText stateKind = iota
	stateComment
	stateRCDATA
	stateScript
	stateScriptJSON
	stateStyle
	stateTag
	stateAttr
)

type tagSubState uint8

const (
	tagAttrBoundary     tagSubState = iota // ready for next attribute, '>', or '/>'
	tagInName                              // mid-tag-name right after '<' (cannot split across branch)
	tagAfterAttrNameEq                     // right after 'attr=' expecting opening quote
	tagSelfClosingSlash                    // right after '/' expecting '>'
	tagUnquotedAttr                        // inside unquoted attribute value
)

type attrKind uint8

const (
	attrNormal attrKind = iota
	attrURL
	attrSrcSet
	attrStyle
	attrEvent
	attrForbidden
	attrMetaContent // tracked for meta[http-equiv=refresh][content] regardless of attribute order
)

type urlPos uint8

const (
	urlStart urlPos = iota
	urlAfterWhole
	urlPathReady // ready for a path segment action (e.g. after '/' or 'https://host/')
	urlAfterPathAction
	urlQueryReady // ready for a query value action (after '?...' or '&...')
	urlAfterQueryAction
	urlFragReady // ready for fragment action (after '#')
	urlAfterFragAction
	urlUnsafePrefix // e.g. tel:, mailto:, javascript:, https:// without host/path
)

type srcsetPos uint8

const (
	srcsetStart         srcsetPos = iota // start of candidate URL (beginning or after ',')
	srcsetAfterURL                       // right after dynamic URL action; expects whitespace + descriptor
	srcsetAfterURLSpace                  // saw whitespace after dynamic URL; expects static descriptor
	srcsetInDesc                         // inside static descriptor after dynamic URL
	srcsetStatic                         // inside static candidate URL/descriptor
)

type tagMeta struct {
	name          string // lowercase tag name
	hasScriptType bool
	scriptType    string // lowercase trimmed static type attr on <script>
	metaRefresh   bool   // static http-equiv="refresh" on <meta>
	dynContentPos parse.Pos
	hasDynContent bool
	isClosing     bool
}

type state struct {
	kind stateKind

	// For stateRCDATA: closing tag name ("textarea" or "title").
	rcdataTag string

	// For stateScriptJSON:
	jsonActions     int
	jsonStatic      bool // non-JSON-whitespace static text seen in JSON block
	jsonRawStatic   string
	jsonOpenPos     parse.Pos
	jsonErrReported bool

	// For stateTag and stateAttr:
	tag     tagMeta
	tagSub  tagSubState
	needSep bool // at tagAttrBoundary: next attribute must be preceded by ASCII whitespace

	// For stateAttr:
	attrName        string
	attrKind        attrKind
	attrQuote       byte // '"' or '\''
	attrRawStatic   string
	urlPos          urlPos
	urlStaticPrefix string // static bytes accumulated in URL attr so far
	srcsetPos       srcsetPos
}

func (st state) describe() string {
	switch st.kind {
	case stateText:
		return "html text"
	case stateComment:
		return "html comment"
	case stateRCDATA:
		return "<" + st.rcdataTag + ">"
	case stateScript:
		return "<script>"
	case stateScriptJSON:
		return "<script type=\"application/json\">"
	case stateStyle:
		return "<style>"
	case stateTag:
		return "opening tag <" + st.tag.name + ">"
	case stateAttr:
		if st.attrKind == attrURL {
			return fmt.Sprintf("attribute %s on <%s> (%s)", st.attrName, st.tag.name, st.urlPos.describe())
		}
		if st.attrKind == attrSrcSet {
			return fmt.Sprintf("attribute srcset on <%s> (%s)", st.tag.name, st.srcsetPos.describe())
		}
		return fmt.Sprintf("attribute %s on <%s>", st.attrName, st.tag.name)
	default:
		return "unknown"
	}
}

func (u urlPos) describe() string {
	switch u {
	case urlStart:
		return "url start"
	case urlAfterWhole:
		return "after complete url"
	case urlPathReady, urlAfterPathAction:
		return "url path"
	case urlQueryReady, urlAfterQueryAction:
		return "url query"
	case urlFragReady, urlAfterFragAction:
		return "url fragment"
	case urlUnsafePrefix:
		return "url prefix"
	default:
		return "url"
	}
}

func (p srcsetPos) describe() string {
	switch p {
	case srcsetStart:
		return "candidate url"
	case srcsetAfterURL, srcsetAfterURLSpace:
		return "awaiting descriptor"
	case srcsetInDesc:
		return "descriptor"
	case srcsetStatic:
		return "static candidate"
	default:
		return "srcset"
	}
}

func mergeTagMeta(a, b tagMeta) (tagMeta, bool) {
	if a.name != b.name ||
		a.isClosing != b.isClosing ||
		a.hasScriptType != b.hasScriptType ||
		a.scriptType != b.scriptType ||
		a.metaRefresh != b.metaRefresh {
		return tagMeta{}, false
	}
	merged := a
	if b.hasDynContent {
		merged.hasDynContent = true
		if merged.dynContentPos == 0 {
			merged.dynContentPos = b.dynContentPos
		}
	}
	return merged, true
}

// joinStates checks whether two control-flow branch exit states can join,
// and returns the conservatively joined state.
//
// Inside opening tags at whole-attribute boundaries (stateTag + tagAttrBoundary),
// needSep is joined conservatively via OR (so a branch without trailing space
// requires whitespace before any following attribute, while still permitting '>').
// Significant tag metadata (name, script type, meta refresh) must match exactly,
// while deferred hazard flags (hasDynContent) are unioned from both branches.
func joinStates(a, b state) (state, bool) {
	if a.kind != b.kind {
		return state{}, false
	}
	switch a.kind {
	case stateText, stateComment, stateScript, stateStyle:
		return a, true
	case stateRCDATA:
		return a, a.rcdataTag == b.rcdataTag
	case stateScriptJSON:
		return a, a.jsonActions == b.jsonActions && a.jsonStatic == b.jsonStatic
	case stateTag:
		if a.tagSub != b.tagSub || a.tagSub != tagAttrBoundary {
			return state{}, false
		}
		mergedTag, ok := mergeTagMeta(a.tag, b.tag)
		if !ok {
			return state{}, false
		}
		joined := a
		joined.tag = mergedTag
		joined.needSep = a.needSep || b.needSep
		return joined, true
	case stateAttr:
		if a.attrName != b.attrName ||
			a.attrKind != b.attrKind ||
			a.attrQuote != b.attrQuote {
			return state{}, false
		}
		mergedTag, ok := mergeTagMeta(a.tag, b.tag)
		if !ok {
			return state{}, false
		}
		if a.attrKind == attrURL && a.urlPos != b.urlPos {
			return state{}, false
		}
		if a.attrKind == attrSrcSet && a.srcsetPos != b.srcsetPos {
			return state{}, false
		}
		joined := a
		joined.tag = mergedTag
		return joined, true
	default:
		return state{}, false
	}
}

type scanner struct {
	actions map[*parse.ActionNode]ActionKind
	errors  []Error
}

func (s *scanner) addError(pos parse.Pos, msg, hint string) {
	s.errors = append(s.errors, Error{Pos: pos, Message: msg, Hint: hint})
}

func (s *scanner) walkList(list *parse.ListNode, st state) state {
	if list == nil {
		return st
	}
	for _, node := range list.Nodes {
		st = s.walkNode(node, st)
	}
	return st
}

func (s *scanner) walkNode(node parse.Node, st state) state {
	switch n := node.(type) {
	case *parse.TextNode:
		return s.scanText(st, string(n.Text), n.Position())
	case *parse.ActionNode:
		return s.handleAction(st, n)
	case *parse.IfNode:
		return s.handleBranch(st, n.Position(), "if", n.List, n.ElseList)
	case *parse.WithNode:
		return s.handleBranch(st, n.Position(), "with", n.List, n.ElseList)
	case *parse.RangeNode:
		return s.handleRange(st, n)
	case *parse.TemplateNode:
		if st.kind != stateText {
			s.addError(n.Position(),
				fmt.Sprintf("template call %q is only allowed in HTML text context, not in %s", n.Name, st.describe()),
				"move the template call into HTML text context")
		}
		return st
	case *parse.CommentNode:
		if isContentMarkerComment(n.Text) && st.kind != stateText {
			s.addError(n.Position(),
				fmt.Sprintf("@content marker is only allowed in HTML text context, not in %s", st.describe()),
				"move {{/* @content */}} into HTML text context")
		}
		return st
	default:
		return st
	}
}

func (s *scanner) isFixedStaticAttr(st state) bool {
	return st.kind == stateAttr &&
		((st.tag.name == "script" && st.attrName == "type") ||
			(st.tag.name == "meta" && st.attrName == "http-equiv"))
}

func (s *scanner) handleBranch(entry state, pos parse.Pos, kind string, thenList, elseList *parse.ListNode) state {
	if entry.kind == stateScriptJSON {
		s.addError(pos,
			fmt.Sprintf("%s is not allowed inside <script type=\"application/json\">", kind),
			"wrap the entire <script> element in the condition instead")
		return entry
	}
	if s.isFixedStaticAttr(entry) {
		s.addError(pos,
			fmt.Sprintf("%s is not allowed inside <%s %s=...>", kind, entry.tag.name, entry.attrName),
			"use a static attribute value (or wrap the entire element in the condition)")
		return entry
	}
	if entry.kind == stateTag && entry.tagSub != tagAttrBoundary {
		s.addError(pos,
			fmt.Sprintf("%s inside <%s> is only allowed at a whole-attribute boundary", kind, entry.tag.name),
			"place complete attributes (including leading whitespace) inside the branch")
		return entry
	}

	thenEnd := s.walkList(thenList, entry)
	elseEnd := entry
	if elseList != nil && len(elseList.Nodes) > 0 {
		elseEnd = s.walkList(elseList, entry)
	}

	joined, ok := joinStates(thenEnd, elseEnd)
	if !ok {
		s.addError(pos,
			fmt.Sprintf("%s branches leave incompatible HTML contexts (%s vs %s)", kind, thenEnd.describe(), elseEnd.describe()),
			"ensure all branches end in the same HTML context (and on whole-attribute boundaries inside tags)")
		return entry
	}
	return joined
}

func (s *scanner) handleRange(entry state, n *parse.RangeNode) state {
	if entry.kind == stateScriptJSON {
		s.addError(n.Position(),
			"range is not allowed inside <script type=\"application/json\">",
			"marshal the full slice into tpl.JSON in Go before rendering")
		return entry
	}
	if s.isFixedStaticAttr(entry) {
		s.addError(n.Position(),
			fmt.Sprintf("range is not allowed inside <%s %s=...>", entry.tag.name, entry.attrName),
			"use a static attribute value")
		return entry
	}
	if entry.kind == stateTag && entry.tagSub != tagAttrBoundary {
		s.addError(n.Position(),
			fmt.Sprintf("range inside <%s> is only allowed at a whole-attribute boundary", entry.tag.name),
			"emit complete attributes (including leading whitespace) per iteration")
		return entry
	}

	// Pass 1: 0 -> 1 iteration.
	bodyEnd := s.walkList(n.List, entry)
	joined, ok := joinStates(entry, bodyEnd)
	if !ok {
		s.addError(n.Position(),
			fmt.Sprintf("range body changes HTML context from %s to %s", entry.describe(), bodyEnd.describe()),
			"ensure each iteration starts and ends in the same HTML context")
		return entry
	}

	// Pass 2: verify back-edge from end of iteration 1 into start of iteration 2.
	// This catches e.g. <div {{range .A}}data-x="{{.}}"{{end}}> where entry had
	// needSep=false (valid on iter 1) but bodyEnd has needSep=true (invalid on iter 2).
	if bodyEnd.kind == stateTag && bodyEnd.needSep && !entry.needSep {
		probe := &scanner{actions: make(map[*parse.ActionNode]ActionKind)}
		bodyEnd2 := probe.walkList(n.List, bodyEnd)
		for _, err := range probe.errors {
			s.addError(err.Pos, err.Message+" (on subsequent range iteration)", err.Hint)
		}
		if _, ok2 := joinStates(joined, bodyEnd2); !ok2 && len(probe.errors) == 0 {
			s.addError(n.Position(),
				"range body leaves inconsistent HTML context on subsequent iterations",
				"include an attribute separator inside the range body")
		}
	}

	if n.ElseList != nil && len(n.ElseList.Nodes) > 0 {
		elseEnd := s.walkList(n.ElseList, entry)
		joined2, okElse := joinStates(joined, elseEnd)
		if !okElse {
			s.addError(n.Position(),
				fmt.Sprintf("range else branch leaves incompatible HTML context (%s vs %s)", elseEnd.describe(), joined.describe()),
				"ensure range and else branches end in the same HTML context")
			return joined
		}
		joined = joined2
	}
	return joined
}

func (s *scanner) handleAction(st state, n *parse.ActionNode) state {
	// Pure variable declaration (e.g. {{$x := .Field}}) produces no output.
	if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
		return st
	}

	switch st.kind {
	case stateText:
		s.actions[n] = ActionHTML
		return st
	case stateRCDATA:
		s.actions[n] = ActionRCDATA
		return st
	case stateComment:
		s.addError(n.Position(), "dynamic interpolation is not allowed inside HTML comments", "remove the expression or use a Go template comment {{/* ... */}}")
		return st
	case stateScript:
		s.addError(n.Position(), "dynamic interpolation is not allowed inside executable <script> body", "pass data via <script type=\"application/json\"> or data-* attributes")
		return st
	case stateStyle:
		s.addError(n.Position(), "dynamic interpolation is not allowed inside <style>", "use static CSS classes instead")
		return st
	case stateScriptJSON:
		if st.jsonStatic || st.jsonActions > 0 {
			if !st.jsonErrReported {
				if st.jsonStatic {
					s.addError(n.Position(), "<script type=\"application/json\"> may contain only a single template action surrounded by JSON whitespace (space, tab, CR, LF)", "prepare the entire JSON value in Go via tpl.MarshalJSON or tpl.RawJSON")
				} else {
					s.addError(n.Position(), "<script type=\"application/json\"> may contain only a single template action", "prepare the entire JSON value in Go via tpl.MarshalJSON or tpl.RawJSON")
				}
				st.jsonErrReported = true
			}
			st.jsonActions++
			return st
		}
		st.jsonActions++
		s.actions[n] = ActionScriptJSON
		return st
	case stateTag:
		switch st.tagSub {
		case tagInName:
			s.addError(n.Position(), "dynamic HTML tag names are not allowed", "use static tag names")
		case tagUnquotedAttr:
			s.addError(n.Position(), fmt.Sprintf("dynamic interpolation in unquoted attribute %q is not allowed", st.attrName), "wrap the attribute value in quotes")
		case tagAfterAttrNameEq:
			s.addError(n.Position(), fmt.Sprintf("dynamic interpolation in unquoted attribute %q is not allowed", st.attrName), "wrap the attribute value in quotes")
		default:
			s.addError(n.Position(), fmt.Sprintf("dynamic attribute names or bare expressions inside <%s> are not allowed", st.tag.name), "use static attribute names inside if/with blocks")
		}
		return st
	case stateAttr:
		return s.handleAttrAction(st, n)
	default:
		s.addError(n.Position(), "unsupported HTML context", "")
		return st
	}
}

func (s *scanner) handleAttrAction(st state, n *parse.ActionNode) state {
	switch st.attrKind {
	case attrNormal:
		if st.tag.name == "script" && st.attrName == "type" {
			s.addError(n.Position(), "dynamic <script type=...> is not allowed", "use a static type attribute")
			return st
		}
		if st.tag.name == "meta" && st.attrName == "http-equiv" {
			s.addError(n.Position(), "dynamic <meta http-equiv=...> is not allowed", "use a static http-equiv attribute")
			return st
		}
		s.actions[n] = ActionAttr
		return st
	case attrMetaContent:
		st.tag.hasDynContent = true
		if st.tag.dynContentPos == 0 {
			st.tag.dynContentPos = n.Position()
		}
		s.actions[n] = ActionAttr
		return st
	case attrStyle:
		s.actions[n] = ActionStyleAttr
		return st
	case attrEvent:
		s.addError(n.Position(), fmt.Sprintf("dynamic interpolation inside JS event handler %q is not allowed", st.attrName), "pass data via data-* attributes and bind listeners in external JS")
		return st
	case attrForbidden:
		s.addError(n.Position(), fmt.Sprintf("dynamic interpolation inside %s[%s] is not allowed", st.tag.name, st.attrName), "this attribute accepts active content and is forbidden")
		return st
	case attrURL:
		switch st.urlPos {
		case urlStart:
			s.actions[n] = ActionURLWhole
			st.urlPos = urlAfterWhole
		case urlPathReady:
			s.actions[n] = ActionURLPath
			st.urlPos = urlAfterPathAction
		case urlQueryReady:
			s.actions[n] = ActionURLQuery
			st.urlPos = urlAfterQueryAction
		case urlFragReady:
			s.actions[n] = ActionURLFrag
			st.urlPos = urlAfterFragAction
		case urlAfterWhole:
			s.addError(n.Position(), fmt.Sprintf("cannot concatenate multiple dynamic parts into URL attribute %q", st.attrName), "build the complete URL in Go and pass it as a single expression")
		case urlAfterPathAction, urlAfterQueryAction, urlAfterFragAction:
			s.addError(n.Position(), fmt.Sprintf("multiple adjacent dynamic expressions in the same URL component of %q are not allowed", st.attrName), "build the URL or component in Go")
		case urlUnsafePrefix:
			s.addError(n.Position(), fmt.Sprintf("dynamic interpolation after URL prefix %q in %q is not allowed", st.urlStaticPrefix, st.attrName), "build the complete URL in Go (for example TelURL() or MailURL()) and pass it to "+st.attrName+"=\"{{.URL}}\"")
		}
		return st
	case attrSrcSet:
		switch st.srcsetPos {
		case srcsetStart:
			s.actions[n] = ActionSrcSetURL
			st.srcsetPos = srcsetAfterURL
		default:
			s.addError(n.Position(), "dynamic interpolation in srcset is only allowed at the URL position before a static descriptor (e.g. srcset=\"{{.URL}} 2x\")", "keep descriptors like 2x static and pass only the URL")
		}
		return st
	default:
		s.addError(n.Position(), "unsupported attribute context", "")
		return st
	}
}

func (s *scanner) scanText(st state, text string, basePos parse.Pos) state {
	for i := 0; i < len(text); {
		switch st.kind {
		case stateText:
			idx := strings.IndexByte(text[i:], '<')
			if idx < 0 {
				return st
			}
			i += idx
			if strings.HasPrefix(text[i:], "<!--") {
				st = state{kind: stateComment}
				i += 4
				continue
			}
			if i+1 >= len(text) {
				// Trailing '<' at end of text node (e.g. `<{{.Tag}}>`).
				return state{kind: stateTag, tagSub: tagInName}
			}
			next := text[i+1]
			if next == '!' || next == '?' {
				// DOCTYPE / CDATA / processing instruction: skip to '>'.
				end := strings.IndexByte(text[i+2:], '>')
				if end < 0 {
					return st
				}
				i += 2 + end + 1
				continue
			}
			if next == '/' {
				// Closing tag: scan tag name and skip to '>'.
				j := i + 2
				for j < len(text) && isTagNameByte(text[j]) {
					j++
				}
				end := strings.IndexByte(text[j:], '>')
				if end < 0 {
					// Incomplete closing tag spanning an action/branch.
					st = state{
						kind:   stateTag,
						tag:    tagMeta{name: strings.ToLower(text[i+2 : j]), isClosing: true},
						tagSub: tagInName,
					}
					return st
				}
				i = j + end + 1
				continue
			}
			if isASCIIAlpha(next) {
				j := i + 1
				for j < len(text) && isTagNameByte(text[j]) {
					j++
				}
				name := strings.ToLower(text[i+1 : j])
				st = state{
					kind:    stateTag,
					tag:     tagMeta{name: name},
					tagSub:  tagAttrBoundary,
					needSep: true,
				}
				if j == len(text) {
					// Right after tag name with no space or '>' yet: still valid
					// before e.g. {{if .A}} class="x"{{end}}> because needSep=true
					// requires leading whitespace before any attribute!
					return st
				}
				i = j
				continue
			}
			i++

		case stateComment:
			end := strings.Index(text[i:], "-->")
			if end < 0 {
				return st
			}
			i += end + 3
			st = state{kind: stateText}

		case stateRCDATA:
			closeSeq := "</" + st.rcdataTag
			idx := indexCloseTag(text[i:], closeSeq)
			if idx < 0 {
				return st
			}
			j := i + idx + len(closeSeq)
			gt := strings.IndexByte(text[j:], '>')
			if gt < 0 {
				return st
			}
			i = j + gt + 1
			st = state{kind: stateText}

		case stateScript, stateScriptJSON:
			idx := indexCloseTag(text[i:], "</script")
			chunk := text[i:]
			if idx >= 0 {
				chunk = text[i : i+idx]
			}
			if st.kind == stateScriptJSON {
				st.jsonRawStatic += chunk
				if hasNonJSONWhitespace(chunk) {
					st.jsonStatic = true
					if st.jsonActions > 0 && !st.jsonErrReported {
						s.addError(basePos+parse.Pos(i), "<script type=\"application/json\"> may contain only a single template action surrounded by JSON whitespace (space, tab, CR, LF)", "serialize the whole JSON value in Go")
						st.jsonErrReported = true
					}
				}
			}
			if idx < 0 {
				return st
			}
			if st.kind == stateScriptJSON && !st.jsonErrReported {
				if st.jsonActions == 0 {
					if !json.Valid([]byte(st.jsonRawStatic)) {
						s.addError(st.jsonOpenPos, "<script type=\"application/json\"> must contain a template action or valid static JSON", "pass a tpl.JSON value or provide valid static JSON")
					}
				} else if st.jsonStatic {
					s.addError(st.jsonOpenPos, "<script type=\"application/json\"> may contain only a single template action surrounded by JSON whitespace (space, tab, CR, LF)", "serialize the whole JSON value in Go")
				}
			}
			j := i + idx + len("</script")
			gt := strings.IndexByte(text[j:], '>')
			if gt < 0 {
				return st
			}
			i = j + gt + 1
			st = state{kind: stateText}

		case stateStyle:
			idx := indexCloseTag(text[i:], "</style")
			if idx < 0 {
				return st
			}
			j := i + idx + len("</style")
			gt := strings.IndexByte(text[j:], '>')
			if gt < 0 {
				return st
			}
			i = j + gt + 1
			st = state{kind: stateText}

		case stateTag:
			st, i = s.scanTag(st, text, i, basePos)

		case stateAttr:
			st, i = s.scanAttrValue(st, text, i, basePos)
		}
	}
	return st
}

func (s *scanner) scanTag(st state, text string, i int, basePos parse.Pos) (state, int) {
	switch st.tagSub {
	case tagSelfClosingSlash:
		if text[i] == '>' {
			return s.closeOpeningTag(st, basePos+parse.Pos(i)), i + 1
		}
		// Stray '/' inside tag: treat as back to boundary needing separator.
		st.tagSub = tagAttrBoundary
		st.needSep = false
		return st, i

	case tagUnquotedAttr:
		for i < len(text) {
			c := text[i]
			if c == '>' {
				return s.closeOpeningTag(st, basePos+parse.Pos(i)), i + 1
			}
			if isHTMLSpace(c) {
				st.tagSub = tagAttrBoundary
				st.needSep = false
				return st, i + 1
			}
			i++
		}
		return st, i

	case tagAfterAttrNameEq:
		for i < len(text) && isHTMLSpace(text[i]) {
			i++
		}
		if i >= len(text) {
			return st, i
		}
		if text[i] == '"' || text[i] == '\'' {
			return enterQuotedAttr(st, text[i]), i + 1
		}
		st.tagSub = tagUnquotedAttr
		return st, i

	case tagInName:
		for i < len(text) && text[i] != '>' {
			i++
		}
		if i < len(text) && text[i] == '>' {
			return state{kind: stateText}, i + 1
		}
		return st, i

	case tagAttrBoundary:
		if isHTMLSpace(text[i]) {
			for i < len(text) && isHTMLSpace(text[i]) {
				i++
			}
			st.needSep = false
			return st, i
		}
		if text[i] == '>' {
			return s.closeOpeningTag(st, basePos+parse.Pos(i)), i + 1
		}
		if text[i] == '/' {
			if i+1 < len(text) && text[i+1] == '>' {
				return s.closeOpeningTag(st, basePos+parse.Pos(i+1)), i + 2
			}
			st.tagSub = tagSelfClosingSlash
			return st, i + 1
		}
		if isAttrNameByte(text[i]) {
			if st.needSep {
				s.addError(basePos+parse.Pos(i),
					fmt.Sprintf("missing whitespace separator before attribute in <%s>", st.tag.name),
					"add a space before the attribute (split attribute names across branches are not allowed)")
			}
			start := i
			for i < len(text) && isAttrNameByte(text[i]) {
				i++
			}
			attrName := strings.ToLower(text[start:i])
			wsStart := i
			for i < len(text) && isHTMLSpace(text[i]) {
				i++
			}
			if i >= len(text) {
				// End of text node right after attribute name (boolean attribute or before '=').
				// If whitespace followed, next attribute doesn't need sep; otherwise it does.
				st.attrName = attrName
				st.tagSub = tagAttrBoundary
				st.needSep = i == wsStart
				return st, i
			}
			if text[i] != '=' {
				// Boolean attribute (e.g. selected, defer, hidden).
				st.attrName = ""
				st.tagSub = tagAttrBoundary
				st.needSep = i == wsStart
				return st, i
			}
			// Saw '='.
			i++
			for i < len(text) && isHTMLSpace(text[i]) {
				i++
			}
			st.attrName = attrName
			st.attrKind = classifyAttr(st.tag.name, attrName)
			if i >= len(text) {
				st.tagSub = tagAfterAttrNameEq
				return st, i
			}
			if text[i] == '"' || text[i] == '\'' {
				return enterQuotedAttr(st, text[i]), i + 1
			}
			// Static unquoted attribute value (e.g. input[type=text] — rare in HTML, scan to space/'>').
			valStart := i
			for i < len(text) && !isHTMLSpace(text[i]) && text[i] != '>' {
				i++
			}
			val := text[valStart:i]
			st = s.recordStaticTagAttr(st, attrName, val, basePos+parse.Pos(start))
			if i >= len(text) {
				st.tagSub = tagUnquotedAttr
				return st, i
			}
			if text[i] == '>' {
				return s.closeOpeningTag(st, basePos+parse.Pos(i)), i + 1
			}
			st.tagSub = tagAttrBoundary
			st.needSep = false
			return st, i + 1
		}
		// Unexpected byte in tag: skip.
		return st, i + 1
	}
	return st, i
}

func enterQuotedAttr(st state, quote byte) state {
	st.kind = stateAttr
	st.attrQuote = quote
	st.attrRawStatic = ""
	st.urlPos = urlStart
	st.urlStaticPrefix = ""
	st.srcsetPos = srcsetStart
	return st
}

func (s *scanner) scanAttrValue(st state, text string, i int, basePos parse.Pos) (state, int) {
	end := strings.IndexByte(text[i:], st.attrQuote)
	var chunk string
	closed := false
	if end < 0 {
		chunk = text[i:]
		i = len(text)
	} else {
		chunk = text[i : i+end]
		i += end + 1
		closed = true
	}

	if len(chunk) > 0 {
		st.attrRawStatic += chunk
		switch st.attrKind {
		case attrURL:
			st = s.advanceURLStatic(st, chunk, basePos)
		case attrSrcSet:
			st = s.advanceSrcSetStatic(st, chunk, basePos)
		}
	}

	if closed {
		if st.attrKind == attrSrcSet && (st.srcsetPos == srcsetAfterURL || st.srcsetPos == srcsetAfterURLSpace) {
			s.addError(basePos+parse.Pos(i-1),
				"dynamic URL in srcset must be followed by a static descriptor (e.g. srcset=\"{{.URL}} 2x\")",
				"add a static descriptor like 2x after the URL")
		}
		st = s.recordStaticTagAttr(st, st.attrName, st.attrRawStatic, basePos+parse.Pos(i-1))
		st.kind = stateTag
		st.tagSub = tagAttrBoundary
		st.needSep = true
		st.attrName = ""
		st.attrKind = attrNormal
		st.attrQuote = 0
		st.attrRawStatic = ""
		st.urlPos = urlStart
		st.urlStaticPrefix = ""
		st.srcsetPos = srcsetStart
	}
	return st, i
}

func (s *scanner) recordStaticTagAttr(st state, attrName, val string, pos parse.Pos) state {
	if st.tag.name == "script" && attrName == "type" {
		if st.tag.hasScriptType {
			s.addError(pos, "duplicate type attribute on <script> is not allowed", "keep a single unambiguous type attribute")
			return st
		}
		st.tag.hasScriptType = true
		st.tag.scriptType = strings.ToLower(strings.TrimSpace(html.UnescapeString(val)))
	}
	if st.tag.name == "meta" && attrName == "http-equiv" {
		if strings.EqualFold(strings.TrimSpace(html.UnescapeString(val)), "refresh") {
			st.tag.metaRefresh = true
		}
	}
	return st
}

func (s *scanner) closeOpeningTag(st state, closePos parse.Pos) state {
	if st.tag.name == "meta" && st.tag.metaRefresh && st.tag.hasDynContent {
		s.addError(st.tag.dynContentPos,
			"dynamic interpolation inside meta[http-equiv=refresh][content] is not allowed",
			"use an HTTP redirect instead of a dynamic meta refresh")
	}
	switch st.tag.name {
	case "textarea", "title":
		return state{kind: stateRCDATA, rcdataTag: st.tag.name}
	case "script":
		if st.tag.hasScriptType && (st.tag.scriptType == "application/json" || st.tag.scriptType == "application/ld+json") {
			return state{kind: stateScriptJSON, jsonOpenPos: closePos}
		}
		return state{kind: stateScript}
	case "style":
		return state{kind: stateStyle}
	default:
		return state{kind: stateText}
	}
}

func (s *scanner) advanceURLStatic(st state, chunk string, pos parse.Pos) state {
	decoded := html.UnescapeString(chunk)
	st.urlStaticPrefix += decoded
	switch st.urlPos {
	case urlAfterWhole:
		s.addError(pos, fmt.Sprintf("trailing static text %q after complete URL expression in %q is not allowed", chunk, st.attrName), "build the complete URL in Go")
		return st
	case urlStart:
		st.urlPos = classifyURLPrefix(st.urlStaticPrefix)
		return st
	case urlPathReady, urlAfterPathAction:
		if strings.ContainsRune(decoded, '#') {
			st.urlPos = urlFragReady
		} else if strings.ContainsRune(decoded, '?') {
			st.urlPos = urlQueryReady
		} else if strings.ContainsRune(decoded, '/') {
			st.urlPos = urlPathReady
		}
		return st
	case urlQueryReady, urlAfterQueryAction:
		if strings.ContainsRune(decoded, '#') {
			st.urlPos = urlFragReady
		} else if strings.ContainsRune(decoded, '&') || strings.ContainsRune(decoded, '?') {
			st.urlPos = urlQueryReady
		}
		return st
	case urlFragReady, urlAfterFragAction:
		return st
	case urlUnsafePrefix:
		st.urlPos = classifyURLPrefix(st.urlStaticPrefix)
		return st
	}
	return st
}

// classifyURLPrefix determines the URL sub-position after scanning static
// prefix bytes at the start of a URL attribute.
func classifyURLPrefix(prefix string) urlPos {
	trimmed := strings.TrimLeft(prefix, " \t\r\n\f")
	if trimmed == "" {
		return urlStart
	}
	// Fragment-only or relative-with-fragment: "#..." or "/a#..."
	if strings.ContainsRune(trimmed, '#') {
		return urlFragReady
	}
	// Query present: "?..." or "/a?q=..." or "https://host/path?a=1&b="
	if qIdx := strings.IndexByte(trimmed, '?'); qIdx >= 0 {
		if hasSafeStaticSchemeOrRelative(trimmed[:qIdx]) {
			return urlQueryReady
		}
		return urlUnsafePrefix
	}
	// Relative path starting with '/' (or '//host/...')
	if strings.HasPrefix(trimmed, "/") {
		if strings.HasPrefix(trimmed, "//") {
			// Need a host + '/' before allowing a path segment.
			rest := trimmed[2:]
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				return urlPathReady
			}
			return urlUnsafePrefix
		}
		return urlPathReady
	}
	// Absolute URL with scheme: only allow path after "http(s)://host/"
	if colon := strings.IndexByte(trimmed, ':'); colon >= 0 {
		scheme := strings.ToLower(trimmed[:colon])
		if (scheme == "http" || scheme == "https") && strings.HasPrefix(trimmed[colon:], "://") {
			afterHost := trimmed[colon+3:]
			if slash := strings.IndexByte(afterHost, '/'); slash > 0 {
				return urlPathReady
			}
		}
		// tel:, mailto:, javascript:, https:// without host/path -> reject dynamic suffix.
		return urlUnsafePrefix
	}
	// Relative path without leading slash (e.g. "images/"):
	if strings.ContainsRune(trimmed, '/') {
		return urlPathReady
	}
	return urlUnsafePrefix
}

func hasSafeStaticSchemeOrRelative(beforeQuery string) bool {
	if beforeQuery == "" || strings.HasPrefix(beforeQuery, "/") {
		return true
	}
	if colon := strings.IndexByte(beforeQuery, ':'); colon >= 0 {
		scheme := strings.ToLower(beforeQuery[:colon])
		return (scheme == "http" || scheme == "https") && strings.HasPrefix(beforeQuery[colon:], "://")
	}
	return true
}

func (s *scanner) advanceSrcSetStatic(st state, chunk string, pos parse.Pos) state {
	for i := 0; i < len(chunk); i++ {
		c := chunk[i]
		switch st.srcsetPos {
		case srcsetStart:
			if isHTMLSpace(c) {
				continue
			}
			if c == ',' {
				continue
			}
			st.srcsetPos = srcsetStatic
		case srcsetAfterURL:
			if isHTMLSpace(c) {
				st.srcsetPos = srcsetAfterURLSpace
				continue
			}
			s.addError(pos+parse.Pos(i),
				"dynamic URL in srcset must be separated from its static descriptor by whitespace",
				"write e.g. srcset=\"{{.RetinaURL}} 2x\"")
			st.srcsetPos = srcsetStatic
		case srcsetAfterURLSpace:
			if isHTMLSpace(c) {
				continue
			}
			if c == ',' {
				s.addError(pos+parse.Pos(i),
					"dynamic URL in srcset is missing a static descriptor before ','",
					"write e.g. srcset=\"{{.URL1}} 1x, {{.URL2}} 2x\"")
				st.srcsetPos = srcsetStart
				continue
			}
			st.srcsetPos = srcsetInDesc
		case srcsetInDesc:
			if c == ',' {
				st.srcsetPos = srcsetStart
			}
		case srcsetStatic:
			if c == ',' {
				st.srcsetPos = srcsetStart
			}
		}
	}
	return st
}

func classifyAttr(tag, attr string) attrKind {
	if strings.HasPrefix(attr, "on") && len(attr) > 2 {
		return attrEvent
	}
	if attr == "style" {
		return attrStyle
	}
	if attr == "srcset" {
		return attrSrcSet
	}
	if (tag == "iframe" && attr == "srcdoc") || (tag == "object" && attr == "data") {
		return attrForbidden
	}
	if tag == "meta" && attr == "content" {
		return attrMetaContent
	}
	switch attr {
	case "href", "xlink:href", "src", "action", "formaction", "poster", "cite":
		return attrURL
	}
	return attrNormal
}

func indexCloseTag(s, closePrefix string) int {
	n := len(closePrefix)
	for i := 0; i+n <= len(s); i++ {
		if s[i] != '<' || s[i+1] != '/' {
			continue
		}
		if strings.EqualFold(s[i:i+n], closePrefix) {
			if i+n == len(s) || isHTMLSpace(s[i+n]) || s[i+n] == '>' || s[i+n] == '/' {
				return i
			}
		}
	}
	return -1
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTagNameByte(c byte) bool {
	return isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '-' || c == ':'
}

func isAttrNameByte(c byte) bool {
	return isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':' || c == '.'
}

func isContentMarkerComment(text string) bool {
	body := strings.TrimSpace(text)
	body = strings.TrimPrefix(body, "/*")
	body = strings.TrimSuffix(body, "*/")
	for line := range strings.SplitSeq(body, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) > 0 && fields[0] == "@content" {
			return true
		}
	}
	return false
}

// hasNonJSONWhitespace reports whether s contains any byte outside RFC 8259
// JSON whitespace (space 0x20, tab 0x09, LF 0x0A, CR 0x0D). In particular,
// Unicode spaces such as U+00A0 (NBSP) are rejected.
func hasNonJSONWhitespace(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
		default:
			return true
		}
	}
	return false
}

func isHTMLSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	default:
		return false
	}
}
