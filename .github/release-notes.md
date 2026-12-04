### 更新

NAS 和 AI 伺服器要一起更新（版本不同時 NAS 不會派任務給 AI 伺服器）：

```sh
docker compose -f compose.nas.yml pull && docker compose -f compose.nas.yml up -d   # NAS
docker compose -f compose.ai.yml pull && docker compose -f compose.ai.yml up -d     # AI 伺服器
```

第一次安裝見 [README](https://github.com/zoosewu/kara-creator#readme)。
