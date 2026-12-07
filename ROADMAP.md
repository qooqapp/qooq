# Roadmap

English | [繁體中文](ROADMAP.zh-TW.md)

What we plan to work on next, roughly in order. Nothing here is a promise of a date. If you want to
work on one of these, open an issue first so we can agree on the approach.

## Next

- **Measure how well AI agents deploy.** `scripts/agent-eval.sh` has Claude Code, Codex or Cursor
  deploy a set of sample projects and checks for itself that each URL works. Next: publish baseline
  numbers for each agent, and run it regularly, so a change to the deploy skill shows whether it made
  things better or worse.

## Later

- A preview deploy per Git branch, so a broken change does not replace the working version.
- A local web page that shows services, their status and their logs.
- Scheduled jobs (cron).
- Stronger isolation for code you have not reviewed: a sandboxed runtime and limits on outbound
  network access.

## Testing

- Running the end-to-end tests on Docker Desktop. CI runs them on Docker Engine and rootless Podman
  on Linux, and they have been run by hand on OrbStack and Colima.

## Done recently

See [CHANGELOG](CHANGELOG.md).
