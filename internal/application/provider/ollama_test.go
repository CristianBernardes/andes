package provider

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"andes/internal/config"
	"andes/internal/domain/message"
	"andes/internal/infrastructure"
)

// fakeOllama simula /api/tags, /api/show e /api/chat.
type fakeOllama struct {
	srv   *httptest.Server
	mu    sync.Mutex
	chats []map[string]any
	steps []func(w http.ResponseWriter, body map[string]any)
	caps  []string
	ctx   int
}

func newFakeOllama(t *testing.T, caps []string, steps ...func(w http.ResponseWriter, body map[string]any)) *fakeOllama {
	f := &fakeOllama{steps: steps, caps: caps, ctx: 262144}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen3:8b"},{"name":"kimi:cloud"}]}`)
		case "/api/show":
			caps, _ := json.Marshal(f.caps)
			_, _ = io.WriteString(w, `{"capabilities":`+string(caps)+`,"model_info":{"qwen3.context_length":`+jsonInt(f.ctx)+`}}`)
		case "/api/chat":
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			f.mu.Lock()
			i := len(f.chats)
			f.chats = append(f.chats, body)
			f.mu.Unlock()
			if i >= len(f.steps) {
				i = len(f.steps) - 1
			}
			f.steps[i](w, body)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func assertCleanStream(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Fatalf("resposta não contém %q:\n%s", want, out)
	}
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("stream sem [DONE]:\n%s", out)
	}
	if strings.Contains(out, "proxy]") {
		t.Fatalf("erro vazou para o cliente:\n%s", out)
	}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func ndjson(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	for _, l := range lines {
		_, _ = io.WriteString(w, l+"\n")
		w.(http.Flusher).Flush()
	}
}

func okChat(text string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		ndjson(w,
			`{"message":{"role":"assistant","content":"","thinking":"pensando..."},"done":false}`,
			`{"message":{"role":"assistant","content":`+jsonStr(text)+`},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":50,"eval_count":7}`)
	}
}

func ollamaStatus(code int, msg string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"error":`+jsonStr(msg)+`}`)
	}
}

func testOllama(f *fakeOllama, mod func(*config.Config)) *OllamaProvider {
	cfg := &config.Config{
		OllamaURL:             f.srv.URL,
		OllamaNumCtx:          65536,
		OllamaKeepAlive:       "30m",
		OllamaThink:           true,
		OllamaLoadTimeout:     2 * time.Second,
		OllamaIdleTimeout:     2 * time.Second,
		MaxAttempts:           4,
		RetryBaseDelay:        5 * time.Millisecond,
		SSEKeepAliveInterval:  time.Hour,
		OllamaAPITimeout:      2 * time.Second,
		OllamaProbeTimeout:    time.Second,
		ConnectTimeout:        time.Second,
		RetryMaxDelay:         50 * time.Millisecond,
		HTTPIdleTimeout:       time.Minute,
		OllamaRefreshInterval: time.Hour,
		OllamaMaxOutputTokens: 16384,
		ContextMarginPercent:  15,
	}
	if mod != nil {
		mod(cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cat := NewOllamaCatalog(cfg, logger, nil)
	return NewOllamaProvider(cfg, logger, infrastructure.NewSemaphore(4), cat)
}

func runOllama(t *testing.T, p *OllamaProvider, reqJSON string) string {
	t.Helper()
	var req message.OpenAIRequest
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	p.Handle(context.Background(), rec, "t", &req, req.Model)
	return rec.Body.String()
}

const ollamaReq = `{"model":"qwen3:8b","stream":true,"temperature":0.2,"messages":[{"role":"system","content":"sys"},{"role":"user","content":"oi"}]}`

func TestOllamaStreamsWithContextThinkAndKeepAlive(t *testing.T) {
	f := newFakeOllama(t, []string{"completion", "tools", "thinking"}, okChat("olá!"))
	out := runOllama(t, testOllama(f, nil), ollamaReq)
	assertCleanStream(t, out, `"content":"olá!"`)
	if strings.Contains(out, "pensando") {
		t.Fatal("o raciocínio não deve vazar como resposta")
	}
	b := f.chats[0]
	opts := b["options"].(map[string]any)
	if opts["num_ctx"].(float64) != 65536 {
		t.Fatalf("num_ctx errado: %v", opts["num_ctx"])
	}
	if b["think"] != true || b["keep_alive"] != "30m" || b["stream"] != true {
		t.Fatalf("think/keep_alive/stream errados: %v", b)
	}
	if _, has := opts["temperature"]; has {
		t.Fatal("temperature não deveria ser enviada")
	}
}

func TestOllamaRetriesBeforeFirstText(t *testing.T) {
	midErr := func(w http.ResponseWriter, _ map[string]any) {
		ndjson(w, `{"message":{"role":"assistant","content":"","thinking":"hmm"},"done":false}`,
			`{"error":"model runner has unexpectedly stopped"}`)
	}
	f := newFakeOllama(t, []string{"completion"}, ollamaStatus(500, "boom"), midErr, okChat("recuperado"))
	assertCleanStream(t, runOllama(t, testOllama(f, nil), ollamaReq), "recuperado")
	if len(f.chats) != 3 {
		t.Fatalf("esperava 3 chamadas, houve %d", len(f.chats))
	}
}

func TestOllamaToolCallsRoundTrip(t *testing.T) {
	tool := func(w http.ResponseWriter, _ map[string]any) {
		ndjson(w,
			`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"read_file","arguments":{"path":"a.go"}}}]},"done":false}`,
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}`)
	}
	f := newFakeOllama(t, []string{"completion", "tools"}, tool)
	req := `{"model":"qwen3:8b","stream":true,"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"x"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"list","arguments":"{\"d\":\".\"}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"a.go"}]}`
	out := runOllama(t, testOllama(f, nil), req)
	for _, want := range []string{`"name":"read_file"`, `"arguments":"{\"path\":\"a.go\"}"`, `"finish_reason":"tool_calls"`, "[DONE]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("faltou %s em:\n%s", want, out)
		}
	}
	msgs := f.chats[0]["messages"].([]any)
	toolMsg := msgs[2].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_name"] != "list" {
		t.Fatalf("resultado de ferramenta mal convertido: %v", toolMsg)
	}
	asst := msgs[1].(map[string]any)
	args := asst["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if args.(map[string]any)["d"] != "." {
		t.Fatalf("argumentos devem ir como objeto: %v", args)
	}
}

