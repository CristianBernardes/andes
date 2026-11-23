package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"andes/internal/config"
)

// OllamaModelInfo descreve o que um modelo instalado no Ollama suporta.
type OllamaModelInfo struct {
	Name          string
	Tools         bool
	Vision        bool
	Thinking      bool
	Cloud         bool
	ContextLength int // contexto máximo do modelo
	NumCtx        int // contexto efetivo usado pelo Andes
	maxOutput     int
	maxInput      int
}

// MaxOutputTokens é o teto de resposta coerente com o contexto efetivo.
func (m *OllamaModelInfo) MaxOutputTokens() int { return m.maxOutput }

// MaxInputTokens é o que o Copilot pode enviar: contexto menos a resposta,
// com a margem de OLLAMA_CONTEXT_MARGIN (o Copilot conta tokens de forma
// aproximada e, se passar do num_ctx, o Ollama corta o COMEÇO do prompt).
func (m *OllamaModelInfo) MaxInputTokens() int { return m.maxInput }

// OllamaCatalog descobre os modelos do Ollama e as capacidades de cada um.
type OllamaCatalog struct {
	cfg      *config.Config
	logger   *slog.Logger
	client   *http.Client
	onChange func(names []string)

	mu    sync.RWMutex
	names []string
	info  map[string]*OllamaModelInfo

	url    atomic.Value // string: endereço do Ollama em uso
	found  atomic.Bool  // Ollama respondendo no endereço atual
	warned atomic.Bool  // já avisou que não encontrou
}

func NewOllamaCatalog(cfg *config.Config, logger *slog.Logger, onChange func([]string)) *OllamaCatalog {
	c := &OllamaCatalog{
		cfg: cfg, logger: logger, onChange: onChange,
		client: &http.Client{Timeout: cfg.OllamaAPITimeout},
		info:   map[string]*OllamaModelInfo{},
	}
	c.url.Store(cfg.OllamaURL)
	return c
}

// BaseURL é o endereço do Ollama em uso (configurado ou descoberto).
func (c *OllamaCatalog) BaseURL() string { return c.url.Load().(string) }

// Discover testa OLLAMA_URL e depois OLLAMA_DISCOVERY_URLS, e passa a usar
// o primeiro endereço que responder.
func (c *OllamaCatalog) Discover(ctx context.Context) bool {
	tries := []string{c.cfg.OllamaURL}
	for _, u := range c.cfg.OllamaDiscoveryURLs {
		if u != c.cfg.OllamaURL {
			tries = append(tries, u)
		}
	}
	probe := &http.Client{Timeout: c.cfg.OllamaProbeTimeout}
	for _, u := range tries {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/api/version", nil)
		if err != nil {
			continue
		}
		resp, err := probe.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			if old := c.BaseURL(); old != u || !c.found.Load() {
				c.logger.Info("ollama encontrado", "url", u)
			}
			c.url.Store(u)
			c.found.Store(true)
			c.warned.Store(false)
			return true
		}
	}
	if c.found.Swap(false) || !c.warned.Swap(true) {
		c.logger.Warn("ollama não encontrado; tentando de novo", "testados", tries,
			"dica", "confira se o Ollama está rodando (ollama serve / systemctl status ollama)")
	}
	return false
}

