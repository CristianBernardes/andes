// Package application expõe os endpoints HTTP consumidos pelo Copilot.
package application

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"andes/internal/application/provider"
	"andes/internal/config"
	"andes/internal/domain/message"
)

var reqCounter uint64

// Controller atende os endpoints OpenAI-compatíveis e o gerador de config.
type Controller struct {
	cfg     *config.Config
	logger  *slog.Logger
	ollama  *provider.OllamaProvider
	catalog *provider.OllamaCatalog
}

func NewController(cfg *config.Config, logger *slog.Logger, ollama *provider.OllamaProvider, catalog *provider.OllamaCatalog) *Controller {
	return &Controller{cfg: cfg, logger: logger, ollama: ollama, catalog: catalog}
}

// HandleChatCompletions processa POST /v1/chat/completions.
func (c *Controller) HandleChatCompletions(w http.ResponseWriter, r *http.Request) {
	reqID := strconv.FormatUint(atomic.AddUint64(&reqCounter, 1), 10)

	// O contexto segue o cliente: se o VSCode cancelar (botão Stop), a
	// geração no Ollama é interrompida na hora.
	ctx, cancel := context.WithTimeout(r.Context(), c.cfg.RequestTimeout)
	defer cancel()

	body, err := io.ReadAll(io.LimitReader(r.Body, c.cfg.MaxRequestBytes))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "erro lendo body")
		return
	}
	var req message.OpenAIRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "json inválido: "+err.Error())
		return
	}
	if req.Model == "" {
		writeErr(w, http.StatusBadRequest, "campo 'model' obrigatório")
		return
	}
	model := strings.TrimPrefix(req.Model, "ollama/")

	c.logger.Info("request", "req", reqID, "model", model, "stream", req.Stream,
		"msgs", len(req.Messages), "tools", len(req.Tools), "bytes", len(body))
	c.ollama.Handle(ctx, w, reqID, &req, model)
}

// HandleListModels responde GET /v1/models com os modelos instalados no Ollama.
func (c *Controller) HandleListModels(w http.ResponseWriter, r *http.Request) {
	data := []map[string]any{}
	for _, m := range c.catalog.Models(r.Context()) {
		data = append(data, map[string]any{"id": m.Name, "object": "model", "owned_by": "ollama"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// HandleVSCodeModels gera o vscode-chat-models.json a partir dos modelos
// instalados no Ollama, com capacidades e limites corretos de cada um.
// A url aponta para o próprio Andes (como o cliente o acessou).
func (c *Controller) HandleVSCodeModels(w http.ResponseWriter, r *http.Request) {
	if err := c.catalog.Refresh(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, "ollama indisponível: "+err.Error())
		return
	}
	type vsModel struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		URL             string `json:"url"`
		ToolCalling     bool   `json:"toolCalling"`
		Vision          bool   `json:"vision"`
		MaxInputTokens  int    `json:"maxInputTokens"`
		MaxOutputTokens int    `json:"maxOutputTokens"`
	}
	type vsVendor struct {
		Name    string    `json:"name"`
		Vendor  string    `json:"vendor"`
		APIType string    `json:"apiType"`
		Models  []vsModel `json:"models"`
	}
	base := "http://" + r.Host
	models := []vsModel{}
	for _, m := range c.catalog.Models(r.Context()) {
		label := m.Name + " (Ollama)"
		if m.Cloud {
			label = strings.TrimSuffix(strings.TrimSuffix(m.Name, ":cloud"), "-cloud") + " (Ollama Cloud)"
		}
		models = append(models, vsModel{
			ID: m.Name, Name: label, URL: base, ToolCalling: m.Tools, Vision: m.Vision,
			MaxInputTokens: m.MaxInputTokens(), MaxOutputTokens: m.MaxOutputTokens(),
		})
	}
	out := []vsVendor{{Name: "Ollama", Vendor: "customendpoint", APIType: "chat-completions", Models: models}}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "    ")
	_ = enc.Encode(out)
}

// HandleHealth responde GET /health.
func (c *Controller) HandleHealth(w http.ResponseWriter, r *http.Request) {
	names := []string{}
	for _, m := range c.catalog.Models(r.Context()) {
		names = append(names, m.Name)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"service": "andes",
		"ollama":  c.catalog.BaseURL(),
		"models":  names,
	})
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "type": "proxy_error"},
	})
}
