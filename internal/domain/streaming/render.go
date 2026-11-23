// Package streaming gera as respostas no formato OpenAI (SSE e JSON).
package streaming

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ToolCall é uma chamada de ferramenta feita pelo modelo.
type ToolCall struct {
	ID   string
	Name string
	Args string // JSON
}

// Result é a resposta completa do modelo.
type Result struct {
	Text         string
	ToolCalls    []ToolCall
	Truncated    bool // parou por limite de tokens
	InputTokens  int
	OutputTokens int
}

// Empty indica que o modelo não produziu nada aproveitável.
func (r *Result) Empty() bool {
	return strings.TrimSpace(r.Text) == "" && len(r.ToolCalls) == 0
}

// FinishReason no vocabulário OpenAI.
func (r *Result) FinishReason() string {
	switch {
	case len(r.ToolCalls) > 0:
		return "tool_calls"
	case r.Truncated:
		return "length"
	}
	return "stop"
}

// Renderer gera chunks SSE / JSON no formato OpenAI chat-completions.
type Renderer struct {
	ID      string
	Created int64
	Model   string
}

func NewRenderer(model string) *Renderer {
	return &Renderer{
		ID:      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		Created: time.Now().Unix(),
		Model:   model,
	}
}

// Chunk monta uma linha "data: {...}\n\n".
func (r *Renderer) Chunk(delta map[string]any, finish *string) []byte {
	return r.sse(map[string]any{
		"id": r.ID, "object": "chat.completion.chunk", "created": r.Created, "model": r.Model,
		"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
	})
}

// RoleChunk é o primeiro chunk do stream.
func (r *Renderer) RoleChunk() []byte {
	return r.Chunk(map[string]any{"role": "assistant", "content": ""}, nil)
}

// TextChunk é um pedaço de texto.
func (r *Renderer) TextChunk(text string) []byte {
	return r.Chunk(map[string]any{"content": text}, nil)
}

// ToolCallChunks gera um chunk completo por tool call.
func (r *Renderer) ToolCallChunks(res *Result) []byte {
	var out []byte
	for i, tc := range res.ToolCalls {
		out = append(out, r.Chunk(map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": tc.ID, "type": "function",
			"function": map[string]any{"name": tc.Name, "arguments": nonEmptyArgs(tc.Args)},
		}}}, nil)...)
	}
	return out
}

// FinishChunks gera o chunk final (+ usage opcional) e o [DONE].
func (r *Renderer) FinishChunks(res *Result, includeUsage bool) []byte {
	reason := res.FinishReason()
	out := r.Chunk(map[string]any{}, &reason)
	if includeUsage {
		out = append(out, r.sse(map[string]any{
			"id": r.ID, "object": "chat.completion.chunk", "created": r.Created, "model": r.Model,
			"choices": []any{}, "usage": r.usage(res),
		})...)
	}
	return append(out, []byte("data: [DONE]\n\n")...)
}

// FullSSE gera o stream completo de uma resposta já pronta.
func (r *Renderer) FullSSE(res *Result, includeUsage bool) []byte {
	out := r.RoleChunk()
	if res.Text != "" {
		out = append(out, r.TextChunk(res.Text)...)
	}
	out = append(out, r.ToolCallChunks(res)...)
	return append(out, r.FinishChunks(res, includeUsage)...)
}

// TextAsSSE gera um stream contendo só texto (para mostrar erros no chat).
func (r *Renderer) TextAsSSE(text string, includeUsage bool) []byte {
	return r.FullSSE(&Result{Text: text}, includeUsage)
}

// Completion gera a resposta JSON não-stream.
func (r *Renderer) Completion(res *Result) []byte {
	msg := map[string]any{"role": "assistant", "content": res.Text}
	if len(res.ToolCalls) > 0 {
		var tcs []any
		for _, tc := range res.ToolCalls {
			tcs = append(tcs, map[string]any{
				"id": tc.ID, "type": "function",
				"function": map[string]any{"name": tc.Name, "arguments": nonEmptyArgs(tc.Args)},
			})
		}
		msg["tool_calls"] = tcs
		if res.Text == "" {
			msg["content"] = nil
		}
	}
	b, _ := json.Marshal(map[string]any{
		"id": r.ID, "object": "chat.completion", "created": r.Created, "model": r.Model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": res.FinishReason()}},
		"usage":   r.usage(res),
	})
	return b
}

func (r *Renderer) usage(res *Result) map[string]any {
	return map[string]any{
		"prompt_tokens":     res.InputTokens,
		"completion_tokens": res.OutputTokens,
		"total_tokens":      res.InputTokens + res.OutputTokens,
	}
}

func (r *Renderer) sse(v any) []byte {
	b, _ := json.Marshal(v)
	out := make([]byte, 0, len(b)+8)
	out = append(out, "data: "...)
	out = append(out, b...)
	return append(out, '\n', '\n')
}

func nonEmptyArgs(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
