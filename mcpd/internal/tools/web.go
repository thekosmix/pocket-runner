package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"pocket-runner/mcpd/internal/config"
)

const (
	DefaultMaxSearchResults  = 5
	DefaultMaxFetchChars     = 8000
	MaxSearchSnippetChars    = 600
	MaxSearchTotalChars      = 3500
	MaxFetchBodyBytes        = 2 * 1024 * 1024 // 2MB cap on raw download
	CompliantUserAgent       = "PocketRunner/1.2 (Android Local MCP Client; +https://github.com/pocket-runner)"
)

var (
	reStyle       = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reScript      = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reNoScript    = regexp.MustCompile(`(?is)<noscript[^>]*>.*?</noscript>`)
	reTags        = regexp.MustCompile(`<[^>]+>`)
	reSpaces      = regexp.MustCompile(`\s+`)
	reMdEscapes   = regexp.MustCompile(`\\([\[\]_*#])`)
	reDDGSnippet  = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>`)
	reDDGTitleURL = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]*)"[^>]*>(.*?)</a>`)
)

type WebClient struct {
	SearchBaseURL     string // Override DDG HTML URL in tests
	WikipediaBaseURL  string // Override Wikipedia API URL in tests
	DDGInstantBaseURL string // Override DDG Instant Answer API URL in tests
	BraveBaseURL      string // Override Brave Search API URL in tests
	TavilyBaseURL     string // Override Tavily Search API URL in tests
	TavilyExtractURL  string // Override Tavily Extract API URL in tests
	SerperBaseURL     string // Override Serper.dev API URL in tests
	AllowPrivate      bool   // Must remain false in production; only for local httptest unit tests
	HTTPClient        *http.Client
	SearchConfigFn    func() config.SearchConfig
}

func NewWebClient(cfg *config.Config) *WebClient {
	wc := &WebClient{
		SearchBaseURL:     "https://html.duckduckgo.com/html/",
		WikipediaBaseURL:  "https://en.wikipedia.org/w/api.php",
		DDGInstantBaseURL: "https://api.duckduckgo.com/",
		BraveBaseURL:      "https://api.search.brave.com/res/v1/web/search",
		TavilyBaseURL:     "https://api.tavily.com/search",
		TavilyExtractURL:  "https://api.tavily.com/extract",
		SerperBaseURL:     "https://google.serper.dev/search",
		AllowPrivate:      false,
	}
	if cfg != nil {
		wc.SearchConfigFn = cfg.GetSearchConfig
	}
	return wc
}

func (wc *WebClient) searchConfig() config.SearchConfig {
	if wc.SearchConfigFn != nil {
		return wc.SearchConfigFn()
	}
	return config.SearchConfig{Provider: "auto"}
}

func (wc *WebClient) client(timeout time.Duration) *http.Client {
	if wc.HTTPClient != nil {
		return wc.HTTPClient
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !wc.AllowPrivate {
				if err := validateDialAddress(ctx, addr); err != nil {
					return nil, err
				}
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return errors.New("stopped after 6 redirects")
			}
			if !wc.AllowPrivate {
				if err := ValidatePublicURL(req.URL.String()); err != nil {
					return fmt.Errorf("redirect blocked: %w", err)
				}
			}
			return nil
		},
	}
}

// ValidatePublicURL rejects non-http(s) schemes and obvious local/private hostnames or IPs.
func ValidatePublicURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("blocked scheme %q: only http and https are allowed", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("missing hostname")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("blocked private/local host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateOrSpecialIP(ip) {
			return fmt.Errorf("blocked private/local IP %s", ip.String())
		}
	}
	return nil
}

func validateDialAddress(ctx context.Context, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid dial address %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateOrSpecialIP(ip) {
			return fmt.Errorf("ssrf guard blocked IP %s", ip.String())
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("no DNS records for %s", host)
	}
	for _, ipAddr := range ips {
		if isPrivateOrSpecialIP(ipAddr.IP) {
			return fmt.Errorf("ssrf guard blocked resolved private IP %s for host %s", ipAddr.IP.String(), host)
		}
	}
	return nil
}

func isPrivateOrSpecialIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		if ip4[0] == 0 {
			return true
		}
	}
	return false
}

// Search queries the configured search provider (brave, tavily, searxng, or auto fallback).
func (wc *WebClient) Search(ctx context.Context, query string, maxResults int) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", errors.New("query is required")
	}
	if maxResults <= 0 || maxResults > 10 {
		maxResults = DefaultMaxSearchResults
	}

	sc := wc.searchConfig()
	switch sc.Provider {
	case "brave":
		if sc.APIKey == "" {
			return "", errors.New("brave search selected but api_key is not configured")
		}
		return wc.searchBrave(ctx, query, maxResults, sc.APIKey)
	case "tavily":
		if sc.APIKey == "" {
			return "", errors.New("tavily search selected but api_key is not configured")
		}
		return wc.searchTavily(ctx, query, maxResults, sc.APIKey)
	case "serper":
		if sc.APIKey == "" {
			return "", errors.New("serper search selected but api_key is not configured")
		}
		return wc.searchSerper(ctx, query, maxResults, sc.APIKey)
	case "searxng":
		if sc.SearxngURL == "" {
			return "", errors.New("searxng search selected but searxng_url is not configured")
		}
		return wc.searchSearXNG(ctx, query, maxResults, sc.SearxngURL)
	default:
		// Auto mode: try DuckDuckGo HTML first; if challenged (HTTP 202/anomaly) or empty,
		// fall back cleanly to DuckDuckGo Instant Answer API + Wikipedia Search API.
		if res, ok := wc.searchDDGHTML(ctx, query, maxResults); ok {
			return res, nil
		}
		var sections []string
		if ddgAns, ok := wc.searchDDGInstant(ctx, query, maxResults); ok {
			sections = append(sections, ddgAns)
		}
		if wikiRes, ok := wc.searchWikipedia(ctx, query, maxResults); ok {
			sections = append(sections, wikiRes)
		}
		if len(sections) > 0 {
			return strings.Join(sections, "\n\n"), nil
		}
		return "No web search results found (DuckDuckGo HTML rate-limited/challenged this IP; configure SearXNG, Brave Search, or Tavily in Pocket Runner settings for full web search).", nil
	}
}

func (wc *WebClient) searchDDGHTML(ctx context.Context, query string, maxResults int) (string, bool) {
	base := wc.SearchBaseURL
	if base == "" {
		base = "https://html.duckduckgo.com/html/"
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	searchURL := base + sep + "q=" + url.QueryEscape(query)

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, searchURL, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := wc.client(8 * time.Second).Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()

	// HTTP 202 is DuckDuckGo's anti-bot anomaly challenge; do not try to scrape it
	if resp.StatusCode != http.StatusOK {
		return "", false
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxFetchBodyBytes))
	if err != nil {
		return "", false
	}
	rawHTML := string(body)
	if strings.Contains(rawHTML, "anomaly-modal") || strings.Contains(rawHTML, "challenge-form") {
		return "", false
	}

	titles := reDDGTitleURL.FindAllStringSubmatch(rawHTML, maxResults)
	snippets := reDDGSnippet.FindAllStringSubmatch(rawHTML, maxResults)

	var lines []string
	count := len(snippets)
	if len(titles) > count {
		count = len(titles)
	}
	if count > maxResults {
		count = maxResults
	}
	for i := 0; i < count; i++ {
		var parts []string
		if i < len(titles) {
			title := cleanHTML(titles[i][2])
			href := html.UnescapeString(strings.TrimSpace(titles[i][1]))
			if title != "" && href != "" {
				parts = append(parts, fmt.Sprintf("%d. %s (%s)", i+1, title, href))
			} else if title != "" {
				parts = append(parts, fmt.Sprintf("%d. %s", i+1, title))
			}
		}
		if i < len(snippets) {
			snip := cleanHTML(snippets[i][1])
			if snip != "" {
				parts = append(parts, snip)
			}
		}
		if len(parts) > 0 {
			lines = append(lines, strings.Join(parts, "\n"))
		}
	}
	if len(lines) == 0 {
		return "", false
	}
	return strings.Join(lines, "\n\n"), true
}

