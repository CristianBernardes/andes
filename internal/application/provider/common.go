// Package provider contém o cliente do Ollama.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"andes/internal/config"
	"andes/internal/infrastructure"
)

var (
	errIdle      = errors.New("o modelo ficou em silêncio além do limite (idle timeout)")
	errTruncated = &infrastructure.ErrRetryable{Msg: "stream terminou antes do fim da resposta"}
	errEmpty     = &infrastructure.ErrRetryable{Msg: "modelo devolveu resposta vazia"}
)

// NewUpstreamClient cria o http.Client usado para falar com o Ollama.
// Sem timeout global: cada pedido controla o seu (carga do modelo, silêncio).
func NewUpstreamClient(cfg *config.Config) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: cfg.ConnectTimeout}).DialContext,
		MaxIdleConnsPerHost: max(cfg.MaxConcurrent, 1),
		IdleConnTimeout:     cfg.HTTPIdleTimeout,
		DisableCompression:  true,
	}}
}

// idleReader reinicia o timer de silêncio a cada leitura com dados.
type idleReader struct {
	r io.Reader
	t *time.Timer
	d time.Duration
}

func (i *idleReader) Read(b []byte) (int, error) {
	n, err := i.r.Read(b)
	if n > 0 {
		i.t.Reset(i.d)
	}
	return n, err
}

// withCause troca "context canceled" pelo motivo real (load/idle timeout).
func withCause(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return &infrastructure.ErrRetryable{Msg: c.Error()}
	}
	return err
}

func short(err error) string {
	if err == nil {
		return "desconhecido"
	}
	return infrastructure.Shorten(err.Error(), 300)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "type": "proxy_error", "code": status},
	})
}
