# synthusers

**Synthetic-user monitoring for any website, written in Go.**

Instead of waiting for real users to hit your site's problems, synthusers
rents out a small fleet of simulated, human-like visitors that continuously
browse any website it is attached to — following links with human think
time, keeping their login sessions, replaying your critical flows — and
report every problem they bump into as a deduplicated, auto-resolving issue
on a built-in dashboard.

Think of it as Checkly / Datadog Synthetics, but self-hosted, embeddable as
a Go library, and driven by exploration instead of only hand-written checks.

```
                      ┌──────────────────────────────────────────────┐
                      │                  synthusersd                 │
   sites attach ────► │  Engine                                      │
   (API / YAML)       │   ├─ scheduler (per-target cadence, sharding)│
                      │   ├─ explorer runner  (free-roam crawler)    │
                      │   ├─ journey runner   (scripted flows)       │
                      │   ├─ checks: http · assets · content         │
                      │   ├─ jserror runner   (headless Chrome)      │
                      │   └─ issue pipeline (fingerprint → store)    │
                      │  Dashboard: JSON API + UI   Store: pg | mem  │
                      └───────────────────┬──────────────────────────┘
                                          │ rate-limited traffic
                              ┌───────────▼───────────┐
                              │  your websites (N)    │
                              └───────────────────────┘
```

## What the users detect

| Family | Type | Severity | How |
| --- | --- | --- | --- |
| HTTP & speed | `http_status` | critical 5xx / warning 4xx | every page fetch |
| | `slow_response` | warning | latency above threshold (default 3s) |
| | `ssl_expiry` | warning <14d, critical <3d | TLS peer certificate |
| Assets | `broken_asset` | warning 4xx / critical 5xx | imgs, scripts, stylesheets, fonts, CSS `url()` refs |
| | `broken_link` | warning / critical | every `a[href]` per page |
| | `mixed_content` | critical | `http://` subresource on an `https://` page |
| Content | `content_mismatch` | warning | per-target assertions (contains / not-contains / regex / min bytes) |
| | `soft_404` | warning | HTTP 200 page that is actually a "not found" screen |
| Browser | `js_error` | critical / warning / info | uncaught exceptions, `console.error`, failed requests in a real Chrome |
| Flows | `journey_failed` | critical | a scripted journey (login, checkout…) failed a step |

Every check also emits **pass** observations, so issues resolve themselves
when the site is fixed — the dashboard shows a clean picture, not a stale
list. Findings dedupe by fingerprint (target + type + URL), so a broken logo
linked from 40 pages is **one** issue with a growing occurrence count.

## Repository layout

```
*.go (root)            core library (import "github.com/s-Himansh/synthusers"): types, Engine,
                       scheduler, personas, rate limiting, live events,
                       Store interface, memory store
runners/               what a visit does
  explorer/            free-roaming human-like crawler
  journey/             scripted HTTP flow player + small CSS selector engine
  browserjourney/      scripted journeys in Chrome
  autoflow/            optional HTML form discovery and journey generation
checks/                http / assets / content detectors
  jserror/             headless-Chrome (chromedp) JS error detector
store/postgres/        PostgreSQL store (pgx) + embedded schema
internal/              used by the daemon only, not importable
  dashboard/           JSON API + embedded single-page UI
  alerts/              Slack and Discord alerts
  brokensite/          the deliberately broken demo site
cmd/synthusersd/       the daemon (YAML config, one binary)
cmd/brokensite/        runs the demo site
test/e2e/              full-stack tests against the demo site
configs/               example.yaml (every key documented), docker.yaml,
                       demo.yaml (demo shop in Chrome on a Mac),
                       local.yaml (yours, git-ignored)
deploy/                Dockerfiles + docker-compose.yml (full stack)
```

## Quick start

Watch your own site (needs Go; no config file or database):

```bash
go install github.com/s-Himansh/synthusers/cmd/synthusersd@latest
synthusersd https://your-site.com     # then open http://localhost:8080
```

It visits every 5 minutes at up to 2 requests per second, and loads a few
pages in Chrome if one is on your `PATH`. History is kept in memory, so it
resets on restart. Only point it at sites you are allowed to test.

### Try it on the demo shop

```bash
make build
./bin/brokensite -http :6060 -https :6161 &   # deliberately broken demo shop
./bin/synthusersd -config configs/example.yaml &  # in-memory store, port 8080
open http://localhost:8080
```

