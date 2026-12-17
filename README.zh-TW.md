# qooq

**AI agent 剛寫好的專案，一個指令就部署在你自己的電腦上。**

![在沒有任何設定的 Node 專案執行 qooq deploy .：建置、啟動並印出網址](docs/assets/qooq-demo.gif)

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | sh
qooq up          # 在背景啟動 qooq
qooq deploy .    # 建置並執行目前的目錄，印出網址
```

不用寫 Dockerfile，也不用管 port 或 proxy：qooq 會判斷專案類型、建置、確認網址真的打得開，並讓它持續運作。
Claude Code、Codex、Cursor 都能用。以 Apache 2.0 授權開源；建置和執行都在你的電腦上，程式碼不會傳出去。

[English](README.md) | 繁體中文

## 特色

- **不用設定** — 看專案的檔案就知道怎麼建置：Next.js、Vite/React、Express、FastAPI、Flask、
  Django、Go、Rust、Rails、Laravel、Spring Boot、.NET、靜態網站，已經有 Dockerfile 也能直接用。
- **要細調時只要一個檔** — `qooq.yaml` 設定建置、port、健康檢查、資源上限和資料庫，跟程式碼一起 commit。
- **資料庫一行搞定** — PostgreSQL、MySQL、MariaDB、Redis、MongoDB。重新部署資料還在，
  `DATABASE_URL` 自動幫你填好。
- **機密不進建置** — 在 `inputs:` 列出 app 需要的金鑰，部署時再填。`.env` 不會被上傳。
- **自己修復** — app 當掉會自動重啟，新版起不來就換回上一個正常的版本。
- **每個 app 都有名字** — 用 `http://my-app.localhost` 打開，不用記 port（內建反向代理）。
  重新部署後網址不變。
- **push 就部署** — 可以選擇監看 Git repo，每次 push 自動重新部署（GitOps）。
- **多個專案一起跑** — `qooq.stack.yaml` 依順序部署，並自動把彼此串起來。
- **為 AI agent 設計** — Claude Code、Codex、Cursor 共用一個部署 skill，回報成功前會先實際打開網址確認；
  另有 MCP server（`qooq mcp`）。

## 系統需求

- macOS 或 Linux（amd64／arm64）
- Docker（Docker Desktop、OrbStack、Colima 或 Docker Engine），`docker ps` 要能正常執行；或 Podman，
  `podman ps` 要能正常執行（Linux 上還要 `systemctl --user enable --now podman.socket`）
- Windows：請用 WSL2，AI agent 也要在 WSL2 裡執行（部署 skill 的腳本是 bash）

Linux 上還沒有 Docker？下面兩行會裝好 Docker Engine 並讓你的帳號能用它（第二行之後要登出再登入，
否則 `docker ps` 會回 "permission denied"）：

```bash
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker $USER
```

## 快速開始

### 1. 安裝

