package packs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"pocket-runner/mcpd/internal/logbus"
)

const (
	PackPythonWASI = "python-wasi"
	PackPHPWASI    = "php-wasi"
	PackRubyWASI   = "ruby-wasi"
)

type PackSpec struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	Languages  []string `json:"languages"`
	FileName   string   `json:"file_name"`
	URL        string   `json:"url"`
	SHA256     string   `json:"sha256"`
	SizeBytes  int64    `json:"size_bytes"`
	RunnerType string   `json:"runner_type"`
}

type PackStatus struct {
	PackSpec
	State           string `json:"state"` // "not_installed", "downloading", "verifying", "installed", "error"
	BytesDownloaded int64  `json:"bytes_downloaded"`
	Error           string `json:"error,omitempty"`
}

type Manager struct {
	packsDir string
	bus      *logbus.Bus
	specs    []PackSpec

	mu     sync.RWMutex
	states map[string]*PackStatus
}

func DefaultSpecs() []PackSpec {
	return []PackSpec{
		{
			ID:         PackPythonWASI,
			Name:       "Python 3.12 (WASI)",
			Version:    "3.12.0",
			Languages:  []string{"py"},
			FileName:   "python-3.12.0.wasm",
			URL:        "https://github.com/vmware-archive/webassembly-language-runtimes/releases/download/python/3.12.0%2B20231211-040d5a6/python-3.12.0.wasm",
			SHA256:     "e5dc5a398b07b54ea8fdb503bf68fb583d533f10ec3f930963e02b9505f7a763",
			SizeBytes:  26267204,
			RunnerType: "wasi-python",
		},
		{
			ID:         PackPHPWASI,
			Name:       "PHP 8.2 (WASI Slim)",
			Version:    "8.2.6",
			Languages:  []string{"php"},
			FileName:   "php-cgi-8.2.6-slim.wasm",
			URL:        "https://github.com/vmware-archive/webassembly-language-runtimes/releases/download/php/8.2.6%2B20230714-11be424/php-cgi-8.2.6-slim.wasm",
			SHA256:     "4fd2e8c42ae529ba72f88a0f1e46de1fc69a4b4f01e01fedd65ca966b8ffe6fa",
			SizeBytes:  6259973,
			RunnerType: "wasi-php",
		},
		{
			ID:         PackRubyWASI,
			Name:       "Ruby 3.2 (WASI Slim)",
			Version:    "3.2.2",
			Languages:  []string{"ruby"},
			FileName:   "ruby-3.2.2-slim.wasm",
			URL:        "https://github.com/vmware-archive/webassembly-language-runtimes/releases/download/ruby/3.2.2%2B20230714-11be424/ruby-3.2.2-slim.wasm",
			SHA256:     "de598f394e398763d2b147e3e51a6eeadf048128598ac4a3f992a97204c192b0",
			SizeBytes:  8239563,
			RunnerType: "wasi-ruby",
		},
	}
}

func NewManager(packsDir string, bus *logbus.Bus, specs []PackSpec) (*Manager, error) {
	if err := os.MkdirAll(packsDir, 0o700); err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		specs = DefaultSpecs()
	}
	m := &Manager{
		packsDir: packsDir,
		bus:      bus,
		specs:    specs,
		states:   make(map[string]*PackStatus),
	}
	for _, s := range specs {
		st := &PackStatus{PackSpec: s, State: "not_installed"}
		if info, err := os.Stat(m.filePath(s)); err == nil && info.Size() > 0 {
			st.State = "installed"
			st.BytesDownloaded = info.Size()
		}
		m.states[s.ID] = st
	}
	return m, nil
}

func (m *Manager) filePath(s PackSpec) string {
	return filepath.Join(m.packsDir, s.ID, s.FileName)
}

func (m *Manager) List() []PackStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]PackStatus, 0, len(m.specs))
	for _, s := range m.specs {
		st := *m.states[s.ID]
		out = append(out, st)
	}
	return out
}

