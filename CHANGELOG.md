# Changelog

What changed in each release of qooq (`qooqd`, `qooq-watcher`, the deploy skill and `install.sh`).
The `qooq` CLI has its own releases in [qooq-cli](https://github.com/qooqapp/qooq-cli/releases).

## Unreleased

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
- Watcher, shared-node namespaces only (`<account>--<ns>`): git fetches for a tenant (ls-remote,
  clone, a stack's own repo) now check the address actually being dialled and refuse loopback,
  private (RFC 1918, `fc00::/7`), link-local (including `169.254.169.254`), CGNAT `100.64/10`,
  unspecified and multicast addresses, IPv4-mapped forms included; redirects are not followed and no
  proxy is used. A name that resolves inside the network, or a public URL redirecting into it, could
  previously make the watcher connect there. Tenant repositories cannot use `ssh://` or `git://`
  (`file://` stays governed by `untrusted_repos`). An image target's registry, and the image of a deploy
  request, a `services:` image and a Dockerfile `FROM` or `COPY --from` image (continuation lines and the `# escape=` directive
  followed as the builder does) are refused the same way when the
  registry name resolves to such an address. Offline (non-tenant) targets are unchanged.
- Deploy skill: `wait-and-verify.sh` sends the token `qooq up` keeps in `$QOOQ_HOME/token` when
  `QOOQ_TOKEN` / `QOOQ_WATCHER_TOKEN` are unset and the address is loopback, like the CLI.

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
