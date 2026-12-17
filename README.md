<p align="center">
  <img src="img/logo.png" alt="Andes" width="420">
</p>

<h1 align="center">Andes</h1>

<p align="center"><b>A ponte entre o GitHub Copilot e os modelos do seu Ollama.</b></p>

O Andes fica entre o VSCode e o Ollama e cuida de tudo que costuma quebrar no meio do
caminho: contexto cortado, modelos que não suportam certos campos, carga lenta na GPU,
quedas e erros sem explicação. Para o Copilot, ele é só mais um endpoint compatível com
OpenAI. Para o modelo, cada pedido chega no formato e no tamanho certos.

```
VSCode (Copilot)  ──►  Andes :11436  ──►  Ollama :11434  ──►  modelo local ou :cloud
```

---

## Começando

```bash
cp .env.example .env   # só na primeira vez
make up        # builda e sobe em http://localhost:11436
make models    # gera o vscode-chat-models.json com os modelos instalados
```

1. Copie o conteúdo de `vscode-chat-models.json` para a configuração de modelos do Copilot.
2. Recarregue o VSCode (`Ctrl+Shift+P` → *Recarregar Janela*).
3. Escolha um modelo do Ollama no seletor do chat.

O Andes publica a porta `PROXY_PORT` (11436) para este PC e para a rede: de outra máquina,
use `http://IP-DESTE-PC:11436` na `url` do VSCode. Ele alcança o Ollama local pelo gateway
da rede do Docker, `172.17.0.1` (o Ollama precisa escutar em `0.0.0.0`; veja o `.env`). Se
não responder ali, tenta os endereços de `OLLAMA_DISCOVERY_URLS`, e o log mostra
`ollama encontrado url=...`.

Instalou ou removeu um modelo (`ollama pull ...`, `ollama rm ...`)? O Andes percebe sozinho
em até 30 segundos. Rode `make models` de novo para atualizar o VSCode.

---

## Por que o Andes existe

### 🧠 O modelo recebe o prompt inteiro

O endpoint compatível com OpenAI do Ollama usa um único `OLLAMA_CONTEXT_LENGTH` para tudo.
O Copilot envia cerca de 50 mil tokens só de definições de ferramentas. Quando o prompt passa
do limite, o Ollama **corta o começo em silêncio**, e é ali que estão as instruções. O modelo
parece "burro" sem ninguém saber por quê.

O Andes fala a API nativa do Ollama e define o `num_ctx` de cada modelo: o menor valor entre o
contexto que o modelo suporta e `OLLAMA_NUM_CTX`. O valor é fixo por modelo, para o Ollama não
precisar recarregar o modelo a cada pedido.

### 📏 O Copilot sabe o limite real

O `vscode-chat-models.json` é gerado a partir do que cada modelo realmente suporta: ferramentas,
visão e janela de contexto. O `maxInputTokens` cabe no `num_ctx` com margem, então o Copilot
resume a conversa **antes** de estourar, em vez de o Ollama cortar depois.

### 💭 Os modelos pensam

Nos modelos com raciocínio (*thinking*), o Andes liga o `think`. O raciocínio fica fora da
resposta: você vê só o resultado.

### ⚡ Fluido do começo ao fim

- O texto aparece **ao vivo**, enquanto o modelo escreve.
- O modelo fica **carregado na GPU** entre pedidos (`keep_alive`), então só o primeiro espera
  a carga.
- Enquanto o modelo carrega ou pensa, o VSCode recebe *keepalive* e não dá timeout.
- Se o VSCode cancelar (botão *Stop*), a geração no Ollama para na hora.

### 🛡️ Falhas que você não vê

- Erros passageiros (Ollama reiniciando, falha no meio da geração, resposta vazia) são
  **retentados de forma transparente** até o primeiro texto aparecer.
- Chamadas de ferramenta só são entregues **completas**.
- Se um modelo recusar `think` ou ferramentas, o Andes remove o campo, tenta de novo e
  **lembra** disso para os próximos pedidos.
- Um modelo sem visão recebe um aviso no lugar das imagens, em vez de dar erro.

### 💬 Falhas que você precisa ver aparecem claras no chat

