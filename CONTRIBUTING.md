# Contributing to qooq

English | [繁體中文](CONTRIBUTING.zh-TW.md)

Thanks for helping. Bug reports, fixes, docs and new project types are all welcome.

## Before you start

- **Found a bug?** Open an issue with the bug template. `qooq --version`, `qooqd -version` and the
  output of `qooq watch build-log <name>` or `qooq watch logs <name>` (`<name>` is the service name in
  `qooq watch ls`) usually tell us most of it.
- **Want to add something bigger?** Open an issue first and describe what you want to do, so we can
  agree on the approach before you spend time on it. [ROADMAP](ROADMAP.md) lists what is planned.
- **Security problem?** Do not open a public issue. See [SECURITY](SECURITY.md).

## Setting up

You need Go (the version in `go.mod`), Docker with `docker ps` working, and git.

qooq is two repositories that are developed side by side:

| Repository | What is in it |
|---|---|
| [qooq](https://github.com/qooqapp/qooq) (this one) | The daemons `qooqd` and `qooq-watcher`, the deploy skill, `install.sh` |
| [qooq-cli](https://github.com/qooqapp/qooq-cli) | The `qooq` command-line tool |

```bash
git clone https://github.com/qooqapp/qooq
git clone https://github.com/qooqapp/qooq-cli
cd qooq
make build                              # bin/qooqd, bin/qooq-watcher
make -C ../qooq-cli workspace build     # ../qooq-cli/bin/qooq, built against this checkout
```

`make workspace` writes a `go.work` (not committed) so the CLI uses your local qooq instead of the
released version its `go.mod` pins.

To try your build without replacing an installed qooq:

```bash
qooq down
QOOQ_BIN_DIR=$PWD/bin ../qooq-cli/bin/qooq up
```

## Tests

| Command | When |
|---|---|
| `make check` | Always. vet, gofmt, and the dependency walls described in [ARCHITECTURE](docs/ARCHITECTURE.md#module-map-and-dependency-walls) |
| `make test` | Always. Unit tests with `-race` |
| `make smoke` | When you change anything a deploy goes through. Real Docker, git and HTTP, about 1 minute |
| `make smoke-multi` | When you touch the watcher, ports, health checks or `${...}` interpolation |
| `make lint` | Always. golangci-lint, with the settings in `.golangci.yml` |
| `make upgrade-test` | When you change anything stored (the databases, labels, file layout): the previous release's data has to keep working |
| `make failure-test` | When you change how a build is run, interrupted or retried |
| `make fuzz` | When you change how uploads, `qooq.yaml` or `${...}` are read |
| `scripts/agent-eval.sh` | When you change the deploy skill: has a real AI agent deploy sample projects and checks the URLs. Costs one agent session per project; see `--help` |

CI runs all of them except the agent eval (and fuzz runs only its seeds). The smoke tests stop qooq if they started it, but they reuse one that is already
running on ports 7777/7778, so stop your own qooq first if you want them to test your build.

A test for a fix should fail without the fix. If the fix is "call this helper from here", test
through that call site, not only the helper.

## Writing the change

- **Read [ARCHITECTURE](docs/ARCHITECTURE.md) first** for anything beyond a small fix. The repository
  deliberately uses two styles (qooqd: chi/slog/bbolt; the watcher: fx/weedbox/gin/gorm); follow the
  one of the part you are changing.
- **User docs are in two languages.** `README`, `docs/USAGE`, `docs/DEPLOY-CONFIG`,
  `docs/WALKTHROUGH`, `docs/ARCHITECTURE` and the examples' READMEs each have an English `X.md` and a
  Traditional Chinese `X.zh-TW.md`. Change both; if you cannot write one of them, say so in the pull
  request and we will fill it in.
- Changing an API route or DTO? Update `internal/api/openapi.yaml` or `internal/watcher/openapi.yaml`
  by hand, and build qooq-cli against it (`make -C ../qooq-cli workspace build`).
- Commit messages: a short subject that says what changes for the user (“Keep the LAN address when
  only a VPN tunnel is left”), and a body that says why.

## Pull requests

Keep a pull request to one change. CI must be green. Describe what you changed, why, and how you
checked it; the template asks for these.

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE),
and you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).