The dashboard fills with real findings in about two minutes: broken images
and scripts (incl. one referenced from CSS), dead links, an HTTP 500, a soft
404, mixed content on the HTTPS site, a slow endpoint, a 10-day TLS
certificate, and a failing login journey. Visitors pause between pages like
people do, and a visit reports its findings once it has finished browsing.

For journeys, schedules or Postgres, use a config file:
`cp configs/example.yaml configs/local.yaml`, edit `targets:`, then `make run`.

## The dashboard

Local only by default: it has **no login**, and anyone who can reach it can
add or remove sites. Put an authenticating proxy in front before exposing it,
and have the proxy keep the original `Host` header. To open it under your own
name, list that name in `server.hosts`; only `localhost` and IP addresses work
without it, so that other websites can't reach it through your browser. Changes
sent by other websites are refused. The API never returns header values, what journeys from
the config type into forms, or what test paths type into hidden fields.

- **Overview**: key numbers with small charts, live visits, the issues that
  need attention, and what Chrome is doing. Each live visit is a route of
  pages; click a page to see its requests or JavaScript errors.
- **Issues**: filter, search, expand evidence, resolve manually (they also
  auto-resolve).
- **Chrome**: whether the browser is reachable, and recent JavaScript checks
  and journeys.
- **Sites**: add a site, visit it now, remove it, or edit its
  [test paths](#test-paths).
- **Visits**: what the users did recently.
- JSON API under `/api/*` (`/api/stats`, `/api/issues`, `/api/targets`,
  `/api/runs`, `/api/browser`, `/api/live` (SSE)) and `/healthz`: everything
  the UI does is available to scripts.

### Test paths

A test path is a journey added in the dashboard, without code or a restart:
**Sites → Test paths → New test path**. List the steps in the words on the
page (open `/login`, fill in "Password", click "Sign in", the page should show
"Welcome back"), press **Try it** to see which step fails and why, then
**Save**. Every visitor runs it on each visit, after the journeys from the
config, unless the site is set to "Explore only".

- **Steps are real.** Trying or visiting submits forms and places orders. With
  three visitors, a path that orders something orders three per visit.
- **Use a test account.** Passwords are stored unencrypted. They are never
  shown again, and are deleted if the site moves to another address; the path
  then waits until you type them again. If the site's own form puts a password
  in the page address, it can still appear in live visits and issues.
- Paths only open pages on the site's own address. Journeys from the config
  are read-only here, and win over a test path with the same name.
- Limits: 20 paths per site, 50 steps per path, one try at a time per site,
  each stopped after two minutes.
- They survive restarts with Postgres, not with the in-memory store.

| Request | Does |
|---|---|
| `GET /api/targets/{id}/journeys` | list them, with their `source` (`config` or `dashboard`) |
| `PUT /api/targets/{id}/journeys/{name}` | add or replace: `{"steps":[{"goto":"/login"}, …]}` |
| `DELETE /api/targets/{id}/journeys/{name}` | delete, and resolve its issue |
| `POST /api/targets/{id}/journeys/try` | run once without saving; returns each step's result |

## Alerts

Create an incoming webhook in Slack or Discord and pass its URL:

```bash
export SYNTHUSERS_SLACK_URL=https://hooks.slack.com/services/...
export SYNTHUSERS_DISCORD_URL=https://discord.com/api/webhooks/...
synthusersd https://your-site.com
```

After each visit you get one message listing the issues that opened (or came
back) and the ones that were fixed. Only critical issues alert by default;
set `alerts.min_severity` in the config for more. With the in-memory store,
open issues alert again after a restart.

## Configuration (`configs/example.yaml` documents every key)

```yaml
server:      { addr: 127.0.0.1:8080 }
store:       { backend: memory | postgres, dsn: postgres://... }
engine:
  interval: 5m          # default cadence per target
  workers: 8            # concurrent target runs
  rate_limit: 2         # req/s per target domain — the safety valve
  shard: 0 ; shards: 1  # fleet sharding (see below)
explorer:    { max_pages: 15, max_depth: 3 }
checks:      { slow_ms: 3000, ssl_warn_days: 14, max_assets: 25, max_links: 20 }
js:          { enabled: true, remote_url: http://chrome:9222, sample_default: 3 }
targets:
  - id: shop
    start_url: https://shop.example.com/
    mode: both            # explorer | journey | both
    interval: 10m
    visitors: 3           # a crowd: 3 personas browse at once, own cookies each
    insecure_skip_verify: false
    assertions: [ { contains: "Add to cart" } ]
    js: { sample: 3, sample_visitors: 2, always: [/checkout] }  # 2 visitors JS-sample 3 random pages, plus /checkout every time
    journeys:
      - name: login-and-checkout
        steps:
          - goto: /login
          - fill: { selector: "input[name=username]", value: "demo" }
          - fill: { selector: "input[name=password]", value: "hunter2" }
          - submit: "form[action=/login]"
          - expect: { contains: "Welcome back", status: 200, max_ms: 1500 }
          - click: "a[href=/logout]"
          - expect: { contains: "Signed out" }
```

Journey steps: `goto`, `fill`, `submit` (real form simulation: hidden
fields, checkboxes, selects, method/action from the markup), `click`
(links and submit buttons), `expect` (status / contains / not-contains /
regex / headers / max_ms), `think` (human pause). Selectors support
`tag`, `#id`, `.class`, `[attr]`, `[attr=v]`, `[attr*=v]` and descendant
combinators — enough for real forms without a full CSS engine.

Steps can also use the words on the page instead of selectors:

```yaml
- fill: { label: "Password", value: "hunter2" }
- click_text: "Sign in"
```

`label` matches a field's label, `aria-label` or placeholder; `click_text`
matches a button's or link's text, `aria-label` or image description. The
whole text must match; case and extra spaces don't matter. For a dropdown,
`value` can be the option's visible text. If nothing matches, or more than one
thing does, the step fails and says what the page has. Checkboxes still need a
selector, and Chrome.

Journeys run over plain HTTP by default, so page scripts don't run. Set
`browser_journey.enabled: true` to replay them in Chrome, which JavaScript
sites need. There, each step waits up to `browser_journey.wait` (10s) for its
element or expected text to appear, `max_ms` limits that wait, and
every visitor starts each visit with no cookies.

## AutoFlow

AutoFlow discovers forms in server-rendered HTML and can replay them through
the configured HTTP or Chrome journey runner. Start with the demo shop and
add this top-level section to a copy of `configs/example.yaml`.

```yaml
autoflow:
  enabled: true
  allow_post: false
  max_pages: 8
  max_depth: 2
  max_flows: 5
  ignore_paths: ["/admin", "/internal"]
```

With `allow_post: false` (the default), each visitor logs the number of
eligible flows and runs only the manual journeys. AutoFlow is disabled for
`mode: explorer`. Page and depth limits on a target can lower the discovery
budgets. The crawl follows same-origin links and skips destructive path
segments starting with logout, signout, delete, remove or cancel, plus the
configured path prefixes. These restrictions are specific to AutoFlow.
The explorer, manual journeys and JavaScript sampling run independently.

**Enable replay only on disposable test sites.** Setting `allow_post: true`
enables real GET and POST form submissions across eligible targets. A page
can create accounts, send messages or place orders. The checks on discovered
links and actions cannot constrain what a page's JavaScript does. Chrome
networking also runs outside the engine's HTTP rate limiter.

For the demo login, add `credentials: {login: {username: demo, password: hunter2}}`
under `autoflow`. Credentials are shared by flow kind across YAML target
start URLs and used only for POST forms. Use throwaway accounts and keep
local configuration out of version control.

AutoFlow runs generated journeys after manual ones. It infers login, signup,
contact, search, checkout or other from the form action and fields. It skips
ambiguous selectors, unsupported actions and password forms using GET.
Hidden inputs keep their server-provided values. HTTP replay expects a final
200, and both runners look for “welcome” on login/signup or “thank” on
contact, ignoring case. These English checks are heuristics. Write a manual
journey for site-specific success criteria. Look for `autoflow:` in journey
names in the dashboard. A later successful replay resolves the same issue.

## Using it as a Go library

```go
import (
    "github.com/s-Himansh/synthusers"
    "github.com/s-Himansh/synthusers/checks"
    "github.com/s-Himansh/synthusers/runners/explorer"
    "github.com/s-Himansh/synthusers/runners/journey"
)

eng := synthusers.New(synthusers.Config{Interval: 5 * time.Minute}, synthusers.NewMemoryStore())
eng.Use(checks.HTTP(checks.HTTPOptions{SlowThreshold: 3 * time.Second}))
eng.Use(checks.Assets(checks.AssetsOptions{}))
eng.Use(checks.Content())
eng.SetRunner("explorer", explorer.New(explorer.Options{MaxPages: 20}))
eng.SetRunner("journey", journey.New())
_ = eng.AddTarget(synthusers.Target{ID: "shop", StartURL: "https://shop.example.com/"})
eng.Start(ctx) // returns immediately; cancel ctx to stop
```

Optional pieces: `eng.UseJS(jserror.New(jserror.Options{RemoteURL: "http://chrome:9222"}))`
for browser checks, `postgres.New(ctx, dsn)` for a durable store, and
`eng.NewFetcher(target, persona)` if you write your own runner. A custom store
can keep test paths by also implementing `synthusers.JourneyStore`, and a
custom journey runner reports each step to "Try it" through
`RunRequest.OnStep`.
The core package depends only on the standard library plus
`golang.org/x/net`; every optional capability is a subpackage you wire in.

## Deployment

### Docker Compose (full stack)

```bash
make up                       # synthusersd + postgres + headless chrome + demo site
open http://localhost:8080
```

`configs/docker.yaml` wires the daemon to the Postgres sidecar and the
`chromedp/headless-shell` sidecar that provides real-browser JS checks.
Remove the `brokensite` service (`deploy/docker-compose.yml`) and the demo
target for production. `make down` stops the stack.

### Binary

```bash
make build
./bin/synthusersd -config /etc/synthusers/config.yaml
```

The binary is static (`CGO_ENABLED=0`); the distroless Docker image only
adds CA certificates.

## Scaling to 100+ sites: sharding

Run several `synthusersd` instances against the **same Postgres store**, each
with a distinct shard:

```bash
SYNTHUSERS_SHARDS=4 SYNTHUSERS_SHARD=0 ./synthusersd -config config.yaml
SYNTHUSERS_SHARDS=4 SYNTHUSERS_SHARD=1 ./synthusersd -config config.yaml
...
```

Targets are partitioned by `hash(target.id) % shards`, so every site is
visited by exactly one instance — cadence stays correct and the per-domain
rate limit (which is per instance) is never split across instances.
Restart jitter spreads targets across the interval, so a whole fleet
restarting does not thundering-herd a datacenter. The dashboard aggregates
automatically because all instances share one store.

**Live events across shards**: with the postgres store the daemon
automatically starts a LISTEN/NOTIFY bridge, so a dashboard attached to any
shard streams the whole fleet's live runs — every card, every instance.
Persona names in config are validated at startup: a typo in `personas:` is
warned about the moment the daemon starts, not at the first run.

## Being a good citizen on the sites it watches

- **Per-domain token bucket** on every outbound request (default 2 req/s,
  configurable per target), independent of think-time pacing.
- **Human think time** (2–10s per page, per persona) between page actions.
- **Budgets everywhere**: pages per run, depth, assets per page (25),
  links per page (20), one probe per URL per run (shared probe cache).
- **Crowds share the budget**: `visitors: N` runs N distinct personas at
  once, but they draw from the same per-domain token bucket, so a crowd
  never raises the request rate against the site. Only the first visitor
  runs browser (JS) checks.
- **Identity rotation**: six built-in personas (Chrome/Firefox/Safari/Edge/
  iPhone) with their own cookie jars — sessions persist like a returning
  visitor. Custom personas via config.
- Sites under test can opt out per header (`targets[].headers`), and
  `rate_limit` can be lowered per target.
- `targets[].headers` go only to the site itself: the start URL's host, with
  or without `www.`, and never from an https site to plain http. Other hosts,
  including other subdomains, don't get them.

## Development

```bash
make test   # unit + integration + full-stack E2E + real-Postgres store test
make lint   # formatting, go mod tidy, vet, staticcheck, workflow files
make vuln   # known vulnerabilities
make smoke  # Docker stack: build, start, check the demo login in Chrome, remove
make run-demo   # demo site + daemon
make run        # daemon on configs/local.yaml
```

The test suite boots a real PostgreSQL 17 (embedded binaries, no Docker
needed) and runs the whole engine against the broken demo site, asserting
every issue family is detected, deduplicated, and auto-resolved after a fix.

CI runs `lint`, `test` and `docker` on every pull request. A skipped test fails
CI, so Chrome and Postgres are always covered there.

### Notes

- The `jserror` package needs a Chrome DevTools endpoint: either a local
  Chrome/Chromium (`js.exec_path` or on `PATH`) or the headless-shell
  sidecar (`js.remote_url`). Without one, JS checks are skipped gracefully
  — everything else keeps working.
- The in-memory store resets on restart; use Postgres for history.

## License

[MIT](LICENSE). The embedded Geist fonts are under the
[SIL Open Font License 1.1](internal/dashboard/static/fonts/OFL.txt).
