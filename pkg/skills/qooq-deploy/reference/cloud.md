# Deploying to qooq Cloud

Read this only when `cloud-deploy.sh detect` printed `CLOUD=ready` and the user wants
qooq Cloud (see the table at the top of SKILL.md).

qooq Cloud gives the service a public address and gets the code one of **two ways**:

- **Upload**: packs the directory as it is on disk and sends it. No git, no GitHub.
  Nothing redeploys by itself; every change is another upload. (`cloud-deploy.sh upload`
  wraps the CLI's `qooq deploy --cloud`; use the script, it reports the same way as `ship`.)
- **GitHub**: qooq Cloud builds from a GitHub repo, and every `git push` redeploys.

The steps all go through `~/.claude/skills/qooq-deploy/scripts/cloud-deploy.sh`; exit codes
are `0` ok, `1` failed, `2` needs the user's input, `3` stop and ask the user (or have them
do something).

1. **Config.** Detect and write `qooq.yaml` exactly as in SKILL.md's **Steps** 2, 3 and 5
   (container port, `auto:` host port, `inputs:` for values only the user knows; never
   commit a `.env`). Run `qooq manifest validate qooq.yaml`.
2. **Pick the way in.** `cloud-deploy.sh remote <project-dir>` first (read-only).
   - `REMOTE=github` → the project already lives on GitHub; use the GitHub path
     (steps 3-6) unless the user asked for an upload.
   - `REMOTE=none` / `not_github` (exit 3) → **always STOP and ask the user**
     (multiple-choice), offering both: **upload directly** (no git or GitHub needed; run it
     again after each change) or **connect a GitHub repo** (push to redeploy; a new repo is
     created for them, private or public). List upload first as the recommended option.
   - Upload chosen → **skip steps 3-5**: run
     `cloud-deploy.sh upload <project-dir> <name> [-n <namespace>]`, then report as in
     step 6. It uploads what `.gitignore`/`.qooqignore` let through and never a `.env*`
     file (secrets are referenced from qooq.yaml as `${secret.NAME}`); the CLI prints
     `packed N files, <size>` first, so tell the user if that is far larger than the
     project should be and add a `.qooqignore`. An exit 3 means the name belongs to a
     git-built service: ask for another name. Identical content is a no-op; add
     `--force` to rebuild anyway.
3. **Commit** (GitHub path). `cloud-deploy.sh commit <project-dir> <name>` — git init if needed, then the
   same large-file guard as local GitOps (it stops and names the files; relay that, do
   not bypass it with `QOOQ_ALLOW_LARGE_FILES` unless the user says those files belong).
   The component name follows the same DNS-label rule as step 1.
4. **GitHub remote.** Skip when step 2 printed `REMOTE=github`. Otherwise the user chose
   GitHub in step 2; ask **private or public?** (default to private; say that public means
   anyone can read the code). Only after the answer:
   `cloud-deploy.sh create-repo <project-dir> <repo-name> private|public`. If it prints
     `GH=not_installed` or `GH=not_authenticated`, do not improvise: relay its `NEXT=` lines
     (the user creates the empty repo or runs `gh auth login` themselves), then re-run `remote`.
5. **Ship.** `cloud-deploy.sh ship <project-dir> <name> [-n <namespace>]` (namespace
   defaults to `default`). It refuses uncommitted changes, pushes the branch, then runs
   `qooq project create <name> --repo <https URL> --branch <branch> -n <ns> --wait -o json`
   for a new service, or `qooq project deploy <name> -n <ns> --wait -o json` when
   `project get` finds it. `--wait` follows the **new** build, so the result is this
   deploy's, not the previous one's. If a service of that name exists but builds a
   **different repo**, the script stops (exit 3): ask the user whether to overwrite or
   rename; do not pick for them.
6. **Report.** The script prints `ENDPOINT=<url>` and `PROBE=<url> -> HTTP <code>` (it
   really calls the URL). Report the URL and the code you saw. `ENDPOINT=none` means
   deployed but **no public URL**: the app publishes no port; the usual cause is a missing
   `run.ports: ["auto:<port>"]` — fix the manifest, then commit and ship again (or upload again). A non-2xx probe
   right after a green deploy is worth one retry in ~10 s before calling it broken.

**Updating later**: on the GitHub path a `git push` to the deployed branch redeploys by itself; on the upload path run `upload` again.
`qooq project deploy <name> -n <ns> --wait` forces one; `qooq project logs <name> -n <ns>`
prints what the running app writes (`--tail N`, `-f` to follow), and `--build` prints the
last build log instead.

