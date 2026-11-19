#!/usr/bin/env bash
# 產生作品集的截圖 docs/screenshots/（見 AGENTS.md「作品集」）：用自己寫的示範資料建一個臨時曲庫，
# 接假的 AI 伺服器（fakeworker，不需要顯示卡）跑完流程，再用 Playwright 截圖。介面改了就重跑一次。
#
#   npm run screenshots                       # 在 nas/web 裡執行；需要 go、ffmpeg、Noto Sans CJK
#   CHROME=/path/to/chrome npm run screenshots   # 指定 Chromium（預設用 Playwright 安裝的）
set -euo pipefail
web=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$web/../.." && pwd)
work=$(mktemp -d)
port=${PORT:-8797}
font=${FONT:-/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc}
cleanup() {
  kill $(jobs -p) 2>/dev/null || true
  wait 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

(cd "$web" && npm run build >/dev/null)
(cd "$root" && go build -o "$work/kara-nas" ./nas/cmd/kara-nas && go build -o "$work/fakeworker" ./nas/cmd/fakeworker)
mkdir -p "$work/lib/fonts" "$work/videos"
ln -s "$font" "$work/lib/fonts/"

"$work/kara-nas" --library "$work/lib" --listen "127.0.0.1:$port" --tools "$work/tools" --export "$work/export" --init \
  >"$work/nas.log" 2>&1 &
for _ in $(seq 60); do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then break; fi
  sleep 0.5
done
"$work/fakeworker" --nas "http://127.0.0.1:$port" --name pc-4070 >"$work/worker.log" 2>&1 &

# 示範影片：漸層畫面 + 一個音（歌名、演唱者都是自己編的；放進 inbox 時用「演唱者 - 歌名」當檔名）
video() {
  ffmpeg -y -v error -f lavfi -i "gradients=s=1280x720:r=30:d=40:c0=$2:c1=$3:speed=0.01" -f lavfi -i "sine=f=$4:d=40" \
    -shortest -c:v libx264 -pix_fmt yuv420p -c:a aac "$work/videos/$1.mp4"
  mv "$work/videos/$1.mp4" "$work/lib/inbox/"
}
video "架空シンガー - 星屑のメロディ" 0x1b2a6b 0x8a3ab9 440
video "虛構樂團 - 夏夜的約定" 0x0f4c5c 0xe36414 392
video "卡拉OK頻道 - 午後的海風（伴唱版）" 0x0b6e4f 0x08a045 330
video "新人歌手 - 還在找歌詞的歌" 0x3d3d3d 0x8d8d8d 294

node "$web/scripts/screenshots.mjs" "http://127.0.0.1:$port" "$root/docs/screenshots"