func (wc *WebClient) searchDDGInstant(ctx context.Context, query string, maxResults int) (string, bool) {
	base := wc.DDGInstantBaseURL
	if base == "" {
		base = "https://api.duckduckgo.com/"
	}
	u := fmt.Sprintf("%s?q=%s&format=json&no_html=1&skip_disambig=1", strings.TrimRight(base, "/"), url.QueryEscape(query))

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", CompliantUserAgent)

	resp, err := wc.client(8 * time.Second).Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return "", false
	}
	defer resp.Body.Close()

	var payload struct {
		Heading       string `json:"Heading"`
		AbstractText  string `json:"AbstractText"`
		AbstractURL   string `json:"AbstractURL"`
		RelatedTopics []struct {
			Text     string `json:"Text"`
			FirstURL string `json:"FirstURL"`
		} `json:"RelatedTopics"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return "", false
	}

	var out []string
	if payload.AbstractText != "" {
		header := payload.Heading
		if payload.AbstractURL != "" {
			header = fmt.Sprintf("%s (%s)", payload.Heading, payload.AbstractURL)
		}
		out = append(out, fmt.Sprintf("[Instant Answer] %s\n%s", header, payload.AbstractText))
	}
	added := 0
	for _, rt := range payload.RelatedTopics {
		if rt.Text == "" || added >= maxResults {
			continue
		}
		if rt.FirstURL != "" {
			out = append(out, fmt.Sprintf("- %s (%s)", rt.Text, rt.FirstURL))
		} else {
			out = append(out, "- "+rt.Text)
		}
		added++
	}
	if len(out) == 0 {
		return "", false
	}
	return strings.Join(out, "\n"), true
}

func (wc *WebClient) searchWikipedia(ctx context.Context, query string, maxResults int) (string, bool) {
	base := wc.WikipediaBaseURL
	if base == "" {
		base = "https://en.wikipedia.org/w/api.php"
	}
	u := fmt.Sprintf("%s?action=query&list=search&srsearch=%s&srlimit=%d&format=json&utf8=1", base, url.QueryEscape(query), maxResults)

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := wc.client(10 * time.Second).Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return "", false
	}
	defer resp.Body.Close()

	var payload struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return "", false
	}
	if len(payload.Query.Search) == 0 {
		return "", false
	}

	var lines []string
	for i, item := range payload.Query.Search {
		pageURL := "https://en.wikipedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(item.Title, " ", "_"))
		snip := cleanHTML(item.Snippet)
		lines = append(lines, fmt.Sprintf("%d. %s (%s)\n%s", i+1, item.Title, pageURL, snip))
	}
	return "[Wikipedia Search]\n" + strings.Join(lines, "\n\n"), true
}

func (wc *WebClient) searchBrave(ctx context.Context, query string, maxResults int, apiKey string) (string, error) {
	base := wc.BraveBaseURL
	if base == "" {
		base = "https://api.search.brave.com/res/v1/web/search"
	}
	u := fmt.Sprintf("%s?q=%s&count=%d", base, url.QueryEscape(query), maxResults)

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", apiKey)

	resp, err := wc.client(12 * time.Second).Do(req)
	if err != nil {
		return "", fmt.Errorf("brave search request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("brave search HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("brave search decode failed: %w", err)
	}
	if len(payload.Web.Results) == 0 {
		return "No Brave search results found.", nil
	}
	var lines []string
	for i, r := range payload.Web.Results {
		if i >= maxResults {
			break
		}
		lines = append(lines, fmt.Sprintf("%d. %s (%s)\n%s", i+1, cleanHTML(r.Title), r.URL, cleanSearchSnippet(r.Description, MaxSearchSnippetChars)))
	}
	return capSearchOutput(strings.Join(lines, "\n\n")), nil
}

func (wc *WebClient) searchTavily(ctx context.Context, query string, maxResults int, apiKey string) (string, error) {
	base := wc.TavilyBaseURL
	if base == "" {
		base = "https://api.tavily.com/search"
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"api_key":        apiKey,
		"query":          query,
		"search_depth":   "advanced",
		"include_answer": true,
		"max_results":    maxResults,
	})

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := wc.client(15 * time.Second).Do(req)
	if err != nil {
		return "", fmt.Errorf("tavily search request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tavily search HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Answer  string `json:"answer"`
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("tavily decode failed: %w", err)
	}

	var sections []string
	if ans := cleanSearchSnippet(payload.Answer, 900); ans != "" {
		sections = append(sections, "[Summary]\n"+ans)
	}
	for i, r := range payload.Results {
		if i >= maxResults {
			break
		}
		snippet := cleanSearchSnippet(r.Content, MaxSearchSnippetChars)
		sections = append(sections, fmt.Sprintf("%d. %s (%s)\n%s", i+1, cleanHTML(r.Title), r.URL, snippet))
	}
	if len(sections) == 0 {
		return "No Tavily search results found.", nil
	}
	return capSearchOutput(strings.Join(sections, "\n\n")), nil
}

func (wc *WebClient) extractTavily(ctx context.Context, rawURL, apiKey string, maxChars int) (string, error) {
	base := wc.TavilyExtractURL
	if base == "" {
		base = "https://api.tavily.com/extract"
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"api_key": apiKey,
		"urls":    []string{rawURL},
	})

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := wc.client(15 * time.Second).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tavily extract HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Results []struct {
			URL        string `json:"url"`
			RawContent string `json:"raw_content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return "", err
	}
	if len(payload.Results) == 0 || strings.TrimSpace(payload.Results[0].RawContent) == "" {
		return "", errors.New("tavily extract returned empty content")
	}
	text := strings.TrimSpace(payload.Results[0].RawContent)
	if len(text) > maxChars {
		text = text[:maxChars] + "... [Truncated]"
	}
	return text, nil
}

