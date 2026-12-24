package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pocket-runner/mcpd/internal/config"
)

func TestValidatePublicURLBlocksSSRF(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:8090/health",
		"http://localhost:8080/",
		"http://sub.localhost/foo",
		"http://192.168.1.1/admin",
		"http://10.0.0.5/secret",
		"http://172.16.0.1/internal",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/",
		"http://[::1]:8090/",
		"http://0.0.0.0:8090/",
		"http://printer.local/",
		"file:///etc/passwd",
		"ftp://example.com/file",
		"javascript:alert(1)",
	}
	for _, raw := range blocked {
		if err := ValidatePublicURL(raw); err == nil {
			t.Errorf("SECURITY VIOLATION: expected ValidatePublicURL(%q) to fail, got nil", raw)
		}
	}

	allowed := []string{
		"https://example.com/docs",
		"http://93.184.216.34/",
		"https://go.dev/doc/",
	}
	for _, raw := range allowed {
		if err := ValidatePublicURL(raw); err != nil {
			t.Errorf("expected ValidatePublicURL(%q) to succeed, got %v", raw, err)
		}
	}
}

func TestFetchURLContentBlocksLocalhostEvenAtDial(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret internal data"))
	}))
	defer ts.Close()

	wc := NewWebClient(nil) // AllowPrivate == false
	if _, err := wc.FetchURLContent(context.Background(), ts.URL, 4000); err == nil {
		t.Fatalf("SECURITY VIOLATION: expected FetchURLContent(%q) to be blocked by SSRF guard", ts.URL)
	}
}

func TestSearchDDGHTMLParsing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "" {
			http.Error(w, "missing query", 400)
			return
		}
		_, _ = w.Write([]byte(`
			<html><body>
				<a class="result__a" href="https://go.dev">The <b>Go</b> Programming Language</a>
				<a class="result__snippet">Go is an open source programming language &amp; runtime.</a>
				<a class="result__a" href="https://wazero.io">wazero</a>
				<a class="result__snippet">Zero dependency WebAssembly runtime for Go.</a>
			</body></html>
		`))
	}))
	defer ts.Close()

	wc := &WebClient{
		SearchBaseURL: ts.URL,
		AllowPrivate:  true,
	}
	res, err := wc.Search(context.Background(), "golang wazero", 5)
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if !strings.Contains(res, "The Go Programming Language (https://go.dev)") {
		t.Fatalf("missing parsed title/url: %q", res)
	}
	if !strings.Contains(res, "programming language & runtime.") {
		t.Fatalf("missing unescaped snippet: %q", res)
	}
}

func TestSearchAutoFallsBackWhenDDGChallenged(t *testing.T) {
	ddgChallenged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted) // 202 anti-bot challenge
		_, _ = w.Write([]byte(`<div class="anomaly-modal">challenge</div>`))
	}))
	defer ddgChallenged.Close()

	ddgInstant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Heading":      "Kadane's algorithm",
			"AbstractText": "Finds maximum subarray sum in O(n) time.",
			"AbstractURL":  "https://en.wikipedia.org/wiki/Maximum_subarray_problem",
		})
	}))
	defer ddgInstant.Close()

	wikiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "PocketRunner/") {
			http.Error(w, "bad user agent", 429)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query": map[string]any{
				"search": []map[string]string{
					{
						"title":   "Maximum subarray problem",
						"snippet": "In computer science, the <span>maximum sum subarray</span> problem...",
					},
				},
			},
		})
	}))
	defer wikiSrv.Close()

	wc := &WebClient{
		SearchBaseURL:     ddgChallenged.URL,
		DDGInstantBaseURL: ddgInstant.URL,
		WikipediaBaseURL:  wikiSrv.URL,
		AllowPrivate:      true,
	}
	res, err := wc.Search(context.Background(), "maximum subarray problem", 3)
	if err != nil {
		t.Fatalf("auto fallback search error: %v", err)
	}
	if !strings.Contains(res, "[Instant Answer]") || !strings.Contains(res, "Kadane's algorithm") {
		t.Fatalf("expected Instant Answer fallback in result: %q", res)
	}
	if !strings.Contains(res, "[Wikipedia Search]") || !strings.Contains(res, "https://en.wikipedia.org/wiki/Maximum_subarray_problem") {
		t.Fatalf("expected Wikipedia fallback in result: %q", res)
	}
}

