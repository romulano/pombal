#!/usr/bin/env bash
# Teste de fumaça: para cada provedor cria uma caixa, lista mensagens e apaga.
# Uso: ./scripts/smoke.sh [provedor ...]   (padrão: todos de /v1/providers)
set -euo pipefail

cd "$(dirname "$0")/.."
BASE="${POMBAL_URL:-http://127.0.0.1:${POMBAL_PORT:-8080}}"
KEY="${POMBAL_API_KEY:-$(grep -E '^POMBAL_API_KEY=' .env 2>/dev/null | cut -d= -f2-)}"

api() { # método caminho [corpo]
  curl -sS -X "$1" "$BASE$2" -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
       ${3:+--data "$3"} -w '\n%{http_code}'
}
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }

echo "== $BASE"
curl -fsS "$BASE/readyz" >/dev/null && echo "readyz ok"

if [ $# -gt 0 ]; then
  providers="$*"
else
  providers=$(api GET /v1/providers | head -n -1 | json "' '.join(p['name'] for p in d['providers'])")
fi

fail=0
for p in $providers; do
  out=$(api POST /v1/inboxes "{\"provider\":\"$p\"}")
  code=$(tail -n1 <<<"$out"); body=$(head -n -1 <<<"$out")
  if [ "$code" != 201 ]; then
    echo "✗ $p: create HTTP $code $body"; fail=1; continue
  fi
  id=$(json "d['id']" <<<"$body"); addr=$(json "d['address']" <<<"$body")

  out=$(api GET "/v1/inboxes/$id/messages")
  lcode=$(tail -n1 <<<"$out"); count=$(head -n -1 <<<"$out" | json "d.get('count','?')" 2>/dev/null || echo "?")

  dcode=$(api DELETE "/v1/inboxes/$id" | tail -n1)
  if [ "$lcode" = 200 ] && [ "$dcode" = 204 ]; then
    echo "✓ $p: $addr (mensagens: $count)"
  else
    echo "✗ $p: $addr list=$lcode delete=$dcode"; fail=1
  fi
done

echo "== status"
api GET /v1/providers | head -n -1 | json "'\n'.join(f\"  {p['name']:10} {p['state']}\" for p in d['providers'])"
exit $fail