func (wc *WebClient) searchSerper(ctx context.Context, query string, maxResults int, apiKey string) (string, error) {
	base := wc.SerperBaseURL
	if base == "" {
		base = "https://google.serper.dev/search"
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"q":   query,
		"num": maxResults,
	})

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-KEY", apiKey)

	resp, err := wc.client(12 * time.Second).Do(req)
	if err != nil {
		return "", fmt.Errorf("serper search request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("serper search HTTP %d", resp.StatusCode)
	}

	var payload struct {
		AnswerBox struct {
			Title   string `json:"title"`
			Answer  string `json:"answer"`
			Snippet string `json:"snippet"`
		} `json:"answerBox"`
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("serper decode failed: %w", err)
	}

	var sections []string
	if payload.AnswerBox.Answer != "" || payload.AnswerBox.Snippet != "" {
		ans := payload.AnswerBox.Answer
		if ans == "" {
			ans = payload.AnswerBox.Snippet
		}
		if payload.AnswerBox.Title != "" {
			sections = append(sections, fmt.Sprintf("[Answer] %s: %s", payload.AnswerBox.Title, ans))
		} else {
			sections = append(sections, "[Answer] "+ans)
		}
	}
	for i, r := range payload.Organic {
		if i >= maxResults {
			break
		}
		sections = append(sections, fmt.Sprintf("%d. %s (%s)\n%s", i+1, cleanHTML(r.Title), r.Link, cleanSearchSnippet(r.Snippet, MaxSearchSnippetChars)))
	}
	if len(sections) == 0 {
		return "No Serper search results found.", nil
	}
	return capSearchOutput(strings.Join(sections, "\n\n")), nil
}

