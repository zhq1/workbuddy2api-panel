#!/usr/bin/env bash
# WorkBuddy2API Panel 一键启动（Linux / macOS 终端；Docker 用 docker compose）
# 用法：bash start.sh   （或 chmod +x 后 ./start.sh）
# 与 start.command 的区别：不依赖 macOS 的 open/lsof，改用 ss/python3，
# 无头服务器与 systemd 环境同样可用。
set -u

cd "$(dirname "$0")" || exit 1
HERE=$(pwd -P)

PORT=$(python3 -c 'import json;print(str(json.load(open("config.json")).get("listen","0.0.0.0:8766")).rsplit(":",1)[-1])' 2>/dev/null || echo 8766)
KEY=$(python3 -c 'import json;print(json.load(open("config.json")).get("api_key",""))' 2>/dev/null || echo "")

# 端口占用检查：优先 ss，退回 lsof，都没有则跳过（启动失败时日志会说明）。
listeners() {
  if command -v ss >/dev/null 2>&1; then
    ss -ltnp 2>/dev/null | grep -E "[:.]$PORT[[:space:]]" | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u
  elif command -v lsof >/dev/null 2>&1; then
    lsof -nP -iTCP:"$PORT" -sTCP:LISTEN -t 2>/dev/null | sort -u
  fi
}

PIDS=$(listeners)
if [ -n "$PIDS" ]; then
  echo "[OK] 服务已在运行（端口 ${PORT}，pid: $(echo "$PIDS" | tr '\n' ' ')）"
  echo "[OK] 面板: http://127.0.0.1:$PORT/panel/"
  [ -n "$KEY" ] && echo "[KEY] 面板密钥: $KEY"
  exit 0
fi

if [ ! -x ./wb2api ]; then
  echo "[BUILD] 编译中..."
  go build -o wb2api ./cmd/server || exit 1
fi

mkdir -p data
echo "[START] 启动服务，日志 -> data/wb2api.log"
nohup ./wb2api >> data/wb2api.log 2>&1 &
echo $! > data/wb2api.pid

for i in $(seq 1 30); do
  if [ -n "$(listeners)" ]; then
    echo "[OK] 面板: http://127.0.0.1:$PORT/panel/"
    [ -n "$KEY" ] && echo "[KEY] 面板密钥: $KEY"
    exit 0
  fi
  sleep 0.5
done

echo "[FAIL] 启动超时，日志末尾："
tail -n 40 data/wb2api.log
exit 1
