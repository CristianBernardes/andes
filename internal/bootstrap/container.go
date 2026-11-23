package bootstrap

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"andes/internal/application"
	"andes/internal/application/provider"
	"andes/internal/config"
	"andes/internal/infrastructure"
)

// Container monta o grafo de dependências.
type Container struct {
	Config *config.Config
	Logger *slog.Logger
	Router http.Handler
}

// NewContainer constrói todas as dependências a partir do ambiente/.env.
func NewContainer() *Container {
	loadDotEnv(".env")

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "andes:", err)
		os.Exit(1)
	}
	logger := infrastructure.NewLogger(cfg.LogLevel)

	sem := infrastructure.NewSemaphore(cfg.MaxConcurrent)
	catalog := provider.NewOllamaCatalog(cfg, logger, nil)
	ollama := provider.NewOllamaProvider(cfg, logger, sem, catalog)
	ctrl := application.NewController(cfg, logger, ollama, catalog)
	catalog.Start(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", ctrl.HandleHealth)
	mux.HandleFunc("GET /vscode-chat-models.json", ctrl.HandleVSCodeModels)
	// O Copilot (customendpoint) pode chamar com ou sem o prefixo /v1.
	for _, p := range []string{"/v1/models", "/models"} {
		mux.HandleFunc("GET "+p, ctrl.HandleListModels)
	}
	for _, p := range []string{"/v1/chat/completions", "/chat/completions"} {
		mux.HandleFunc("POST "+p, ctrl.HandleChatCompletions)
	}

	return &Container{Config: cfg, Logger: logger, Router: accessLog(logger, mux)}
}

func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		logger.Debug("http", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start).Round(time.Millisecond).String())
	})
}

// loadDotEnv carrega CHAVE=valor do arquivo (se existir). Variáveis já
// definidas no ambiente têm precedência.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i]) // comentário inline
		}
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
}
