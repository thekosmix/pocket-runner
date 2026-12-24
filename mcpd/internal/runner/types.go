package runner

import "strings"

type ExecRequest struct {
	Language   string   `json:"language"`
	Code       string   `json:"code,omitempty"`
	WasmBase64 string   `json:"wasm_base64,omitempty"`
	Stdin      string   `json:"stdin,omitempty"`
	Args       []string `json:"args,omitempty"`
	TimeoutMs  int      `json:"timeout_ms,omitempty"`
}

type ExecResult struct {
	Language   string `json:"language"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	Output     string `json:"output"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	Error      string `json:"error,omitempty"`
}

type WorkerPayload struct {
	Language        string   `json:"language"`
	Code            string   `json:"code,omitempty"`
	WasmBase64      string   `json:"wasm_base64,omitempty"`
	Args            []string `json:"args,omitempty"`
	TimeoutMs       int      `json:"timeout_ms"`
	MaxMemMB        int      `json:"max_mem_mb"`
	RuntimeWasmPath string   `json:"runtime_wasm_path,omitempty"`
	WasmCacheDir    string   `json:"wasm_cache_dir,omitempty"`
}

func NormalizeLanguage(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	switch lang {
	case "go", "golang":
		return "go"
	case "py", "python", "python3":
		return "py"
	case "js", "javascript", "node", "nodejs", "ecmascript":
		return "js"
	case "c", "c99", "c11", "ansi-c":
		return "c"
	case "php", "php8":
		return "php"
	case "rb", "ruby":
		return "ruby"
	case "sql", "sqlite", "sqlite3":
		return "sql"
	case "jq":
		return "jq"
	case "wasm", "wasi":
		return "wasm"
	case "c++", "cpp", "cc", "cxx":
		return "cpp"
	default:
		return lang
	}
}
