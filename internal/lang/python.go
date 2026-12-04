package lang

import (
	"fmt"
	"strings"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	"github.com/noissefnoc/hodoki/internal/model"
)

func analyzePython(root *tree_sitter.Node, filePath string, src []byte, mode ParseMode, out *FileAnalysis) {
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

		// 1. Imports & call identifiers (Light and Full modes)
		switch kind {
		case "import_statement":
			extractPythonImport(n, src, out)
			return false
		case "import_from_statement":
			extractPythonFromImport(n, src, out)
			return false
		case "call":
			fnNode := n.ChildByFieldName("function")
			if fnNode != nil {
				switch fnNode.Kind() {
				case "identifier":
					addIdent(nodeText(fnNode, src), nodeStartLine(fnNode))
				case "attribute":
					if attr := fnNode.ChildByFieldName("attribute"); attr != nil {
						addIdent(nodeText(attr, src), nodeStartLine(attr))
					}
					if obj := fnNode.ChildByFieldName("object"); obj != nil && obj.Kind() == "identifier" {
						addIdent(nodeText(obj, src), nodeStartLine(obj))
					}
				}
			}
		}

		if mode == ModeLight {
			return true
		}

		// 2. Full mode: Symbols & AST Anti-Slop
		switch kind {
		case "function_definition":
			extractPythonFunction(n, filePath, src, out)

		case "class_definition":
			name := nodeText(n.ChildByFieldName("name"), src)
			if name != "" {
				startLine := nodeStartLine(n)
				if p := n.Parent(); p != nil && p.Kind() == "decorated_definition" {
					startLine = nodeStartLine(p)
				}
				out.Symbols = append(out.Symbols, model.Symbol{
					Name:      name,
					Kind:      model.SymbolClass,
					Signature: cleanPythonSignature(nodeText(n, src), 120),
					StartLine: startLine,
					EndLine:   nodeEndLine(n),
					Exported:  !strings.HasPrefix(name, "_"),
				})
			}

		case "except_clause":
			if isPythonSwallowedExcept(n, src) {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "swallowed-except",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Exception swallowed (`except: pass`, `...`, `return None`, or bare `except:`)",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "default_parameter", "typed_default_parameter":
			val := n.ChildByFieldName("value")
			if val != nil && (val.Kind() == "list" || val.Kind() == "dictionary" || val.Kind() == "set") {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "mutable-default-arg",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(n),
					Message:  "Mutable default argument is shared across calls",
					Snippet:  firstLineSnippet(nodeText(n, src), 120),
				})
			}

		case "call":
			inspectPythonCall(n, filePath, src, out)

		case "comment":
			text := nodeText(n, src)
			for _, token := range []string{"type: ignore", "noqa"} {
				if strings.Contains(text, token) {
					out.ASTFindings = append(out.ASTFindings, model.Finding{
						RuleID:   "py-suppress",
						Severity: model.SeverityMedium,
						File:     filePath,
						Line:     nodeStartLine(n),
						Message:  fmt.Sprintf("Type/lint check suppressed with `# %s`", token),
						Snippet:  firstLineSnippet(text, 120),
					})
					break
				}
			}
		}

		return true
	})
}

func extractPythonImport(n *tree_sitter.Node, src []byte, out *FileAnalysis) {
	line := nodeStartLine(n)
	for i := uint(0); i < n.NamedChildCount(); i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		switch ch.Kind() {
		case "dotted_name":
			out.Imports = append(out.Imports, ImportRef{
				Source: nodeText(ch, src),
				Line:   line,
			})
		case "aliased_import":
			if nameNode := ch.ChildByFieldName("name"); nameNode != nil {
				out.Imports = append(out.Imports, ImportRef{
					Source: nodeText(nameNode, src),
					Line:   line,
				})
			}
		}
	}
}

