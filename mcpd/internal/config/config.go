package config

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ToolToggles struct {
	CodeCompiler    bool `json:"code_compiler"`
	RunWasm         bool `json:"run_wasm"`
	Search          bool `json:"search"`
	FetchURLContent bool `json:"fetch_url_content"`
}

type SearchConfig struct {
	Provider   string `json:"provider"`              // "auto", "searxng", "brave", "tavily", "serper"
	SearxngURL string `json:"searxng_url,omitempty"` // e.g. "https://searx.example.com"
	APIKey     string `json:"api_key,omitempty"`     // Brave, Tavily, or Serper API key
}

type Config struct {
	Host             string
	Port             int
	DataDir          string
	Token            string
	AuthEnabled      bool
	RequireLoopAuth  bool
	MaxConcurrency   int
	DefaultTimeoutMs int
	MaxTimeoutMs     int
	MaxMemMB         int
	MaxOutputBytes   int
	DNSServer        string

	mu     sync.RWMutex
	tools  ToolToggles
	search SearchConfig
}

func Default() *Config {
	return &Config{
		Host:             "0.0.0.0",
		Port:             8090,
		AuthEnabled:      true,
		MaxConcurrency:   2,
		DefaultTimeoutMs: 8000,
		MaxTimeoutMs:     15000,
		MaxMemMB:         128,
		MaxOutputBytes:   32 * 1024,
		tools: ToolToggles{
			CodeCompiler:    true,
			RunWasm:         false,
			Search:          true,
			FetchURLContent: true,
		},
		search: SearchConfig{
			Provider: "auto",
		},
	}
}

func (c *Config) GetSearchConfig() SearchConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sc := c.search
	if sc.Provider == "" {
		sc.Provider = "auto"
	}
	return sc
}

func (c *Config) SetSearchConfig(sc SearchConfig) error {
	p := strings.ToLower(strings.TrimSpace(sc.Provider))
	switch p {
	case "", "auto", "searxng", "brave", "tavily", "serper":
		if p == "" {
			p = "auto"
		}
		sc.Provider = p
	default:
		sc.Provider = "auto"
	}
	sc.SearxngURL = strings.TrimSpace(sc.SearxngURL)
	sc.APIKey = strings.TrimSpace(sc.APIKey)

	c.mu.Lock()
	c.search = sc
	dataDir := c.DataDir
	c.mu.Unlock()

	if dataDir != "" {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return err
		}
		b, err := json.MarshalIndent(sc, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dataDir, "search.json"), b, 0o600)
	}
	return nil
}

// LoadEnvFile loads KEY=VALUE pairs from a .env file into process env (without overwriting already-set env vars).
func LoadEnvFile(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

func (c *Config) LoadSearchConfig() {
	// Load .env from DataDir first, then current working dir / parent repo dir
	if c.DataDir != "" {
		LoadEnvFile(filepath.Join(c.DataDir, ".env"))
	}
	LoadEnvFile(".env")
	LoadEnvFile("../.env")

	// Start with defaults from env/.env
	sc := searchConfigFromEnv()

	// Overlay persisted UI config from DataDir/search.json if present
	if c.DataDir != "" {
		if b, err := os.ReadFile(filepath.Join(c.DataDir, "search.json")); err == nil {
			var persisted SearchConfig
			if err := json.Unmarshal(b, &persisted); err == nil {
				if persisted.Provider != "" {
					sc.Provider = persisted.Provider
				}
				if persisted.SearxngURL != "" {
					sc.SearxngURL = persisted.SearxngURL
				}
				if persisted.APIKey != "" {
					sc.APIKey = persisted.APIKey
				}
			}
		}
	}

	if sc.Provider == "" {
		sc.Provider = "auto"
	}
	c.mu.Lock()
	c.search = sc
	c.mu.Unlock()
}

func searchConfigFromEnv() SearchConfig {
	sc := SearchConfig{
		Provider:   strings.ToLower(strings.TrimSpace(os.Getenv("SEARCH_PROVIDER"))),
		SearxngURL: strings.TrimSpace(os.Getenv("SEARXNG_URL")),
	}
	tavily := strings.TrimSpace(os.Getenv("TAVILY_API_KEY"))
	serper := strings.TrimSpace(os.Getenv("SERPER_API_KEY"))
	brave := strings.TrimSpace(os.Getenv("BRAVE_API_KEY"))

	// Infer provider if SEARCH_PROVIDER wasn't explicitly set
	if sc.Provider == "" {
		switch {
		case tavily != "":
			sc.Provider = "tavily"
		case serper != "":
			sc.Provider = "serper"
		case brave != "":
			sc.Provider = "brave"
		case sc.SearxngURL != "":
			sc.Provider = "searxng"
		default:
			sc.Provider = "auto"
		}
	}

	switch sc.Provider {
	case "tavily":
		sc.APIKey = tavily
	case "serper":
		sc.APIKey = serper
	case "brave":
		sc.APIKey = brave
	}
	return sc
}

func (c *Config) GetTools() ToolToggles {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tools
}

func (c *Config) SetTools(t ToolToggles) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tools = t
}

func (c *Config) PacksDir() string {
	return filepath.Join(c.DataDir, "packs")
}

// LoadOrCreateToken loads a persisted bearer token from DataDir/token or generates a new 256-bit hex token.
func LoadOrCreateToken(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	tokenPath := filepath.Join(dataDir, "token")
	if b, err := os.ReadFile(tokenPath); err == nil {
		tok := strings.TrimSpace(string(b))
		if len(tok) >= 16 {
			return tok, nil
		}
	}
	return RegenerateToken(dataDir)
}

func RegenerateToken(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf)
	tokenPath := filepath.Join(dataDir, "token")
	if err := os.WriteFile(tokenPath, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// InitAndroidDNS configures a pure-Go DNS resolver and Android system CA certs when running
// a static GOOS=linux binary on Android (where /etc/resolv.conf and /etc/ssl/certs are absent).
func InitAndroidDNS(dnsServer string) {
	if os.Getenv("SSL_CERT_DIR") == "" {
		var certDirs []string
		for _, dir := range []string{"/apex/com.android.conscrypt/cacerts", "/system/etc/security/cacerts"} {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				certDirs = append(certDirs, dir)
			}
		}
		if len(certDirs) > 0 {
			_ = os.Setenv("SSL_CERT_DIR", strings.Join(certDirs, ":"))
		}
	}
	if _, err := os.Stat("/etc/resolv.conf"); err == nil && dnsServer == "" {
		return
	}
	target := strings.TrimSpace(dnsServer)
	if target == "" {
		target = strings.TrimSpace(os.Getenv("ANDROID_DNS_SERVER"))
	}
	if target == "" {
		target = "1.1.1.1:53"
	}
	if !strings.Contains(target, ":") {
		target = net.JoinHostPort(target, "53")
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "udp", target)
		},
	}
}
