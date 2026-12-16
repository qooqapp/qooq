# 手動走一遍

[English](WALKTHROUGH.md) | 繁體中文

*從什麼都沒裝，到「push 完就自動部署」，每一步都有「你應該看到什麼」。約 10 分鐘。*

> 欄位參考見 [DEPLOY-CONFIG.md](DEPLOY-CONFIG.zh-TW.md)；完整操作見 [USAGE.md](USAGE.zh-TW.md)。

## 準備

**Docker。** Mac 上打開 Docker Desktop 或 OrbStack。Linux 上如果還沒有 Docker：

```bash
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker $USER     # 之後要登出再登入，否則 `docker ps` 會說 "permission denied"
```

繼續之前，`docker ps` 要能不報錯地執行。

**qooq。** 一行裝好 CLI 和兩個 daemon：

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | sh
```

---

## 第一關：啟動 qooq（10 秒）

```bash
qooq up
qooq status
```

應該看到：

```
qooqd          :7777  up
qooq-watcher   :7778  up
```

`qooq up` 也會印出 app 會拿到的網址格式（`http://<名字>.localhost`）。它是 idempotent 的，已經在跑就不動。
所有 state（資料庫、log）都在 `~/.qooq`，不會在你當下的目錄寫任何東西。

**起不來的話**，訊息會說原因和該跑什麼——Linux 上通常就是上面 docker 群組那一步。

## 第二關：第一次部署（30 秒）

```bash
mkdir hello && cd hello
echo '<h1>hello from qooq</h1>' > index.html
qooq deploy .
```

不用設定檔：qooq 看到 `index.html`，就用 nginx 服務它。第一次比較久，因為要拉 nginx image。最後會印出：

```
deployed: http://hello.localhost, http://hello.192.168.1.50.nip.io, http://192.168.1.50:19000
```

- **`hello.localhost`**：在這台機器的瀏覽器直接打開，不用改 hosts、不用設 DNS。
- **`hello.<區網IP>.nip.io`**：同網段的手機或別台電腦也打得開，一樣不用設定。

改點東西再部署一次——同一個指令、同一個網址：

```bash
echo '<h1>changed</h1>' > index.html
qooq deploy .
```

## 第三關：加一個資料庫（2 分鐘）

一個從環境變數讀資料庫位址的小 Node app：

```bash
mkdir ~/notes && cd ~/notes
cat > package.json <<'EOF'
{ "name": "notes", "scripts": { "start": "node server.js" } }
EOF
cat > server.js <<'EOF'
require('http').createServer((req, res) => {
  res.end(process.env.DATABASE_URL ? 'database configured\n' : 'no database\n')
}).listen(process.env.PORT || 3000)
EOF
```

接著要一個資料庫。整份 `qooq.yaml` 就這樣：

```yaml
version: 1
app: notes
services:
  db:
    type: postgres
```

沒有 `build:` 區塊，也不需要：qooq 會偵測怎麼 build 這個專案（這裡是 Node），跟沒有 `qooq.yaml` 時完全一樣。
先檢查，再部署：

```bash
qooq manifest validate      # qooq.yaml: ok … detected: node
qooq deploy .
curl http://notes.localhost # database configured
```

qooq 在 app 旁邊起了一個 postgres（密碼自動產生，重新部署也不會變），並把 `DATABASE_URL`、`DB_HOST`、`DB_PORT`、
`DB_USER`、`DB_PASSWORD`、`DB_DATABASE` 給了 app。

打錯字會在 build 之前就被抓到：`servcies:` 或 `type: postgress` 會讓 `qooq manifest validate`（以及部署）失敗，
並提示「did you mean」。

## 第四關：只有你知道的值（1 分鐘）

API key 屬於部署的人，不屬於 repo。在同一份 `qooq.yaml` 加上：

```yaml
inputs:
  API_KEY:
    description: 第三方 API key，到供應商的後台拿
    required: true
    secret: true
```

```bash
qooq deploy .
```

部署會停在 **`needs_input`，不是 `failed`**，而且什麼都還沒 build，並印出要跑的那一行指令：

