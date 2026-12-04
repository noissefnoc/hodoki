package lang

import (
	"fmt"
	"strings"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	"github.com/noissefnoc/hodoki/internal/model"
)

var jsRouteMethods = map[string]bool{
	"get": true, "post": true, "put": true, "patch": true,
	"delete": true, "options": true, "head": true, "all": true, "use": true, "route": true,
}

var jsRouteObjects = map[string]bool{
	"app": true, "router": true, "server": true, "api": true,
	"hono": true, "fastify": true, "express": true, "r": true,
}

func analyzeJSFamily(root *tree_sitter.Node, filePath string, src []byte, mode ParseMode, out *FileAnalysis) {
	seenIdent := make(map[string]bool)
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

	walkNode(root, func(n *tree_sitter.Node) bool {
		kind := n.Kind()

		// 1. Imports & re-exports (needed in both Light and Full modes)
		switch kind {
		case "import_statement":
			if ref, ok := extractJSImport(n, src, false); ok {
				out.Imports = append(out.Imports, ref)
			}
			return true
		case "export_statement":
			if srcNode := n.ChildByFieldName("source"); srcNode != nil {
				if ref, ok := extractJSImport(n, src, true); ok {
					out.Imports = append(out.Imports, ref)
				}
			}
			return true
		case "call_expression":
			fnNode := n.ChildByFieldName("function")
			argsNode := n.ChildByFieldName("arguments")
			if fnNode != nil {
				fnText := nodeText(fnNode, src)
				// require("./foo") or dynamic import("./foo")
				if (fnText == "require" || fnNode.Kind() == "import") && argsNode != nil {
					if firstArg := firstNamedChild(argsNode); firstArg != nil && (firstArg.Kind() == "string" || firstArg.Kind() == "template_string") {
						source := stripQuotes(nodeText(firstArg, src))
						if source != "" {
							out.Imports = append(out.Imports, ImportRef{
								Source:     source,
								IsRelative: strings.HasPrefix(source, "."),
								Line:       nodeStartLine(n),
							})
						}
					}
				}
				// Collect called identifier for blast radius matching
				collectJSCallIdentifiers(fnNode, src, addIdent)
			}
		case "type_identifier", "jsx_opening_element", "jsx_self_closing_element":
			if kind == "type_identifier" {
				addIdent(nodeText(n, src), nodeStartLine(n))
			} else if nameNode := n.ChildByFieldName("name"); nameNode != nil {
				addIdent(nodeText(nameNode, src), nodeStartLine(nameNode))
			}
		}

		if mode == ModeLight {
			return true
		}

		// 2. Full mode: Symbols & AST Anti-Slop
		switch kind {
		case "function_declaration", "generator_function_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolFunction,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isJSExported(n),
				})
			}

		case "class_declaration", "abstract_class_declaration":
			className := nodeText(n.ChildByFieldName("name"), src)
			if className != "" {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      className,
					Kind:      model.SymbolClass,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isJSExported(n),
				})
			}

		case "method_definition":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" && name != "constructor" {
				parentClass, classExported := findEnclosingJSClass(n, src)
				// Ignore object literal methods (e.g. `return { next() {} }`) to keep outlines clean.
				if parentClass != "" {
					out.Symbols = append(out.Symbols, model.Symbol{
						Name:      name,
						Kind:      model.SymbolMethod,
						Signature: cleanSignature(nodeText(n, src), 120),
						StartLine: nodeStartLine(n),
						EndLine:   nodeEndLine(n),
						Exported:  classExported && isJSMethodPublic(n, name, src),
						Parent:    parentClass,
					})
				}
			}

		case "interface_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolInterface,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isJSExported(n),
				})
			}

		case "type_alias_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolType,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isJSExported(n),
				})
			}

		case "enum_declaration":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolEnum,
					Signature: cleanSignature(nodeText(n, src), 120),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  isJSExported(n),
				})
			}

		case "variable_declarator":
			if isTopLevelJSDecl(n) {
				val := n.ChildByFieldName("value")
				if val != nil && (val.Kind() == "arrow_function" || val.Kind() == "function_expression" || val.Kind() == "function") {
					name := nodeText(n.ChildByFieldName("name"), src)
					if name != "" {
						out.Symbols = append(out.Symbols, model.Symbol{
							Name:      name,
							Kind:      model.SymbolFunction,
							Signature: cleanSignature("const "+nodeText(n, src), 120),
							StartLine: nodeStartLine(n),
							EndLine:   nodeEndLine(n),
							Exported:  isJSExported(n.Parent()),
						})
					}
				}
			}

		case "call_expression":
			inspectJSCall(n, filePath, src, out)

		case "new_expression":
			ctor := n.ChildByFieldName("constructor")
			if ctor != nil && nodeText(ctor, src) == "Function" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "dangerous-api",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Dynamic code execution via `new Function(...)`",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "as_expression":
			// TypeScript `expr as any`
			for i := uint(0); i < n.NamedChildCount(); i++ {
				ch := n.NamedChild(i)
				if ch != nil && ch.Kind() == "predefined_type" && nodeText(ch, src) == "any" {
					out.ASTFindings = append(out.ASTFindings, model.Finding{
						RuleID:   "as-any",
						Severity: model.SeverityMedium,
						File:     filePath,
						Line:     nodeStartLine(n),
						Message:  "Type safety bypassed with `as any`",
						Snippet:  firstLineSnippet(nodeText(n, src), 120),
					})
					break
				}
			}

		case "type_annotation":
			// `: any`
			for i := uint(0); i < n.NamedChildCount(); i++ {
				ch := n.NamedChild(i)
				if ch != nil && ch.Kind() == "predefined_type" && nodeText(ch, src) == "any" {
					out.ASTFindings = append(out.ASTFindings, model.Finding{
						RuleID:   "as-any",
						Severity: model.SeverityLow,
						File:     filePath,
						Line:     nodeStartLine(n),
						Message:  "Explicit `: any` type annotation weakens type checking",
						Snippet:  firstLineSnippet(nodeText(n.Parent(), src), 120),
					})
					break
				}
			}

		case "catch_clause":
			body := n.ChildByFieldName("body")
			if body != nil && isJSSwallowedCatch(body, src) {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "empty-catch",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Catch block swallows errors (empty or only logs/returns)",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "jsx_attribute":
			if firstNamedChild(n) != nil && nodeText(firstNamedChild(n), src) == "dangerouslySetInnerHTML" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "dangerous-api",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Use of `dangerouslySetInnerHTML` introduces XSS risk",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "pair":
			key := nodeText(n.ChildByFieldName("key"), src)
			val := nodeText(n.ChildByFieldName("value"), src)
			if stripQuotes(key) == "rejectUnauthorized" && val == "false" {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "dangerous-api",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "TLS certificate verification disabled (`rejectUnauthorized: false`)",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "comment":
			text := nodeText(n, src)
			for _, token := range []string{"@ts-ignore", "@ts-expect-error", "@ts-nocheck", "eslint-disable"} {
				if strings.Contains(text, token) {
					out.ASTFindings = append(out.ASTFindings, model.Finding{
						RuleID:   "ts-suppress",
						Severity: model.SeverityHigh,
						File:     filePath,
						Line:     nodeStartLine(n),
						Message:  fmt.Sprintf("Type/lint check suppressed with `%s`", token),
						Snippet:  firstLineSnippet(text, 120),
					})
					break
				}
			}
		}

		return true
	})
}

