# Changelog

What changed in each release of qooq (`qooqd`, `qooq-watcher`, the deploy skill and `install.sh`).
The `qooq` CLI has its own releases in [qooq-cli](https://github.com/qooqapp/qooq-cli/releases).

## v0.8.13 — 2026-12-30

- watcher: `GET /v1/targets` and `GET /v1/targets/{name}` say when qooqd could not be read for a target
  (`runtime_error`, also set when its deploy_spec does not parse; empty when the read succeeded) and when a
  component does not exist (`component_absent` on the target, `absent` on each `topology.services` entry). Before, both cases left an empty phase. Existing fields are unchanged.

- watcher: `POST /v1/targets/{name}/stop?services=1` stops the app and then the target's services;
  `start?services=1` starts the services, waits until each is ready, then starts the app (502 and the app stays
  stopped if a service does not become ready). Without the flag both act on the app alone, as before.
  `watcherclient.StopTargetWith` / `StartTargetWith` take `LifecycleOptions{Services: true}`. With the flag the
  call holds the target (423 while a build or deploy of it runs); a later deploy starts the services again, so
  pause the target (or its stack) first to keep it stopped.

- A successful build and deploy of a target brought in by `migrate import` ends its pending restore:
  `restore_pending` turns false and `restore-imported` answers `already_restored`. A failed build changes nothing.
- qooqd records which host ports it chose for `auto:` (`auto_assigned: true` on component ports). The flag is
  recorded when a component is deployed by this release: components deployed before the upgrade do not have it
  until they are deployed once more. A component that is not running and whose `auto:` port is now held by another
  running component gets a new port on its next deploy instead of failing with a port conflict forever; a running
  component always keeps its port. A request may send `auto_host` with a `host_port` as a preferred port. Pinned
  ports are unchanged.
- `restore-imported` sends a port marked `auto_assigned` as `auto` with its old number preferred, so a restore onto a
  node where another account already holds that number picks another port instead of failing with 409. Components
  deployed before the source node was upgraded carry no flag: their port is restored pinned (a clash is still a 409,
  which the target's next build and deploy on the destination then recovers from) until they are deployed once
  after the upgrade.
- `restore-imported` run again after a call cut off mid-create removes the component it created that has no container
  and creates it again, instead of reporting it `already_present` while it stays Failed.

## v0.8.12 — 2026-12-26

- `qooq skill install --force` removes files an earlier install wrote that the skill no longer ships. It keeps a list
  of what it wrote (`.qooq-installed`); files you added to the skill directory are never touched.
- `qooq-watcher migrate images|export|import` moves one account's watcher state to a watcher on another node,
  including the values no endpoint returns (service passwords, clone credentials, input values, namespace secrets),
  in a passphrase-encrypted bundle; the two watchers may use different secret keys. Import is all or nothing and
  leaves the targets paused and held. `POST /v1/targets/{name}/restore-imported` then recreates the components from
  the stored specs with the same images, no build, and can be called again safely; targets show `restore_pending`.
- qooqd: deploy and upsert accept `previous_image`, `desired_state: "stopped"` and `advertise_host`, honoured only when
  the call creates the component (an upsert that would replace one answers 409). Components report their `command`
  and the `advertise_host` they were deployed with. Restored components keep the source node's address, so they show
  as `stale addr` until `qooq watch redeploy --stale-addr`.

## v0.8.11 — 2026-12-24

- A laptop that falls asleep while a health probe is running no longer gets its apps restarted on waking. The gap was
  inside the probe, so it was not seen; a probe that ends well past its timeout (30s or more) is now taken as a sleep,
  with the same 60s grace as a gap between probes.

## v0.8.10 — 2026-12-24

- Health checks no longer restart a working app after a laptop wakes. For 60s after a gap between probes (the host
  slept), failed probes are not counted, and the gap is measured from the end of the previous probe, so a slow probe
  is not mistaken for a sleep.
- A restart whose removal of the old container gets no answer from the container engine (a docker VM asleep) waits
  and retries (30s, doubling, up to 5 minutes) instead of failing, and the exit of that removal, carried out once the
  engine is back, is no longer counted as a crash.
- Builds ask the engine for the classic builder by name. The shared-node registry allowlist and build-step tracking
  are only right for it; an engine without it now fails the build instead of switching builders silently.
- The watcher refuses to clone, build, deploy, stop, start, roll back or remove the component of a target whose stored
  `deploy_spec` cannot be read (409), instead of treating it as belonging to no namespace, which shared-node checks
  read as the operator's own and component lookups as `default`. `DELETE ?keep_component=1` still removes the row.
- Shared-node checkouts are limited to 50,000 files.
- A git fetch is cancelled when the watcher stops, instead of running out its timeout; that is not counted as the
  repository failing.
- Deploy skill: `wait-and-verify.sh` refuses `--expect`, `--path` or `--target` with no value (it looped forever),
  and follows redirects only while they stay on the app's host name, http to https included (one to another host is
  reported, not requested).
- The API docs say plainly that the deploy history `actor` is a label the caller supplies, not a verified identity.

## v0.8.9 — 2026-12-23

- `pkg/controlclient`: `CLITokenResponse` carries what a browser sign-in's token may do (`token_id`, `name`, `preset`,
  `actions`, `scopes`, `expires_at`, `effective_actions`; `actions` is nil when the server predates scoped sign-ins),
  and `RevokeToken` lets a token revoke itself (`DELETE /apis/v1/token`).