func TestOllamaThinkRejectedIsRemembered(t *testing.T) {
	f := newFakeOllama(t, []string{"completion", "thinking"},
		ollamaStatus(400, `"qwen3:8b" does not support thinking`), okChat("sem pensar"), okChat("de novo"))
	p := testOllama(f, nil)
	assertCleanStream(t, runOllama(t, p, ollamaReq), "sem pensar")
	assertCleanStream(t, runOllama(t, p, ollamaReq), "de novo")
	if _, has := f.chats[1]["think"]; has {
		t.Fatal("retry ainda mandou think")
	}
	if _, has := f.chats[2]["think"]; has {
		t.Fatal("deveria lembrar que o modelo não aceita think")
	}
}

func TestOllamaPaymentRequiredIsClearAndNotRetried(t *testing.T) {
	f := newFakeOllama(t, []string{"completion"}, ollamaStatus(402, "Add usage credits or subscribe"))
	out := runOllama(t, testOllama(f, nil), `{"model":"kimi:cloud","stream":true,"messages":[{"role":"user","content":"oi"}]}`)
	if len(f.chats) != 1 {
		t.Fatalf("402 não deve ser retentado (%d chamadas)", len(f.chats))
	}
	if !strings.Contains(out, "sem créditos") || !strings.Contains(out, "[DONE]") {
		t.Fatalf("mensagem 402 deveria aparecer no chat:\n%s", out)
	}
	if _, has := f.chats[0]["options"].(map[string]any)["num_ctx"]; has {
		t.Fatal("modelo cloud não deve receber num_ctx")
	}
}

func TestOllamaDropsImagesForTextOnlyModels(t *testing.T) {
	f := newFakeOllama(t, []string{"completion"}, okChat("ok"))
	runOllama(t, testOllama(f, nil), `{"model":"qwen3:8b","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"veja"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`)
	m := f.chats[0]["messages"].([]any)[0].(map[string]any)
	if _, has := m["images"]; has || !strings.Contains(m["content"].(string), "omitida") {
		t.Fatalf("imagem deveria ser omitida para modelo sem visão: %v", m)
	}
}

func TestOllamaNonStreamClient(t *testing.T) {
	f := newFakeOllama(t, []string{"completion"}, okChat("json"))
	out := runOllama(t, testOllama(f, nil), `{"model":"qwen3:8b","messages":[{"role":"user","content":"oi"}]}`)
	if !strings.Contains(out, `"content":"json"`) || !strings.Contains(out, `"object":"chat.completion"`) {
		t.Fatalf("resposta JSON inesperada: %s", out)
	}
}

func TestCatalogLimits(t *testing.T) {
	f := newFakeOllama(t, []string{"completion", "tools", "vision"}, okChat("x"))
	p := testOllama(f, nil)
	if err := p.catalog.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	local := p.catalog.Info(context.Background(), "qwen3:8b")
	cloud := p.catalog.Info(context.Background(), "kimi:cloud")
	if local.NumCtx != 65536 || cloud.NumCtx != 262144 {
		t.Fatalf("contexto efetivo errado: local=%d cloud=%d", local.NumCtx, cloud.NumCtx)
	}
	if !local.Tools || !local.Vision {
		t.Fatal("capacidades não lidas")
	}
	if in := local.MaxInputTokens(); in <= 0 || in+local.MaxOutputTokens() > local.NumCtx {
		t.Fatalf("maxInputTokens incoerente: %d", in)
	}
}

func TestDiscoverFindsLocalOllama(t *testing.T) {
	f := newFakeOllama(t, []string{"completion"}, okChat("x"))
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"0.40.12"}`)
	})
	p := testOllama(f, func(c *config.Config) {
		c.OllamaURL = "http://127.0.0.1:1" // configurado, mas morto
		c.OllamaDiscoveryURLs = []string{"http://127.0.0.1:2", f.srv.URL}
	})
	if !p.catalog.Discover(context.Background()) {
		t.Fatal("deveria encontrar o Ollama")
	}
	if p.catalog.BaseURL() != f.srv.URL {
		t.Fatalf("escolheu %s, esperava %s", p.catalog.BaseURL(), f.srv.URL)
	}

	// OLLAMA_URL definido e respondendo tem prioridade.
	p2 := testOllama(f, nil)
	p2.catalog.Discover(context.Background())
	if p2.catalog.BaseURL() != f.srv.URL {
		t.Fatal("OLLAMA_URL configurado deveria ser usado")
	}
}