func extractJSImport(n *tree_sitter.Node, src []byte, isReExport bool) (ImportRef, bool) {
	srcNode := n.ChildByFieldName("source")
	if srcNode == nil {
		return ImportRef{}, false
	}
	source := stripQuotes(nodeText(srcNode, src))
	if source == "" {
		return ImportRef{}, false
	}

	var names []string
	walkNode(n, func(ch *tree_sitter.Node) bool {
		switch ch.Kind() {
		case "import_specifier", "export_specifier":
			if nameNode := ch.ChildByFieldName("name"); nameNode != nil {
				names = append(names, nodeText(nameNode, src))
			}
			return false
		case "namespace_import", "namespace_export":
			names = append(names, "*")
			return false
		case "import_clause":
			// Default import identifier directly under import_clause.
			for i := uint(0); i < ch.NamedChildCount(); i++ {
				sub := ch.NamedChild(i)
				if sub != nil && sub.Kind() == "identifier" {
					names = append(names, nodeText(sub, src))
				}
			}
		}
		return true
	})

	return ImportRef{
		Source:     source,
		Names:      names,
		IsRelative: strings.HasPrefix(source, "."),
		IsReExport: isReExport,
		Line:       nodeStartLine(n),
	}, true
}

func collectJSCallIdentifiers(fnNode *tree_sitter.Node, src []byte, add func(string, int)) {
	switch fnNode.Kind() {
	case "identifier":
		add(nodeText(fnNode, src), nodeStartLine(fnNode))
	case "member_expression":
		if prop := fnNode.ChildByFieldName("property"); prop != nil {
			add(nodeText(prop, src), nodeStartLine(prop))
		}
		if obj := fnNode.ChildByFieldName("object"); obj != nil && obj.Kind() == "identifier" {
			add(nodeText(obj, src), nodeStartLine(obj))
		}
	}
}

