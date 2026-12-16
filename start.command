#!/bin/bash
# WorkBuddy2API Panel 一键启动（macOS 双击运行）
set -u

cd "$(dirname "$0")" || exit 1

# 从 config.json 读端口与密钥，避免硬编码
PORT=$(python3 -c 'import json;print(json.load(open("config.json")).get("listen","0.0.0.0:8766").rsplit(":",1)[-1])' 2>/dev/null || echo 8766)
KEY=$(python3 -c 'import json;print(json.load(open("config.json")).get("api_key",""))' 2>/dev/null || echo "")

# 已运行则只打开面板，不重复启动
if lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  echo "[OK] 服务已在运行，打开面板..."
  open "http://127.0.0.1:$PORT/panel/"
  exit 0
fi

# 二进制不存在则自动编译
if [ ! -x ./wb2api ]; then
  echo "[BUILD] 编译中..."
  go build -o wb2api ./cmd/server || exit 1
fi

mkdir -p data
echo "[START] 启动服务，日志 -> data/wb2api.log"
nohup ./wb2api >> data/wb2api.log 2>&1 &
echo $! > data/wb2api.pid

# 等端口就绪（最多 15 秒）
for i in $(seq 1 30); do
  if lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    echo "[OK] 面板: http://127.0.0.1:$PORT/panel/"
    echo "[KEY] 面板密钥: $KEY"
    open "http://127.0.0.1:$PORT/panel/"
    exit 0
  fi
  sleep 0.5
done

echo "[FAIL] 启动超时，日志末尾："
tail -n 40 data/wb2api.log
exit 1