- Deploy skill: a `qooq auth login` token is no longer described as able to do everything. It is deployer by default,
  and removing a service needs `qooq auth login --preset admin`.

## v0.8.8 — 2026-12-23

- `${env.NAME}` in a manifest can no longer read qooq's own `QOOQ_*` variables (the API token, the passphrase that
  decrypts stored credentials), even when `secrets.allow_process_env` is on; it fails with a message saying so.
  `build.command` already filtered them, and both now share one rule. `${secret.NAME}` reading `QOOQ_SECRET_NAME`
  is unchanged.
- Data that could not be deleted when a component was removed (moved to `mounts.dir/.trash`) is now retried on every
  disk-usage pass, and what remains counts toward its namespace's disk usage.
- A failed image pull is no longer reported with the build-failure (422) message path.
- `pkg/watcherclient`: `TriggerTarget` and `RollbackTarget` escape the target name in the URL path like the other methods.
- Dependency: `go-chi/chi` v5.5.0 (fixes GO-2026-6823 and GO-2026-6824).

## v0.8.7 — 2026-12-23

- The watcher answers `GET /v1/version` with `{"version","commit"}`, the same values `qooq-watcher -version`
  prints ("dev" for a build without injected values), behind the same token as the rest of `/v1`.
  `pkg/watcherclient` has `Version(ctx)`. A watcher older than this answers 404.

## v0.8.6 — 2026-12-23

- `qooq up`, `qooq status`, `qooq manifest validate` and `qooq init` print a short ✓/✗/! checklist on a terminal,
  like `qooq deploy .`; `-v`, `QOOQ_OUTPUT=detailed` or `qooq config set output detailed` shows the full text.
  Piped output is unchanged. `qooq up` says when apps are reachable from other devices on the network
  (`access: lan`) and when a changed setting needs `qooq down && qooq up`; `qooq status` says when qooq runs but
  Docker does not.
- Docs: making a scoped API token in the console (role, scope, expiry) and handing it to an agent or CI;
  `QOOQ_ACCOUNT` is optional with an API token.

## v0.8.5 — 2026-12-22

- Scoped API tokens for agents and CI. `QOOQ_CONTROL_TOKEN`, or `--token-file PATH` (`-` reads stdin) on the cloud
  commands (`project …`, `deploy --cloud`, `auth status`, `qooq mcp`), deploys to qooq Cloud with a token made in
  the console; the account is read from the token when `QOOQ_ACCOUNT` is not set. `qooq mcp install
  --cloud-token-file PATH` registers the MCP server with the file's path only, never the token, and the MCP server
  gains `qooq_cloud_deploy`, `qooq_cloud_list`, `qooq_cloud_status` and `qooq_cloud_logs`.
- A request a token is not allowed to make now says why: `default/web is outside this token's scope`,
  `this token may not project.delete`. `pkg/controlclient.APIError` carries the server's `Code`, `Action`, `Target`
  and `Missing`, and `Client.Token` reads what a token may do. `qooq auth status` shows a token's preset, scopes and
  effective actions.
- Apps run by the process runtime no longer inherit qooqd's `QOOQ_*` environment variables (values the spec sets are
  still passed).