func TestSearchBraveTavilySearXNG(t *testing.T) {
	braveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") != "brave-key-123" {
			http.Error(w, "unauthorized", 401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"web": map[string]any{
				"results": []map[string]string{
					{"title": "SPOJ MAXSUMSQ", "url": "https://www.spoj.com/problems/MAXSUMSQ/", "description": "Maximum Sum Sequences problem."},
				},
			},
		})
	}))
	defer braveSrv.Close()

	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["api_key"] != "tavily-key-456" || body["include_answer"] != true {
			http.Error(w, "bad tavily payload", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answer": "Find the max subarray sum and number of contiguous subarrays achieving it.",
			"results": []map[string]string{
				{"title": "Tavily MAXSUMSQ", "url": "https://example.org/maxsumsq", "content": "Count max sum subarrays."},
			},
		})
	}))
	defer tavilySrv.Close()

	serperSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "serper-key-789" {
			http.Error(w, "unauthorized", 401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answerBox": map[string]string{
				"title":  "SPOJ MAXSUMSQ",
				"answer": "Maximum Sum Sequences",
			},
			"organic": []map[string]string{
				{"title": "MAXSUMSQ - SPOJ", "link": "https://www.spoj.com/problems/MAXSUMSQ/", "snippet": "Given an array A, find max sum and count."},
			},
		})
	}))
	defer serperSrv.Close()

	searxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]string{
				{"title": "SearXNG MAXSUMSQ", "url": "https://example.net/maxsumsq", "content": "Prefix sum O(N) trick."},
			},
		})
	}))
	defer searxSrv.Close()

	// Brave
	wcBrave := &WebClient{
		BraveBaseURL:   braveSrv.URL,
		AllowPrivate:   true,
		SearchConfigFn: func() config.SearchConfig { return config.SearchConfig{Provider: "brave", APIKey: "brave-key-123"} },
	}
	resB, err := wcBrave.Search(context.Background(), "MAXSUMSQ", 3)
	if err != nil || !strings.Contains(resB, "SPOJ MAXSUMSQ") {
		t.Fatalf("Brave search failed: err=%v res=%q", err, resB)
	}

	// Tavily (with include_answer summary)
	wcTavily := &WebClient{
		TavilyBaseURL:  tavilySrv.URL,
		AllowPrivate:   true,
		SearchConfigFn: func() config.SearchConfig { return config.SearchConfig{Provider: "tavily", APIKey: "tavily-key-456"} },
	}
	resT, err := wcTavily.Search(context.Background(), "MAXSUMSQ", 3)
	if err != nil || !strings.Contains(resT, "[Summary]") || !strings.Contains(resT, "Tavily MAXSUMSQ") {
		t.Fatalf("Tavily search failed: err=%v res=%q", err, resT)
	}

	// Serper.dev
	wcSerper := &WebClient{
		SerperBaseURL:  serperSrv.URL,
		AllowPrivate:   true,
		SearchConfigFn: func() config.SearchConfig { return config.SearchConfig{Provider: "serper", APIKey: "serper-key-789"} },
	}
	resSp, err := wcSerper.Search(context.Background(), "MAXSUMSQ", 3)
	if err != nil || !strings.Contains(resSp, "[Answer]") || !strings.Contains(resSp, "MAXSUMSQ - SPOJ") {
		t.Fatalf("Serper search failed: err=%v res=%q", err, resSp)
	}

	// SearXNG
	wcSearx := &WebClient{
		AllowPrivate:   true,
		SearchConfigFn: func() config.SearchConfig { return config.SearchConfig{Provider: "searxng", SearxngURL: searxSrv.URL} },
	}
	resS, err := wcSearx.Search(context.Background(), "MAXSUMSQ", 3)
	if err != nil || !strings.Contains(resS, "SearXNG MAXSUMSQ") {
		t.Fatalf("SearXNG search failed: err=%v res=%q", err, resS)
	}
}