func extractPythonFromImport(n *tree_sitter.Node, src []byte, out *FileAnalysis) {
	line := nodeStartLine(n)
	modNode := n.ChildByFieldName("module_name")
	if modNode == nil {
		return
	}

	source := ""
	dots := 0
	if modNode.Kind() == "relative_import" {
		for i := uint(0); i < modNode.NamedChildCount(); i++ {
			ch := modNode.NamedChild(i)
			if ch == nil {
				continue
			}
			switch ch.Kind() {
			case "import_prefix":
				dots = strings.Count(nodeText(ch, src), ".")
			case "dotted_name":
				source = nodeText(ch, src)
			}
		}
	} else {
		source = nodeText(modNode, src)
	}

	var names []string
	for i := uint(0); i < n.NamedChildCount(); i++ {
		ch := n.NamedChild(i)
		if ch == nil || ch == modNode {
			continue
		}
		switch ch.Kind() {
		case "dotted_name":
			names = append(names, nodeText(ch, src))
		case "aliased_import":
			if nameNode := ch.ChildByFieldName("name"); nameNode != nil {
				names = append(names, nodeText(nameNode, src))
			}
		case "wildcard_import":
			names = append(names, "*")
		}
	}

	out.Imports = append(out.Imports, ImportRef{
		Source:     source,
		Names:      names,
		Dots:       dots,
		IsRelative: dots > 0,
		Line:       line,
	})
}

func extractPythonFunction(n *tree_sitter.Node, filePath string, src []byte, out *FileAnalysis) {
	name := nodeText(n.ChildByFieldName("name"), src)
	if name == "" {
		return
	}

	startLine := nodeStartLine(n)
	symKind := model.SymbolFunction
	parentClass := findEnclosingPythonClass(n, src)
	if parentClass != "" {
		symKind = model.SymbolMethod
	}
	if strings.HasPrefix(name, "test_") {
		symKind = model.SymbolTest
	}

	// Inspect decorators if wrapped in decorated_definition.
	var routeDeco string
	if p := n.Parent(); p != nil && p.Kind() == "decorated_definition" {
		startLine = nodeStartLine(p)
		for i := uint(0); i < p.NamedChildCount(); i++ {
			ch := p.NamedChild(i)
			if ch == nil || ch.Kind() != "decorator" {
				continue
			}
			decoText := nodeText(ch, src)
			decoLower := strings.ToLower(decoText)
			if strings.Contains(decoLower, "pytest.mark.skip") ||
				strings.Contains(decoLower, "unittest.skip") ||
				strings.HasPrefix(decoLower, "@skip") {
				out.ASTFindings = append(out.ASTFindings, model.Finding{
					RuleID:   "skipped-test",
					Severity: model.SeverityHigh,
					File:     filePath,
					Line:     nodeStartLine(ch),
					Message:  "Test skipped via decorator",
					Snippet:  firstLineSnippet(decoText, 120),
				})
			}
			if !IsTestFile(filePath) && isPythonRouteDecorator(decoLower) {
				symKind = model.SymbolRoute
				routeDeco = firstLineSnippet(decoText, 60)
			}
		}
	}

	sig := cleanPythonSignature(nodeText(n, src), 120)
	if routeDeco != "" {
		sig = routeDeco + " " + sig
	}

	out.Symbols = append(out.Symbols, model.Symbol{
		Name:      name,
		Kind:      symKind,
		Signature: sig,
		StartLine: startLine,
		EndLine:   nodeEndLine(n),
		Exported:  parentClass == "" && !strings.HasPrefix(name, "_"),
		Parent:    parentClass,
	})
}

func isPythonRouteDecorator(decoLower string) bool {
	for _, prefix := range []string{
		"@app.get", "@app.post", "@app.put", "@app.patch", "@app.delete", "@app.route", "@app.api_route",
		"@router.get", "@router.post", "@router.put", "@router.patch", "@router.delete", "@router.route", "@router.api_route",
		"@bp.route", "@blueprint.route",
	} {
		if strings.HasPrefix(decoLower, prefix) {
			return true
		}
	}
	return false
}