// Start descobre o Ollama e atualiza a lista de modelos agora e a cada
// OLLAMA_REFRESH_INTERVAL (modelos instalados/removidos aparecem sem
// reiniciar). Se o Ollama sumir, redescobre.
func (c *OllamaCatalog) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(max(c.cfg.OllamaRefreshInterval, time.Second))
		defer t.Stop()
		for {
			if !c.found.Load() {
				c.Discover(ctx)
			}
			if c.found.Load() {
				if err := c.Refresh(ctx); err != nil {
					c.logger.Warn("ollama parou de responder", "url", c.BaseURL(), "err", err)
					c.found.Store(false)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Refresh relê /api/tags e busca capacidades dos modelos novos.
func (c *OllamaCatalog) Refresh(ctx context.Context) error {
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := c.get(ctx, "/api/tags", &tags); err != nil {
		return err
	}
	var names []string
	for _, m := range tags.Models {
		if m.Name != "" {
			names = append(names, m.Name)
		}
	}
	slices.Sort(names)

	c.mu.Lock()
	changed := !slices.Equal(names, c.names)
	c.names = names
	c.mu.Unlock()

	for _, n := range names {
		c.mu.RLock()
		_, known := c.info[n]
		c.mu.RUnlock()
		if !known {
			if _, err := c.fetch(ctx, n); err != nil {
				c.logger.Warn("ollama: falha ao ler capacidades", "model", n, "err", err)
			}
		}
	}
	if changed {
		c.logger.Info("ollama: modelos disponíveis", "models", names)
		if c.onChange != nil {
			c.onChange(names)
		}
	}
	return nil
}

// Info devolve as capacidades do modelo (buscando se ainda não conhece).
// Nunca retorna nil: na falha, assume suporte a ferramentas e o contexto padrão.
func (c *OllamaCatalog) Info(ctx context.Context, name string) *OllamaModelInfo {
	c.mu.RLock()
	info, ok := c.info[name]
	c.mu.RUnlock()
	if ok {
		return info
	}
	if info, err := c.fetch(ctx, name); err == nil {
		return info
	}
	return c.finish(&OllamaModelInfo{Name: name, Tools: true, Cloud: isCloudName(name)})
}

// Models devolve as capacidades de todos os modelos instalados.
func (c *OllamaCatalog) Models(ctx context.Context) []*OllamaModelInfo {
	c.mu.RLock()
	names := append([]string(nil), c.names...)
	c.mu.RUnlock()
	out := make([]*OllamaModelInfo, 0, len(names))
	for _, n := range names {
		out = append(out, c.Info(ctx, n))
	}
	return out
}

// Forget faz o catálogo reler as capacidades na próxima consulta.
func (c *OllamaCatalog) Forget(name string) {
	c.mu.Lock()
	delete(c.info, name)
	c.mu.Unlock()
}

func (c *OllamaCatalog) fetch(ctx context.Context, name string) (*OllamaModelInfo, error) {
	var show struct {
		Capabilities []string       `json:"capabilities"`
		ModelInfo    map[string]any `json:"model_info"`
		RemoteHost   string         `json:"remote_host"`
	}
	if err := c.post(ctx, "/api/show", map[string]string{"model": name}, &show); err != nil {
		return nil, err
	}
	info := &OllamaModelInfo{Name: name, Cloud: show.RemoteHost != "" || isCloudName(name)}
	for _, cp := range show.Capabilities {
		switch cp {
		case "tools":
			info.Tools = true
		case "vision":
			info.Vision = true
		case "thinking":
			info.Thinking = true
		}
	}
	for k, v := range show.ModelInfo {
		if strings.HasSuffix(k, "context_length") {
			if f, ok := v.(float64); ok && f > 0 {
				info.ContextLength = int(f)
			}
		}
	}
	info = c.finish(info)
	c.mu.Lock()
	c.info[name] = info
	c.mu.Unlock()
	return info, nil
}

// finish calcula o contexto efetivo.
func (c *OllamaCatalog) finish(info *OllamaModelInfo) *OllamaModelInfo {
	ctxLen := info.ContextLength
	if ctxLen <= 0 {
		ctxLen = c.cfg.OllamaNumCtx // modelo não informou: usa o configurado
	}
	if info.Cloud {
		// Na nuvem a memória não é sua: usa o contexto completo do modelo.
		info.NumCtx = ctxLen
	} else {
		info.NumCtx = min(ctxLen, max(c.cfg.OllamaNumCtx, 4096))
	}
	info.maxOutput = min(max(c.cfg.OllamaMaxOutputTokens, 256), max(info.NumCtx/4, 2048))
	margin := min(max(c.cfg.ContextMarginPercent, 0), 90)
	info.maxInput = (info.NumCtx - info.maxOutput) * (100 - margin) / 100
	return info
}

func isCloudName(name string) bool {
	l := strings.ToLower(name)
	return strings.HasSuffix(l, ":cloud") || strings.HasSuffix(l, "-cloud")
}

func (c *OllamaCatalog) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+path, nil)
	if err != nil {
		return err
	}
	return c.do(req, out)
}

func (c *OllamaCatalog) post(ctx context.Context, path string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL()+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, out)
}

func (c *OllamaCatalog) do(req *http.Request, out any) error {
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama %s: status %d", req.URL.Path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