func (m *Manager) InstalledPath(id string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st, ok := m.states[id]
	if !ok || st.State != "installed" {
		return "", false
	}
	p := m.filePath(st.PackSpec)
	if _, err := os.Stat(p); err != nil {
		return "", false
	}
	return p, true
}

func (m *Manager) Install(ctx context.Context, id string) error {
	m.mu.Lock()
	st, ok := m.states[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown pack: %s", id)
	}
	if st.State == "downloading" || st.State == "verifying" {
		m.mu.Unlock()
		return errors.New("pack installation already in progress")
	}
	if st.State == "installed" {
		if _, err := os.Stat(m.filePath(st.PackSpec)); err == nil {
			m.mu.Unlock()
			return nil
		}
	}
	spec := st.PackSpec
	st.State = "downloading"
	st.BytesDownloaded = 0
	st.Error = ""
	m.mu.Unlock()

	if m.bus != nil {
		m.bus.Publish(logbus.Event{Kind: "pack", Message: fmt.Sprintf("Downloading runtime pack %s (%s)", spec.Name, spec.Version)})
	}

	err := m.downloadAndVerify(ctx, spec)
	m.mu.Lock()
	if err != nil {
		st.State = "error"
		st.Error = err.Error()
		m.mu.Unlock()
		if m.bus != nil {
			m.bus.Publish(logbus.Event{Level: "error", Kind: "pack", Message: fmt.Sprintf("Failed to install %s: %v", spec.ID, err)})
		}
		return err
	}
	st.State = "installed"
	st.BytesDownloaded = spec.SizeBytes
	st.Error = ""
	m.mu.Unlock()

	if m.bus != nil {
		m.bus.Publish(logbus.Event{Kind: "pack", Message: fmt.Sprintf("Installed and verified %s (SHA-256 OK)", spec.Name)})
	}
	return nil
}

func (m *Manager) downloadAndVerify(ctx context.Context, spec PackSpec) error {
	packDir := filepath.Join(m.packsDir, spec.ID)
	if err := os.MkdirAll(packDir, 0o700); err != nil {
		return err
	}
	finalPath := m.filePath(spec)
	tmpPath := finalPath + ".tmp"
	defer os.Remove(tmpPath)

	dlCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, spec.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "pocket-runner/1.0")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o400)
	if err != nil {
		return err
	}

	hasher := sha256.New()
	buf := make([]byte, 64*1024)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				return werr
			}
			hasher.Write(buf[:n])
			written += int64(n)

			m.mu.Lock()
			if st, ok := m.states[spec.ID]; ok {
				st.BytesDownloaded = written
			}
			m.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}

	m.mu.Lock()
	if st, ok := m.states[spec.ID]; ok {
		st.State = "verifying"
	}
	m.mu.Unlock()

	if spec.SHA256 != "" {
		got := hex.EncodeToString(hasher.Sum(nil))
		if got != spec.SHA256 {
			return fmt.Errorf("sha256 mismatch: expected %s, got %s", spec.SHA256, got)
		}
	}

	if err := os.Chmod(tmpPath, 0o400); err != nil {
		return err
	}
	return os.Rename(tmpPath, finalPath)
}

func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[id]
	if !ok {
		return fmt.Errorf("unknown pack: %s", id)
	}
	if st.State == "downloading" || st.State == "verifying" {
		return errors.New("cannot delete while installation is in progress")
	}
	packDir := filepath.Join(m.packsDir, id)
	if err := os.RemoveAll(packDir); err != nil {
		return err
	}
	st.State = "not_installed"
	st.BytesDownloaded = 0
	st.Error = ""
	if m.bus != nil {
		m.bus.Publish(logbus.Event{Kind: "pack", Message: fmt.Sprintf("Removed runtime pack %s", st.Name)})
	}
	return nil
}