| Situação | O que aparece |
|---|---|
| Ollama Cloud sem créditos | `402: sem créditos/assinatura` + link para ollama.com/plans |
| Modelo não instalado | `Rode: ollama pull <modelo>` |
| Ollama fora do ar | o motivo, depois das tentativas |

---

## Configuração

**Toda** a configuração fica no `.env`, e só nele: o código não tem valores padrão. Cada
variável vem explicada no próprio arquivo. Se faltar alguma ou houver um valor inválido, o
Andes não sobe e diz exatamente qual é. Na primeira vez: `cp .env.example .env`. Depois de
mudar algo: `make up`.

| Grupo | Variáveis |
|---|---|
| Rede | `PROXY_PORT`, `OLLAMA_URL`, `OLLAMA_DISCOVERY_URLS` |
| Qualidade | `OLLAMA_NUM_CTX`, `OLLAMA_THINK`, `OLLAMA_MAX_OUTPUT_TOKENS`, `OLLAMA_CONTEXT_MARGIN`, `OLLAMA_KEEP_ALIVE` |
| Velocidade | `MAX_CONCURRENT_STREAMS`, `OLLAMA_REFRESH_INTERVAL` |
| Resiliência | `OLLAMA_LOAD_TIMEOUT`, `OLLAMA_IDLE_TIMEOUT`, `OLLAMA_API_TIMEOUT`, `OLLAMA_PROBE_TIMEOUT`, `CONNECT_TIMEOUT`, `MAX_ATTEMPTS`, `RETRY_BASE_DELAY`, `RETRY_MAX_DELAY`, `SSE_KEEPALIVE`, `REQUEST_TIMEOUT` |
| Servidor HTTP | `MAX_REQUEST_MB`, `HTTP_READ_HEADER_TIMEOUT`, `HTTP_IDLE_TIMEOUT`, `SHUTDOWN_TIMEOUT` |
| Logs | `LOG_LEVEL` |

As mais importantes no dia a dia:

- **`OLLAMA_NUM_CTX`**: contexto dos modelos locais. Mais contexto significa mais memória
  de GPU; abaixo de 32768, o modelo perde as instruções do Copilot.
- **`OLLAMA_THINK`**: liga o raciocínio. `false` deixa as respostas mais rápidas e diretas.
- **`OLLAMA_KEEP_ALIVE`**: quanto tempo o modelo fica carregado na GPU entre pedidos.
- **`OLLAMA_URL`** / **`OLLAMA_DISCOVERY_URLS`**: onde está o Ollama, e onde procurar se ele
  não responder. O log mostra `ollama encontrado url=...`.

---

## Comandos

| Comando | O que faz |
|---|---|
| `make up` | Builda e sobe |
| `make models` | Gera o `vscode-chat-models.json` |
| `make logs` | Acompanha os logs |
| `make down` | Para o Andes |
| `make smoke MODEL=qwen3:8b` | Pergunta rápida a um modelo, direto no terminal |
| `make test` | Testes com *race detector* (precisa de Go) |
| `make run` | Roda sem Docker (precisa de Go) |

### Endpoints

| Rota | Descrição |
|---|---|
| `POST /v1/chat/completions` | Chat compatível com OpenAI (stream ou não) |
| `GET /v1/models` | Modelos instalados no Ollama |
| `GET /vscode-chat-models.json` | Configuração pronta para o Copilot |
| `GET /health` | Estado e modelos disponíveis |

---

## Lendo os logs

```
msg=ok model=qwen3:8b dur=206ms in=144 out=98 finish=tool_calls tools=1 num_ctx=40960
```

- `ok`: resposta entregue. `dur` é o tempo total; `in` e `out` são os tokens.
- `retentando` / `falha no ollama`: um erro passageiro foi absorvido. Se vier um `ok` depois,
  você não perdeu nada.
- `desistindo`: falha definitiva; o motivo apareceu no chat.
- `modelo recusou o parâmetro think`: o Andes se adaptou ao modelo e vai lembrar disso.

---

## Licença

Copyright (C) 2026 Cristian Anderson Oliveira Bernardes

O Andes é software livre, distribuído sob a [GNU Affero General Public License v3.0](LICENSE)
(AGPL-3.0). Você pode usar, estudar, modificar e redistribuir o código. Se oferecer uma versão
modificada como serviço pela rede, precisa disponibilizar o código-fonte dessa versão aos
usuários, sob a mesma licença.