func inspectJSCall(n *tree_sitter.Node, filePath string, src []byte, out *FileAnalysis) {
	fnNode := n.ChildByFieldName("function")
	argsNode := n.ChildByFieldName("arguments")
	if fnNode == nil {
		return
	}

	// eval(...)
	if fnNode.Kind() == "identifier" && nodeText(fnNode, src) == "eval" {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "dangerous-api",
			Severity: model.SeverityHigh,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  "Dynamic code execution via `eval(...)`",
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}

	// test("...") / it("...") / describe("...")
	if fnNode.Kind() == "identifier" {
		fnName := nodeText(fnNode, src)
		if (fnName == "test" || fnName == "it" || fnName == "describe") && argsNode != nil {
			if firstArg := firstNamedChild(argsNode); firstArg != nil && (firstArg.Kind() == "string" || firstArg.Kind() == "template_string") {
				label := stripQuotes(nodeText(firstArg, src))
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      fmt.Sprintf("%s(%q)", fnName, label),
					Kind:      model.SymbolTest,
					Signature: fmt.Sprintf("%s(%q)", fnName, label),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
				})
			}
		}
		return
	}

	if fnNode.Kind() != "member_expression" {
		return
	}

	objText := strings.ToLower(nodeText(fnNode.ChildByFieldName("object"), src))
	propText := nodeText(fnNode.ChildByFieldName("property"), src)
	propLower := strings.ToLower(propText)

	// it.skip / test.only / describe.skip
	if (propLower == "skip" || propLower == "only") &&
		(strings.Contains(objText, "test") || strings.Contains(objText, "it") || strings.Contains(objText, "describe")) {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "skipped-test",
			Severity: model.SeverityHigh,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  fmt.Sprintf("Test execution altered with `.%s`", propText),
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}

	// Promise `.catch(() => {})` or `.catch(function() {})` swallowing rejection
	if propLower == "catch" && argsNode != nil {
		if firstArg := firstNamedChild(argsNode); firstArg != nil &&
			(firstArg.Kind() == "arrow_function" || firstArg.Kind() == "function_expression" || firstArg.Kind() == "function") {
			if isJSEmptyPromiseCatchHandler(firstArg, src) {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "empty-catch",
					Severity: model.SeverityMedium,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Promise `.catch(...)` handler swallows rejection (empty or trivial)",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}
		}
		return
	}

	// Express / Hono / Fastify route definition: app.get("/users", ...)
	// Skip mock app routes defined inside test files to avoid inflating BlastScore.
	if !IsTestFile(filePath) && jsRouteMethods[propLower] && isJSRouteObject(objText) && argsNode != nil {
		if firstArg := firstNamedChild(argsNode); firstArg != nil && (firstArg.Kind() == "string" || firstArg.Kind() == "template_string") {
			routePath := stripQuotes(nodeText(firstArg, src))
			if strings.HasPrefix(routePath, "/") || propLower != "use" {
				name := fmt.Sprintf("%s %s", strings.ToUpper(propLower), routePath)
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolRoute,
					Signature: fmt.Sprintf("%s.%s(%q, ...)", objText, propLower, routePath),
					StartLine: nodeStartLine(n),
					EndLine:   nodeEndLine(n),
					Exported:  true,
				})
			}
		}
	}
}

