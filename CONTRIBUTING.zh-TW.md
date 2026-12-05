# 參與 qooq 開發

[English](CONTRIBUTING.md) | 繁體中文

謝謝你願意幫忙。回報 bug、修正、文件、支援新的專案類型都歡迎。

## 開始之前

- **發現 bug？** 用 bug 範本開 issue。附上 `qooq --version`、`qooqd -version`，以及
  `qooq watch build-log <name>` 或 `qooq watch logs <name>` 的輸出（`<name>` 是 `qooq watch ls` 裡的服務名稱），
  通常就能看出大半原因。
- **想加比較大的功能？** 先開 issue 說明想做什麼，方向談好再動手，免得白做。
  已規劃的項目見 [ROADMAP](ROADMAP.zh-TW.md)。
- **安全問題？** 請不要開公開 issue，見 [SECURITY](SECURITY.zh-TW.md)。

## 環境準備

需要 Go（版本見 `go.mod`）、能正常執行 `docker ps` 的 Docker，以及 git。

qooq 分成兩個 repo，並排開發：

| Repo | 內容 |
|---|---|
| [qooq](https://github.com/qooqapp/qooq)（本 repo） | daemon `qooqd` 與 `qooq-watcher`、部署 skill、`install.sh` |
| [qooq-cli](https://github.com/qooqapp/qooq-cli) | 命令列工具 `qooq` |

```bash
git clone https://github.com/qooqapp/qooq
git clone https://github.com/qooqapp/qooq-cli
cd qooq
make build                              # bin/qooqd、bin/qooq-watcher
make -C ../qooq-cli workspace build     # ../qooq-cli/bin/qooq，用本 repo 的原始碼 build
```

`make workspace` 會產生一個 `go.work`（不進 git），讓 CLI 用你本機的 qooq，而不是 `go.mod` 釘住的已發版版本。

想試自己 build 的版本、又不想取代已安裝的 qooq：

```bash
qooq down
QOOQ_BIN_DIR=$PWD/bin ../qooq-cli/bin/qooq up
```

## 測試

| 指令 | 什麼時候跑 |
|---|---|
| `make check` | 每次。vet、gofmt，以及 [ARCHITECTURE](docs/ARCHITECTURE.zh-TW.md) 說明的依賴邊界 |
| `make test` | 每次。帶 `-race` 的單元測試 |
| `make smoke` | 改到部署會經過的程式時。真的 Docker、git、HTTP，約 1 分鐘 |
| `make smoke-multi` | 改到 watcher、port、健康檢查或 `${...}` 插值時 |
| `make lint` | 每次。golangci-lint，設定在 `.golangci.yml` |
| `make upgrade-test` | 改到會被存下來的東西時（資料庫、label、檔案位置）：上一個版本的資料必須繼續能用 |
| `make failure-test` | 改到 build 怎麼執行、中斷或重試時 |
| `make fuzz` | 改到上傳、`qooq.yaml` 或 `${...}` 的讀取方式時 |
| `scripts/agent-eval.sh` | 改到部署 skill 時：讓真的 AI agent 部署範例專案並確認網址。每個專案會用掉一個 agent session，見 `--help` |

除了 agent 評測，CI 全部都會跑（fuzz 只跑種子輸入）。smoke 測試如果是自己啟動 qooq 的，結束時會關掉；但如果 7777／7778 已經有 qooq 在跑，
它會直接沿用。想測自己 build 的版本，先把原本的 qooq 停掉。

修 bug 的測試，在拿掉修正後應該要失敗。如果修法是「在某處呼叫某個 helper」，測試要走那個呼叫點，不能只測 helper。

## 寫程式時

- 小修正以外的改動，**先讀 [ARCHITECTURE](docs/ARCHITECTURE.zh-TW.md)**。這個 repo 刻意用兩種風格
  （qooqd：chi/slog/bbolt；watcher：fx/weedbox/gin/gorm），改哪一邊就照哪一邊的寫法。
- **使用者文件有兩種語言。** `README`、`docs/USAGE`、`docs/DEPLOY-CONFIG`、`docs/WALKTHROUGH`、
  `docs/ARCHITECTURE` 和各範例的 README 都有英文 `X.md` 與繁中 `X.zh-TW.md`，兩邊都要改。
  寫不了其中一種的話，在 PR 裡說一聲，我們會補上。
- 改了 API 路由或 DTO？手動同步 `internal/api/openapi.yaml` 或 `internal/watcher/openapi.yaml`，
  並用它 build 一次 qooq-cli（`make -C ../qooq-cli workspace build`）。
- commit message 用英文：標題簡短說明使用者會看到什麼改變（例如 “Keep the LAN address when only a VPN tunnel
  is left”），內文說明原因。

## Pull request

一個 PR 只做一件事，CI 必須通過。說明改了什麼、為什麼、怎麼驗證的，PR 範本會提示你。

送出貢獻即表示你同意以 [Apache License 2.0](LICENSE) 授權，並遵守[行為準則](CODE_OF_CONDUCT.md)。
