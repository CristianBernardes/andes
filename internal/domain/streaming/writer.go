package streaming

import (
	"net/http"
	"sync"
	"time"
)

// SSEWriter envia a resposta SSE ao cliente com keepalive contínuo.
//
// Os comentários ": keepalive" são ignorados por qualquer parser SSE, então
// podem ser enviados à vontade enquanto o proxy espera/retenta o upstream
// sem que o Copilot veja nada além de "ainda trabalhando".
type SSEWriter struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	f       http.Flusher
	started bool
	done    chan struct{}
	once    sync.Once
	err     error
}

func NewSSEWriter(w http.ResponseWriter) *SSEWriter {
	f, _ := w.(http.Flusher)
	return &SSEWriter{w: w, f: f, done: make(chan struct{})}
}

// Start envia os headers e inicia o keepalive.
func (s *SSEWriter) Start(interval time.Duration) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	s.writeLocked([]byte(": proxy conectado\n\n"))
	s.mu.Unlock()

	if interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-s.done:
				return
			case <-t.C:
				if s.Write([]byte(": keepalive\n\n")) != nil {
					return
				}
			}
		}
	}()
}

// Write escreve e faz flush. Thread-safe.
func (s *SSEWriter) Write(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(b)
}

func (s *SSEWriter) writeLocked(b []byte) error {
	if s.err != nil {
		return s.err
	}
	if _, err := s.w.Write(b); err != nil {
		s.err = err
		return err
	}
	if s.f != nil {
		s.f.Flush()
	}
	return nil
}

// Close encerra o keepalive. Pode ser chamado várias vezes.
func (s *SSEWriter) Close() {
	s.once.Do(func() { close(s.done) })
}
