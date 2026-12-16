# Manual Walkthrough

English | [繁體中文](WALKTHROUGH.zh-TW.md)

*From nothing installed to "push and it deploys itself", with what you should see at every step. About 10 minutes.*

> For field reference see [DEPLOY-CONFIG.md](DEPLOY-CONFIG.md); for the full operations guide see [USAGE.md](USAGE.md).

## Preparation

**Docker.** On a Mac, open Docker Desktop or OrbStack. On Linux, if you have no Docker yet:

```bash
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker $USER     # then log out and back in, or `docker ps` says "permission denied"
```

`docker ps` should answer without an error before you go on.

**qooq.** One line installs the CLI and the two daemons:

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | sh
```

---

## Stage 1: Start qooq (10 seconds)

```bash
qooq up
qooq status
```

You should see:

```
qooqd          :7777  up
qooq-watcher   :7778  up
```

`qooq up` also prints the URL pattern your apps will get (`http://<name>.localhost`). It is idempotent: if the
daemons are already running, it leaves them alone. All state (databases, logs) lives in `~/.qooq`; nothing is
written to your current directory.

**If it fails**, the message says why and what to run — on Linux that is usually the docker group step above.

## Stage 2: Your first deploy (30 seconds)

```bash
mkdir hello && cd hello
echo '<h1>hello from qooq</h1>' > index.html
qooq deploy .
```

No config file needed: qooq sees `index.html` and serves it with nginx. The first time takes longer because it pulls
the nginx image. It ends with:

```
deployed: http://hello.localhost, http://hello.192.168.1.50.nip.io, http://192.168.1.50:19000
```

- **`hello.localhost`**: open it in a browser on this machine; no hosts file, no DNS.
- **`hello.<LAN IP>.nip.io`**: a phone or another computer on the same network can open it, again with no setup.

Change something and deploy again — same command, same URL:

```bash
echo '<h1>changed</h1>' > index.html
qooq deploy .
```

## Stage 3: Add a database (2 minutes)

A small Node app that reads its database address from the environment:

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

Now ask for a database. This is the whole `qooq.yaml`:

```yaml
version: 1
app: notes
services:
  db:
    type: postgres
```

There is no `build:` section, and none is needed: qooq detects how to build the project (here, Node) exactly as it
would without a `qooq.yaml`. Check it, then deploy:

```bash
qooq manifest validate      # qooq.yaml: ok … detected: node
qooq deploy .
curl http://notes.localhost # database configured
```

qooq started a postgres next to the app (with a generated password that stays the same across redeploys) and gave the
app `DATABASE_URL`, `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD` and `DB_DATABASE`.

A typo is caught before anything is built: `servcies:` or `type: postgress` fails `qooq manifest validate` (and the
deploy) with a "did you mean" hint.

## Stage 4: Values only you know (1 minute)

An API key belongs to whoever deploys, not to the repo. Add this to the same `qooq.yaml`:

```yaml
inputs:
  API_KEY:
    description: Third-party API key, from your provider's dashboard
    required: true
    secret: true
```

```bash
qooq deploy .
```

The deploy stops at **`needs_input`, not `failed`**, before building anything, and prints the exact command to run:

```bash
qooq watch set-input notes API_KEY=abc123      # supply it and it redeploys
qooq watch set-input notes API_KEY=@key.txt    # or read it from a file, keeping it out of shell history
```

The app then sees `API_KEY` as an environment variable. Map it in `run.env` only if the app wants another name
(`run: {env: {STRIPE_SECRET_KEY: "${input.API_KEY}"}}`). Secret values are encrypted in qooq's database, and the
API always shows them as `***`.

## Stage 5: Push to deploy (GitOps)

`qooq deploy .` uploads a folder. qooq can instead watch a git repository and deploy every push by itself.

Make a small repo and a bare repo next to it for the watcher to poll:

```bash
mkdir ~/qooq-demo && cd ~/qooq-demo
echo '<h1>first version</h1>' > index.html
git init -q -b main && git add -A && git commit -qm "first version"
git clone -q --bare . ~/qooq-demo.git
git remote add origin ~/qooq-demo.git && git push -q -u origin main

qooq watch add --name demo --component demo --repo file://$HOME/qooq-demo.git --poll 10
qooq watch get demo
```

`last_build_status` goes from `never` → `building` → `success` within a few seconds; if it fails, `last_build_error`
is in the same output. Now change the page and **run no deploy command at all**:

```bash
echo '<h1>I changed this</h1>' > index.html
git commit -qam "test" && git push -q
# wait 10-30 seconds
curl http://demo.localhost     # the content has changed
```

The watcher sees the new commit → clones → builds → replaces the container. Nobody runs a command along the way.

## Stage 6 (optional): HTTPS on this machine

For things that need a secure context (service workers, the clipboard API):

```bash
qooq down && qooq up --ingress-tls --ingress-tls-issuer internal
curl -k https://hello.localhost      # -k: the certificate is signed by Caddy's own CA
```

**Keep `--ingress-tls-issuer internal`**: the default `acme` goes through Let's Encrypt, which cannot issue certificates
for `.localhost`. The cost of the built-in CA is that each device must trust its root certificate; see
[the TLS section of USAGE.md](USAGE.md#tls).

## Wrapping up

```bash
qooq watch ls                 # what is deployed
qooq watch rm demo            # removes the target and its app
qooq down                     # stop the daemons (your apps keep running)
```

`qooq down` does **not** stop the apps you deployed; they are containers, not child processes of the daemons. The next
`qooq up` picks them back up.

---

## When you are stuck

| Symptom | Usually |
|---|---|
| `qooq up` on Linux says permission denied | Your user is not in the `docker` group yet: `sudo usermod -aG docker $USER`, then log out and back in |
| `qooq up` on Linux says docker is not running | `sudo systemctl start docker` |
| `qooq up` on a Mac says docker is not responding | Docker Desktop / OrbStack is not open |
| `deploy failed: …` | The line after it is the reason; `qooq watch build-log <name>` shows the full build output when there is one |
| `qooq manifest validate` says `no build: section` | The project has no Dockerfile and nothing qooq recognizes; add a Dockerfile or `build: {template: …}` |
| Status `needs_input` | Nothing is broken; a value is missing. See stage 4 |
| An app's URL returns 502 | The app is not running yet, or listens on a different port than qooq expects; `qooq watch logs <name>` |
| Build succeeds but the container dies right after starting | The path the app writes to is not covered by a volume, or `USER <non-root>` lacks permission. See [Files and Volumes in DEPLOY-CONFIG](DEPLOY-CONFIG.md#files-and-volumes) |

For more, see [the FAQ in USAGE.md](USAGE.md#faq).