func isPythonSwallowedExcept(n *tree_sitter.Node, src []byte) bool {
	// Bare `except:` has no exception type expression before the colon.
	hasType := false
	var block *tree_sitter.Node
	for i := uint(0); i < n.NamedChildCount(); i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		if ch.Kind() == "block" {
			block = ch
		} else if ch.Kind() != "comment" {
			hasType = true
		}
	}
	if !hasType {
		return true
	}
	if block == nil {
		return false
	}

	stmtCount := 0
	onlyTrivial := true
	for i := uint(0); i < block.NamedChildCount(); i++ {
		st := block.NamedChild(i)
		if st == nil || st.Kind() == "comment" {
			continue
		}
		stmtCount++
		switch st.Kind() {
		case "pass_statement":
			// trivial
		case "expression_statement":
			txt := strings.TrimSpace(nodeText(st, src))
			if txt != "..." && !strings.HasPrefix(txt, "print(") {
				onlyTrivial = false
			}
		case "return_statement":
			txt := strings.TrimSpace(nodeText(st, src))
			if txt != "return" && txt != "return None" && txt != "return False" {
				onlyTrivial = false
			}
		default:
			onlyTrivial = false
		}
	}
	return stmtCount == 0 || onlyTrivial
}

func inspectPythonCall(n *tree_sitter.Node, filePath string, src []byte, out *FileAnalysis) {
	fnNode := n.ChildByFieldName("function")
	argsNode := n.ChildByFieldName("arguments")
	if fnNode == nil {
		return
	}
	fnText := nodeText(fnNode, src)

	if fnText == "eval" || fnText == "exec" {
		out.ASTFindings = append(out.ASTFindings, model.Finding{
			RuleID:   "dangerous-api",
			Severity: model.SeverityHigh,
			File:     filePath,
			Line:     nodeStartLine(n),
			Message:  fmt.Sprintf("Dynamic code execution via `%s(...)`", fnText),
			Snippet:  firstLineSnippet(nodeText(n, src), 120),
		})
		return
	}

	if argsNode == nil {
		return
	}

	isSubprocess := strings.HasPrefix(fnText, "subprocess.") || fnText == "Popen"
	isRequests := strings.HasPrefix(fnText, "requests.") || strings.HasPrefix(fnText, "httpx.")

	if !isSubprocess && !isRequests {
		return
	}

	for i := uint(0); i < argsNode.NamedChildCount(); i++ {
		arg := argsNode.NamedChild(i)
		if arg == nil || arg.Kind() != "keyword_argument" {
			continue
		}
		k := nodeText(arg.ChildByFieldName("name"), src)
		v := nodeText(arg.ChildByFieldName("value"), src)
		if isSubprocess && k == "shell" && v == "True" {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "dangerous-api",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "Command injection risk with `subprocess.*(shell=True)`",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
		}
		if isRequests && k == "verify" && v == "False" {
			out.ASTFindings = append(out.ASTFindings, model.Finding{
				RuleID:   "dangerous-api",
				Severity: model.SeverityHigh,
				File:     filePath,
				Line:     nodeStartLine(n),
				Message:  "TLS verification disabled with `verify=False`",
				Snippet:  firstLineSnippet(nodeText(n, src), 120),
			})
		}
	}
}

func findEnclosingPythonClass(n *tree_sitter.Node, src []byte) string {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == "class_definition" {
			return nodeText(p.ChildByFieldName("name"), src)
		}
	}
	return ""
}

func cleanPythonSignature(raw string, maxLen int) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	// Take lines up to the first ':' that ends the def/class header.
	lines := strings.Split(s, "\n")
	var parts []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		parts = append(parts, trimmed)
		if strings.HasSuffix(trimmed, ":") {
			break
		}
		if len(parts) >= 5 {
			break
		}
	}
	out := strings.TrimSuffix(strings.Join(parts, " "), ":")
	if len(out) > maxLen {
		return out[:maxLen-3] + "..."
	}
	return out
}
