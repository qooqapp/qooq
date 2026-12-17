# qooq

**Deploy what your AI agent just wrote, on your own machine, in one command.**

![qooq deploy . on a Node app with no config: it builds, runs and prints the URL](docs/assets/qooq-demo.gif)

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | sh
qooq up          # start qooq in the background
qooq deploy .    # build and run the current directory, print its URL
```

No Dockerfile, no ports, no proxy: qooq detects the project, builds it, checks that it answers,
and keeps it running. Works with Claude Code, Codex and Cursor. Open source under Apache 2.0;
everything is built and run on your machine, and your code never leaves it.

English | [繁體中文](README.zh-TW.md)

## Features

- **No config needed** — reads the project's files and works out how to build it: Next.js,
  Vite/React, Express, FastAPI, Flask, Django, Go, Rust, Rails, Laravel, Spring Boot, .NET,
  static sites, or your own Dockerfile.
- **One file when you want control** — `qooq.yaml` sets the build, ports, health checks,
  resource limits and databases, and is committed with your code.
- **Databases in one line** — PostgreSQL, MySQL, MariaDB, Redis, MongoDB. Data survives
  redeploys, and `DATABASE_URL` is filled in for you.
- **Secrets stay out of the build** — list the keys your app needs under `inputs:` and enter
  them at deploy time. `.env` files are never uploaded.
- **Fixes itself** — restarts an app that crashes, and puts the last working version back when
  a new one will not start.
- **Every app gets a name** — open `http://my-app.localhost` instead of remembering ports
  (built-in reverse proxy). Redeploys keep the same address.
- **Deploy on push** — optionally watch a Git repository and redeploy on every push (GitOps).
- **Several projects together** — `qooq.stack.yaml` deploys them in order and connects them.
- **Built for AI agents** — one deploy skill for Claude Code, Codex and Cursor that opens the
  URL before reporting success, plus an MCP server (`qooq mcp`).

## Requirements

- macOS or Linux (amd64 / arm64)
- Docker (Docker Desktop, OrbStack, Colima or Docker Engine), with `docker ps` working — or Podman, with
  `podman ps` working (on Linux, also `systemctl --user enable --now podman.socket`)
- Windows: use WSL2, and run your AI agent inside WSL2 too (the deploy skill's scripts are bash)

No Docker yet on Linux? This installs Docker Engine and lets your user run it (log out and back in after the
second line, or `docker ps` answers "permission denied"):

```bash
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker $USER
```

## Quick start

### 1. Install

The install line at the top puts `qooq` in `/usr/local/bin`. No write access there? Install into
your home directory instead:

```bash
curl -fsSL https://raw.githubusercontent.com/qooqapp/qooq/main/install.sh | PREFIX=~/.local/bin sh
```

### 2. Start

```bash
qooq up    # runs in the background; data is kept in ~/.qooq
```

To start qooq automatically at login, run `qooq service install` once.

### 3. Deploy

From the project directory (no Git needed):

```bash
qooq deploy .
# deployed: http://my-app.localhost, http://my-app.192.168.1.20.nip.io
```

The first address works on this machine, the second from other devices on the same network.
Run it again after a change to redeploy; if nothing changed, nothing is rebuilt.

**Or let your AI agent do it.** Install the skill, open a new session in the project directory
and ask it to deploy. It runs the same `qooq deploy .`, then opens the URL itself and reports
success only on a 2xx; ask it for redeploy-on-push and it sets up GitOps instead:

```bash
qooq skill install qooq-deploy                 # Claude Code
qooq skill install qooq-deploy --agent codex   # Codex
qooq skill install qooq-deploy --agent cursor  # Cursor
```

Other ways to connect an agent:

- **Claude Code plugin** (also installs qooq if it is missing):
  `/plugin marketplace add qooqapp/qooq`, then `/plugin install qooq-deploy@qooq`
- **MCP tools** (deploy, list services, read logs and build output, store secrets):
  `qooq mcp install`, with `--agent cursor` or `--agent codex` for those agents.
  The Claude Code plugin already includes them.

## Everyday commands

| Command | What it does |
|---|---|
| `qooq watch ls` | List services and how their last deploy went |
| `qooq watch build-log <name>` | Build output, when a deploy fails |
| `qooq watch logs <name> -f` | The app's own output |
| `qooq watch stop <name>` / `start <name>` | Stop / start a service |
| `qooq watch rm <name>` | Remove a service **and its data, including databases** |
| `qooq down` | Stop qooq (deployed services keep running) |

### Settings

```bash
qooq config                          # show the current settings
qooq config set ingress.port 8080    # port for <name>.localhost (default 80; 0 = use IP:port instead)
qooq config set access local         # local: this machine only; lan (default): also the local network
qooq config set output detailed      # qooq deploy shows every step with its details (default: simple)
```

Settings are kept in `~/.qooq/config.yaml`. `ingress.port` and `access` apply the next time qooq
starts (`qooq down && qooq up`); `output` applies to the next deploy.

## How it works

```
source ──► qooq-watcher ──► qooqd ──► containers / native processes
           detect, build,    run, restart,
           verify            health checks
```

| Component | What it does |
|---|---|
| **qooqd** | Runs services on this machine: start and stop, restarts, health checks, resource limits, `<name>.localhost` routing |
| **qooq-watcher** | Turns source into a running service: detects the project, builds the image, deploys and verifies it, watches Git |
| **qooq** ([qooq-cli](https://github.com/qooqapp/qooq-cli)) | The command-line tool and the AI agent skill |

Each one is a single Go binary with no C dependencies (no CGO). Both daemons listen only on
`127.0.0.1` by default. Deploying a project runs its code on your machine, so deploy only code
you trust.

## Documentation

Every document is available in English and Traditional Chinese.

| Document | Contents |
|---|---|
| [WALKTHROUGH](docs/WALKTHROUGH.md) | Getting started, with what you should see at each step |
| [USAGE](docs/USAGE.md) | The full guide: deploying, GitOps, stacks, backups, troubleshooting |
| [DEPLOY-CONFIG](docs/DEPLOY-CONFIG.md) | Every `qooq.yaml` field |
| [qooq.reference.yaml](docs/qooq.reference.yaml) | A fully commented example configuration |
| [ARCHITECTURE](docs/ARCHITECTURE.md) | How it is built, and the security model |
| [examples/](examples/) | 13 ready-to-run projects: four need no config at all, and `todo-stack` deploys two together |

## Contributing

Bug reports, fixes and docs are welcome — see [CONTRIBUTING](CONTRIBUTING.md). What is planned next is in
[ROADMAP](ROADMAP.md), and what changed in each release is in [CHANGELOG](CHANGELOG.md).

## Building from source

```bash
make build     # bin/qooqd, bin/qooq-watcher
make test      # unit tests (-race)
make check     # static analysis and dependency-boundary checks
make smoke     # end-to-end tests (requires Docker)
```

## License

[Apache License 2.0](LICENSE)