- The deploy skill uses an API token from the environment and no longer requires `QOOQ_ACCOUNT` with it.

## v0.8.4 — 2026-12-17

- `qooq deploy .` prints a short checklist on a terminal (`✓ packed`, `✓ uploaded`, `✓ built and running`, then
  `deployed: <url>` with the time it took); `-v`, `QOOQ_OUTPUT=detailed` or `qooq config set output detailed`
  shows every step. Piped output (scripts, agents) is unchanged, except a `warning: …` line when a build reports
  low disk space. `NO_COLOR` is honoured.
- README: a 15-second demo and a three-command start at the top.
- **Breaking:** an unknown key *inside* a `qooq.yaml` section is now an error too, where it used to be ignored.
  `run.evn`, `build.templte`, `services.db.tpye` or `health.intervall` fail `qooq manifest validate` and the deploy
  with a "did you mean" hint, and every unknown key in the file is listed in one error. The known keys are read off
  the structs qooq decodes into, so they cannot drift from what is actually read. Names you choose are not checked
  (env variable names, `inputs:` and `services:` names, `build.template_vars` names, which the template checks);
  the fields under `services.<name>` and `inputs.<name>` are. Keys starting with `x-` are allowed at every level.
  A `qooq.yaml` with a key this version does not know must drop it or rename it to `x-…`.
- `qooq status` now has a Docker line: `running`, `not running`, `not installed` or `no permission` (Linux: not in
  the `docker` group), each with the same fix `qooq up` gives. It goes through the `docker` CLI, so OrbStack and
  Colima contexts are honoured, and gives up after 3 seconds instead of hanging on a wedged daemon.
- Low-disk warning: below `QOOQ_LOW_DISK_WARN` free (qooqd flag `-low-disk-warn`, default 5GiB, `0` turns it off),
  a build's output starts with a warning naming the path, the free space and what to clean up (`docker system
  prune`, `qooq image rm`); `qooq deploy .` prints it and `qooq status` checks `$QOOQ_HOME` and, on Linux, Docker's
  data root. It never refuses a build and never deletes anything; the `-build-min-free-disk` 507 gate is unchanged.

## v0.8.3 — 2026-12-16

- A `qooq.yaml` without a `build:` section is now built the way qooq detects, the same as a project with no
  `qooq.yaml` at all. Before, a `qooq.yaml` that only added `services:` (a database) or `inputs:` fell back to
  "build the Dockerfile at the root", so a Node or Python app without a Dockerfile failed with "internal error".
  A project with no Dockerfile and nothing qooq recognizes now fails with "no build: section … add one of" and the
  list of templates, both on deploy and in `qooq manifest validate`.
- Build failures caused by the project now reach you with their cause. qooqd answers 422 with the builder's own
  message ("Cannot locate specified Dockerfile", "The command … returned a non-zero code") instead of "internal
  error"; a build step that runs out of space says "the disk is full" (and still counts as a failed build). Real
  server faults still answer a generic 500. When a build is refused before it prints
  anything, the reason is stored as its build log, so `qooq watch build-log` has something to show.
- An input declared under `inputs:` that the manifest references nowhere now reaches the app as an environment variable
  of the same name. Before, the value had to be repeated in `run.env` (`API_KEY: ${input.API_KEY}`) or the app never
  saw it. Inputs referenced anywhere (run.env, run.command, a service password, …) are unchanged, and a variable a
  service injects (such as `DATABASE_URL`) is never replaced.
- **Breaking:** an unknown top-level key in `qooq.yaml` is now an error, where it used to be ignored. A
  misspelled `servcies:` fails `qooq manifest validate` and the deploy with a "did you mean" hint instead of
  deploying without a database. Keys starting with `x-` (for YAML anchors) are still allowed; unknown keys inside a
  section are still ignored. A `qooq.yaml` with a key this version does not know (for example one written for a
  newer qooq) must drop it or rename it to `x-…`.
- An unknown service type (`type: postgress`) is now caught by `qooq manifest validate`, with a "did you mean"
  hint, instead of failing only after the app image is built. A custom service without an `image` is also caught early.
- Python detection: a project whose requirements name no FastAPI, Flask or uvicorn is started with
  `python <entry file>` instead of `uvicorn main:app`, and a lone `app.py` or `main.py` with no requirements.txt or
  pyproject.toml is now detected as Python (the python template builds with nothing to install).
- Removing a project whose data the watcher may not delete (a database's files owned by the container's user)
  now moves that data aside to `<mounts.dir>/.trash/<namespace>/<name>.<time>` and logs that it can be removed
  with sudo. Before, it stayed in place, and a project recreated under the same name found the old database with
  a new password ("password authentication failed"). Nothing deletes the trash automatically.
- `install.sh` says up front when Docker is missing or `docker ps` fails, with the Linux commands to fix it; the
  README lists them too. The deploy skill's environment check gives the Linux fix (docker group, `systemctl start
  docker`) and prints `QOOQ_CLI=<path>` for the agent's later commands.
- `qooq deploy .` with Docker stopped or not usable gives the same per-OS advice as `qooq up`.
- Ingress: an app that is not running (stopped, crashed, still starting) now answers its address with
  `503` and a short plain-text "This app is not running right now" instead of an empty `200`, so a browser shows
  why and a status check fails. A hostname qooq does not serve answers `404`.
- `inputs:` written as a list (`inputs: [API_KEY]`) fails with a message showing the map form, instead of a raw
  YAML error.
- Deploy skill: an agent deploying one local project now uses `qooq deploy .` by default, the same as the README;
  push-to-deploy (GitOps) is offered as an upgrade when the user wants redeploys on every push, and stays the path
  for multi-project stacks. `wait-and-verify.sh` now fails on any non-2xx answer (`--expect 401,403` for an
  auth-only API), says a 401/403 means the app wants auth rather than "not served", leaves `ENDPOINT_LAN` empty
  when the address only works on this machine (`*.localhost`), and also checks apps reached only through the ingress.
- Docs: USAGE's Quick start now uses the install one-liner, `qooq up` and `qooq deploy .`; running a source build
  moved under "Build (from source)". The walkthrough now starts from the install one-liner and `qooq deploy .`, then adds a database, an input,
  and push-to-deploy. The `services:` and `inputs:` examples in USAGE and DEPLOY-CONFIG match the behaviour above.

## v0.8.2 — 2026-12-16

- Deploy skill: qooq Cloud's address is now `https://console.qooqapp.com` in the sign-in instructions
  (`SKILL.md`, `reference/cloud.md`, `cloud-deploy.sh`).

