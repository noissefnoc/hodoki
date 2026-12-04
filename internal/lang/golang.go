package lang

import (
	"fmt"
	"strings"
	"unicode"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	"github.com/noissefnoc/hodoki/internal/model"
)

var goRouteSelectors = map[string]bool{
	"HandleFunc": true, "Handle": true,
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

var goNonErrorCutCalls = map[string]bool{
	"Cut": true, "CutPrefix": true, "CutSuffix": true, "Split": true,
}

var goNoTimeoutHTTPFuncs = map[string]bool{
	"Get": true, "Post": true, "PostForm": true, "Head": true,
}

var goContextWithCancelFuncs = map[string]bool{
	"WithCancel": true, "WithCancelCause": true,
	"WithTimeout": true, "WithTimeoutCause": true,
	"WithDeadline": true, "WithDeadlineCause": true,
}

var goTestMockWriterMethods = map[string]bool{
	"Encode": true, "Write": true, "WriteString": true,
	"Fprint": true, "Fprintf": true, "Fprintln": true,
}

func analyzeGo(root *tree_sitter.Node, filePath string, src []byte, mode ParseMode, out *FileAnalysis) {
	isTest := IsTestFile(filePath)
	seenIdent := make(map[string]bool)
	seenExport := make(map[string]bool)

	addIdent := func(name string, line int) {
		if name == "" || len(name) < 2 {
			return
		}
		key := fmt.Sprintf("%s@%d", name, line)
		if !seenIdent[key] {
			seenIdent[key] = true
			out.Identifiers = append(out.Identifiers, IdentifierRef{Name: name, Line: line})
		}
	}

	addExport := func(name string) {
		if name != "" && isGoExported(name) && !seenExport[name] {
			seenExport[name] = true
			out.ExportedNames = append(out.ExportedNames, name)
		}
	}

	walkNode(root, func(n *tree_sitter.Node) bool {
		kind := n.Kind()

		// 1. Package, Imports, Identifiers, and ExportedNames (Light and Full modes)
		switch kind {
		case "package_clause":
			for i := uint(0); i < n.NamedChildCount(); i++ {
				ch := n.NamedChild(i)
				if ch != nil && ch.Kind() == "package_identifier" {
					out.PackageName = nodeText(ch, src)
				}
			}
			return false

		case "import_spec":
			pathNode := n.ChildByFieldName("path")
			if pathNode != nil {
				impPath := stripQuotes(nodeText(pathNode, src))
				var names []string
				if aliasNode := n.ChildByFieldName("name"); aliasNode != nil {
					names = append(names, nodeText(aliasNode, src))
				}
				if impPath != "" {
					out.Imports = append(out.Imports, ImportRef{
						Source:     impPath,
						Names:      names,
						IsRelative: strings.HasPrefix(impPath, "."),
						Line:       nodeStartLine(n),
					})
				}
			}
			return false

		case "function_declaration":
			addExport(nodeText(n.ChildByFieldName("name"), src))

		case "method_declaration":
			addExport(nodeText(n.ChildByFieldName("name"), src))

		case "type_spec":
			addExport(nodeText(n.ChildByFieldName("name"), src))

		case "var_spec", "const_spec":
			if isGoTopLevelSpec(n) {
				for i := uint(0); i < n.NamedChildCount(); i++ {
					ch := n.NamedChild(i)
					if ch != nil && ch.Kind() == "identifier" {
						addExport(nodeText(ch, src))
					}
				}
			}

		case "call_expression":
			fnNode := n.ChildByFieldName("function")
			if fnNode != nil {
				switch fnNode.Kind() {
				case "identifier":
					addIdent(nodeText(fnNode, src), nodeStartLine(fnNode))
				case "selector_expression":
					if field := fnNode.ChildByFieldName("field"); field != nil {
						addIdent(nodeText(field, src), nodeStartLine(field))
					}
					if op := fnNode.ChildByFieldName("operand"); op != nil && op.Kind() == "identifier" {
						addIdent(nodeText(op, src), nodeStartLine(op))
					}
				}
			}

		case "selector_expression":
			// Capture package-qualified variable/constant references (e.g., `onepassword.ErrNotFound`, `http.DefaultClient`).
			if field := n.ChildByFieldName("field"); field != nil {
				addIdent(nodeText(field, src), nodeStartLine(field))
			}

		case "type_identifier":
			addIdent(nodeText(n, src), nodeStartLine(n))
		}

		if mode == ModeLight {
			return true
		}

		// 2. Full mode: Symbols & AST Anti-Slop
		switch kind {
		case "function_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				symKind := model.SymbolFunction
				if isGoTestFunc(name) {
					symKind = model.SymbolTest
				}
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      symKind,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isGoExported(name),
				})
			}

		case "method_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				recv := extractGoReceiverType(n.ChildByFieldName("receiver"), src)
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolMethod,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isGoExported(name),
					Parent:    recv,
				})
			}

		case "type_spec":
			name := nodeText(n.ChildByFieldName("name"), src)
			typeNode := n.ChildByFieldName("type")
			if name != "" {
				symKind := model.SymbolType
				if typeNode != nil && typeNode.Kind() == "interface_type" {
					symKind = model.SymbolInterface
				}
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      symKind,
					Signature: cleanSignature("type "+nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isGoExported(name),
				})
			}

		case "call_expression":
			inspectGoCall(n, filePath, isTest, src, out)

		case "selector_expression":
			if !isTest && nodeText(n, src) == "http.DefaultClient" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "http-no-timeout",
					Severity: model.SeverityMedium,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Use of `http.DefaultClient` has no timeout configured",
					Snippet:  firstLineSnippet(nodeText(n.Parent(), src), 120),
				})
			}

		case "composite_literal":
			if !isTest {
				inspectGoCompositeLiteral(n, filePath, src, out)
			}

		case "if_statement":
			cond := nodeText(n.ChildByFieldName("condition"), src)
			body := n.ChildByFieldName("consequence")
			if body != nil && strings.Contains(cond, "err") && strings.Contains(cond, "!=") && strings.Contains(cond, "nil") {
				if isGoSwallowedErrBlock(body, src) {
					out.ASTFindings = append(out.ASTFindings, model.Finding{
						RuleID:   "empty-err-branch",
						Severity: model.SeverityHigh,
						File:     filePath,
						Line:     nodeStartLine(n),
						Message:  "Error branch swallows `err` (empty block or `_ = err`)",
						Snippet:  firstLineSnippet(nodeText(n, src), 120),
					})
				}
			}

		case "short_var_declaration", "assignment_statement":
			inspectGoIgnoredError(n, filePath, isTest, src, out)

		case "defer_statement":
			if !isTest {
				inspectGoDeferInLoop(n, filePath, src, out)
			}

		case "keyed_element":
			txt := strings.ReplaceAll(nodeText(n, src), " ", "")
			if txt == "InsecureSkipVerify:true" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "dangerous-api",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "TLS certificate verification disabled (`InsecureSkipVerify: true`)",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "comment":
			text := nodeText(n, src)
			if strings.Contains(text, "//nolint") || strings.Contains(text, "// nolint") {
				sev, msg := classifyGoNolint(text)
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "ignored-error",
					Severity: sev,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  msg,
					Snippet:  firstLineSnippet(text, 120),
				})
			}
		}

		return true
	})
}