func isJSRouteObject(objLower string) bool {
	if jsRouteObjects[objLower] {
		return true
	}
	parts := strings.Split(objLower, ".")
	last := parts[len(parts)-1]
	return jsRouteObjects[last] || strings.HasSuffix(last, "router") || strings.HasSuffix(last, "app")
}

func isJSSwallowedCatch(body *tree_sitter.Node, src []byte) bool {
	stmtCount := 0
	onlyTrivial := true
	for i := uint(0); i < body.NamedChildCount(); i++ {
		st := body.NamedChild(i)
		if st == nil || st.Kind() == "comment" {
			continue
		}
		stmtCount++
		if !isJSTrivialCatchStmt(st, src) {
			onlyTrivial = false
		}
	}
	return stmtCount == 0 || onlyTrivial
}

func isJSTrivialCatchStmt(st *tree_sitter.Node, src []byte) bool {
	switch st.Kind() {
	case "empty_statement":
		return true
	case "return_statement":
		// `return`, `return null`, `return undefined`, `return false`
		if st.NamedChildCount() == 0 {
			return true
		}
		val := strings.TrimSpace(nodeText(st.NamedChild(0), src))
		return val == "null" || val == "undefined" || val == "false"
	case "expression_statement":
		txt := strings.TrimSpace(nodeText(st, src))
		return strings.HasPrefix(txt, "console.log(") ||
			strings.HasPrefix(txt, "console.warn(") ||
			strings.HasPrefix(txt, "console.error(") ||
			strings.HasPrefix(txt, "console.debug(")
	default:
		return false
	}
}

func isJSExported(n *tree_sitter.Node) bool {
	if n == nil {
		return false
	}
	p := n.Parent()
	return p != nil && p.Kind() == "export_statement"
}

func isTopLevelJSDecl(varDecl *tree_sitter.Node) bool {
	decl := varDecl.Parent()
	if decl == nil {
		return false
	}
	p := decl.Parent()
	if p == nil {
		return false
	}
	if p.Kind() == "program" {
		return true
	}
	return p.Kind() == "export_statement" && p.Parent() != nil && p.Parent().Kind() == "program"
}

func isJSEmptyPromiseCatchHandler(fnNode *tree_sitter.Node, src []byte) bool {
	body := fnNode.ChildByFieldName("body")
	if body == nil {
		return false
	}
	if body.Kind() == "statement_block" {
		return isJSSwallowedCatch(body, src)
	}
	txt := strings.TrimSpace(nodeText(body, src))
	return txt == "undefined" || txt == "null" || txt == "void 0"
}

func isJSMethodPublic(methodNode *tree_sitter.Node, name string, src []byte) bool {
	if strings.HasPrefix(name, "#") {
		return false
	}
	for i := uint(0); i < methodNode.ChildCount(); i++ {
		ch := methodNode.Child(i)
		if ch != nil && ch.Kind() == "accessibility_modifier" {
			mod := strings.TrimSpace(nodeText(ch, src))
			if mod == "private" || mod == "protected" {
				return false
			}
		}
	}
	return true
}

func findEnclosingJSClass(n *tree_sitter.Node, src []byte) (string, bool) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "class_declaration" || p.Kind() == "abstract_class_declaration" || p.Kind() == "class" {
			return nodeText(p.ChildByFieldName("name"), src), isJSExported(p)
		}
		// Stop if we cross a function/arrow boundary inside a class method (object literal returned inside a method).
		if p.Kind() == "arrow_function" || p.Kind() == "function_expression" || p.Kind() == "function_declaration" || p.Kind() == "object" {
			return "", false
		}
	}
	return "", false
}

func firstNamedChild(n *tree_sitter.Node) *tree_sitter.Node {
	if n == nil || n.NamedChildCount() == 0 {
		return nil
	}
	return n.NamedChild(0)
}