最上面那行安裝指令會把 `qooq` 放進 `/usr/local/bin`。沒有那裡的寫入權限？改裝到自己的家目錄：

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | PREFIX=~/.local/bin sh
```

### 2. 啟動

```bash
qooq up    # 在背景執行，資料都放在 ~/.qooq
```

想要開機登入後自動啟動，執行一次 `qooq service install`。

### 3. 部署

在專案目錄下執行（不需要 Git）：

```bash
qooq deploy .
# deployed: http://my-app.localhost, http://my-app.192.168.1.20.nip.io
```

第一個網址在這台電腦上用，第二個給同一個網路裡的其他裝置用。
改完程式再跑一次就會更新；內容沒變就不會重新建置。

**也可以交給 AI agent。** 安裝 skill 後，在專案目錄開一個新的對話，請它部署。它跑的就是同一個
`qooq deploy .`，接著自己打開網址，回應 2xx 才回報成功；想要 push 就自動重新部署，跟它說一聲，它會改設定成 GitOps：

```bash
qooq skill install qooq-deploy                 # Claude Code
qooq skill install qooq-deploy --agent codex   # Codex
qooq skill install qooq-deploy --agent cursor  # Cursor
```

其他接上 agent 的方式：

- **Claude Code plugin**（沒裝 qooq 的話會一起裝）：
  `/plugin marketplace add qooqapp/qooq`，接著 `/plugin install qooq-deploy@qooq`
- **MCP 工具**（部署、列出服務、看日誌和建置輸出、存 secret）：
  `qooq mcp install`，Cursor 或 Codex 加上 `--agent cursor`／`--agent codex`。
  Claude Code plugin 已經內建，不用另外裝。

## 常用指令

| 指令 | 用途 |
|---|---|
| `qooq watch ls` | 列出所有服務和最近一次部署的結果 |
| `qooq watch build-log <name>` | 建置輸出，部署失敗時看這個 |
| `qooq watch logs <name> -f` | app 自己的輸出 |
| `qooq watch stop <name>` / `start <name>` | 停止／啟動服務 |
| `qooq watch rm <name>` | 移除服務，**連同資料（包含資料庫）一起刪除** |
| `qooq down` | 停止 qooq（已部署的服務會繼續跑） |

### 設定

```bash
qooq config                          # 看目前的設定
qooq config set ingress.port 8080    # <name>.localhost 用的 port（預設 80；設 0 = 改用 IP:port）
qooq config set access local         # local：只有這台電腦；lan（預設）：同網路的裝置也能連
qooq config set output detailed      # qooq deploy 列出每個步驟和細節（預設：simple）
```

設定存在 `~/.qooq/config.yaml`。`ingress.port` 和 `access` 在下次啟動 qooq 時生效（`qooq down && qooq up`）；
`output` 下一次部署就生效。

## 運作方式

```
原始碼 ──► qooq-watcher ──► qooqd ──► 容器／原生程序
           偵測、建置、驗證     執行、重啟、健康檢查
```

| 元件 | 負責什麼 |
|---|---|
| **qooqd** | 在這台電腦上跑服務：啟動與停止、重啟、健康檢查、資源上限、`<name>.localhost` 路由 |
| **qooq-watcher** | 把原始碼變成跑起來的服務：偵測專案、建置 image、部署並驗證、監看 Git |
| **qooq**（[qooq-cli](https://github.com/qooqapp/qooq-cli)） | 命令列工具和 AI agent skill |

每個元件都是單一 Go 執行檔，沒有 C 相依（無 CGO）。兩個 daemon 預設只聽 `127.0.0.1`。
部署一個專案就是在你的電腦上執行它的程式碼，所以只部署你信任的程式碼。

## 文件

所有文件都有英文和繁體中文版。

| 文件 | 內容 |
|---|---|
| [WALKTHROUGH](docs/WALKTHROUGH.zh-TW.md) | 入門教學，每一步都寫了你應該看到什麼 |
| [USAGE](docs/USAGE.zh-TW.md) | 完整操作手冊：部署、GitOps、stack、備份、疑難排解 |
| [DEPLOY-CONFIG](docs/DEPLOY-CONFIG.zh-TW.md) | `qooq.yaml` 每個欄位的說明 |
| [qooq.reference.yaml](docs/qooq.reference.zh-TW.yaml) | 附完整註解的設定範例 |
| [ARCHITECTURE](docs/ARCHITECTURE.zh-TW.md) | 架構和安全模型 |
| [examples/](examples/) | 13 個可以直接跑的專案：其中四個完全不用設定，`todo-stack` 示範兩個專案一起部署 |

## 參與開發

歡迎回報 bug、修正程式或改善文件，請看 [CONTRIBUTING](CONTRIBUTING.zh-TW.md)。接下來的規劃在
[ROADMAP](ROADMAP.zh-TW.md)，各版本的變更在 [CHANGELOG](CHANGELOG.md)。

## 從原始碼建置

```bash
make build     # 產生 bin/qooqd、bin/qooq-watcher
make test      # 單元測試（-race）
make check     # 靜態分析與依賴邊界檢查
make smoke     # 端對端測試（需要 Docker）
```

## 授權

[Apache License 2.0](LICENSE)
