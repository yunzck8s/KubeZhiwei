#!/usr/bin/env bash
# Agent 诊断 eval 回归脚本：逐 case 调 /api/agent/chat，按关键词命中判定
# 用法: ./run.sh [kubea_base_url]   （默认 http://127.0.0.1:19090）
set -u
BASE="${1:-http://127.0.0.1:19090}"
DIR="$(cd "$(dirname "$0")" && pwd)"
RESULTS="$DIR/results"
mkdir -p "$RESULTS"

pass=0; fail=0; total=0
for case_file in "$DIR"/cases/*.json; do
  name=$(jq -r .name "$case_file")
  question=$(jq -r .question "$case_file")
  ctx=$(jq -c .context "$case_file")
  total=$((total + 1))

  # 聚合 SSE 的 message_delta 为最终回答
  answer=$(curl -sN -X POST "$BASE/api/agent/chat" \
    -H 'content-type: application/json' \
    -d "{\"message\":$(jq -n --arg q "$question" '$q'),\"context\":$ctx}" \
    --max-time 600 \
    | sed -n 's/^data: //p' | jq -r 'select(.text?) | .text' 2>/dev/null | tr -d '\n')
  echo "$answer" > "$RESULTS/$name.txt"

  hit_all=1
  while IFS= read -r kw; do
    [ -z "$kw" ] && continue
    if ! grep -qi "$kw" "$RESULTS/$name.txt"; then
      hit_all=0; echo "  [MISS] $name 缺少关键词: $kw"
    fi
  done < <(jq -r '.expect_keywords[]' "$case_file")

  if [ "$hit_all" = "1" ]; then pass=$((pass + 1)); echo "[PASS] $name"; else fail=$((fail + 1)); echo "[FAIL] $name（完整回答见 results/$name.txt）"; fi
done
echo "-----"
echo "total=$total pass=$pass fail=$fail"
[ "$fail" = "0" ]