func inspectGoCall(n *tree_sitter.Node, filePath string, isTest bool, src []byte, out *FileAnalysis) {
	fnNode := n.ChildByFieldName("function")
	argsNode := n.ChildByFieldName("arguments")
	if fnNode == nil {
		return
	}

	// 1. Direct builtin calls: panic(...)
	if fnNode.Kind() == "identifier" {
		fnName := nodeText(fnNode, src)
		if fnName == "panic" {
			inspectGoPanic(n, argsNode, filePath, isTest, src, out)
		}
		return
	}

	if fnNode.Kind() != "selector_expression" {
		return
	}

	field := nodeText(fnNode.ChildByFieldName("field"), src)
	operand := nodeText(fnNode.ChildByFieldName("operand"), src)

	// 2. Test skips: t.Skip / t.Skipf / t.SkipNow
	if (field == "Skip" || field == "Skipf" || field == "SkipNow") && (operand == "t" || operand == "b" || strings.HasSuffix(operand, ".t")) {
		sev := model.SeverityMedium
		msg := fmt.Sprintf("Test unconditionally skipped via `%s.%s`", operand, field)
		if isInsideGoConditional(n) {
			sev = model.SeverityLow
			msg = fmt.Sprintf("Test conditionally skipped via `%s.%s`", operand, field)
		}
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "skipped-test",
			Severity: sev,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  msg,
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}

	// 3. Stub errors: errors.New("not implemented") / fmt.Errorf("TODO...")
	if ((operand == "errors" && field == "New") || (operand == "fmt" && field == "Errorf")) && argsNode != nil {
		if firstArg := firstNamedChild(argsNode); firstArg != nil && isGoStubString(nodeText(firstArg, src)) {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "todo-stub",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "Unimplemented stub error returned",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
	}

	// 4. Context propagation & stub checks (production files only)
	if !isTest && operand == "context" {
		if field == "TODO" {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "context-leak",
				Severity: model.SeverityLow,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "`context.TODO()` left in production code",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
		if field == "Background" {
			enclosingName, hasCtxParam := findEnclosingGoFunc(n, src)
			if hasCtxParam && enclosingName != "main" && enclosingName != "init" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "context-leak",
					Severity: model.SeverityMedium,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  fmt.Sprintf("`context.Background()` breaks context propagation inside `%s` which already accepts `context.Context`", enclosingName),
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
				return
			}
		}
	}

	// 5. Explicit nil context passed to *WithContext / context.With*
	if !isTest && argsNode != nil && (strings.HasSuffix(field, "WithContext") || (operand == "context" && strings.HasPrefix(field, "With"))) {
		if firstArg := firstNamedChild(argsNode); firstArg != nil && firstArg.Kind() == "nil" {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "nil-context",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  fmt.Sprintf("Passing `nil` context to `%s.%s(...)`", operand, field),
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
	}

	// 6. Default HTTP client helpers without timeout (http.Get / http.Post / ...)
	if !isTest && operand == "http" && goNoTimeoutHTTPFuncs[field] {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "http-no-timeout",
			Severity: model.SeverityMedium,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  fmt.Sprintf("`http.%s(...)` uses `http.DefaultClient` with no timeout", field),
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}

	// 7. Dangerous APIs: template.HTML/JS (XSS) and exec.Command("sh", "-c", dynamicVar)
	if !isTest && operand == "template" && (field == "HTML" || field == "JS" || field == "URL") {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "dangerous-api",
			Severity: model.SeverityHigh,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  fmt.Sprintf("Unescaped `template.%s(...)` bypasses html/template auto-escaping", field),
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}
	if !isTest && (operand == "exec" || operand == "safeexec") && (field == "Command" || field == "CommandContext") && argsNode != nil {
		if isGoShellExecWithDynamicArg(argsNode, field == "CommandContext", src) {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "dangerous-api",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "Shell execution (`sh -c` / `bash -c`) with dynamic argument introduces command injection risk",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
	}

	// 8. Production HTTP route registration
	if !isTest && goRouteSelectors[field] && argsNode != nil {
		if firstArg := firstNamedChild(argsNode); firstArg != nil &&
			(firstArg.Kind() == "interpreted_string_literal" || firstArg.Kind() == "raw_string_literal") {
			routePath := stripQuotes(nodeText(firstArg, src))
			if strings.HasPrefix(routePath, "/") || strings.Contains(routePath, " /") {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      fmt.Sprintf("%s %s", field, routePath),
					Kind:      model.SymbolRoute,
					Signature: firstLineSnippet(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  true,
				})
			}
		}
	}
}

func inspectGoPanic(n, argsNode *tree_sitter.Node, filePath string, isTest bool, src []byte, out *FileAnalysis) {
	if argsNode != nil {
		if firstArg := firstNamedChild(argsNode); firstArg != nil && isGoStubString(nodeText(firstArg, src)) {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "todo-stub",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "Unimplemented stub `panic(...)` found",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
	}
	if isTest {
		return
	}
	enclosingName, _ := findEnclosingGoFunc(n, src)
	if enclosingName == "main" || enclosingName == "init" ||
		strings.HasPrefix(enclosingName, "Must") || strings.HasPrefix(enclosingName, "must") {
		return
	}
	out.ASTFindings = append(out.ASTFindings, model.Finding{
		RuleID:   "unhandled-panic",
		Severity: model.SeverityHigh,
		File:     filePath,
		Line:     nodeStartLine(n),
		Message:  "Direct `panic(...)` in non-Must production function; prefer returning an error",
		Snippet:  firstLineSnippet(nodeText(n, src), 120),
	})
}

func inspectGoCompositeLiteral(n *tree_sitter.Node, filePath string, src []byte, out *FileAnalysis) {
	typeNode := n.ChildByFieldName("type")
	bodyNode := n.ChildByFieldName("body")
	if typeNode == nil || bodyNode == nil {
		return
	}
	if nodeText(typeNode, src) != "http.Client" {
		return
	}
	hasTimeout := false
	walkNode(bodyNode, func(ch *tree_sitter.Node) bool {
		if ch.Kind() == "keyed_element" {
			txt := strings.TrimSpace(nodeText(ch, src))
			if strings.HasPrefix(txt, "Timeout:") || strings.HasPrefix(txt, "Timeout ") {
				hasTimeout = true
				return false
			}
		}
		return true
	})
	if !hasTimeout {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "http-no-timeout",
			Severity: model.SeverityMedium,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  "`http.Client{}` created without `Timeout` field",
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
	}
}

func inspectGoIgnoredError(n *tree_sitter.Node, filePath string, isTest bool, src []byte, out *FileAnalysis) {
	left := n.ChildByFieldName("left")
	right := n.ChildByFieldName("right")
	if left == nil || right == nil {
		return
	}
	// Pattern: `x, _ := fn()` or `_ = fn()` where right is a single call_expression.
	if right.NamedChildCount() != 1 {
		return
	}
	rhs := right.NamedChild(0)
	if rhs == nil || rhs.Kind() != "call_expression" {
		return
	}
	lhsCount := left.NamedChildCount()
	if lhsCount == 0 {
		return
	}
	lastLHS := left.NamedChild(lhsCount - 1)
	if lastLHS == nil || nodeText(lastLHS, src) != "_" {
		return
	}

	// Check `ctx, _ := context.WithTimeout/WithCancel/WithDeadline(...)` (lostcancel leak).
	if !isTest && lhsCount >= 2 {
		if fnNode := rhs.ChildByFieldName("function"); fnNode != nil && fnNode.Kind() == "selector_expression" {
			op := nodeText(fnNode.ChildByFieldName("operand"), src)
			fld := nodeText(fnNode.ChildByFieldName("field"), src)
			if op == "context" && goContextWithCancelFuncs[fld] {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "context-leak",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  fmt.Sprintf("Context cancel function from `context.%s` discarded with `_`", fld),
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
				return
			}
		}
	}

	// Suppress universal Go HTTP body cleanup idioms (`_ = resp.Body.Close()`, `_, _ = io.Copy(io.Discard, ...)`).
	if isGoIdiomaticCleanupCall(rhs, src) {
		return
	}

	// In test files, multi-return test helpers (`ios, _, _, _ := iostreams.Test()`),
	// mock HTTP response writers (`_ = json.NewEncoder(w).Encode(...)`), and `Example*`
	// doc examples are idiomatic and noisy to flag.
	if isTest {
		if lhsCount > 1 {
			return
		}
		if enclosingName, _ := findEnclosingGoFunc(n, src); strings.HasPrefix(enclosingName, "Example") {
			return
		}
		if fnNode := rhs.ChildByFieldName("function"); fnNode != nil && fnNode.Kind() == "selector_expression" {
			if goTestMockWriterMethods[nodeText(fnNode.ChildByFieldName("field"), src)] {
				return
			}
		}
	}

	// Skip well-known multi-return stdlib functions whose trailing return value is `ok bool`, not `error`.
	if lhsCount > 1 {
		if fnNode := rhs.ChildByFieldName("function"); fnNode != nil && fnNode.Kind() == "selector_expression" {
			field := nodeText(fnNode.ChildByFieldName("field"), src)
			if goNonErrorCutCalls[field] {
				return
			}
		}
	}

	sev := model.SeverityLow
	msg := "Trailing return value (likely error) discarded with `_`"
	if lhsCount == 1 {
		sev = model.SeverityMedium
		msg = "Return value (likely error) explicitly discarded with `_ = ...`"
	}
	out.ASTFindings = append(out.ASTFindings, model.Finding{
		RuleID:   "ignored-error",
		Severity: sev,
		File:     filePath,
		Line:     nodeStartLine(n),
		Message:  msg,
		Snippet:  firstLineSnippet(nodeText(n, src), 120),
	})
}

func inspectGoDeferInLoop(n *tree_sitter.Node, filePath string, src []byte, out *FileAnalysis) {
	// If the defer's immediate enclosing block terminates with `return` (e.g., retry loop
	// returning on success `if ok { defer res.Body.Close(); ...; return nil }`), the defer
	// executes immediately on that iteration and does not leak across loop iterations.
	if enclosingBlockEndsWithReturn(n) {
		return
	}
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "func_literal", "function_declaration", "method_declaration":
			return
		case "for_statement":
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "defer-in-loop",
				Severity: model.SeverityMedium,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "`defer` inside loop delays cleanup until enclosing function returns",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
			return
		}
	}
}

func enclosingBlockEndsWithReturn(n *tree_sitter.Node) bool {
	var block *tree_sitter.Node
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "block" {
			block = p
			break
		}
		if p.Kind() == "func_literal" || p.Kind() == "function_declaration" || p.Kind() == "method_declaration" {
			return false
		}
	}
	if block == nil {
		return false
	}
	last := lastNonCommentNamedChild(block)
	if last != nil && last.Kind() == "statement_list" {
		last = lastNonCommentNamedChild(last)
	}
	return last != nil && last.Kind() == "return_statement"
}

