package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"pocket-runner/mcpd/internal/config"
	"pocket-runner/mcpd/internal/logbus"
	"pocket-runner/mcpd/internal/runner"
	"pocket-runner/mcpd/internal/tools"
)

type CodeCompilerInput struct {
	Language  string `json:"language" jsonschema:"The programming language to execute (prefer py or js for general algorithms; supported: py, js, go, c, sql, jq, php, ruby)"`
	Code      string `json:"code" jsonschema:"The complete, runnable source code (or SQL/jq query) to compile and execute inside the sandbox (use proper indentation and \\n newlines)"`
	Input     string `json:"input,omitempty" jsonschema:"Optional stdin input to pass to the program (e.g. JSON input for jq, or test data for code)"`
	Stdin     string `json:"stdin,omitempty" jsonschema:"Alias for input: optional stdin text to pass to the program"`
	TimeoutMs int    `json:"timeout_ms,omitempty" jsonschema:"Optional execution timeout in milliseconds (max 15000)"`
}

type CodeCompilerOutput struct {
	Output     string `json:"output" jsonschema:"Combined stdout/stderr output or error messages"`
	ExitCode   int    `json:"exit_code" jsonschema:"Process exit code (0 on success)"`
	DurationMs int64  `json:"duration_ms" jsonschema:"Execution duration in milliseconds"`
	TimedOut   bool   `json:"timed_out" jsonschema:"Whether execution was terminated due to timeout"`
}

type RunWasmInput struct {
	WasmBase64 string   `json:"wasm_base64" jsonschema:"Base64-encoded WASI Preview 1 .wasm binary"`
	Input      string   `json:"input,omitempty" jsonschema:"Optional stdin input to pass to the WASM module"`
	Args       []string `json:"args,omitempty" jsonschema:"Optional CLI arguments passed to the WASM module"`
	TimeoutMs  int      `json:"timeout_ms,omitempty" jsonschema:"Optional execution timeout in milliseconds (max 15000)"`
}

type SearchInput struct {
	Query      string `json:"query" jsonschema:"The search keywords or terms requested"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Maximum number of search results to return (default 5, max 10)"`
}

type SearchOutput struct {
	Results string `json:"results" jsonschema:"The raw text snippets extracted from the web"`
}

type FetchURLInput struct {
	URL      string `json:"url" jsonschema:"The public http/https web page URL link to read and parse into clean text"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"Maximum characters to return (default 8000, max 32000)"`
}

type FetchURLOutput struct {
	Content string `json:"content" jsonschema:"The clean readable plain text from the webpage body"`
}

func NewHandler(cfg *config.Config, sup *runner.Supervisor, web *tools.WebClient, bus *logbus.Bus) http.Handler {
	if web == nil {
		web = tools.NewWebClient(cfg)
	}
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return buildServer(cfg, sup, web, bus)
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})
}

