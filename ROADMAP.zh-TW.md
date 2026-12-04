# Roadmap

[English](ROADMAP.md) | 繁體中文

接下來打算做的事，大致依照順序。這裡列的都不保證時程。想參與其中一項的話，請先開 issue 談好做法。

## 接下來

- **量 AI agent 部署得好不好。** 一組固定的範例專案，加上一支腳本，讓 Claude Code、Codex 或 Cursor
  各自部署每個專案，並確認網址真的打得開。改了部署 skill 之後，就知道是變好還是變差。
- **把 app 分享給網路外面的人。** 一個指令就讓跑著的 app 拿到暫時的公開 HTTPS 網址，方便給別人看。
- **app 資料快照。** 儲存與還原 app 的資料庫，migration 出錯時可以退回去。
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
