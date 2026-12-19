#!/usr/bin/env bash
# WorkBuddy2API Panel 一键停止（Linux / macOS 终端）
# 用法：bash stop.sh
set -u

cd "$(dirname "$0")" || exit 1
PORT=$(python3 -c 'import json;print(str(json.load(open("config.json")).get("listen","0.0.0.0:8766")).rsplit(":",1)[-1])' 2>/dev/null || echo 8766)

if [ -f data/wb2api.pid ]; then
  PID=$(cat data/wb2api.pid)
  if kill -0 "$PID" 2>/dev/null; then
    kill "$PID" && echo "[OK] 已停止 PID $PID"
  else
    echo "[INFO] PID $PID 已不在"
  fi
  rm -f data/wb2api.pid
fi

# 清理残留监听（ss / lsof，都不在则跳过）
PIDS=""
if command -v ss >/dev/null 2>&1; then
  PIDS=$(ss -ltnp 2>/dev/null | grep -E "[:.]$PORT[[:space:]]" | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u)
elif command -v lsof >/dev/null 2>&1; then
  PIDS=$(lsof -nP -t -iTCP:"$PORT" -sTCP:LISTEN 2>/dev/null | sort -u)
fi
if [ -n "$PIDS" ]; then
  kill $PIDS && echo "[OK] 已停止残留监听: $(echo "$PIDS" | tr '\n' ' ')"
fi

echo "[DONE]"
