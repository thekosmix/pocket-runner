package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"pocket-runner/mcpd/internal/config"
	"pocket-runner/mcpd/internal/logbus"
	"pocket-runner/mcpd/internal/mcpserver"
	"pocket-runner/mcpd/internal/packs"
	"pocket-runner/mcpd/internal/runner"
	"pocket-runner/mcpd/internal/tools"
)

type Server struct {
	cfg       *config.Config
	sup       *runner.Supervisor
	packs     *packs.Manager
	bus       *logbus.Bus
	mcp       http.Handler
	startedAt time.Time
}

func New(cfg *config.Config, sup *runner.Supervisor, packMgr *packs.Manager, bus *logbus.Bus) *Server {
	return NewWithWebClient(cfg, sup, packMgr, tools.NewWebClient(cfg), bus)
}

func NewWithWebClient(cfg *config.Config, sup *runner.Supervisor, packMgr *packs.Manager, web *tools.WebClient, bus *logbus.Bus) *Server {
	return &Server{
		cfg:       cfg,
		sup:       sup,
		packs:     packMgr,
		bus:       bus,
		mcp:       mcpserver.NewHandler(cfg, sup, web, bus),
		startedAt: time.Now(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/v1/run", s.handleRun)
	mux.Handle("/mcp", s.mcp)
	mux.HandleFunc("/v1/tools", s.handleTools)
	mux.HandleFunc("/v1/search-config", s.handleSearchConfig)
	mux.HandleFunc("/v1/packs", s.handlePacks)
	mux.HandleFunc("/v1/packs/", s.handlePackAction)
	mux.HandleFunc("/v1/logs", s.handleLogs)
	mux.HandleFunc("/v1/logs/stream", s.handleLogsStream)

	return s.withCORS(s.withAuth(mux))
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Accept, mcp-protocol-version, Mcp-Session-Id")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Type, Mcp-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		// Require Bearer token on non-loopback requests when AuthEnabled is true (or on loopback if RequireLoopAuth is true)
		needAuth := s.cfg.RequireLoopAuth || (s.cfg.AuthEnabled && !isLoopback(r.RemoteAddr))
		if needAuth && s.cfg.Token != "" {
			auth := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if !strings.HasPrefix(auth, prefix) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing bearer token"})
				return
			}
			provided := strings.TrimPrefix(auth, prefix)
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.cfg.Token)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid bearer token"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"name":            "pocket-runner",
		"version":         "1.4.0",
		"uptime_sec":      int64(time.Since(s.startedAt).Seconds()),
		"bind":            fmt.Sprintf("%s:%d", s.cfg.Host, s.cfg.Port),
		"auth_enabled":    s.cfg.AuthEnabled,
		"search_provider": s.cfg.GetSearchConfig().Provider,
		"active_runs":     s.sup.ActiveRuns(),
		"languages":       s.sup.AvailableLanguages(),
		"tools":           s.cfg.GetTools(),
		"packs":           s.packs.List(),
		"max_timeout_ms":  s.cfg.MaxTimeoutMs,
		"max_mem_mb":      s.cfg.MaxMemMB,
	})
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	// Limit incoming request payload to 4MB (source code or base64 WASM)
	r.Body = http.MaxBytesReader(w, r.Body, 4*1024*1024)
	var req runner.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid json: %v", err)})
		return
	}
	res := s.sup.Execute(r.Context(), req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.cfg.GetTools())
	case http.MethodPatch, http.MethodPost:
		var t config.ToolToggles
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&t); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.cfg.SetTools(t)
		if s.bus != nil {
			s.bus.Publish(logbus.Event{Kind: "server", Message: fmt.Sprintf("Updated MCP tools: code_compiler=%v, run_wasm=%v, search=%v, fetch_url_content=%v", t.CodeCompiler, t.RunWasm, t.Search, t.FetchURLContent)})
		}
		writeJSON(w, http.StatusOK, t)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleSearchConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		sc := s.cfg.GetSearchConfig()
		writeJSON(w, http.StatusOK, map[string]any{
			"provider":    sc.Provider,
			"searxng_url": sc.SearxngURL,
			"has_api_key": sc.APIKey != "",
		})
	case http.MethodPatch, http.MethodPost:
		var incoming config.SearchConfig
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&incoming); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// Preserve existing API key if caller leaves api_key blank while switching/keeping provider
		cur := s.cfg.GetSearchConfig()
		if incoming.APIKey == "" && incoming.Provider == cur.Provider {
			incoming.APIKey = cur.APIKey
		}
		if err := s.cfg.SetSearchConfig(incoming); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		sc := s.cfg.GetSearchConfig()
		if s.bus != nil {
			s.bus.Publish(logbus.Event{Kind: "server", Message: fmt.Sprintf("Updated search provider: %s", sc.Provider)})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"provider":    sc.Provider,
			"searxng_url": sc.SearxngURL,
			"has_api_key": sc.APIKey != "",
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handlePacks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"packs": s.packs.List()})
}

func (s *Server) handlePackAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/packs/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pack id required"})
		return
	}
	packID := parts[0]

	if len(parts) == 2 && parts[1] == "install" && r.Method == http.MethodPost {
		syncMode := r.URL.Query().Get("sync") == "true"
		if syncMode {
			if err := s.packs.Install(r.Context(), packID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "installed", "packs": s.packs.List()})
			return
		}
		go func() {
			_ = s.packs.Install(context.Background(), packID)
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "downloading", "pack_id": packID})
		return
	}

	if len(parts) == 1 && r.Method == http.MethodDelete {
		if err := s.packs.Delete(packID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "packs": s.packs.List()})
		return
	}

	writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown pack action"})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": s.bus.Recent()})
}

func (s *Server) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	for _, ev := range s.bus.Recent() {
		if b, err := json.Marshal(ev); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
	}
	flusher.Flush()

	ch, unsub := s.bus.Subscribe()
	defer unsub()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if b, err := json.Marshal(ev); err == nil {
				fmt.Fprintf(w, "data: %s\n\n", b)
				flusher.Flush()
			}
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
