# Dashboard

Management panel with pooled quota, history and run-out projections.

Imported from [Nichokas/CLIProxyAPI](https://github.com/Nichokas/CLIProxyAPI) at `29f6345e3` (MIT),
which is inspired by Theo's "prox". Local changes: Kiro sign-in removed, more complete secret
masking in the config editor, `soonest-reset` in the strategy picker, newer axios.

Build with Bun 1.5+: `bun install --frozen-lockfile && bun run build`, then copy `dist/index.html`
to `static/management.html` next to the server. Set `management.disable-auto-update-panel: true`,
or the server replaces it with the upstream panel.

The server records Claude and Codex quota history from the rate limit headers on normal traffic, so
the chart fills in without a browser open. Other providers are recorded only while the panel is open.