**Where to stop and ask**: (a) running `qooq auth login`, (b) upload or GitHub, and a new GitHub repo's
visibility, (c) a name collision with a different repo, (d) `needs_input` values, (e) deploying
to qooq Cloud when the request sounded local. Everything else runs unattended.

| Symptom | Cause | What to do |
|---|---|---|
| `detect` → `not_signed_in`; or a command says "not signed in" / "token is no longer accepted" | no login, or the token was revoked | the user runs `qooq auth login --control-addr https://console.qooqapp.com` (interactive browser flow; later commands use the address they last signed in to) and you re-run; never ask them to paste a token into the chat |
| `QOOQ_CONTROL_TOKEN` is set (agents, CI): `detect` → `not_signed_in` with a `WHY` naming the token, or a command says "QOOQ_CONTROL_TOKEN is not accepted" | the env token expired / was revoked, or (older server only) no account could be found for it | the user sets a valid `QOOQ_CONTROL_TOKEN` from the console's API token page (`QOOQ_ACCOUNT` is optional: the server names the token's account, and it is only needed when it cannot); the env token takes precedence over any login, so `qooq auth login` does not help |
| a command says "this token isn't allowed to …" / "… is outside this token's scope" / "created by someone who can no longer …" | the token lacks the action or the target (a `qooq auth login` token is scoped too: deployer by default) | tell the user what it said, including the `or sign in again …: qooq auth login …` line the CLI printed, if any; signing in again is the user's step, not yours. For a `QOOQ_CONTROL_TOKEN` or `--token-file` token, an account admin issues one that covers it. Do not retry |
| `REMOTE=none` | project has no GitHub remote | step 2: ask upload or GitHub; then `upload`, or `create-repo` (or give the user the two commands) |
| `ship` says push failed | git credentials or no permission on the remote | relay git's message; the user fixes access, then re-run |
| build failed with `could not read Username`, `authentication required` or `repository not found` | the repo is private and qooq Cloud cannot read it | say so plainly: grant qooq Cloud access to this repo (the script prints where), then `ship` again. Or make the repo public |
| `BUILD: failed` for another reason | Dockerfile / build error | the CLI already printed the log tail; fetch more with `qooq project logs <name> -n <ns> --build`, fix the cause, commit, `ship` again |
| exit 2, `BUILD: needs_input` | `inputs:` declared in `qooq.yaml` with no value yet | `qooq project input <name> -n <ns>` lists them; ask the user for each value by its description (never invent one), then `qooq project input <name> -n <ns> NAME=value` (secrets: `NAME=@file`, keeps it out of shell history) — that redeploys by itself. |
| deployed but `ENDPOINT=none` | no published port | see step 6 |
| the CLI refuses with a message about the account (not allowed, limit reached) | the account cannot do this right now | relay the message as is; remove a service only if the user asks (`qooq project rm`, which needs an admin token: the default login is deployer and gets a 403, so the user signs in again with `qooq auth login --preset admin` first) |

A token can also come from a file for one command or one MCP server: `--token-file PATH` (`-` = stdin; mode 600, max 4 KiB; wins over `QOOQ_CONTROL_TOKEN`), or `qooq mcp install --cloud-token-file PATH` which registers the path, never the token. A "readable by other users" error means `chmod 600` the file. A process-substitution path (`<(cmd)`) is refused as not a regular file: pipe into `--token-file -` instead. Never put a token value in an argument or in chat.

When the user wants you (or CI) to deploy without their own login, suggest a scoped token: on the console, API token → Create token, pick a role (usually deployer) and a scope limited to the namespaces or services you work on, then they place it in `QOOQ_CONTROL_TOKEN` or a mode-600 file themselves.

A login token from `qooq auth login` is scoped as well. With no flags it is **deployer, whole account, 90 days**: it can deploy, roll back, stop/start, pause/resume, create services and set inputs, and read status and logs, but it **cannot remove a service or delete a service's data**. Anything more is the user's choice, made when they sign in: `--preset viewer|deployer|admin` (or `--actions a,b`), `--scope project:<ns>/<name>` (repeatable; `*` for a whole segment), `--expires-in 30d|never`. Never suggest `--preset admin` or `--expires-in never` for your own use; mention `--preset admin` only when the user asked for something that needs it (removing a service). `qooq auth status` shows what the stored token can do.

Do not run `qooq-env.sh`, start qooqd/watcher, or add a `qooq` git remote on either path:
nothing runs locally; on the GitHub path the user's `origin` is the only remote involved.