func buildServer(cfg *config.Config, sup *runner.Supervisor, web *tools.WebClient, bus *logbus.Bus) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "pocket-runner",
		Version: "1.1.0",
	}, nil)

	toggles := cfg.GetTools()
	langs := sup.AvailableLanguages()

	if toggles.CodeCompiler {
		desc := fmt.Sprintf(
			"Runs code in an isolated on-device sandbox (no network, no local file access, strict timeout) and returns stdout/stderr. Installed languages: %s. Prefer py (Python 3) or js (JavaScript) for general coding/algorithms unless the user requests another language. Notes: c uses PicoC (C89 only: fixed-size arrays or malloc, no VLAs like int a[n], no 'long long'); go uses pure stdlib; sql runs in-memory SQLite; jq takes filter in code and JSON in input. If execution fails, read the error line and Hint/Did-you-mean, fix it, and re-run until exit_code is 0.",
			strings.Join(langs, ", "),
		)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "code_compiler",
			Description: desc,
		}, func(ctx context.Context, req *mcp.CallToolRequest, in CodeCompilerInput) (*mcp.CallToolResult, CodeCompilerOutput, error) {
			if bus != nil {
				bus.Publish(logbus.Event{Kind: "mcp", Language: runner.NormalizeLanguage(in.Language), Message: fmt.Sprintf("MCP call: code_compiler (%s)", in.Language)})
			}
			stdinText := in.Input
			if stdinText == "" {
				stdinText = in.Stdin
			}
			res := sup.Execute(ctx, runner.ExecRequest{
				Language:  in.Language,
				Code:      in.Code,
				Stdin:     stdinText,
				TimeoutMs: in.TimeoutMs,
			})
			out := CodeCompilerOutput{
				Output:     res.Output,
				ExitCode:   res.ExitCode,
				DurationMs: res.DurationMs,
				TimedOut:   res.TimedOut,
			}
			text := res.Output
			if text == "" {
				text = fmt.Sprintf("(no output, exit_code=%d)", res.ExitCode)
			}
			return &mcp.CallToolResult{
				IsError: res.ExitCode != 0,
				Content: []mcp.Content{&mcp.TextContent{Text: text}},
			}, out, nil
		})
	}

	if toggles.RunWasm {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "run_wasm",
			Description: "Executes a base64-encoded WASI Preview 1 (.wasm) binary in an isolated sandbox (no network, no host filesystem, strict memory and timeout caps).",
		}, func(ctx context.Context, req *mcp.CallToolRequest, in RunWasmInput) (*mcp.CallToolResult, CodeCompilerOutput, error) {
			if bus != nil {
				bus.Publish(logbus.Event{Kind: "mcp", Language: "wasm", Message: "MCP call: run_wasm"})
			}
			res := sup.Execute(ctx, runner.ExecRequest{
				Language:   "wasm",
				WasmBase64: in.WasmBase64,
				Stdin:      in.Input,
				Args:       in.Args,
				TimeoutMs:  in.TimeoutMs,
			})
			out := CodeCompilerOutput{
				Output:     res.Output,
				ExitCode:   res.ExitCode,
				DurationMs: res.DurationMs,
				TimedOut:   res.TimedOut,
			}
			text := res.Output
			if text == "" {
				text = fmt.Sprintf("(no output, exit_code=%d)", res.ExitCode)
			}
			return &mcp.CallToolResult{
				IsError: res.ExitCode != 0,
				Content: []mcp.Content{&mcp.TextContent{Text: text}},
			}, out, nil
		})
	}

	if toggles.Search {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "search",
			Description: "Searches the web using the configured search provider (Tavily, Serper, Brave, SearXNG, or DuckDuckGo/Wikipedia fallback) and returns clean concise text summaries and URLs.",
		}, func(ctx context.Context, req *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
			if bus != nil {
				bus.Publish(logbus.Event{Kind: "mcp", Message: fmt.Sprintf("MCP call: search (%q)", in.Query)})
			}
			results, err := web.Search(ctx, in.Query, in.MaxResults)
			if err != nil {
				msg := fmt.Sprintf("search error: %v", err)
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: msg}},
				}, SearchOutput{Results: msg}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: results}},
			}, SearchOutput{Results: results}, nil
		})
	}

	if toggles.FetchURLContent {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "fetch_url_content",
			Description: "Downloads a public web page (SSRF-protected: blocks localhost/private LAN IPs) and strips scripts, styles, and HTML tags to extract clean readable plain text.",
		}, func(ctx context.Context, req *mcp.CallToolRequest, in FetchURLInput) (*mcp.CallToolResult, FetchURLOutput, error) {
			if bus != nil {
				bus.Publish(logbus.Event{Kind: "mcp", Message: fmt.Sprintf("MCP call: fetch_url_content (%s)", in.URL)})
			}
			content, err := web.FetchURLContent(ctx, in.URL, in.MaxChars)
			if err != nil {
				msg := fmt.Sprintf("fetch_url_content error: %v", err)
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: msg}},
				}, FetchURLOutput{Content: msg}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: content}},
			}, FetchURLOutput{Content: content}, nil
		})
	}

	return s
}