func (wc *WebClient) searchSearXNG(ctx context.Context, query string, maxResults int, searxURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(searxURL), "/")
	if !strings.HasSuffix(base, "/search") {
		base += "/search"
	}
	u := fmt.Sprintf("%s?q=%s&format=json", base, url.QueryEscape(query))

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	// Note: SearXNG may be self-hosted on LAN, so use a direct client for explicitly configured SearXNG
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Accept", "application/json")

	c := wc.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 12 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("searxng request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("searxng HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("searxng decode failed: %w", err)
	}
	if len(payload.Results) == 0 {
		return "No SearXNG search results found.", nil
	}
	var lines []string
	for i, r := range payload.Results {
		if i >= maxResults {
			break
		}
		lines = append(lines, fmt.Sprintf("%d. %s (%s)\n%s", i+1, cleanHTML(r.Title), r.URL, cleanSearchSnippet(r.Content, MaxSearchSnippetChars)))
	}
	return capSearchOutput(strings.Join(lines, "\n\n")), nil
}

// FetchURLContent downloads a public web page (SSRF-guarded) and extracts clean readable plain text.
func (wc *WebClient) FetchURLContent(ctx context.Context, rawURL string, maxChars int) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", errors.New("url is required")
	}
	if !wc.AllowPrivate {
		if err := ValidatePublicURL(rawURL); err != nil {
			return "", err
		}
	}
	if maxChars <= 0 || maxChars > 32000 {
		maxChars = DefaultMaxFetchChars
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", CompliantUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.5")

	resp, err := wc.client(15 * time.Second).Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		// If Tavily is configured, fall back to Tavily's official Extract API (URL already passed SSRF guard above)
		if sc := wc.searchConfig(); sc.Provider == "tavily" && sc.APIKey != "" {
			if extracted, err := wc.extractTavily(ctx, rawURL, sc.APIKey, maxChars); err == nil {
				return extracted, nil
			}
		}
		return "", fmt.Errorf("upstream HTTP 403 (site blocks automated HTTP requests)")
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("upstream HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxFetchBodyBytes))
	if err != nil {
		return "", fmt.Errorf("failed reading response body: %w", err)
	}

	cleaned := cleanHTML(string(body))
	if len(cleaned) > maxChars {
		cleaned = cleaned[:maxChars] + "... [Truncated]"
	}
	if cleaned == "" {
		return "Failed to extract readable text from target webpage.", nil
	}
	return cleaned, nil
}

func cleanHTML(raw string) string {
	s := reStyle.ReplaceAllString(raw, " ")
	s = reScript.ReplaceAllString(s, " ")
	s = reNoScript.ReplaceAllString(s, " ")
	s = reTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = reSpaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func cleanSearchSnippet(raw string, maxChars int) string {
	s := cleanHTML(raw)
	s = reMdEscapes.ReplaceAllString(s, "$1")
	s = strings.TrimSpace(s)
	if maxChars > 0 && len(s) > maxChars {
		// Trim cleanly at a word boundary when possible
		cut := s[:maxChars]
		if idx := strings.LastIndexAny(cut, " \t\n"); idx > maxChars-80 && idx > 0 {
			cut = cut[:idx]
		}
		s = strings.TrimSpace(cut) + "..."
	}
	return s
}

func capSearchOutput(s string) string {
	if len(s) <= MaxSearchTotalChars {
		return s
	}
	cut := s[:MaxSearchTotalChars]
	if idx := strings.LastIndex(cut, "\n"); idx > MaxSearchTotalChars-250 && idx > 0 {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut) + "\n... [Truncated]"
}
