# 安全政策

[English](SECURITY.md) | 繁體中文

## 回報漏洞

安全問題請不要開公開的 issue，改用私下管道回報：

- **Email：** qooqapp1010@gmail.com
- 或本 repo *Security* 分頁裡 GitHub 的 **Report a vulnerability** 按鈕

請附上你發現的問題、重現步驟和版本（`qooq --version`、`qooqd -version`）。
收到後會回信確認；修正版發佈之後，這份回報就可以公開。

## 範圍

涵蓋 [qooqapp/qooq](https://github.com/qooqapp/qooq)（qooqd、qooq-watcher、部署 skill、`install.sh`）
與 [qooqapp/qooq-cli](https://github.com/qooqapp/qooq-cli) 的程式碼。

部署一個專案就是在你的機器上執行它的程式碼，所以「部署了不可信的專案」本身不算漏洞，
安全模型見 [ARCHITECTURE](docs/ARCHITECTURE.zh-TW.md#安全模型)。

## 支援的版本

只修在最新的 release。

## 驗證下載的版本

從 v0.7.8 起，每個安裝包都附有 build provenance attestation（GitHub 簽署的聲明：這個檔案是本 repo
的 release workflow 從哪個 commit 建出來的），以及列出其中 Go 套件的 SPDX SBOM（`<安裝包>.sbom.json`）。

```sh
gh attestation verify qooq_0.7.8_linux_amd64.tar.gz -R qooqapp/qooq
gh attestation verify qooq-cli_0.7.6_linux_amd64.tar.gz -R qooqapp/qooq-cli
```

`install.sh` 本來就會拒絕跟 `checksums.txt` 對不上的安裝包；attestation 多證明了「是誰建的」，
這是放在同一個頁面上的 checksum 證明不了的。
