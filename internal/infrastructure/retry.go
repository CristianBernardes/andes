// Package infrastructure contém utilitários sem regra de negócio.
package infrastructure

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"time"
)

// Backoff exponencial com jitter: ~1s, 2s, 4s, 8s... limitado a max.
func Backoff(attempt int, base, max time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := base << (attempt - 1)
	if d > max || d <= 0 {
		d = max
	}
	// jitter de ±25% para não sincronizar retries paralelos do Copilot
	j := time.Duration(rand.Int64N(int64(d)/2+1)) - d/4
	return d + j
}

// Sleep espera d ou até o contexto acabar.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// UpstreamError representa uma resposta HTTP de erro do upstream.
type UpstreamError struct {
	Status int
	Body   string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream status %d: %s", e.Status, Shorten(e.Body, 300))
}

// Retryable decide se o erro do upstream é transitório.
func (e *UpstreamError) Retryable() bool {
	switch {
	case e.Status == 408, e.Status == 409, e.Status == 425, e.Status == 429:
		return true
	case e.Status >= 500:
		return true
	case e.Status == 200: // 200 com corpo inesperado (HTML do gateway etc.)
		return true
	}
	b := strings.ToLower(e.Body)
	for _, s := range []string{"throttl", "too many", "serviceunavailable", "service unavailable",
		"modelnotready", "internalserver", "timeout", "timed out", "bad gateway", "try again"} {
		if strings.Contains(b, s) {
			return true
		}
	}
	return false
}

// IsThrottle indica limitação de taxa (espera maior antes do retry).
func (e *UpstreamError) IsThrottle() bool {
	return e.Status == 429 || strings.Contains(strings.ToLower(e.Body), "throttl")
}

// ErrRetryable marca erros internos que devem ser retentados.
type ErrRetryable struct{ Msg string }

func (e *ErrRetryable) Error() string { return e.Msg }

// IsRetryable decide se um erro qualquer vale nova tentativa.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.Retryable()
	}
	var re *ErrRetryable
	if errors.As(err, &re) {
		return true
	}
	var r interface{ Retryable() bool }
	if errors.As(err, &r) {
		return r.Retryable()
	}
	// Erros de rede (reset, EOF, timeout, DNS) são transitórios.
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, k := range []string{"eof", "reset", "broken pipe", "refused", "timeout", "tls", "connection", "stream", "malformado"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// Shorten corta s em n bytes, removendo quebras de linha (para logs).
func Shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