func lastNonCommentNamedChild(n *tree_sitter.Node) *tree_sitter.Node {
	for i := int(n.NamedChildCount()) - 1; i >= 0; i-- {
		ch := n.NamedChild(uint(i))
		if ch != nil && ch.Kind() != "comment" {
			return ch
		}
	}
	return nil
}

func isGoIdiomaticCleanupCall(rhs *tree_sitter.Node, src []byte) bool {
	fnNode := rhs.ChildByFieldName("function")
	if fnNode == nil || fnNode.Kind() != "selector_expression" {
		return false
	}
	field := nodeText(fnNode.ChildByFieldName("field"), src)
	operand := nodeText(fnNode.ChildByFieldName("operand"), src)
	if field == "Close" && (operand == "Body" || strings.HasSuffix(operand, ".Body")) {
		return true
	}
	if operand == "io" && field == "Copy" {
		if args := rhs.ChildByFieldName("arguments"); args != nil {
			if firstArg := firstNamedChild(args); firstArg != nil {
				argTxt := nodeText(firstArg, src)
				if argTxt == "io.Discard" || argTxt == "ioutil.Discard" {
					return true
				}
			}
		}
	}
	return false
}

func classifyGoNolint(comment string) (model.Severity, string) {
	trimmed := strings.TrimSpace(comment)
	idx := strings.Index(trimmed, "nolint")
	if idx == -1 {
		return model.SeverityMedium, "Linter warning suppressed with `//nolint`"
	}
	rest := trimmed[idx+len("nolint"):]
	if !strings.HasPrefix(rest, ":") {
		return model.SeverityMedium, "Blanket `//nolint` suppresses all linters"
	}
	// Specific linter with inline justification (`//nolint:gosec // reason`) is lower risk.
	if strings.Contains(rest, "//") {
		return model.SeverityLow, "Linter warning suppressed with `//nolint`"
	}
	return model.SeverityMedium, "Linter warning suppressed with `//nolint` (no justification)"
}

