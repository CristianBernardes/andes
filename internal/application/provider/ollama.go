package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"andes/internal/config"
	"andes/internal/domain/message"
	"andes/internal/domain/streaming"
	"andes/internal/infrastructure"
)

// OllamaProvider atende modelos do Ollama pela API nativa /api/chat.
//
// Por que não o endpoint /v1 (compatível com OpenAI) do Ollama: ele usa o
// OLLAMA_CONTEXT_LENGTH global e, quando o prompt do Copilot (~50k tokens só
// de ferramentas) passa disso, o Ollama CORTA O COMEÇO do prompt em
// silêncio — o modelo perde as instruções e parece "burro". Pela API nativa
// o proxy define num_ctx por modelo, liga o raciocínio (think) e mantém o
// modelo carregado (keep_alive).
//
// Resiliência:
//   - headers SSE + keepalive na hora (o VSCode nunca dá timeout, nem
//     enquanto o modelo carrega na GPU);
//   - retry transparente até o primeiro texto; tool calls só saem completos;
//   - parâmetro recusado por um modelo (think/tools) é removido e lembrado;
//   - erro definitivo (402 sem créditos, 404 modelo ausente) vira texto claro.
type OllamaProvider struct {
	cfg     *config.Config
	logger  *slog.Logger
	sem     *infrastructure.Semaphore
	client  *http.Client
	catalog *OllamaCatalog
	noThink sync.Map
	noTools sync.Map
}

func NewOllamaProvider(cfg *config.Config, logger *slog.Logger, sem *infrastructure.Semaphore, catalog *OllamaCatalog) *OllamaProvider {
	return &OllamaProvider{cfg: cfg, logger: logger, sem: sem, client: NewUpstreamClient(cfg), catalog: catalog}
}

var errOllamaLoad = errors.New("ollama não começou a responder a tempo (load timeout)")

