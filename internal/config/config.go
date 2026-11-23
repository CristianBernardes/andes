// Package config lê a configuração do Andes.
//
// O .env é a única fonte da verdade: não há valores padrão no código. Se
// alguma variável faltar ou for inválida, o Andes não sobe e diz qual é.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config contém toda a configuração do Andes. Cada campo vem de uma
// variável do .env (o nome está ao lado); a explicação de cada uma está no
// próprio .env.example.
type Config struct {
	// Rede
	ProxyPort           int      // PROXY_PORT
	OllamaURL           string   // OLLAMA_URL
	OllamaDiscoveryURLs []string // OLLAMA_DISCOVERY_URLS

	// Qualidade das respostas
	OllamaNumCtx          int    // OLLAMA_NUM_CTX
	OllamaThink           bool   // OLLAMA_THINK
	OllamaMaxOutputTokens int    // OLLAMA_MAX_OUTPUT_TOKENS
	ContextMarginPercent  int    // OLLAMA_CONTEXT_MARGIN
	OllamaKeepAlive       string // OLLAMA_KEEP_ALIVE

	// Velocidade
	MaxConcurrent         int           // MAX_CONCURRENT_STREAMS
	OllamaRefreshInterval time.Duration // OLLAMA_REFRESH_INTERVAL

	// Resiliência
	OllamaLoadTimeout    time.Duration // OLLAMA_LOAD_TIMEOUT
	OllamaIdleTimeout    time.Duration // OLLAMA_IDLE_TIMEOUT
	OllamaAPITimeout     time.Duration // OLLAMA_API_TIMEOUT
	OllamaProbeTimeout   time.Duration // OLLAMA_PROBE_TIMEOUT
	ConnectTimeout       time.Duration // CONNECT_TIMEOUT
	MaxAttempts          int           // MAX_ATTEMPTS
	RetryBaseDelay       time.Duration // RETRY_BASE_DELAY
	RetryMaxDelay        time.Duration // RETRY_MAX_DELAY
	SSEKeepAliveInterval time.Duration // SSE_KEEPALIVE
	RequestTimeout       time.Duration // REQUEST_TIMEOUT

	// Servidor HTTP
	MaxRequestBytes   int64         // MAX_REQUEST_MB
	ReadHeaderTimeout time.Duration // HTTP_READ_HEADER_TIMEOUT
	HTTPIdleTimeout   time.Duration // HTTP_IDLE_TIMEOUT
	ShutdownTimeout   time.Duration // SHUTDOWN_TIMEOUT

	// Logs
	LogLevel string // LOG_LEVEL
}

// Load lê todas as variáveis. Devolve erro listando as ausentes/inválidas.
func Load() (*Config, error) {
	r := &reader{}
	c := &Config{
		ProxyPort:           r.int("PROXY_PORT"),
		OllamaURL:           strings.TrimRight(r.str("OLLAMA_URL"), "/"),
		OllamaDiscoveryURLs: r.list("OLLAMA_DISCOVERY_URLS"),

		OllamaNumCtx:          r.int("OLLAMA_NUM_CTX"),
		OllamaThink:           r.bool("OLLAMA_THINK"),
		OllamaMaxOutputTokens: r.int("OLLAMA_MAX_OUTPUT_TOKENS"),
		ContextMarginPercent:  r.int("OLLAMA_CONTEXT_MARGIN"),
		OllamaKeepAlive:       r.str("OLLAMA_KEEP_ALIVE"),

		MaxConcurrent:         r.int("MAX_CONCURRENT_STREAMS"),
		OllamaRefreshInterval: r.dur("OLLAMA_REFRESH_INTERVAL"),

		OllamaLoadTimeout:    r.dur("OLLAMA_LOAD_TIMEOUT"),
		OllamaIdleTimeout:    r.dur("OLLAMA_IDLE_TIMEOUT"),
		OllamaAPITimeout:     r.dur("OLLAMA_API_TIMEOUT"),
		OllamaProbeTimeout:   r.dur("OLLAMA_PROBE_TIMEOUT"),
		ConnectTimeout:       r.dur("CONNECT_TIMEOUT"),
		MaxAttempts:          r.int("MAX_ATTEMPTS"),
		RetryBaseDelay:       r.dur("RETRY_BASE_DELAY"),
		RetryMaxDelay:        r.dur("RETRY_MAX_DELAY"),
		SSEKeepAliveInterval: r.dur("SSE_KEEPALIVE"),
		RequestTimeout:       r.dur("REQUEST_TIMEOUT"),

		MaxRequestBytes:   int64(r.int("MAX_REQUEST_MB")) << 20,
		ReadHeaderTimeout: r.dur("HTTP_READ_HEADER_TIMEOUT"),
		HTTPIdleTimeout:   r.dur("HTTP_IDLE_TIMEOUT"),
		ShutdownTimeout:   r.dur("SHUTDOWN_TIMEOUT"),

		LogLevel: strings.ToLower(r.str("LOG_LEVEL")),
	}
	if len(r.problems) > 0 {
		return nil, fmt.Errorf("configuração incompleta no .env (compare com o .env.example):\n  - %s",
			strings.Join(r.problems, "\n  - "))
	}
	return c, nil
}

// reader acumula todos os problemas para reportar de uma vez.
type reader struct{ problems []string }

func (r *reader) raw(key string) (string, bool) {
	v, ok := os.LookupEnv(key)
	if !ok {
		r.problems = append(r.problems, key+": ausente")
		return "", false
	}
	return strings.TrimSpace(v), true
}

func (r *reader) str(key string) string {
	v, ok := r.raw(key)
	if ok && v == "" {
		r.problems = append(r.problems, key+": vazia")
	}
	return v
}

func (r *reader) int(key string) int {
	v, ok := r.raw(key)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.problems = append(r.problems, fmt.Sprintf("%s: %q não é um número inteiro", key, v))
	}
	return n
}

func (r *reader) bool(key string) bool {
	v, ok := r.raw(key)
	if !ok {
		return false
	}
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	}
	r.problems = append(r.problems, fmt.Sprintf("%s: %q deve ser true ou false", key, v))
	return false
}

// dur aceita "90s", "2m", "1h".
func (r *reader) dur(key string) time.Duration {
	v, ok := r.raw(key)
	if !ok {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.problems = append(r.problems, fmt.Sprintf("%s: %q não é uma duração (ex.: 30s, 5m, 1h)", key, v))
	}
	return d
}

// list lê valores separados por vírgula (pode ser vazia).
func (r *reader) list(key string) []string {
	v, ok := r.raw(key)
	if !ok {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimRight(strings.TrimSpace(p), "/"); p != "" {
			out = append(out, p)
		}
	}
	return out
}