## v0.8.1 — 2026-12-15

- Watcher: deploy history. Every finished deploy of a target (build, image deploy, rollback) is now
  recorded with its trigger (`poll`, `force`, `upload`, `image`, `rollback`, `branch`, `inputs`, `manifest`,
  `domain` or `stack`), the commit, its message and author, success or failure with the first line of the error,
  start and finish times and the image deployed. `GET /v1/targets/{name}/deploys?limit=` lists them
  newest first (default 20, at most 50); the newest 50 per target are kept, and removing a target
  removes its history. The trigger, deploy, rollback and source-upload endpoints accept an optional
  `actor` (`?actor=`, or `"actor"` in the deploy body), a display name stored with the deploy it causes.
  `pkg/watcherclient` adds `ListDeploys` and `TriggerTargetWith`, `DeployImageWith`,
  `RollbackTargetWith`, `UploadSourceWith` taking `ActionOptions{Actor}`; existing methods are unchanged.
- go-git v5.19.4.

## v0.8.0 — 2026-12-11

- Watcher: new setting `tenant.allowed_registries` (`QOOQ_WATCHER_TENANT_ALLOWED_REGISTRIES`, comma-separated).
  When set, a shared-node namespace (`<account>--<ns>`, the form used on nodes shared by several accounts) may only pull images from the listed registries: image targets, deploy-by-image,
  `services:` images and Dockerfile `FROM`/`COPY --from` are refused otherwise, naming the registry. The
  existing address check cannot stop a registry name whose DNS answer changes between the check and the
  Docker daemon's own lookup; a fixed list of registries closes that. Empty (the default) changes nothing;
  other namespaces are never affected; a malformed entry stops the watcher from starting.