func TestFetchURLContentStripsHTMLTruncatesAndUsesCompliantUA(t *testing.T) {
	var gotUA string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`
			<html>
				<head>
					<style>body { color: red; }</style>
					<script>console.log("hidden")</script>
				</head>
				<body>
					<h1>Pocket Runner</h1>
					<p>Hello &amp; welcome to sandboxed execution.</p>
				</body>
			</html>
		`))
	}))
	defer ts.Close()

	wc := &WebClient{AllowPrivate: true}
	text, err := wc.FetchURLContent(context.Background(), ts.URL, 40)
	if err != nil {
		t.Fatalf("FetchURLContent error: %v", err)
	}
	if !strings.HasPrefix(gotUA, "PocketRunner/") {
		t.Fatalf("expected compliant PocketRunner UA, got %q", gotUA)
	}
	if strings.Contains(text, "console.log") || strings.Contains(text, "color: red") {
		t.Fatalf("script/style leaked into cleaned text: %q", text)
	}
	if !strings.Contains(text, "Pocket Runner") || !strings.Contains(text, "[Truncated]") {
		t.Fatalf("unexpected cleaned/truncated text: %q", text)
	}
}

func TestFetchURLContentFallsBackToTavilyExtractOn403(t *testing.T) {
	blockedOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "cloudflare 403", http.StatusForbidden)
	}))
	defer blockedOrigin.Close()

	extractSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["api_key"] != "tavily-key-456" {
			http.Error(w, "unauthorized", 401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]string{
				{"url": blockedOrigin.URL, "raw_content": "SPOJ MAXSUMSQ: Given an array A of N integers..."},
			},
		})
	}))
	defer extractSrv.Close()

	wc := &WebClient{
		TavilyExtractURL: extractSrv.URL,
		AllowPrivate:     true,
		SearchConfigFn:   func() config.SearchConfig { return config.SearchConfig{Provider: "tavily", APIKey: "tavily-key-456"} },
	}
	text, err := wc.FetchURLContent(context.Background(), blockedOrigin.URL, 500)
	if err != nil {
		t.Fatalf("expected Tavily extract fallback to succeed, got %v", err)
	}
	if !strings.Contains(text, "SPOJ MAXSUMSQ") {
		t.Fatalf("unexpected extracted content: %q", text)
	}
}

func TestSearchTavilyCleansHTMLAndCapsLength(t *testing.T) {
	longNoisy := "Alpha <sub>jt</sub> = <sub>i</sub> " + strings.Repeat("word ", 400)
	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answer": "Summary with <b>tags</b> and \\_escaped\\_ text.",
			"results": []map[string]string{
				{"title": "Result 1", "url": "https://example.org/1", "content": longNoisy},
			},
		})
	}))
	defer tavilySrv.Close()

	wc := &WebClient{
		TavilyBaseURL:  tavilySrv.URL,
		AllowPrivate:   true,
		SearchConfigFn: func() config.SearchConfig { return config.SearchConfig{Provider: "tavily", APIKey: "k"} },
	}
	res, err := wc.Search(context.Background(), "MAXSUMSQ", 3)
	if err != nil {
		t.Fatalf("Tavily search error: %v", err)
	}
	if strings.Contains(res, "<sub>") || strings.Contains(res, "<b>") {
		t.Fatalf("expected HTML tags to be stripped from Tavily output, got: %q", res)
	}
	if len(res) > MaxSearchTotalChars+64 {
		t.Fatalf("expected Tavily output to be capped, got %d chars", len(res))
	}
}