func isInsideGoConditional(n *tree_sitter.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "if_statement", "expression_switch_statement", "type_switch_statement":
			return true
		case "func_literal", "function_declaration", "method_declaration":
			return false
		}
	}
	return false
}

func isGoSwallowedErrBlock(block *tree_sitter.Node, src []byte) bool {
	for i := uint(0); i < block.NamedChildCount(); i++ {
		ch := block.NamedChild(i)
		if ch == nil || ch.Kind() == "comment" {
			continue
		}
		if ch.Kind() == "statement_list" {
			if !isGoSwallowedErrBlock(ch, src) {
				return false
			}
			continue
		}
		// Treat `_ = err` inside `if err != nil { _ = err }` as swallowed error too.
		if ch.Kind() == "assignment_statement" {
			txt := strings.ReplaceAll(strings.TrimSpace(nodeText(ch, src)), " ", "")
			if txt == "_=err" {
				continue
			}
		}
		return false
	}
	return true
}

func isGoShellExecWithDynamicArg(argsNode *tree_sitter.Node, hasCtx bool, src []byte) bool {
	offset := uint(0)
	if hasCtx {
		offset = 1
	}
	if argsNode.NamedChildCount() < offset+3 {
		return false
	}
	binArg := stripQuotes(nodeText(argsNode.NamedChild(offset), src))
	flagArg := stripQuotes(nodeText(argsNode.NamedChild(offset+1), src))
	cmdArg := argsNode.NamedChild(offset + 2)
	isShell := binArg == "sh" || binArg == "bash" || binArg == "/bin/sh" || binArg == "/bin/bash" || binArg == "zsh"
	if !isShell || flagArg != "-c" || cmdArg == nil {
		return false
	}
	// Static literal shell command is lower risk; flag non-literal (variable / sprintf / concat) commands.
	return cmdArg.Kind() != "interpreted_string_literal" && cmdArg.Kind() != "raw_string_literal"
}