- qooqd, shared-node namespaces only: a network is now created with a host bridge
  interface named `qt` + 13 hex digits (a hash of the network name) instead of docker's `br-<id>`, so a host
  firewall can match these containers alone, for example
  `iptables -I DOCKER-USER -i qt+ -d 169.254.169.254/32 -j DROP` for the cloud metadata address. A
  component in such a namespace deployed to qooqd without a network now gets its own (`qooq-<namespace>-<component>`, the name the
  watcher already used) instead of docker's default bridge. Other namespaces and their networks are unchanged.
  **Existing networks keep their `br-<id>` name**: docker cannot rename a bridge and qooq does not delete
  networks. To bring one under such a rule, remove the network (with its components) and deploy again, or leave
  the existing ones as they are. See "Node firewall" in `docs/USAGE.md` for example rules, why not to block
  `172.16.0.0/12`, and applying them at boot.
- Watcher: a build now fails right after the clone (or upload, or stack repo fetch) when the source
  contains a symlink that resolves outside it, naming the link. Such a link could make the build
  write the generated Dockerfile, or read `qooq.yaml` and detection hints, outside the clone. Links
  that stay inside the source (`node_modules/.bin` and the like) work as before. The manifest read,
  the generated-Dockerfile write and project-type detection (`qooq init` too) also refuse
  non-regular files and links out of the project on their own.
- Auth is required whenever the API is reachable from other machines. qooqd now refuses to start
  when `-listen` is not loopback (for example `0.0.0.0`) or `-allowed-hosts` is set and no token is
  configured; the watcher does the same for `http.host` / `http.allowed_hosts` without
  `QOOQ_WATCHER_HTTP_TOKEN`. The Host-header check that guards a token-less API only stops
  browsers, so these setups were open to anyone on the network; the old startup warning also
  wrongly said remote requests would be refused. Loopback without a token still starts. With
  `qooq up` (qooq-cli) a local install now gets a token by default.