// Handle atende uma requisição chat-completions destinada ao Ollama.
func (p *OllamaProvider) Handle(ctx context.Context, w http.ResponseWriter, reqID string, req *message.OpenAIRequest, modelName string) {
	log := p.logger.With("req", reqID, "model", modelName, "upstream", "ollama")
	includeUsage := req.IncludeUsage()
	renderer := streaming.NewRenderer(req.Model)

	var sse *streaming.SSEWriter
	if req.Stream {
		sse = streaming.NewSSEWriter(w)
		sse.Start(p.cfg.SSEKeepAliveInterval)
		defer sse.Close()
	}

	if err := p.sem.Acquire(ctx); err != nil {
		return
	}
	defer p.sem.Release()

	info := p.catalog.Info(ctx, modelName)
	committed := false
	onText := func(text string) error {
		if sse == nil || text == "" {
			return nil
		}
		if !committed {
			committed = true
			if err := sse.Write(renderer.RoleChunk()); err != nil {
				return err
			}
		}
		return sse.Write(renderer.TextChunk(text))
	}

	tries := max(p.cfg.MaxAttempts, 1)
	var lastErr error
	skipWait := false
	for attempt := 1; attempt <= tries; attempt++ {
		if attempt > 1 && !skipWait {
			wait := infrastructure.Backoff(attempt-1, p.cfg.RetryBaseDelay, p.cfg.RetryMaxDelay)
			log.Warn("retentando", "attempt", attempt, "wait", wait.Round(time.Millisecond).String(), "err", short(lastErr))
			if infrastructure.Sleep(ctx, wait) != nil {
				return
			}
		}
		skipWait = false

		body, err := json.Marshal(p.buildRequest(req, modelName, info))
		if err != nil {
			p.fail(w, sse, renderer, includeUsage, http.StatusInternalServerError, "falha ao montar requisição: "+err.Error())
			return
		}

		start := time.Now()
		res, err := p.call(ctx, body, onText)
		if err == nil && res.Empty() && res.FinishReason() != "length" {
			err = errEmpty
		}
		if err == nil {
			log.Info("ok", "attempt", attempt, "dur", time.Since(start).Round(time.Millisecond).String(),
				"in", res.InputTokens, "out", res.OutputTokens, "finish", res.FinishReason(),
				"tools", len(res.ToolCalls), "num_ctx", info.NumCtx)
			p.deliver(w, sse, renderer, res, includeUsage, committed)
			return
		}
		if ctx.Err() != nil {
			log.Info("cliente cancelou a requisição")
			return
		}
		lastErr = err
		log.Warn("falha no ollama", "attempt", attempt, "dur", time.Since(start).Round(time.Millisecond).String(), "err", short(err))

		if committed {
			_ = sse.Write(renderer.Chunk(map[string]any{"content": "\n\n[proxy: a conexão com o Ollama caiu no meio da resposta. Peça para continuar.]"}, nil))
			_ = sse.Write(renderer.FinishChunks(&streaming.Result{}, includeUsage))
			return
		}

		var ue *infrastructure.UpstreamError
		if errors.As(err, &ue) && ue.Status == http.StatusBadRequest {
			b := strings.ToLower(ue.Body)
			if strings.Contains(b, "think") && p.thinkValue(modelName, info) != nil {
				log.Warn("modelo recusou o parâmetro think; desativando para ele")
				p.noThink.Store(modelName, true)
				skipWait, attempt = true, attempt-1
				continue
			}
			if strings.Contains(b, "tool") && p.sendTools(modelName, info) && len(req.Tools) > 0 {
				log.Warn("modelo não suporta ferramentas; enviando sem elas")
				p.noTools.Store(modelName, true)
				skipWait, attempt = true, attempt-1
				continue
			}
		}
		if errors.As(err, &ue) && ue.Status == http.StatusNotFound {
			p.catalog.Forget(modelName)
			p.fail(w, sse, renderer, includeUsage, 404, fmt.Sprintf("o modelo %q não está instalado no Ollama. Rode: ollama pull %s", modelName, modelName))
			return
		}
		if !infrastructure.IsRetryable(err) {
			break
		}
	}

	status := http.StatusBadGateway
	var ue *infrastructure.UpstreamError
	if errors.As(lastErr, &ue) && ue.Status >= 400 && ue.Status < 500 {
		status = ue.Status
	}
	msg := "o Ollama falhou: " + short(lastErr)
	if status == http.StatusPaymentRequired {
		msg = "o Ollama Cloud recusou (402: sem créditos/assinatura). " + ue.Body
	}
	log.Error("desistindo", "err", short(lastErr))
	p.fail(w, sse, renderer, includeUsage, status, msg)
}

// ---- requisição nativa ------------------------------------------------------

type ollamaToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	Images     []string         `json:"images,omitempty"`
	ToolCalls  []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName   string           `json:"tool_name,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type ollamaRequest struct {
	Model     string            `json:"model"`
	Messages  []ollamaMessage   `json:"messages"`
	Tools     []json.RawMessage `json:"tools,omitempty"`
	Stream    bool              `json:"stream"`
	Think     any               `json:"think,omitempty"`
	KeepAlive string            `json:"keep_alive,omitempty"`
	Options   map[string]any    `json:"options,omitempty"`
}

func (p *OllamaProvider) sendTools(model string, info *OllamaModelInfo) bool {
	if _, no := p.noTools.Load(model); no {
		return false
	}
	return info.Tools
}

// thinkValue: true para modelos com raciocínio; os gpt-oss usam nível.
func (p *OllamaProvider) thinkValue(model string, info *OllamaModelInfo) any {
	if !info.Thinking {
		return nil
	}
	if _, no := p.noThink.Load(model); no {
		return nil
	}
	if !p.cfg.OllamaThink {
		return false
	}
	if strings.Contains(strings.ToLower(model), "gpt-oss") {
		return "medium"
	}
	return true
}

func (p *OllamaProvider) buildRequest(req *message.OpenAIRequest, model string, info *OllamaModelInfo) *ollamaRequest {
	out := &ollamaRequest{
		Model:     model,
		Stream:    true, // sempre stream no upstream: permite detectar silêncio/queda
		Think:     p.thinkValue(model, info),
		KeepAlive: p.cfg.OllamaKeepAlive,
		Options:   map[string]any{},
	}

	maxOut := req.MaxCompletionTokens
	if maxOut <= 0 {
		maxOut = req.MaxTokens
	}
	if maxOut <= 0 || maxOut > info.MaxOutputTokens()*2 {
		maxOut = info.MaxOutputTokens()
	}
	out.Options["num_predict"] = maxOut
	if !info.Cloud {
		// Fixo por modelo: mudar num_ctx faz o Ollama recarregar o modelo.
		out.Options["num_ctx"] = info.NumCtx
	}
	if stop := parseStopList(req.Stop); len(stop) > 0 {
		out.Options["stop"] = stop
	}

	tools := p.sendTools(model, info)
	if tools {
		for _, t := range req.Tools {
			if t.Function.Name == "" {
				continue
			}
			params := t.Function.Parameters
			if len(params) == 0 || string(params) == "null" {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			b, _ := json.Marshal(map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": t.Function.Name, "description": t.Function.Description, "parameters": params,
				},
			})
			out.Tools = append(out.Tools, b)
		}
	}

	toolNames := map[string]string{} // tool_call_id → nome
	for _, m := range req.Messages {
		text, images := ollamaContent(m.Content)
		if !info.Vision && len(images) > 0 {
			text += fmt.Sprintf("\n[%d imagem(ns) omitida(s): este modelo não suporta imagens]", len(images))
			images = nil
		}
		switch m.Role {
		case "system", "developer":
			out.Messages = append(out.Messages, ollamaMessage{Role: "system", Content: text})
		case "assistant":
			om := ollamaMessage{Role: "assistant", Content: text}
			for _, tc := range m.ToolCalls {
				toolNames[tc.ID] = tc.Function.Name
				if !tools {
					om.Content += fmt.Sprintf("\n[chamou a ferramenta %s com %s]", tc.Function.Name, tc.Function.Arguments)
					continue
				}
				var otc ollamaToolCall
				otc.ID = tc.ID
				otc.Function.Name = tc.Function.Name
				otc.Function.Arguments = argsObject(tc.Function.Arguments)
				om.ToolCalls = append(om.ToolCalls, otc)
			}
			out.Messages = append(out.Messages, om)
		case "tool", "function":
			if text == "" {
				text = "(sem saída)"
			}
			name := toolNames[m.ToolCallID]
			if name == "" {
				name = m.Name
			}
			if !tools {
				out.Messages = append(out.Messages, ollamaMessage{Role: "user", Content: "Resultado da ferramenta " + name + ":\n" + text})
				continue
			}
			out.Messages = append(out.Messages, ollamaMessage{Role: "tool", Content: text, ToolName: name, ToolCallID: m.ToolCallID})
		default:
			out.Messages = append(out.Messages, ollamaMessage{Role: "user", Content: text, Images: images})
		}
	}
	return out
}

// ollamaContent extrai texto e imagens (base64 puro) do content OpenAI.
func ollamaContent(raw json.RawMessage) (string, []string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		ImageURL json.RawMessage `json:"image_url"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return string(raw), nil
	}
	var sb strings.Builder
	var images []string
	for _, pt := range parts {
		switch pt.Type {
		case "image_url", "input_image":
			url := imageURLString(pt.ImageURL)
			if _, data, ok := strings.Cut(url, ";base64,"); ok && strings.HasPrefix(url, "data:image/") {
				images = append(images, data)
			}
		default:
			if pt.Text != "" {
				if sb.Len() > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString(pt.Text)
			}
		}
	}
	return sb.String(), images
}

func imageURLString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(raw, &obj)
	return obj.URL
}

// argsObject converte a string de argumentos OpenAI em objeto JSON.
func argsObject(args string) json.RawMessage {
	args = strings.TrimSpace(args)
	if args == "" {
		return json.RawMessage(`{}`)
	}
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) == nil && obj != nil {
		return json.RawMessage(args)
	}
	b, _ := json.Marshal(map[string]string{"raw": args})
	return b
}

