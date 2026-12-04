# Roadmap

English | [繁體中文](ROADMAP.zh-TW.md)

What we plan to work on next, roughly in order. Nothing here is a promise of a date. If you want to
work on one of these, open an issue first so we can agree on the approach.

## Next

- **Measure how well AI agents deploy.** A fixed set of sample projects, and a script that has Claude
  Code, Codex or Cursor deploy each one and checks that the URL works. This tells us whether a change
  to the deploy skill made things better or worse.
- **Share an app with someone outside your network.** One command that gives a running app a
  temporary public HTTPS address, for showing work to someone else.
- **Snapshots of app data.** Save and restore an app's database, so a migration that goes wrong can
  be undone.
- **Addresses that work from other devices.** With ingress on, `${component.x.endpoint}` is a
  `<name>.localhost` address, which only works on the machine itself. A frontend that uses it as its
  API address does not work from a phone on the same network.

## Later

- A preview deploy per Git branch, so a broken change does not replace the working version.
- A local web page that shows services, their status and their logs.
- Scheduled jobs (cron).
- Adding detection for a new kind of project without changing qooq's code.
- Podman as a container runtime.
- Stronger isolation for code you have not reviewed: a sandboxed runtime and limits on outbound
  network access.
- Signed releases and a software bill of materials (SBOM).

## Testing

- Fuzz tests for the inputs qooq reads from projects: `qooq.yaml`, uploaded archives, `${...}`
  interpolation.
- Upgrade tests: start a new version on data written by an older one.
- Running the end-to-end tests on Docker Desktop, OrbStack and Colima, not only Docker Engine on
  Linux.
- Failure tests: a daemon killed in the middle of a build, a full disk.

## Done recently

See [CHANGELOG](CHANGELOG.md).
