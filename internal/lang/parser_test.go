package lang

import (
	"strings"
	"sync"
	"testing"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestAnalyzeTypeScript(t *testing.T) {
	src := []byte(`
import { verifyToken } from "./jwt";
export { Helper } from "./helper";

export interface User {
  id: string;
}

export type Role = "admin" | "member";

export class AuthService {
  async login(token: string) {
    try {
      return verifyToken(token as any);
    } catch (e) {
      console.log(e);
    }
  }
}

// @ts-ignore
export const handler = (req: any) => {
  return eval(req.body);
};

app.post("/api/login", handler);
it.skip("should verify login", () => {});
`)

	res, err := ParseFile("src/auth.ts", src)
	if err != nil {
		t.Fatalf("ParseFile ts: %v", err)
	}
	if res.Language != LangTypeScript {
		t.Fatalf("expected typescript, got %s", res.Language)
	}

	// Symbols
	assertHasSymbol(t, res.Symbols, "User", model.SymbolInterface)
	assertHasSymbol(t, res.Symbols, "Role", model.SymbolType)
	assertHasSymbol(t, res.Symbols, "AuthService", model.SymbolClass)
	assertHasSymbol(t, res.Symbols, "login", model.SymbolMethod)
	assertHasSymbol(t, res.Symbols, "handler", model.SymbolFunction)
	assertHasSymbol(t, res.Symbols, "POST /api/login", model.SymbolRoute)

	// Imports (including re-export)
	if len(res.Imports) != 2 {
		t.Fatalf("expected 2 imports, got %d: %+v", len(res.Imports), res.Imports)
	}
	if res.Imports[0].Source != "./jwt" || !res.Imports[0].IsRelative {
		t.Errorf("unexpected import[0]: %+v", res.Imports[0])
	}
	if res.Imports[1].Source != "./helper" || !res.Imports[1].IsReExport {
		t.Errorf("unexpected re-export[1]: %+v", res.Imports[1])
	}

	// AST Slop findings
	assertHasFinding(t, res.ASTFindings, "as-any")
	assertHasFinding(t, res.ASTFindings, "empty-catch")
	assertHasFinding(t, res.ASTFindings, "ts-suppress")
	assertHasFinding(t, res.ASTFindings, "dangerous-api")
	assertHasFinding(t, res.ASTFindings, "skipped-test")
}

func TestTypeScriptRealWorldRefinements(t *testing.T) {
	// 1. Test files must not emit mock app.get() calls as production routes.
	testSrc := []byte(`
const app = new Hono();
app.get("/mock", (c) => c.text("ok"));
it("works", () => {});
`)
	testRes, err := ParseFile("src/adapter/handler.test.ts", testSrc)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range testRes.Symbols {
		if s.Kind == model.SymbolRoute {
			t.Errorf("test file should not emit route symbol: %+v", s)
		}
	}

	// 2. Object literal methods ignored, #private method not exported, promise .catch(() => {}) detected.
	prodSrc := []byte(`
export class Reader {
  async #fill() {
    await stream.cancel().catch(() => {});
  }
  private secret() {}
  public read() {
    return {
      get done() { return true; },
      async next() { return null; }
    };
  }
}
`)
	prodRes, err := ParseFile("src/adapter/http.ts", prodSrc)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range prodRes.Symbols {
		if s.Name == "done" || s.Name == "next" {
			t.Errorf("object literal method should not be extracted as class method: %+v", s)
		}
		if (s.Name == "#fill" || s.Name == "secret") && s.Exported {
			t.Errorf("private method %q should not be marked exported", s.Name)
		}
		if s.Name == "read" && !s.Exported {
			t.Errorf("public method read on exported class should be exported")
		}
	}
	assertHasFinding(t, prodRes.ASTFindings, "empty-catch")
}

func TestAnalyzeTSX(t *testing.T) {
	src := []byte(`
import React from "react";

export const Banner = ({ html }: { html: string }) => (
  <div dangerouslySetInnerHTML={{ __html: html }} />
);
`)
	res, err := ParseFile("src/Banner.tsx", src)
	if err != nil {
		t.Fatalf("ParseFile tsx: %v", err)
	}
	if res.Language != LangTSX {
		t.Fatalf("expected tsx, got %s", res.Language)
	}
	assertHasSymbol(t, res.Symbols, "Banner", model.SymbolFunction)
	assertHasFinding(t, res.ASTFindings, "dangerous-api")
}

func TestAnalyzePython(t *testing.T) {
	src := []byte(`
import subprocess
from .models import User
from ..utils import helper

class BillingService:
    def charge(self, items=[]):
        try:
            subprocess.run("echo ok", shell=True)  # type: ignore
        except Exception:
            pass

@app.get("/health")
async def health_check():
    return {"ok": True}

@pytest.mark.skip(reason="flaky")
def test_charge():
    assert True
`)

	res, err := ParseFile("app/billing.py", src)
	if err != nil {
		t.Fatalf("ParseFile py: %v", err)
	}

	assertHasSymbol(t, res.Symbols, "BillingService", model.SymbolClass)
	assertHasSymbol(t, res.Symbols, "charge", model.SymbolMethod)
	assertHasSymbol(t, res.Symbols, "health_check", model.SymbolRoute)
	assertHasSymbol(t, res.Symbols, "test_charge", model.SymbolTest)

	if len(res.Imports) != 3 {
		t.Fatalf("expected 3 python imports, got %d: %+v", len(res.Imports), res.Imports)
	}
	if res.Imports[1].Dots != 1 || res.Imports[1].Source != "models" {
		t.Errorf("unexpected relative import[1]: %+v", res.Imports[1])
	}
	if res.Imports[2].Dots != 2 || res.Imports[2].Source != "utils" {
		t.Errorf("unexpected relative import[2]: %+v", res.Imports[2])
	}

	assertHasFinding(t, res.ASTFindings, "mutable-default-arg")
	assertHasFinding(t, res.ASTFindings, "dangerous-api")
	assertHasFinding(t, res.ASTFindings, "py-suppress")
	assertHasFinding(t, res.ASTFindings, "swallowed-except")
	assertHasFinding(t, res.ASTFindings, "skipped-test")
}

func TestAnalyzeGo(t *testing.T) {
	src := []byte(`package service

import (
	"crypto/tls"
	"net/http"
	"github.com/noissefnoc/hodoki/internal/model"
)

type Store interface {
	Save(r model.Report) error
}

type Server struct{}

func (s *Server) HandleHealth(w http.ResponseWriter, r *http.Request) {
	_ = &tls.Config{InsecureSkipVerify: true}
	_, err := w.Write([]byte("ok"))
	if err != nil {
	}
	_ = doWork() //nolint:errcheck
}

func register(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("/health", s.HandleHealth)
}

func TestHealth(t *testing.T) {
	t.Skip("wip")
}
`)

	res, err := ParseFile("internal/service/server.go", src)
	if err != nil {
		t.Fatalf("ParseFile go: %v", err)
	}
	if res.PackageName != "service" {
		t.Errorf("expected package service, got %q", res.PackageName)
	}

	assertHasSymbol(t, res.Symbols, "Store", model.SymbolInterface)
	assertHasSymbol(t, res.Symbols, "Server", model.SymbolType)
	assertHasSymbol(t, res.Symbols, "HandleHealth", model.SymbolMethod)
	assertHasSymbol(t, res.Symbols, "TestHealth", model.SymbolTest)
	assertHasSymbol(t, res.Symbols, "HandleFunc /health", model.SymbolRoute)

	if len(res.Imports) != 3 {
		t.Fatalf("expected 3 go imports, got %d", len(res.Imports))
	}

	assertHasFinding(t, res.ASTFindings, "dangerous-api")
	assertHasFinding(t, res.ASTFindings, "empty-err-branch")
	assertHasFinding(t, res.ASTFindings, "ignored-error")
	assertHasFinding(t, res.ASTFindings, "skipped-test")
}

func TestAnalyzeGoSlopRulesAndFalsePositiveSuppression(t *testing.T) {
	prodSrc := []byte(`package billing

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

func Process(ctx context.Context, userCmd string) error {
	_, _ = http.NewRequestWithContext(nil, "GET", "https://example.com", nil)
	_, err := http.Get("https://example.com")
	if err != nil {
		_ = err
	}
	_ = http.DefaultClient
	badClient := &http.Client{}
	goodClient := &http.Client{Timeout: 5 * time.Second}
	_, _ = badClient, goodClient

	bgCtx := context.Background()
	todoCtx := context.TODO()
	_, _ = bgCtx, todoCtx

	exec.Command("sh", "-c", userCmd)
	exec.Command("sh", "-c", "echo static")
	_ = template.HTML(userCmd)

	before, _, _ := strings.Cut(userCmd, ":")
	if before == "" {
		panic("unexpected empty input")
	}
	return errors.New("not implemented")
}

func MustInit() {
	panic("allowed inside Must* helper")
}

func main() {
	_ = context.Background()
	panic("allowed inside main")
}
`)

	res, err := ParseFile("pkg/billing/worker.go", prodSrc)
	if err != nil {
		t.Fatalf("ParseFile prod go: %v", err)
	}

	assertHasFinding(t, res.ASTFindings, "nil-context")
	assertHasFinding(t, res.ASTFindings, "http-no-timeout")
	assertHasFinding(t, res.ASTFindings, "empty-err-branch")
	assertHasFinding(t, res.ASTFindings, "context-leak")
	assertHasFinding(t, res.ASTFindings, "dangerous-api")
	assertHasFinding(t, res.ASTFindings, "unhandled-panic")
	assertHasFinding(t, res.ASTFindings, "todo-stub")

	// Verify false-positive suppressions:
	// - MustInit() and main() must NOT emit unhandled-panic or context-leak
	// - strings.Cut must NOT emit ignored-error
	// - &http.Client{Timeout: ...} must NOT emit http-no-timeout (only 3 bad usages: http.Get, DefaultClient, &http.Client{})
	// - static `exec.Command("sh", "-c", "echo static")` must NOT emit dangerous-api (only 2: dynamic sh -c + template.HTML)
	panicCount := 0
	httpNoTimeoutCount := 0
	dangerousCount := 0
	for _, f := range res.ASTFindings {
		if f.RuleID == "unhandled-panic" {
			panicCount++
		}
		if f.RuleID == "http-no-timeout" {
			httpNoTimeoutCount++
		}
		if f.RuleID == "dangerous-api" {
			dangerousCount++
		}
		if f.RuleID == "ignored-error" && strings.Contains(f.Snippet, "strings.Cut") {
			t.Errorf("strings.Cut should not trigger ignored-error: %+v", f)
		}
	}
	if panicCount != 1 {
		t.Errorf("expected exactly 1 unhandled-panic (excluding MustInit and main), got %d", panicCount)
	}
	if httpNoTimeoutCount != 3 {
		t.Errorf("expected exactly 3 http-no-timeout findings (excluding timed client), got %d", httpNoTimeoutCount)
	}
	if dangerousCount != 2 {
		t.Errorf("expected exactly 2 dangerous-api findings (excluding static sh -c), got %d", dangerousCount)
	}

	// Test files must NOT emit noisy multi-return discards (`ios, _, _, _ := iostreams.Test()`),
	// http.Get, or panic; but explicit `_ = cleanup()` and `t.Skip()` are still caught.
	testSrc := []byte(`package billing

import (
	"net/http"
	"testing"
)

func TestHelperNoise(t *testing.T) {
	ios, _, _, _ := iostreams.Test()
	_ = ios
	_, _ = http.Get("http://127.0.0.1")
	_ = cleanup()
	t.Skip("flaky")
}
`)
	testRes, err := ParseFile("pkg/billing/worker_test.go", testSrc)
	if err != nil {
		t.Fatalf("ParseFile test go: %v", err)
	}
	for _, f := range testRes.ASTFindings {
		if f.RuleID == "http-no-timeout" || f.RuleID == "unhandled-panic" {
			t.Errorf("test file should not emit %s: %+v", f.RuleID, f)
		}
		if f.RuleID == "ignored-error" && strings.Contains(f.Snippet, "iostreams.Test") {
			t.Errorf("multi-return test helper discard should not emit ignored-error: %+v", f)
		}
	}
	assertHasFinding(t, testRes.ASTFindings, "ignored-error")
	assertHasFinding(t, testRes.ASTFindings, "skipped-test")
}

func TestAnalyzeGoRealWorldPRRefinements(t *testing.T) {
	// Models WaveHouse #434 & bifrost #1865 edge cases:
	prodSrc := []byte(`package sdk

import (
	"context"
	"io"
	"net/http"
	"os"
	"time"
)

// Callback taking context.Context is NOT a direct context.Context parameter on newLiveQuery.
func newLiveQuery(fetchFn func(ctx context.Context) error) {
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // cancel is called in Close()
	_ = fetchFn(ctx)
	cancel()
}

// Discarding cancel func MUST fire high-severity context-leak.
func leakCancel(parent context.Context) {
	ctx, _ := context.WithTimeout(parent, time.Second)
	_ = ctx
}

// defer-in-loop: real leak vs returning branch vs closure.
func loopCleanup(paths []string, resp *http.Response) error {
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		defer f.Close()
		func() {
			defer f.Sync()
		}()
		if resp.StatusCode == 200 {
			defer func() { _ = resp.Body.Close() }()
			_, _ = io.Copy(io.Discard, resp.Body)
			return nil
		}
	}
	_ = resp.Body.Close()
	return nil
}
`)

	res, err := ParseFile("clients/go/sdk.go", prodSrc)
	if err != nil {
		t.Fatalf("ParseFile sdk.go: %v", err)
	}

	deferInLoopCount := 0
	cancelLeakHigh := false
	nolintLow := false
	for _, f := range res.ASTFindings {
		if f.RuleID == "context-leak" && strings.Contains(f.Message, "newLiveQuery") {
			t.Errorf("callback parameter func(ctx context.Context) falsely triggered context-leak: %+v", f)
		}
		if f.RuleID == "context-leak" && f.Severity == model.SeverityHigh && strings.Contains(f.Message, "WithTimeout") {
			cancelLeakHigh = true
		}
		if f.RuleID == "defer-in-loop" {
			deferInLoopCount++
			if !strings.Contains(f.Snippet, "f.Close") {
				t.Errorf("unexpected defer-in-loop finding (closure or returning block should be suppressed): %+v", f)
			}
		}
		if f.RuleID == "ignored-error" && (strings.Contains(f.Snippet, "Body.Close") || strings.Contains(f.Snippet, "io.Discard")) {
			t.Errorf("idiomatic HTTP body cleanup should not trigger ignored-error: %+v", f)
		}
		if f.RuleID == "ignored-error" && strings.Contains(f.Snippet, "nolint:gosec") && f.Severity == model.SeverityLow {
			nolintLow = true
		}
	}
	if deferInLoopCount != 1 {
		t.Errorf("expected exactly 1 defer-in-loop (defer f.Close()), got %d: %+v", deferInLoopCount, res.ASTFindings)
	}
	if !cancelLeakHigh {
		t.Errorf("expected high-severity context-leak for discarded WithTimeout cancel func: %+v", res.ASTFindings)
	}
	if !nolintLow {
		t.Errorf("expected low-severity finding for justified //nolint:gosec // reason: %+v", res.ASTFindings)
	}

	// Test file refinements: conditional t.Skip -> low, unconditional t.Skip -> medium,
	// httptest json.NewEncoder(w).Encode and Example* discards suppressed.
	testSrc := []byte(`package sdk_test

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
)

func TestConditionalVsUnconditionalSkip(t *testing.T) {
	if os.Getenv("API_KEY") == "" {
		t.Skipf("missing API_KEY")
	}
	t.Skip("broken")
	_ = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	})
}

func ExampleClient() {
	_ = os.Getenv("DEMO")
}
`)
	testRes, err := ParseFile("clients/go/sdk_test.go", testSrc)
	if err != nil {
		t.Fatalf("ParseFile sdk_test.go: %v", err)
	}
	var condSkipLow, uncondSkipMed bool
	for _, f := range testRes.ASTFindings {
		if f.RuleID == "skipped-test" {
			if strings.Contains(f.Snippet, "Skipf") && f.Severity == model.SeverityLow {
				condSkipLow = true
			}
			if strings.Contains(f.Snippet, `Skip("broken")`) && f.Severity == model.SeverityMedium {
				uncondSkipMed = true
			}
		}
		if f.RuleID == "ignored-error" && (strings.Contains(f.Snippet, "Encode") || strings.Contains(f.Snippet, "Getenv")) {
			t.Errorf("test mock encoder or Example* discard should be suppressed: %+v", f)
		}
	}
	if !condSkipLow || !uncondSkipMed {
		t.Errorf("expected conditional skip=low (%v) and unconditional skip=medium (%v), got %+v", condSkipLow, uncondSkipMed, testRes.ASTFindings)
	}
}

func TestConcurrentSessionsRaceFree(t *testing.T) {
	samples := []struct {
		path string
		src  []byte
	}{
		{"a.ts", []byte("export function add(a: number, b: number) { return a + b; }")},
		{"b.tsx", []byte("export const App = () => <div>Hello</div>;")},
		{"c.js", []byte("export function mul(a, b) { return a * b; }")},
		{"d.py", []byte("def greet(name):\n    return f'hi {name}'\n")},
		{"e.go", []byte("package p\nfunc Run() int { return 42 }\n")},
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			session := NewSession()
			defer session.Close()
			for i := 0; i < 20; i++ {
				s := samples[i%len(samples)]
				if _, err := session.Analyze(s.path, s.src, ModeFull); err != nil {
					t.Errorf("concurrent analyze %s: %v", s.path, err)
				}
			}
		}()
	}
	wg.Wait()
}

func assertHasSymbol(t *testing.T, syms []model.Symbol, name string, kind model.SymbolKind) {
	t.Helper()
	for _, s := range syms {
		if s.Name == name && s.Kind == kind {
			return
		}
	}
	t.Errorf("expected symbol %q (%s), got %+v", name, kind, syms)
}

func assertHasFinding(t *testing.T, findings []model.Finding, ruleID string) {
	t.Helper()
	for _, f := range findings {
		if f.RuleID == ruleID {
			return
		}
	}
	t.Errorf("expected finding %q, got %+v", ruleID, findings)
}
