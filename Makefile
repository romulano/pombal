# Tudo roda em Docker: não é preciso ter Go instalado.
GO_IMAGE ?= golang:1.27
GO_RUN    = docker run --rm -u $$(id -u):$$(id -g) -e HOME=/tmp -e GOCACHE=/tmp/.cache/go-build \
            -e GOMODCACHE=/tmp/.cache/mod -e GOFLAGS=-buildvcs=false \
            -v pombal-gocache:/tmp/.cache -v $(CURDIR):/src -w /src $(GO_IMAGE)

.PHONY: help env up down logs ps build gocache test vet fmt tidy smoke

help: ## Lista os alvos
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-8s %s\n", $$1, $$2}'

env: ## Cria .env com segredos aleatórios (não sobrescreve)
	@if [ -f .env ]; then echo ".env já existe"; else \
	  sed -e "s/^POMBAL_API_KEY=.*/POMBAL_API_KEY=$$(openssl rand -hex 24)/" \
	      -e "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$$(openssl rand -hex 24)/" .env.example > .env && \
	  chmod 600 .env && echo ".env criado"; fi

up: env ## Sobe API + Postgres
	docker compose up -d --build --wait

down: ## Para tudo (mantém o volume do banco)
	docker compose down

logs: ## Segue os logs da API
	docker compose logs -f api

ps: ## Status dos containers
	docker compose ps

build: ## Builda a imagem
	docker compose build

gocache:
	@docker volume create pombal-gocache >/dev/null
	@docker run --rm -v pombal-gocache:/c alpine chown $$(id -u):$$(id -g) /c

test: gocache ## Testes unitários com -race
	$(GO_RUN) go test -race -count=1 ./...

vet: gocache ## go vet + checagem de gofmt
	$(GO_RUN) sh -c 'test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1); go vet ./...'

fmt: gocache ## Formata o código
	$(GO_RUN) gofmt -w .

tidy: gocache ## go mod tidy
	$(GO_RUN) go mod tidy

smoke: ## Teste de fumaça contra a API rodando (provedores reais)
	./scripts/smoke.sh
