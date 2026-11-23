package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

// Run é o ponto de entrada chamado pelo cmd/andes/main.go.
func Run() {
	c := NewContainer()
	cfg := c.Config

	server := &http.Server{
		Addr:              fmt.Sprintf("0.0.0.0:%d", cfg.ProxyPort),
		Handler:           c.Router,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		WriteTimeout:      0, // respostas longas: o limite é REQUEST_TIMEOUT
		IdleTimeout:       cfg.HTTPIdleTimeout,
	}

	go func() {
		c.Logger.Info("andes no ar",
			"porta", cfg.ProxyPort,
			"ollama_url", cfg.OllamaURL,
			"num_ctx", cfg.OllamaNumCtx,
			"think", cfg.OllamaThink,
			"keep_alive", cfg.OllamaKeepAlive)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.Logger.Error("http", "err", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	_ = server.Shutdown(ctx)
}
