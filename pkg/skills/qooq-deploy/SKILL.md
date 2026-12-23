---
name: qooq-deploy
description: Deploy the project the user just finished writing to their local machine with qooq, and hand back a URL that works — one project, or several wired together. Use when the user says "deploy this", "get this running", "can we see this in a browser", "deploy these together", 「幫我部署這個專案」, 「把這個跑起來」, 「把這幾個一起跑起來」, or when a runnable project has just been written and they want to see it live. Detects the project type, writes qooq.yaml (and qooq.stack.yaml for a group), starts qooqd/watcher, deploys, and verifies the endpoint for real. When the user is signed in to qooq Cloud (or asks to deploy there), the same skill ships the project to qooq Cloud instead, by uploading the directory directly (no git needed) or from a GitHub repo.
---

# qooq-deploy: get a local project running in one pass

The user just finished a project and wants to see it work. This skill, for one local
project: **detect** the type → **write or validate `qooq.yaml`** → **`qooq deploy .`** →
**verify the URL by actually calling it** → **report** a working URL.

Report to the user in whatever language they are writing in.

## The default path, and when to leave it

**`qooq deploy .` is the default** — the same command the README gives a person. It uploads
the directory (no git needed), builds it, waits, and prints the URL. Running it again after
a change redeploys; unchanged content is not rebuilt.

Leave the default only for:

- **Redeploy on every push** — the user asks for it ("deploy when I push", "keep it in sync
  with git"). That is GitOps; see "Upgrading to GitOps" below.
- **Several projects deployed together** (`qooq.stack.yaml`) — a stack builds every project
  from git; see `~/.claude/skills/qooq-deploy/reference/multi-project.md`.
- **qooq Cloud** — see below.

**Deploying again?** Keep whatever the project already uses. If
`$QOOQ_CLI watch get <name>` shows `deploy_mode: source` (or `qooq deploy .` stops with
`<name> already exists and deploys from <repo> (source mode)`), the project is on GitOps:
redeploy it the GitOps way (the section below) and do not upload over it. Only move a
project from one to the other when the user asks, and say what it costs first: the old
target has to be removed, which removes its deployment **and its data**.

> [!TIP]
> **If you have `qooq_*` tools (the qooq MCP server), use them instead of shelling out**:
> `qooq_status` / `qooq_up` for step 4, `qooq_deploy` (absolute project path) for step 6,
> `qooq_build_log` when a build fails, `qooq_logs` when the app runs but misbehaves,
> `qooq_secret_import` for `.env` keys. Everything else in this skill still applies — above
> all, open the returned URL yourself before reporting success.

A third target exists: **qooq Cloud** (details in `~/.claude/skills/qooq-deploy/reference/cloud.md`).
Pick it before anything else with:

```bash
~/.claude/skills/qooq-deploy/scripts/cloud-deploy.sh detect
```

| `detect` prints | Do |
|---|---|
| `CLOUD=ready` | The user is signed in to qooq Cloud. **Deploy to qooq Cloud**, unless they said "locally" / "on my machine" |
| `CLOUD=not_signed_in` | Local paths as usual. **Only if the user asked for qooq Cloud / "put it online"**: tell them to run `qooq auth login --control-addr https://console.qooqapp.com` (qooq Cloud's address; it opens a browser, they must finish it), then re-run `detect` |
| `CLOUD=not_signed_in` with `NEXT=set a valid QOOQ_CONTROL_TOKEN…` | The environment carries an API token (`QOOQ_CONTROL_TOKEN`) instead of a login, and it is not accepted (or, on an older server, no account can be found for it: `QOOQ_ACCOUNT` is then needed; it is optional otherwise): the user fixes that variable (never paste the token into the chat), then re-run `detect`. Do not suggest `qooq auth login` here |
| `CLOUD=no_project_command`, `no_cli`, `unreachable` | Local paths as usual. Say why only if the user asked for the cloud |

If `detect` says `ready` but the request is plainly local ("just testing on my laptop"),
ask once which they want — a cloud deployment is visible to others.

## First settle the scope: one project, or several wired together

qooq holds two kinds of deployment side by side, told apart by **namespace**:

| | namespace | when |
|---|---|---|
| **Standalone** | `default` | the ordinary case: one app, deployed on its own |
| **A stack** | the stack's name | several projects that must reach each other, deployed in dependency order from one `qooq.stack.yaml` |

Look at what the machine already has before choosing:

```bash
~/.claude/skills/qooq-deploy/scripts/survey.sh
```

Then:

- **One project** → standalone; go to step 1. If it needs to reach something already
  deployed, see `~/.claude/skills/qooq-deploy/reference/multi-project.md` — that does
  **not** require a stack.
- **Several projects named at once**, or a monorepo with several deployable parts →
  `~/.claude/skills/qooq-deploy/reference/multi-project.md`.
- **Two projects already deployed separately that now need to work as one system** →
  the same section, but read the warning below first.

> [!IMPORTANT]
> **Which apps form one system is the user's knowledge, not something to infer from the
> code.** Two repos that import nothing from each other can still be one product, and two
> that share a library can be unrelated. Guessing is punished quietly: every container
> runs, every health check stays green, and only the browser breaks.

**When the survey shows something already deployed and the user has not said how the new
project relates to it, ask before writing any config** — as a multiple-choice question, not
as prose. The host renders the options as a list the user picks from, and the difference
matters here: "do you want to wire these together?" can only be answered by someone who
already knows what wiring means, while options carrying their consequence can be answered
by someone who does not.

Ask it once, in the user's language. **`newsapi` and `newsweb` in both tables below are
placeholders — substitute the names you actually found, never copy these.** The reader is a
vibe coder: say what they will see, not what qooq will do.

**The two tables say the same thing in two languages. Changing one without the other is a
bug** — they are adjacent so that a diff shows both.

> **`newsweb` 要怎麼跑起來？**（三種都跑在你這台電腦上，網址長得一樣、只差最後的號碼。
> 真正的差別是 `newsweb` 找不找得到 `newsapi`）
>
> | | |
> |---|---|
> | **分開跑，但能互通** | 多數情況選這個。兩個各自更新、互不打擾，`newsweb` 照樣抓得到 `newsapi` 的資料 |
> | **綁成一組** | 跟上面一樣能互通，另外多兩件事：`newsapi` 好了才會換 `newsweb`，而且一個指令管兩個。東西少的時候用不太到 |
> | **各跑各的，不互通** | 只有兩個東西真的無關時才選。**你這份程式碼選了會壞**——畫面會顯示連不上 |

> **How should `newsweb` run?** (All three run on this machine, at the same address with a
> different number on the end. What actually differs is whether `newsweb` can find `newsapi`.)
>
> | | |
> |---|---|
> | **Separate, but talking to each other** | Pick this one unless you know otherwise. You can update either one without disturbing the other, and `newsweb` still gets its data from `newsapi` |
> | **Tied together as one group** | They talk to each other same as above, plus two things: `newsapi` has to be up before `newsweb` is swapped in, and one command handles both. Not worth it when there are only a couple of them |
> | **Fully separate, not talking** | Only if the two really have nothing to do with each other. **Your code will break if you pick this** — the page will say it cannot connect |

Map the answer straight onto the three paths: a stack, a standalone deployment with
`${component....}` references, or a plain standalone deployment. **Only one project on the
machine? Do not ask** — there is nothing to wire to, and a question with one real answer
just costs the user a turn.

> [!WARNING]
> **Moving an already-deployed project into a stack is a move, not a setting.** A stack
> owns its projects' namespace, so `default/api` becomes `<stack>/api` — a **different
> component**, with a different address. The old standalone target has to go first:
>
> 1. `$QOOQ_CLI watch rm <target>` — the old standalone target, its container, **and its
>    data**
> 2. then create the stack
>
> **If the old project keeps data — `services:` (a database) or `run.volumes:` — ask the
> user before step 1**: the stack starts empty. Step 1 deletes the old data, and none of it
> moves to the new namespace. Say so plainly and let them decide (export the data first,
> or accept starting fresh).
>
> Skip step 1 and the stack refuses the project, with `last_error` naming the target that
> already holds it. That is the intended outcome, not a bug to work around: two targets on
> one repository build and deploy independently, and both report success. **Do not reach
> for `--allow-duplicate` to get past it** — that flag exists for deliberately running the
> same app twice (staging beside production), and using it here produces exactly the mess
> the check is there to prevent.
>
> Tell the user before starting: **the app is redeployed and its address changes.** Anything
> pointing at the old address (another app's config, a bookmark, a CORS allowlist) breaks,
> and it breaks far from here.

## Steps

### 1. Settle the project location and name

The component name defaults to the project directory name (lowercased, non-alphanumerics
replaced with `-`). If a component with that name is already running, reuse it — that is a
redeployment of the same app, not a second one.

**The component name must be a lowercase DNS label**: only `a-z`, `0-9`, `-`, not starting
or ending with `-`, at most 63 characters. Directory names like `_tmp` or `2024.專案`
produce something illegal (`-tmp`, `2024--`), so trim the leading and trailing `-` yourself
— an illegal name is rejected at deploy time, not before. The name becomes the container's
DNS alias on the network, which is how other components address it.

### 2. Detect the project type

Read `reference/detect.md` and follow the table, then confirm by **actually reading the
entry point source**:

- which container port the app listens on
- whether there is a usable health endpoint (if you cannot find one, do not set one)
- whether it needs environment variables to start at all (especially projects that read `PORT`)

- whether the code reads an environment variable whose value is nowhere in the repo
  (`process.env.X`, `os.Getenv("X")` with no `.env`/`.env.example` providing it) — that is
  an `inputs:` declaration (see step 5), not a value for you to invent

> [!NOTE]
> If the project needs a database or cache, **declare it under `services:`** (step 5):
> `postgres`, `mysql`, `mariadb`, `redis` and `mongo` are built in — qooq starts it, keeps
> its data across redeploys, waits until it is healthy, and hands the app `DATABASE_URL`
> and friends. Do not ask the user for a database they would have to run themselves.
> A third-party service (Stripe, OpenAI, an external API) is not a reason to stop either:
> keys already in the project's `.env` are imported as secrets; keys nobody has given you yet
> are declared under `inputs:`, which is how the user gets asked for them (both in step 5).
> **Stop and tell the user** only when the app needs a database or server qooq cannot
> start — a type not in that list.

### 3. Let the daemon assign the host port

Write `auto` on the host side and do not pick a number yourself:

```yaml
run:
  ports:
    - "auto:8080"      # 8080 is the port the app listens on inside the container
```

qooqd allocates from 19000-19999 while holding the whole-table view, so there is no window
between choosing and deploying for someone else to take it. **A component keeps the same
host port across redeploys** — the match is on (container port, protocol), so reordering or
adding ports in the manifest does not shuffle the addresses already handed out.

You will not know the number until the deployment finishes; step 6 prints it. Do not write
the host port into `run.env` or a config file — reference the component by name instead
(see `~/.claude/skills/qooq-deploy/reference/multi-project.md`).

### 4. Prepare the environment

```bash
~/.claude/skills/qooq-deploy/scripts/qooq-env.sh
```

Checks docker, finds the qooq CLI — installed on PATH, or a source checkout, or by
installing it — and brings up whichever daemon is down (via `qooq up`, so the state
lands in `~/.qooq` like it would if the user ran it themselves).

`BLOCKED` means something it cannot fix by itself: docker not running, or no way to
obtain qooq. Relay the message it printed and stop; do not push on. The message names
the fix in both cases.

On `READY` it also prints `QOOQ_CLI=<path>`. **`$QOOQ_CLI` in the commands below means that
path** — each shell you run starts fresh, so substitute the path (or plain `qooq` when it
is on PATH); a bare `$QOOQ_CLI` expands to nothing and the command becomes `watch: command
not found`.

### 5. Write or validate `qooq.yaml`

**First check what would be uploaded.** `qooq deploy .` sends what `.gitignore` (and
`.qooqignore`, same syntax) lets through — outside a git repo, everything except `.git`,
`node_modules`, `.venv`, `__pycache__` and `.DS_Store`. Compiled binaries and large data
files belong in `.qooqignore` (or `.gitignore`); add one if they are not covered and tell the
user what you added.

> [!CAUTION]
> `.env*` files are never uploaded (the CLI prints `not uploading N env file(s): ...`), and
> must never be committed either. Do not copy their values into `qooq.yaml`.

**The app's keys are in `.env`?** The deployed app would start without them. Store them
once — `$QOOQ_CLI secret import <project-dir>/.env` — and reference each one in `qooq.yaml` as `run.env: {STRIPE_KEY: "${secret.STRIPE_KEY}"}`.
Use `inputs:` only for values that exist nowhere yet and the user has to supply. The only
question is where the value comes from — already in `.env` → `${secret.X}` in `run.env`,
not there yet → `inputs:` (an input reaches the app as an environment variable of the same
name; reference `${input.X}` in `run.env` only to give it another name).

**A `qooq.yaml` already exists?** Read it, keep it, and only fix what step 2 showed to be
wrong. Otherwise write one in the project root — `$QOOQ_CLI init` writes a first draft from
the same detection the watcher uses (field reference:
<https://github.com/qooqapp/qooq/blob/main/docs/DEPLOY-CONFIG.md>, or `$QOOQ_TREE/docs/DEPLOY-CONFIG.md`
when that directory exists):

```yaml
version: 1
app: <component-name>
description: <one line>

# network: <shared network name>   # only when it must reach another deployed component;
                                  # see ~/.claude/skills/qooq-deploy/reference/multi-project.md

requests:            # omitting limits means limits are 2x requests
  cpu: 0.25
  memory: 256Mi

build:
  template: go       # per detection; if the project has its own Dockerfile, use
                     # build.dockerfile: docker/Dockerfile instead
                     # (**look in docker/ before deciding**)

# services:          # only if the app genuinely needs a database; one line gets defaults
#   db:
#     type: postgres

# inputs:            # only for values that just the person deploying can know
#   STRIPE_KEY:
#     description: Stripe secret key
#     required: true
#     secret: true

run:
  env:
    PORT: "8080"     # only if the app reads PORT
  ports:
    - "auto:8080"    # host side is always auto; 8080 is the container port
  files:             # only if the app reads a config file from its cwd
    - "./config.toml:/app/config.toml"
  volumes:           # only if the app writes files, otherwise data resets on redeploy
    - "appdata:/app/data"

health:              # only when you are sure the endpoint exists
  http: /health
  port: 8080         # the **container** port, the same number as in run.ports
```

**`health.port` must be one of the ports in `run.ports`.** With `auto:` that means the
container port — qooq then probes whichever host port it assigned. Naming a port the
component does not declare is rejected at deploy time, which is deliberate: a probe that
lands on a port some other component happens to hold reports a broken app as healthy.

**Then validate it — every time, including a `qooq.yaml` you did not write:**

```bash
cd <project-dir> && $QOOQ_CLI manifest validate qooq.yaml
```

It needs no daemon, prints `qooq.yaml: ok` when the file would deploy, and otherwise exits
non-zero naming the problem (a YAML error, a `health.port` missing from `run.ports`, a
renamed field such as `requires:`). Fix what it names and run it again; do not go on to
step 6 until it passes — otherwise the mistake only surfaces after the upload and a build.

With `services:` declared, the app automatically gets `DB_HOST`/`DB_PORT`/`DB_USER`/
`DB_PASSWORD`/`DB_DATABASE`/`DATABASE_URL`; a framework that wants different variable names
can take them from `${service.db.host}` and friends (full list in
<https://github.com/qooqapp/qooq/blob/main/docs/DEPLOY-CONFIG.md>).

**When a value is not in the repo and should not be: declare it as an `inputs:` entry.**
Do not guess it and do not leave it blank. Typically API keys, third-party credentials, and
public-facing URLs.

```yaml
inputs:
  STRIPE_KEY:
    description: Stripe secret key   # the user reads this to know where to get it — required
    required: true                   # blocks the deploy until it is supplied
    secret: true                     # stored encrypted, API returns ***
  PUBLIC_URL:
    description: URL a browser uses to reach this app
    default: http://<component-name>.localhost   # the ingress address; a default means the user is never asked
run:
  env:
    STRIPE_SECRET_KEY: "${input.STRIPE_KEY}"   # only to rename; unmapped, the app gets STRIPE_KEY
```

`PUBLIC_URL` needs no `run.env` line: an input the manifest references nowhere is set as an
environment variable with its own name.

The test for "should this be an input": **would this value differ on another machine?**
If yes (keys, public addresses, domains) it is an input; if no (ports, paths, modes)
hard-code it.

A value you already know and that is not secret can be the input's `default:`, so nothing
stops to ask. Missing values are asked for after the deploy (step 6).

`${host}` is the outward-facing address qooqd detected, so it saves asking the user for
their IP. `${env.NAME}` still works, but it reads the watcher process's environment and is
an operator escape hatch — **values the app needs always go through `inputs:`**, because
that is the only path that tells the user what is missing and what it is.

### 6. Deploy: `qooq deploy .`

```bash
cd <project-dir> && $QOOQ_CLI deploy .
```

It packs the directory, uploads it to the watcher on this machine, which builds it exactly
as GitOps would (`qooq.yaml` if present, detected otherwise), and **waits for that build**
(up to 15 minutes, `--timeout` to change). The first run creates the target; every later
run updates the same one. `--name` sets the service name (default: `app:` in qooq.yaml,
else the directory name).

Progress goes to stderr, in this order: `packed N files, <size>` (far larger than the project
should be → add a `.qooqignore` and run it again), `created <name>` (first time only),
`uploading to <name> on this machine (qooq-watcher at <addr>) ...`, `uploaded revision <sha>`,
then `status: ...` lines while it builds. Then:

| Ends with | Exit | Meaning |
|---|---|---|
| `deployed: <urls>` | 0 | built and deployed; the URLs are the watcher's report, **not proof the app answers** — step 7 still applies |
| `deployed: no URL (the app publishes no port)` | 0 | running, but nothing to open: usually `run.ports` is missing `auto:<port>` |
| `nothing was redeployed: ... the one already deployed`, then `running at: <urls>` | 0 | the content is unchanged and is what is running; `--force` rebuilds anyway |
| `nothing was redeployed: ... which failed to deploy before; revision <x> is still the one serving (<reason>)` | 0 | **your files are not what is running** — an older revision is serving. Fix the reason in brackets and deploy again |
| `deploy failed: built fine, but the new version crashed on start; the previous version is still serving`, the watcher's reason, then `--- last lines of the new version's output ---` (stdout shows `running: Running (previous version)` and the URL marked `(previous version)`) | 1 | **the build worked; the app crashed on start** and was rolled back — the old version is serving, so that URL is **not** your change. The output lines printed are the crash: read them (the full crash output and reason: `$QOOQ_CLI watch get <name>`; `watch logs` shows the previous version, which is the one running, not the crash), fix the code, run it again. Without `; the previous version is still serving` nothing was rolled back and nothing working is serving. See "rolled back" below |
| `deploy failed: <reason>` and `--- last lines of the build output ---` (any other reason) | 1 | the build failed; read those lines (the whole log: `$QOOQ_CLI watch build-log <name>`), fix, run it again |
| `deploy failed: <reason>`, then `... details: qooq watch get <name>` (no build output) | 1 | it failed before building (the manifest, a missing value) or the build never started: read `$QOOQ_CLI watch get <name>`; the daemon logs in `~/.qooq/*.log` if that says nothing |
| `deploy failed: ...` then `docker is installed but not responding — ...` (or a podman / Linux variant) | 1 | qooqd cannot reach the container engine. Relay the fix it prints (start Docker Desktop / OrbStack, `systemctl start docker`, the docker group); the user does it, then run step 6 again |
| `the build succeeded but the app is Failed` (or `Exited`) | 1 | the app crashed on start; its output: `$QOOQ_CLI watch logs <name>` |
| `qooq-watcher stopped answering during the deploy ...` | 1 | the watcher went away mid-deploy (usually a crash, or a full disk): read the log it names, check free space, run step 4 and then step 6 again |
| `timed out after <d> waiting for <name>: no finished new build observed ...` | 1 | still building or stuck: `$QOOQ_CLI watch get <name>`; a slow build is not a failure — keep waiting with `wait-and-verify.sh <component-name> --target <component-name>` (next time pass `qooq deploy . --timeout 30m`) |
| `needs input: qooq.yaml declares values that have no answer yet (...)` | 1 | a question for the user, not a failure — see below |
| `waiting: <reason>. It deploys on its own once that is up` | 1 | it references another component that is not deployed yet; nothing to ask |
| `qooq is not running on this machine ...` / `... rejected the request (401) ...` | 1 | go back to step 4 |
| `<name> already exists and deploys from <repo> (source mode)` | 1 | the project is on GitOps; see "Deploying again?" above |
| `<name> already exists and deploys from <image> (image mode)` | 1 | that name belongs to a prebuilt-image deployment, not this directory: do not remove it — ask the user, or pass another `--name` |

Machine-readable result: `-o json` prints the target as JSON on stdout.

**A new version that does not start is rolled back automatically.** If it exits, crash-
restarts, or never passes its health check, the watcher puts the previous image back, marks
the deploy `failed` with the reason and the crash output, and does not redeploy that content
on its own. Tell the user their last good version is serving again (after a gap of a few
seconds while the broken one was tried — the two cannot share the host port, so there is no
zero-downtime swap yet), show the error, fix it and deploy again.
`$QOOQ_CLI watch get <name>` shows the failed revision and its reason (`last_build_revision`, `last_build_error`).

> [!IMPORTANT]
> **`needs input` is not a failure, it is a question.** Get each missing value's description:
>
> ```bash
> ~/.claude/skills/qooq-deploy/scripts/wait-and-verify.sh <component-name> --target <component-name>
> ```
>
> It reads the target's current state (no build is started) and, with exit code 2, prints
> `MISSING_INPUT=<name> | <description> | e.g. <example>`. Then:
> 1. Ask the user for each one **using the description it printed** (do not invent a value,
>    do not skip it)
> 2. `$QOOQ_CLI watch set-input <component-name> NAME=value` (for secrets use `NAME=@file`,
>    which keeps it out of shell history)
> 3. `set-input` already starts the redeploy — do not run `qooq deploy` again. Wait for it:
>    `~/.claude/skills/qooq-deploy/scripts/wait-and-verify.sh <component-name> --target <component-name> --trigger --path /health`
>    (`--trigger` reads the build generation first, so it waits for the new build rather than
>    reporting the old `needs_input`; it then verifies the URL as in step 7)
>
> **Exit 2 with no `MISSING_INPUT` line** (or `qooq deploy` said `waiting:`) means there is
> nothing to ask for: this project waits for another component to finish deploying, and
> resolves itself on the next sweep — `watch get <name>` names who it is waiting for. Asking
> the user for a value here produces a question with no answer. Two projects that reference
> each other's address also resolve on their own: each one's address is reserved before its
> env is resolved, so the second one deploys and the first follows on the next sweep. Only if
> `last_build_error` starts with `circular reference` is it stuck (usually a qooqd older than
> the watcher): tell the user which projects form the loop, and for the first deploy give one
> of them a fixed value instead of the `${component...}` reference, then put it back and
> redeploy.
>
> If the user cannot answer (they have not obtained the key yet), report where it is stuck
> and where to get the value. Do not deploy with a placeholder — the app will start and
> then break somewhere else, which is far harder to trace than being stopped here.

### 7. Verify the URL for real (**not optional**)

```bash
~/.claude/skills/qooq-deploy/scripts/wait-and-verify.sh <component-name> --path /health
```

`--path` is a page the app really serves: its health endpoint if it has one, otherwise `/`
— or, for an API with nothing at `/`, a route you saw in the source that answers a plain GET.

The script waits for the component to be Running, takes the URL qooqd reports, and requests
it with an HTTP status check. Redirects on the app's own host name are followed (`/` to
`/login`, http to https); one to another host is not requested — the script prints
`NOTE: ... redirects to another host` and counts it as the app answering (an external sign-in
page, say). Otherwise **anything but a 2xx is a failure**: the line starts with `FAIL:` and
the exit code is 1. When the app itself is the problem the script
ends with `--- last output of <name> ---`: read it and fix the code before anything else — it
is usually the whole answer (a stack trace). A 404 (`that path is not served`) means the path
is wrong or the app is not serving what you expected; check the source rather than reporting
it. A 401/403 (`the app answers but requires auth there`) means it is up but that route is
protected: pick a public route (a health endpoint, `/`, a login page).

**Only for an API that requires auth on every route** — and only after reading the code and
confirming there is no public route at all — accept those codes explicitly:
`wait-and-verify.sh <component-name> --path /api --expect 401,403`. Never use `--expect` to get
past a 404 or a 5xx, and say in the report that the URL answered 401/403 by design.

On success it prints `HTTP: <code>`, `ENDPOINT_LAN` / `ENDPOINT_LOCAL` / `BODY`. **Do not
claim success when it fails** — read the reason, fix the cause, run step 6 again.

The addresses come from qooqd itself (it is the one that knows where the container is bound
and what this machine's outward address is). `ENDPOINT_LAN` is set **only** when one of them
is reachable from other devices — a LAN IP, a `nip.io`/`sslip.io` name carrying one, or a real
domain — and then the script probes that address rather than localhost, because what has to
be verified is the URL you report. When nothing reported qualifies (for example only
`http://<name>.localhost`, which resolves on this machine alone), it prints `ENDPOINT_LAN=`
empty plus a `NOTE:`, and probes the local address instead.

Common failures:

| Symptom | Cause | What to do |
|---|---|---|
| build failed, message mentions the Dockerfile | template variables do not fit | read the template, adjust `template_vars` (for example `start_cmd`) |
| Running but curl does not connect (`HTTP: 000`) | the app's port ≠ the container port | read the source for the real listen port, fix `run.env.PORT` or the template's `port` |
| `HTTP: 404` | the path you probed is not served | pick a route the app really has (read the source); do not report a 404 as success |
| `HTTP: 401` / `403` | the route needs auth | pick a public route; `--expect 401,403` only for an auth-only API confirmed from the code |
| restarting repeatedly / restart_count climbing | wrong health path, or a missing dependency | drop the `health:` block to confirm the app itself runs, then add the correct path |
| 409 port conflict | a host port was written by hand instead of `auto:` | change `run.ports` to `auto:<container port>` |

### 8. Report

Always include **the URL you actually tested** and **the response you saw**, so the user can
confirm it at a glance:

```
✅ <component-name> deployed

  LAN:    http://192.168.1.51:19000    ← other devices on the network reach this too
  Local:  http://127.0.0.1:19000
  Tested /health → HTTP 200 {"status":"ok"}

After changing code:
  run `qooq deploy .` in the project directory again (or ask me to)
  a version that fails to start is rolled back; the previous one keeps serving
Want it to redeploy by itself on every git push? Ask, and I will set that up.
```

**Write the `LAN:` line only when `ENDPOINT_LAN` was non-empty.** When it was empty, give just
the local URL and say it opens on this machine only — never tell the user another device can
reach a `.localhost` or `127.0.0.1` address.

Also mention the things they may not have noticed: which files were added (`qooq.yaml`,
`.qooqignore`), which `.env` keys were stored as secrets, and that the daemons were started
just now.

## Upgrading to GitOps (redeploy on push)

Only when the user asks for automatic redeploys on push (or the project is already on it).
Steps 1–5 are the same; steps 6–7 become:

```bash
~/.claude/skills/qooq-deploy/scripts/gitops-setup.sh <project-dir> <component-name>
# git init if needed, commits, pushes to a local bare repo; prints BARE=<bare repo path>

$QOOQ_CLI watch add --name <component-name> \
  --repo file://<BARE> --component <component-name> --poll 30

~/.claude/skills/qooq-deploy/scripts/wait-and-verify.sh <component-name> \
  --target <component-name> --trigger --path /health
```

- **It commits.** Before running it, make sure `.gitignore` covers build output,
  `node_modules/`, `.env` and large data files — a commit is forever, and the script stops on
  new files over 50 MB rather than committing them.
- **Already deployed with `qooq deploy .`?** `watch add` under the same name is refused: an
  upload target holds it. Switching means `$QOOQ_CLI watch rm <name>` first, which deletes
  the deployment **and its data** (a `services:` database included) — ask the user first.
- **A target of that name already exists on GitOps?** Do not remove it: run `gitops-setup.sh`
  again (it commits and pushes the current files), then only the `wait-and-verify.sh` line.
  If its repo is a *different* project, stop and ask the user for another name.
- **Pass `--trigger` and let the script start the build**, and do not run `watch trigger`
  yourself first: until the new build starts, every field still describes the previous
  deployment, and `--trigger` reads the build generation first so it knows which build it is
  waiting for. Add `--force` to rebuild an unchanged remote; without it the script prints
  `NOTHING_TO_BUILD` and verifies what is running.
- Values you already know can be passed as `watch add ... --input NAME=value`. Missing ones
  make the script exit 2 with `MISSING_INPUT=` lines, handled as in step 6.
- Do not add `--watcher-addr`: the CLI and the scripts all read `QOOQ_WATCHER_ADDR`.
- **Report** "after changing code: commit and `git push`; it redeploys within 30 s". A
  pre-push hook also pushes to the `qooq` remote, so pushing to origin redeploys too — unless
  `gitops-setup.sh` printed `SKIPPED: pre-push hook` (the project has its own hooks): then
  write `git push qooq` and say why. Say that a git remote named `qooq` was added and
  **origin was not touched**.

## When to read the reference files

These are kept out of this file so it stays short; read one only when its case applies.

| Read | When |
|---|---|
| `~/.claude/skills/qooq-deploy/reference/cloud.md` | `cloud-deploy.sh detect` printed `CLOUD=ready` and the deploy goes to qooq Cloud |
| `~/.claude/skills/qooq-deploy/reference/multi-project.md` | several projects deployed together (`qooq.stack.yaml`), or this project must reach one that is already deployed (`${component.x.endpoint}`, shared networks) |
| `~/.claude/skills/qooq-deploy/reference/detect.md` | detection is unclear: health checks, cgo, port and template details |

## Boundaries and known limits

- **Local paths are local only** (the qooq Cloud path above is the exception: its URL is public).
  At best the address is a LAN address: other devices on the same network reach it, the
  public internet does not. When the daemon runs with `-ingress`, `endpoints` will be
  `http://<name>.localhost` (this machine only) and `http://<name>.<LAN IP>.nip.io` (LAN) —
  **report what `wait-and-verify.sh` sorted into `ENDPOINT_LAN` / `ENDPOINT_LOCAL`**, you do
  not have to work out whether ingress is on. Going public additionally needs a domain and TLS; see
  <https://github.com/qooqapp/qooq/blob/main/docs/USAGE.md>, "URLs instead of ports: `-ingress`".
- **The user's origin remote is never touched.** Local GitOps always uses a remote named `qooq`.
- **Requires docker** (unless the project uses the process runtime, which this skill does not cover).
- Frontend-only projects have to be built first; see `reference/detect.md`.

## Path variables

The scripts read these, with defaults when unset:

| Variable | Default | What it is |
|---|---|---|
| `QOOQ_CLI` | *(found)* | the qooq binary; normally discovered, set it to override |
| `QOOQ_TREE` | `$CLAUDE_PLUGIN_ROOT` (Claude Code plugin installs only), else `$QOOQ_SRC` | qooq's own source tree, for reading its docs and templates. **May not exist**: someone who installed the binaries has no copy of the repository, and no agent other than Claude Code sets a plugin root. When it is missing, read the references at <https://github.com/qooqapp/qooq/tree/main/docs> instead of guessing — do not go looking for a checkout |
| `QOOQ_SRC` / `QOOQ_CLI_SRC` | *(the developer's checkout)* | source checkouts of qooq and qooq-cli, only used on a machine developing qooq |
| `QOOQ_INSTALL_PREFIX` | `~/.local/bin` | where qooq gets installed when the machine has none |
| `QOOQ_HOME` | `~/.qooq` | db, logs and bare repos all live here |

`qooq-env.sh` finds the CLI in this order: `QOOQ_CLI` → **`qooq` on PATH** → a built
source checkout → install it with the repository's `install.sh`. Most machines stop at
the second; only the machine qooq is developed on reaches the third.

> `QOOQ_SRC` is deliberately not called `QOOQ_REPO`: `install.sh` already uses that name
> for the GitHub repository to download from, and one name meaning two things is how a
> filesystem path ends up in an error message about a missing release.
