.PHONY: help test up down restart logs ps models run smoke

# Tudo vem do .env (cópia inicial: cp .env.example .env).
include .env
PORT := $(PROXY_PORT)
ifeq ($(strip $(PORT)),)
$(error PROXY_PORT ausente no .env — compare com o .env.example)
endif

help:
	@echo "make up      -> builda e sobe o Andes em http://localhost:$(PORT)"
	@echo "make models  -> gera vscode-chat-models.json a partir dos modelos do Ollama"
	@echo "make logs    -> acompanha os logs"
	@echo "make down    -> para o Andes"
	@echo "make test    -> testes (precisa de Go instalado)"
	@echo "make smoke   -> pergunta rápida a um modelo: make smoke MODEL=qwen3:8b"

test:
	go vet ./... && go test -race -count=1 ./...

up:
	docker compose up -d --build
	@echo "andes -> http://localhost:$(PORT)  (make logs para acompanhar)"

down:
	docker compose down

restart:
	docker compose restart andes

logs:
	docker compose logs -f --tail=200 andes

ps:
	docker compose ps

## Gera o vscode-chat-models.json com os modelos instalados no Ollama
## (capacidades e limites de contexto corretos de cada um).
models:
	@curl -sf http://localhost:$(PORT)/vscode-chat-models.json -o vscode-chat-models.json.tmp \
	  && mv vscode-chat-models.json.tmp vscode-chat-models.json \
	  && echo "vscode-chat-models.json atualizado:" && grep '"id"' vscode-chat-models.json \
	  || (rm -f vscode-chat-models.json.tmp; echo "Andes não respondeu em localhost:$(PORT) — rode make up"; exit 1)

## Roda sem Docker (precisa de Go instalado).
run:
	PROXY_PORT=$(PORT) go run ./cmd/andes

MODEL ?= qwen3:8b
smoke:
	curl -sN http://localhost:$(PORT)/v1/chat/completions -H 'Content-Type: application/json' \
	  -d '{"model":"$(MODEL)","stream":true,"messages":[{"role":"user","content":"Responda apenas: oi"}]}'
	@echo