```bash
qooq watch set-input notes API_KEY=abc123      # 補上就自動重新部署
qooq watch set-input notes API_KEY=@key.txt    # 或從檔案讀，不留在 shell history
```

之後 app 會在環境變數裡看到 `API_KEY`。只有 app 要的名字不一樣時，才需要在 `run.env` 對應
（`run: {env: {STRIPE_SECRET_KEY: "${input.API_KEY}"}}`）。secret 的值在 qooq 的資料庫裡是加密的，API 一律顯示 `***`。

## 第五關：push 就部署（GitOps）

`qooq deploy .` 是上傳一個資料夾。qooq 也可以改成盯著一個 git repo，每次 push 都自己部署。

做一個小 repo，再在旁邊做一個 bare repo 讓 watcher 輪詢：

```bash
mkdir ~/qooq-demo && cd ~/qooq-demo
echo '<h1>first version</h1>' > index.html
git init -q -b main && git add -A && git commit -qm "first version"
git clone -q --bare . ~/qooq-demo.git
git remote add origin ~/qooq-demo.git && git push -q -u origin main

qooq watch add --name demo --component demo --repo file://$HOME/qooq-demo.git --poll 10
qooq watch get demo
```

幾秒內 `last_build_status` 會從 `never` → `building` → `success`；失敗的話 `last_build_error` 就在同一個輸出裡。
接著改頁面，**不要跑任何部署指令**：

```bash
echo '<h1>I changed this</h1>' > index.html
git commit -qam "test" && git push -q
# 等 10–30 秒
curl http://demo.localhost     # 內容變了
```

watcher 看到新 commit → clone → build → 換掉容器，中間沒有人下指令。

## 第六關（選用）：這台機器上的 HTTPS

需要 secure context 的東西（service worker、clipboard API）：

```bash
qooq down && qooq up --ingress-tls --ingress-tls-issuer internal
curl -k https://hello.localhost      # -k：憑證是 Caddy 自己的 CA 簽的
```

**不要省略 `--ingress-tls-issuer internal`**：預設的 `acme` 走 Let's Encrypt，它不會簽 `.localhost`。
內建 CA 的代價是每台連進來的裝置都要信任它的根憑證，詳見 [USAGE.md 的 TLS 一節](USAGE.zh-TW.md#tls)。

## 收尾

```bash
qooq watch ls                 # 部署了哪些
qooq watch rm demo            # 移除 target 和它的 app
qooq down                     # 停 daemon（你的 app 繼續跑）
```

`qooq down` **不會**停掉你部署的 app——它們是容器，不是 daemon 的子程序。下次 `qooq up` 會自動接回來。

---

## 卡住的時候

| 症狀 | 通常是 |
|---|---|
| Linux 上 `qooq up` 說 permission denied | 你的帳號還不在 `docker` 群組：`sudo usermod -aG docker $USER`，然後登出再登入 |
| Linux 上 `qooq up` 說 docker 沒在跑 | `sudo systemctl start docker` |
| Mac 上 `qooq up` 說 docker 沒回應 | Docker Desktop / OrbStack 沒開 |
| `deploy failed: …` | 後面那句就是原因；有 build 輸出時，`qooq watch build-log <名字>` 看完整內容 |
| `qooq manifest validate` 說 `no build: section` | 專案沒有 Dockerfile，也沒有 qooq 認得的檔案；加一個 Dockerfile 或 `build: {template: …}` |
| 狀態是 `needs_input` | 沒壞，是缺值。見第四關 |
| app 的網址回 502 | app 還沒起來，或聽的 port 跟 qooq 以為的不同；看 `qooq watch logs <名字>` |
| build 成功但容器一啟動就死 | app 寫入的路徑沒有 volume，或 `USER <非 root>` 沒權限。見 [DEPLOY-CONFIG 的 Files 與 Volumes](DEPLOY-CONFIG.zh-TW.md#files-與-volumes) |

更多見 [USAGE.md 的常見問題](USAGE.zh-TW.md#常見問題)。