func isGoStubString(raw string) bool {
	lower := strings.ToLower(stripQuotes(raw))
	return strings.Contains(lower, "not implemented") ||
		strings.Contains(lower, "unimplemented") ||
		lower == "todo" ||
		strings.HasPrefix(lower, "todo:") ||
		strings.HasPrefix(lower, "todo ")
}

func findEnclosingGoFunc(n *tree_sitter.Node, src []byte) (name string, hasCtxParam bool) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "function_declaration" || p.Kind() == "method_declaration" {
			fnName := nodeText(p.ChildByFieldName("name"), src)
			paramsNode := p.ChildByFieldName("parameters")
			if paramsNode != nil {
				for i := uint(0); i < paramsNode.NamedChildCount(); i++ {
					param := paramsNode.NamedChild(i)
					if param == nil {
						continue
					}
					if param.Kind() == "parameter_declaration" || param.Kind() == "variadic_parameter_declaration" {
						if tNode := param.ChildByFieldName("type"); tNode != nil && nodeText(tNode, src) == "context.Context" {
							hasCtxParam = true
							break
						}
					}
				}
			}
			return fnName, hasCtxParam
		}
	}
	return "", false
}

func isGoTopLevelSpec(n *tree_sitter.Node) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	// Direct child of var_declaration/const_declaration whose parent is source_file.
	gp := p.Parent()
	if gp != nil && gp.Kind() == "source_file" {
		return true
	}
	// Grouped `var ( ... )` -> var_spec_list -> var_declaration -> source_file
	if gp != nil && gp.Parent() != nil && gp.Parent().Kind() == "source_file" {
		return true
	}
	return false
}

func isGoExported(name string) bool {
	for _, r := range name {
		return unicode.IsUpper(r)
	}
	return false
}

func isGoTestFunc(name string) bool {
	return strings.HasPrefix(name, "Test") ||
		strings.HasPrefix(name, "Benchmark") ||
		strings.HasPrefix(name, "Fuzz") ||
		strings.HasPrefix(name, "Example")
}

func extractGoReceiverType(recv *tree_sitter.Node, src []byte) string {
	if recv == nil {
		return ""
	}
	var typeName string
	walkNode(recv, func(n *tree_sitter.Node) bool {
		if n.Kind() == "type_identifier" && typeName == "" {
			typeName = nodeText(n, src)
			return false
		}
		return true
	})
	return typeName
}
