# TODO

## URGENT: changing an env file doesn't reach the running app

`dgett <app>.env --set` (and `dgett <remote> <app>.env --copy`, which calls it over ssh) writes
`/etc/dgett/env/<app>.env` and returns. Apps read the file only at start, and nothing restarts them:

- Running `dgett` / `dgett <remote>` again on the same commit does **not** restart either: `deploy()` sees
  `deploys[id]` already exists and only reapplies routes.
- So the only way to apply a new key today is a new commit, or restarting the daemon (which restarts every app).

Wanted: after `envset` succeeds, restart every running deployment whose `EnvFile` is that path.

- Watch deployments (`d.w != nil`): `w.swap(d)` starts a new generation with the env and drains the old one,
  without downtime. `swap` takes `opMu`, and the `envset` case holds `opMu` around `envSet`, so call it after unlocking.
- Commit deployments: `stop(id)` deletes `buildsDir/<id>`, so restarting through `deploy(record.Req, cfg)`
  (as `restoreDeployments` does) rebuilds from scratch. Better: start a new process in the existing build dir and
  swap sockets the way watch does, or at least keep the build dir.
- Report which deployments were restarted (or failed, for example on missing keys) in the `envset` response,
  so `--set` and `--copy` print it.

Related: `--copy` copies this machine's `/etc/dgett/env/<app>.env`, never the repo's `.env`, and fails on a
first remote deploy ("is empty on this machine, nothing to copy"). Consider `--copy` falling back to the repo's
`.env`, or taking a file argument, so one command sets a remote's env from the file the user just edited.
