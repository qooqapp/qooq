# Roadmap

[English](ROADMAP.md) | 繁體中文

接下來打算做的事，大致依照順序。這裡列的都不保證時程。想參與其中一項的話，請先開 issue 談好做法。

## 接下來

- **量 AI agent 部署得好不好。** `scripts/agent-eval.sh` 會讓 Claude Code、Codex 或 Cursor 部署一組範例專案，
  並自己確認每個網址真的打得開。接下來：公布各 agent 的基準數字並定期跑，這樣改了部署 skill 之後，
  就知道是變好還是變差。
- **其他裝置也打得開的位址。** 開了 ingress 之後，`${component.x.endpoint}` 是 `<name>.localhost`
  網址，只有在這台電腦上能用。前端如果拿它當 API 位址，同一個網路裡的手機就連不到。

## 之後

- 每個 Git 分支一個預覽部署，改壞了也不會蓋掉正常的版本。
- 本機網頁介面：看服務、狀態和 log。
- 排程工作（cron）。
- 不改 qooq 程式碼就能新增一種專案的偵測。
- 支援 Podman。
- 對還沒審過的程式碼做更強的隔離：沙箱化的 runtime，以及限制對外連線。
- release 簽章與軟體物料清單（SBOM）。

## 測試

- 對 qooq 從專案讀進來的東西做 fuzz 測試：`qooq.yaml`、上傳的壓縮檔、`${...}` 插值。
- 升級測試：用舊版寫下的資料啟動新版。
- 在 Docker Desktop、OrbStack、Colima 上跑端對端測試，不只 Linux 的 Docker Engine。
- 故障測試：build 到一半 daemon 被殺掉、磁碟寫滿。

## 最近完成的

見 [CHANGELOG](CHANGELOG.md)。