- Watcher, shared-node namespaces only: git fetches (ls-remote,
  clone, a stack's own repo) now check the address actually being dialled and refuse loopback,
  private (RFC 1918, `fc00::/7`), link-local (including `169.254.169.254`), CGNAT `100.64/10`,
  unspecified and multicast addresses, IPv4-mapped forms included; redirects are not followed and no
  proxy is used. A name that resolves inside the network, or a public URL redirecting into it, could
  previously make the watcher connect there. Repositories there cannot use `ssh://` or `git://`
  (`file://` stays governed by `untrusted_repos`). An image target's registry, and the image of a deploy
  request, a `services:` image and a Dockerfile `FROM` or `COPY --from` image (continuation lines and the `# escape=` directive
  followed as the builder does) are refused the same way when the
  registry name resolves to such an address. Targets in other namespaces are unchanged.
- Deploy skill: `wait-and-verify.sh` sends the token `qooq up` keeps in `$QOOQ_HOME/token` when
  `QOOQ_TOKEN` / `QOOQ_WATCHER_TOKEN` are unset and the address is loopback, like the CLI.
- Watcher, shared-node namespaces: always treated as untrusted, whatever `untrusted_repos` says
  (`build.command` refused, mounts narrowed to repo-only even when `mounts.policy` is an
  `allowlist:`, `${env.*}` and the `QOOQ_SECRET_` fallback off, `file://` repos refused). This is a
  behaviour change for those namespaces. It also fixes `untrusted_repos` narrowing mounts in name only: host
  paths were still allowed. (For the operator's own namespaces, `untrusted_repos` narrows `open` to
  repo-only and keeps an allowlist the operator wrote.)
- Watcher, shared-node namespaces: a `FROM` built from ARGs (`ARG BASE=...` then `FROM $BASE`) is
  resolved from the global ARG defaults and checked like any other image; a reference that cannot be
  resolved before the build, or a `COPY --from` containing `$`, fails the build. So does a Dockerfile
  the check cannot read (for example a line over 1 MiB), which used to skip the check and build.
- Watcher: credentials embedded in an http(s) `repo_url` are moved to an encrypted
  `auth_type: basic` credential when a target or stack is created (400 if `auth_credential` is also
  given), and API responses mask userinfo in `repo_url`. Existing rows are masked, not migrated.
- Watcher: git clone and ls-remote time out after `git.clone_timeout` (default 10m), and a clone in
  a shared-node namespace stops after downloading `git.max_clone_bytes` (default 1 GiB). The same limit applies to the
  size of the files such a checkout would write, measured from the tree before anything is
  written, so a small, highly compressed download can no longer unpack into gigabytes.
- Watcher: `run.env_file` refuses anything that is not a regular file (a FIFO no longer blocks the
  pipeline, including one swapped in after the check) and caps what it reads.
- qooqd and the watcher reject JSON request bodies over 4 MiB with 413 (image load/build and source
  upload streams are unaffected). `PUT /v1/targets/{name}/manifest` returns 413 above 1 MiB instead
  of silently truncating.
- Ingress: the proxy is recognised by (default namespace, name), and the name `qooq-ingress` is
  refused in any other namespace, so a component in another namespace can no longer be taken for the proxy and
  joined to every routed network. The per-container attach/leave bookkeeping now forgets containers
  that are gone instead of growing for the life of qooqd.
- A health or crash restart meant for a replaced container no longer restarts the new one (which
  made the watcher roll back the new version). Start and event handling check the container ID the
  same way.
- A docker pull that fails part-way is reported as a failure; an image target no longer records
  the new digest as deployed when it was not pulled.
- Containers started while the docker events stream was down are monitored once it reconnects.
- HTTP health probes no longer follow redirects, so a 3xx counts as healthy as documented (apps that
  force HTTPS no longer stay unready).
- Start and Stop clear a component's readiness, so a restarted database is not treated as ready
  before its probe passes again.
- The restart manager's Inspect under the per-component lock gives up after 30s instead of hanging
  the events loop and reconcile with a stuck docker.
- Process runtime: `meta.json` (which holds the spec's env) and the stdout/stderr logs, including
  the rotated `.old` copies, are written owner-only (0600).
- Stack: a pass that built nothing (a failed revision waiting out its retry backoff), a commit
  waiting for input, and failures qooqd or the disk caused no longer count toward pausing the
  stack. Restarting the watcher no longer rebuilds every `path:` project: the stack's credential is
  compared by value, not by ciphertext.
- Watcher: deploy, upload and stack deploys take the cross-process claim too, so two watchers
  sharing a database no longer deploy the same target at once; a request for a target another
  watcher holds gets 423. A watcher keeps its instance id across restarts (stored 0600 next to the
  sqlite file, or in `mounts.dir` with postgres), so after a crash or kill mid-build it no longer
  answers 423 to its own leftover claim, or holds its stack projects, until the lease runs out.
- qooqd API docs: `openapi.yaml` was invalid YAML (an unquoted description), so `/docs` could not
  load it.
- Deps: bump `go.opentelemetry.io/otel` to v1.47.0, `golang.org/x/net` to v0.64.0
  and the Go toolchain to 1.26.12.

## v0.7.11 — 2026-12-10

- An upsert could be reported as a crash and rolled back while the new version ran fine. A
  reconcile pass that read the record just before the upsert and the containers just after took the
  old container, stopped by the upsert, for the component's own; the restart manager then
  "restarted" it, the watcher rolled back, and the rollback failed on a name conflict with the new
  container. Reconcile now leaves a component alone when its record names another container than
  the one the pass started from, and prefers the recorded or running container when two share it.

## v0.7.10 — 2026-12-10

- Deploy skill: uploading to qooq Cloud no longer fails with "this qooq CLI cannot upload to the
  cloud" when the CLI can. The check piped `qooq deploy --help` into `grep -q`, and under
  `pipefail` the CLI's SIGPIPE failed it.
- Deploy skill: when nobody is signed in to qooq Cloud, it hands the user the full sign-in command,
  `qooq auth login --control-addr https://qooqapp.com`, instead of one that pointed at a local
  development server.

## v0.7.9 — 2026-12-09

- Ingress bound to loopback behind a TLS-terminating proxy on the same machine (`-ingress-bind-ip
  127.0.0.1` with `-ingress-app-domain`): an app's endpoints now list its `https://<host>` address
  under the app domain, without a port. They used to come back empty.

## v0.7.8 — 2026-12-07

- Custom project types: teach a machine a kind of project qooq does not recognize, without changing
  qooq. `~/.qooq/detectors/<name>/` holds `detector.yaml` (which files mark it, its port) and
  `Dockerfile.tmpl`; a repo with those files then deploys without a Dockerfile. `qooq detector
  new|ls|test` in the CLI. See "Custom Project Types" in docs/DEPLOY-CONFIG.md. Run `qooq down && qooq up`
  once after upgrading so the watcher is told where the directory is.
- Template variables may no longer contain line breaks or control characters.
- Gradle projects deploy without a Dockerfile: a new `gradle` build template, picked automatically for
  a repo with `build.gradle` or `build.gradle.kts`. It uses the repo's Gradle wrapper when one is
  committed.
- Ingress: an app's address works again as soon as it starts, instead of up to 5 seconds later. A
  quick stop and start could also leave a started app answering with an empty page for a few seconds:
  a routing pass that read the app as stopped removed its route just after it came back.
- Podman: qooq runs on Podman as well as Docker. qooqd and qooq-watcher reach it through its
  Docker-compatible API; `qooq up` finds Podman's socket by itself when `docker` is not installed.
  Every example is deployed on rootless Podman in CI.
- Docker Desktop, Colima and other engines that run in a VM: when the VM does not share the directory
  a service's data lives in, deploying it said "internal error (500)". It now says which directory the
  engine cannot see and what to do about it (keep qooq's data under your home directory, as
  `qooq up` does, or share the directory in the engine's settings).
- qooq-watcher answers `/healthz` only once its API is up. Before, a client that waited for `/healthz`
  (as `qooq up` does) and then deployed right away could get `404 page not found` from
  `POST /v1/targets`.
- Releases are signed: every archive has a GitHub build provenance attestation and an SPDX SBOM. See "Verifying a release" in SECURITY.md.

## v0.7.7 — 2026-12-05

- CLI: `qooq snapshot save|restore` saves a postgres, mysql, mariadb or mongo component's data to a file and puts it back, so a bad migration can be undone.
- CI now runs the end-to-end smoke tests against real Docker on every change, and the unit tests on
  macOS.
- `${component.x.endpoint}` is now an address other devices can open. With ingress on (the `qooq up`
  default) it was `<name>.localhost`, so a frontend using it as its API address failed on a phone on
  the same network; it is now `<name>.<ip>.nip.io`. Redeploy apps that use it to pick up the change.
- `qooq share <name>` (CLI) gives a running app a temporary public HTTPS address through a Cloudflare
  quick tunnel, until Ctrl-C or `--for`.
- Deploy skill: it no longer passes a fixed `--watcher-addr` when registering a project, so with
  `QOOQ_WATCHER_ADDR` set it deploys to the same watcher it then checks. Its wait script fails at once
  when the watcher has no such target, instead of waiting ten minutes.
- `scripts/agent-eval.sh` measures how often an AI agent, asked to deploy a sample project, ends up
  with a URL that works.
- A `services:` entry with an unknown type (or unsupported `replicas`/`mode`) now fails the deploy
  before any service is created. Before, the services listed ahead of it were already running.
- Removing a project (`qooq watch rm`) no longer races the watcher's self-healing: a check landing in
  the middle of the removal could deploy the app again, leaving it running with no project. During a
  build the removal now answers that a deploy is in progress.
- Tests: every example is deployed in CI; an upgrade test starts this version on data the previous
  release wrote; a failure test kills the daemons mid-build and fills the disk; fuzz tests for uploads, `qooq.yaml` and `${...}`; golangci-lint and coverage in CI.
- Contributor docs: CONTRIBUTING, Code of Conduct, issue and pull request templates, ROADMAP.

## v0.7.6 — 2026-12-02

- The deploy skill redeploys a project the same way it was first deployed (upload or GitOps). Switching
  modes removes the project along with its data, so the skill now does that only when asked, and says
  so first.
- `qooqd` and `qooq-watcher` log their version when they start.

## v0.7.5 — 2026-12-02

- Apps keep their LAN address when the network briefly drops and only a VPN tunnel (such as Tailscale)
  has an address. Before, apps could be given the tunnel address and become unreachable from the LAN.
  The kept address is logged once per gap.

## v0.7.4 — 2026-12-01

- A daemon started without `-ingress` stops the ingress proxy an earlier run left running, so it no
  longer holds port 80.
- The release check that a tag is on `main` now looks at all of `main`'s history, not just its latest commit.

## v0.7.3 — 2026-11-30

- The address apps advertise is taken from the network route out, and never from a Docker or VM
  bridge (such as OrbStack's).
- Apps keep the address they were deployed with across automatic restarts, and each restart has a
  time limit.
- Health checks no longer count failures across a sleep of the machine, so a laptop waking up does
  not restart healthy apps.

## v0.7.2 — 2026-11-27

- Projects that reference each other (`${component.x...}`) deploy correctly the first time, in either
  order.

## v0.7.0 — 2026-11-26

- First public release.