func parseStopList(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return []string{s}
	}
	var arr []string
	_ = json.Unmarshal(raw, &arr)
	return arr
}

// ---- chamada e leitura do stream NDJSON -------------------------------------

type ollamaChunk struct {
	Message *struct {
		Content   string           `json:"content"`
		Thinking  string           `json:"thinking"`
		ToolCalls []ollamaToolCall `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Error           string `json:"error"`
}

func (p *OllamaProvider) call(ctx context.Context, body []byte, onText func(string) error) (*streaming.Result, error) {
	actx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := http.NewRequestWithContext(actx, http.MethodPost, p.catalog.BaseURL()+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	// Até o 1º byte pode levar o tempo de carregar o modelo na GPU.
	watchdog := time.AfterFunc(p.cfg.OllamaLoadTimeout, func() { cancel(errOllamaLoad) })
	defer watchdog.Stop()

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, withCause(actx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, &infrastructure.UpstreamError{Status: resp.StatusCode, Body: ollamaErrorText(data)}
	}

	// Daqui em diante: limite de silêncio entre linhas (o raciocínio também
	// gera linhas, então pensar muito não dispara o limite).
	watchdog.Stop()
	idle := time.AfterFunc(p.cfg.OllamaIdleTimeout, func() { cancel(errIdle) })
	defer idle.Stop()
	reader := bufio.NewReaderSize(&idleReader{r: resp.Body, t: idle, d: p.cfg.OllamaIdleTimeout}, 256*1024)

	res := &streaming.Result{}
	var text strings.Builder
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var ch ollamaChunk
			if err := json.Unmarshal(line, &ch); err != nil {
				return nil, &infrastructure.ErrRetryable{Msg: "linha inválida do ollama: " + infrastructure.Shorten(string(line), 200)}
			}
			if ch.Error != "" {
				return nil, &infrastructure.UpstreamError{Status: 500, Body: ch.Error}
			}
			if ch.Message != nil {
				if ch.Message.Content != "" {
					text.WriteString(ch.Message.Content)
					if err := onText(ch.Message.Content); err != nil {
						return nil, err
					}
				}
				for _, tc := range ch.Message.ToolCalls {
					id := tc.ID
					if id == "" {
						id = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), len(res.ToolCalls))
					}
					res.ToolCalls = append(res.ToolCalls, streaming.ToolCall{ID: id, Name: tc.Function.Name, Args: argsString(tc.Function.Arguments)})
				}
			}
			if ch.Done {
				res.Text = text.String()
				res.InputTokens, res.OutputTokens = ch.PromptEvalCount, ch.EvalCount
				res.Truncated = ch.DoneReason == "length" && len(res.ToolCalls) == 0
				return res, nil
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil, errTruncated
			}
			return nil, withCause(actx, rerr)
		}
	}
}

// argsString devolve os argumentos como string JSON (o Ollama manda objeto;
// alguns modelos mandam string).
func argsString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "{}"
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil && json.Valid([]byte(s)) {
			return s
		}
	}
	return string(raw)
}

func ollamaErrorText(data []byte) string {
	var e struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != nil {
		switch v := e.Error.(type) {
		case string:
			return v
		case map[string]any:
			if m, ok := v["message"].(string); ok {
				return m
			}
		}
	}
	return string(data)
}

func (p *OllamaProvider) deliver(w http.ResponseWriter, sse *streaming.SSEWriter, r *streaming.Renderer, res *streaming.Result, includeUsage, committed bool) {
	if sse == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(r.Completion(res))
		return
	}
	if !committed {
		_ = sse.Write(r.FullSSE(res, includeUsage))
		return
	}
	_ = sse.Write(append(r.ToolCallChunks(res), r.FinishChunks(res, includeUsage)...))
}

func (p *OllamaProvider) fail(w http.ResponseWriter, sse *streaming.SSEWriter, r *streaming.Renderer, includeUsage bool, status int, msg string) {
	if sse != nil {
		_ = sse.Write(r.TextAsSSE("⚠️ [proxy] "+msg, includeUsage))
		return
	}
	writeJSONError(w, status, msg)
}
