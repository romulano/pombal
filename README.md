<p align="center"><img src="img/logo.png" alt="Pombal" width="360"></p>

# Pombal

O Pombal junta vários provedores de e-mail temporário numa única API em Go. Ele cria uma caixa, espera o e-mail chegar e extrai o código de verificação e os links de confirmação. Tudo roda em Docker.

| Provedor | Tipo | Nome personalizado | Apagar mensagem | Caixa pública | Observação |
|----------|------|:--:|:--:|:--:|-------------|
| `mailtm` | REST | ✓ | ✓ | – | 8 req/s por IP |
| `maildrop` | GraphQL | ✓ | ✓ | ✓ | 50 consultas a cada 10 s, máx. 10 mensagens |
| `dropmail` | GraphQL | – | – | – | Token `af_` gerado e renovado sozinho, com extração nativa de código e links |
| `guerrilla` | JSON | ✓ | ✓ | – | Endereço vale 60 min. O Pombal recupera a sessão quando ela expira. |

O planejamento completo, com os bots e a integração do tuamaeaquelaursa, está em [PLANEJAMENTO.md](PLANEJAMENTO.md).

## Subir

Requisitos: Docker com Compose. Não é preciso ter Go instalado.

```bash
make up      # cria o .env com segredos aleatórios e sobe a API e o Postgres
make smoke   # cria e apaga uma caixa em cada provedor real
make logs
make down
```

A API fica em `http://127.0.0.1:${POMBAL_PORT}`, com a porta definida no `.env` (padrão 8080). Todas as rotas `/v1` exigem o header `X-API-Key` com o valor de `POMBAL_API_KEY`.

## Uso

```bash
KEY=$(grep ^POMBAL_API_KEY= .env | cut -d= -f2-)
B=http://127.0.0.1:8080

# criar uma caixa: "auto" escolhe o primeiro provedor saudável
curl -s -X POST $B/v1/inboxes -H "X-API-Key: $KEY" -d '{"provider":"auto"}'
# {"id":"9f…","provider":"mailtm","address":"k2…@euploading.com","created_at":"…","public_inbox":false}

# esperar o próximo e-mail de um remetente (long-poll de até 2 min)
curl -s "$B/v1/inboxes/9f…/wait?timeout=2m&from=loja.com" -H "X-API-Key: $KEY"
# {…,"subject":"Seu código","text":"…","extracted":{"otp":"482913","confirm_link":"https://…"}}
```

| Método | Rota | Descrição |
|--------|------|-----------|
| `GET` | `/v1/providers[?check=true]` | Estado de cada provedor (`up`, `degraded` ou `down`) e o que ele suporta. `check=true` testa todos ao vivo. |
| `POST` | `/v1/inboxes` | Corpo `{"provider":"auto\|mailtm\|maildrop\|dropmail\|guerrilla","name":"opcional"}` |
| `GET` | `/v1/inboxes/{id}` | Dados da caixa |
| `DELETE` | `/v1/inboxes/{id}` | Apaga a caixa no provedor e no Pombal |
| `GET` | `/v1/inboxes/{id}/messages` | Lista as mensagens, da mais recente para a mais antiga |
| `GET` | `/v1/inboxes/{id}/messages/{mid}` | Mensagem completa (texto, HTML, anexos e `extracted`) |
| `DELETE` | `/v1/inboxes/{id}/messages/{mid}` | Apaga a mensagem. Responde 501 se o provedor não suporta. |
| `GET` | `/v1/inboxes/{id}/wait` | Espera uma mensagem. Parâmetros: `timeout`, `from`, `subject`, `since` (RFC3339) e `exclude` (ids separados por vírgula). Responde 408 se nada chegar a tempo. |
| `GET` | `/v1/inboxes/{id}/stream` | Server-Sent Events: emite `event: message` a cada e-mail novo |
| `GET` | `/healthz`, `/readyz` | Saúde (públicas) |

Erros vêm no formato `{"error":{"code":"…","message":"…"}}`:

| Status | Significado |
|--------|-------------|
| 400 | Entrada inválida |
| 404 | Não encontrado |
| 408 | `/wait` sem mensagem a tempo |
| 410 | A caixa expirou no provedor |
| 429 | Limite de requisições do provedor |
| 501 | O provedor não suporta a operação |
| 502 | Provedor fora do ar. Com `auto`, a resposta lista cada tentativa. |

## Como funciona

- Cada provedor implementa a interface `provider.Provider`, em [internal/provider](internal/provider/provider.go).
- Cada provedor tem seu próprio limite de requisições e repete a chamada em caso de 429 ou 5xx.
- Um circuit breaker tira o provedor do modo `auto` depois de 3 falhas seguidas, por 1 minuto.
- Credenciais de cada caixa (JWT, sessão, `sid_token`) ficam no Postgres e **nunca** aparecem na API. Quando o provedor as renova, o Pombal salva de novo.
- O extrator ([internal/extract](internal/extract/extract.go)) encontra códigos OTP e links de confirmação e de redefinição de senha, em português e inglês. Quando o provedor já entrega esses dados (DropMail), os valores dele têm prioridade.

## Desenvolvimento

```bash
make test   # go test -race ./... dentro de um container golang:1.27
make vet    # gofmt + go vet
make fmt
```

Principais variáveis (veja [.env.example](.env.example)):

| Variável | Para que serve |
|----------|----------------|
| `POMBAL_PROVIDERS` | Ordem de preferência do `auto` |
| `DROPMAIL_TOKEN` | Token fixo da DropMail. Vazio, o Pombal gera um. |
| `POMBAL_POLL_INTERVAL` | Intervalo entre consultas ao provedor |
| `POMBAL_MAX_WAIT` | Tempo máximo do `/wait` |
| `POMBAL_STORE` | `postgres` ou `memory` |

> As caixas do Maildrop são públicas: qualquer pessoa que souber o nome lê os e-mails. Não use para nada sensível.
