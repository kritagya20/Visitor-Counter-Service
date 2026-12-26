# Visitor Counter Service

A small Go API that counts total views and unique visitors for websites that have no backend.

Static sites have nowhere to store a visitor count. This service gives them one: the site sends a request when a page loads, and the API returns the updated totals to display. It sets no cookies and never stores IP addresses.

This repository is only the API. A page that shows the numbers belongs to its own project; the first will be [my portfolio](https://kritagya20.github.io/portfolio-website-react). A site's totals are given only to that site's own pages. Each site's analytics are private to its owner unless they choose to open them. Nobody needs an account or a login.

> **Version 1 is live** at `https://visitor-counter-service.vercel.app` since 26 December 2026. No page uses it yet. [Status](#status) says what is still untested.

## Contents

- [Status](#status)
- [Features](#features)
- [How counting works](#how-counting-works)
- [Getting started](#getting-started)
- [Usage](#usage)
- [API](#api)
- [Access and site ownership](#access-and-site-ownership)
- [Configuration](#configuration)
- [Architecture](#architecture)
- [Privacy and security](#privacy-and-security)
- [Development](#development)
- [Deployment](#deployment)
- [Limitations](#limitations)
- [Contributing](#contributing)

## Status

| Part | State |
| --- | --- |
| Record visits; count total views and unique visitors | Built |
| Origin check, body size limit and input checks | Built |
| `add-own-site` admin command and `/health` | Built |
| Summary endpoint | Built |
| Rate limits and traffic caps for each network address | Built |
| Bot filter | Built |
| `pause-site`, `resume-site`, `remove-site`, `set-site` and `check-traffic` admin commands | Built |
| `SERVICE_PAUSED` switch for the whole service | Built |
| Ownership checks, read keys and analytics | Built |
| `export` and `import` admin commands | Built |
| Load tests | Built; [results from one computer](loadtest/README.md#results) |
| Automatic release, daily traffic check and weekly export through GitHub Actions | Live; all three have run on GitHub |
| Ownership check of a site, by file or DNS | Built; refuses a real site without the code. Accepting one is tested only with local stand-ins |
| Public service on Vercel and Neon, with edge cache, firewall rule and address header | Live |
| Country header from Vercel | Built; not confirmed on the live service |

## Features

Version 1 covers:

- **Total views and unique visitors**, counted for the site as a whole
- **Analytics** by day, country, device type and referrer
- **Totals for the site's own pages**, without an API key
- **Private analytics by default**, readable only with that site's read key
- **Ownership checks** before a new site is activated
- **Accurate under load**: simultaneous visits are neither lost nor counted twice
- **Several sites on one deployment**, each with its own counts and settings
- **Abuse protection** through a firewall, traffic caps, bot filtering, origin checks and pause switches

## How counting works

| Term | Meaning |
| --- | --- |
| Total views | Every accepted page load, including refreshes |
| Unique visitors | Visitors counted once per counting window |
| Counting window | Starts when a visitor is counted; refreshing does not extend it. 1 hour by default |
| Same visitor | Same site, network address and browser signature (user agent) |
| Network address | One IPv4 address or one IPv6 /64 block |

For example, with a 1-hour window, one person who loads the site at 10:00, 10:20 and 11:05 adds 3 total views and 2 unique visitors.

To limit fake traffic, each network address can add at most 20 new unique visitors per counting window and 500 views a day to a site. Anything above that is not counted. Known bots, headless browsers and requests without a browser signature are not counted either.

## Getting started

You need [Go](https://go.dev/doc/install), [Docker](https://docs.docker.com/get-docker/) and the [goose](https://github.com/pressly/goose) migration tool.

1. Clone the repository and start PostgreSQL:

   ```bash
   git clone https://github.com/kritagya20/Visitor-Counter-Service.git
   cd Visitor-Counter-Service
   docker compose up -d
   ```

2. Set the environment variables, using the database credentials from `docker-compose.yml`:

   ```bash
   export DATABASE_URL="postgres://USER:PASSWORD@localhost:5432/DATABASE?sslmode=disable"
   export ADMIN_DATABASE_URL="$DATABASE_URL"
   export VISITOR_HASH_KEY="$(openssl rand -hex 32)"
   export PORT=8080
   ```

3. Create the tables and start the server:

   ```bash
   goose -dir migrations postgres "$ADMIN_DATABASE_URL" up
   go run ./cmd/server
   ```

4. In another terminal with the same variables set, add your site and its allowed origin:

   ```bash
   go run ./cmd/admin add-own-site -id portfolio -origin http://localhost:5173
   ```

5. Record a visit. In production, Vercel adds the address header itself. The browser name is needed because plain `curl` counts as a bot:

   ```bash
   curl -X POST http://localhost:8080/v1/sites/portfolio/visits \
     -H "Origin: http://localhost:5173" \
     -H "X-Vercel-Forwarded-For: 203.0.113.7" \
     -A "Firefox"
   ```

The API is now available at `http://localhost:8080`. Sharing one database account is fine locally; production uses two.

## Usage

Record a visit when the page loads. The browser sends the `Origin` header itself, and it must match the origin registered for the site.

```js
const API = "https://your-deployment.vercel.app";
const referrer = document.referrer ? new URL(document.referrer).origin : "";

const response = await fetch(`${API}/v1/sites/portfolio/visits`, {
  method: "POST",
  body: JSON.stringify({ referrer }),
  signal: AbortSignal.timeout(5000),
});

if (response.ok) {
  const { totalViews, uniqueVisitors } = await response.json();
  // Display the totals.
}
```

The body is optional and says which website the visitor came from. Set no content type: `application/json` makes the browser ask for permission first, which this API does not answer.

This adds a view on every page load. To add fewer, [count each browser once a day](#count-each-browser-once-a-day).

Run this after the page has rendered, and hide the counter if the request fails, so that an outage never affects the page.

To keep an open page up to date, fetch `/summary` every `refreshSeconds`. This never adds a view. Pause while the tab is hidden and stop after 10 minutes to avoid needless requests. Give visitors a button to pause the updates too, as [WCAG 2.2.2](https://www.w3.org/WAI/WCAG22/Understanding/pause-stop-hide.html) asks.

The totals are given only to the site's registered origin, so call the API directly from the page. A proxy on the page's own address does not work, because the browser then sends no `Origin`. To check the totals yourself:

```bash
curl -H "Origin: https://your-site.example" \
  https://your-deployment.vercel.app/v1/sites/portfolio/summary
```

To read a private site's analytics, send its read key from a backend:

```bash
curl -H "Authorization: Bearer $READ_KEY" \
  "https://your-deployment.vercel.app/v1/sites/example/stats?from=2026-12-01&to=2026-12-22"
```

Never put a read key in frontend code, where anyone can copy it.

### Count each browser once a day

The first example adds a view on every page load, including refreshes. A site can instead count each browser once every 24 hours and still show the current total on every load.

For example, user 1 visits and is counted, and user 2 visits later. When user 1 refreshes within 24 hours, they see the total with user 2's visit in it, but are not counted again.

| Situation | What the page does |
| --- | --- |
| This browser has recorded no visit in the last 24 hours | Calls `POST /visits`, then saves the total and the time in `localStorage` |
| It has recorded one in the last 24 hours | Calls `GET /summary` and shows its total. Updates the saved total but not the saved time, so that refreshing does not extend the 24 hours |
| The request fails | Shows the last saved total, or hides the counter if there is none |

This example needs an element such as `<span id="visitor-count" hidden></span>` and runs as a module:

```js
const API = "https://your-deployment.vercel.app/v1/sites/portfolio";
const KEY = "visitor-counter";
const DAY = 24 * 60 * 60 * 1000;

function load() {
  try {
    return JSON.parse(localStorage.getItem(KEY));
  } catch {
    return null; // localStorage is blocked, or its text is damaged
  }
}

function save(visit) {
  try {
    localStorage.setItem(KEY, JSON.stringify(visit));
  } catch {
    // Blocked or full. The total can still be shown.
  }
}

function recordVisit() {
  const referrer = document.referrer ? new URL(document.referrer).origin : "";
  return fetch(`${API}/visits`, {
    method: "POST",
    body: JSON.stringify({ referrer }),
    signal: AbortSignal.timeout(5000),
  });
}

function readSummary() {
  return fetch(`${API}/summary`, { signal: AbortSignal.timeout(5000) });
}

async function getTotal() {
  const saved = load();
  const age = saved ? Date.now() - saved.time : DAY;
  const counted = age >= 0 && age < DAY; // below 0 if the clock was set back
  try {
    const response = await (counted ? readSummary() : recordVisit());
    if (!response.ok) throw new Error(`status ${response.status}`);
    const { totalViews } = await response.json();
    const total = counted ? Math.max(saved.total, totalViews) : totalViews;
    save({ total, time: counted ? saved.time : Date.now() });
    return total;
  } catch {
    return saved ? saved.total : null;
  }
}

const total = await getTotal();
const counter = document.querySelector("#visitor-count");
counter.hidden = total === null;
if (total !== null) counter.textContent = total.toLocaleString();
```

- **The summary can be slightly behind**, because it is cached for 15 seconds. The example shows the higher of the saved and fetched totals, so that the number does not drop right after a visit is counted.
- **The 24 hours are the site's own choice**, made in its frontend. They are separate from the service's counting window (`windowMinutes`), which decides unique visitors.
- **`totalViews` then means something else**: at most one view per browser every 24 hours, not every page load. Clearing `localStorage` or using another browser counts again.
- **The browser keeps the 24 hours, so they are not exact.** A browser that blocks `localStorage` is counted on every load. Two tabs opened at the same moment, or a visit whose answer never arrived, can count twice.

## API

[`openapi.yaml`](openapi.yaml) describes the endpoints that are built. `GET /health` reports whether the API can reach its database.

| Endpoint | Purpose | Access | State |
| --- | --- | --- | --- |
| `POST /v1/sites/{siteId}/visits` | Add a view and return the new totals | The site's registered origin | Built |
| `GET /v1/sites/{siteId}/summary` | Return the totals; never adds a view | The site's registered origin | Built |
| `GET /v1/sites/{siteId}/stats?from=&to=` | Return analytics for a date range | The site's read key, or public if the owner allows it | Built |

### Visits and summary

Both endpoints return the same response:

```json
{
  "siteId": "portfolio",
  "totalViews": 1240,
  "uniqueVisitors": 310,
  "refreshSeconds": 30,
  "windowMinutes": 60
}
```

### Stats

`from` and `to` are dates in `YYYY-MM-DD` format. Send both or none. A request can cover up to 365 days; without dates, it returns the 30 days that ended yesterday. Days follow India time (UTC+05:30).

Only finished days count: today and later days show zeros. Today's views appear after midnight in India, while the totals above are always current.

```json
{
  "siteId": "portfolio",
  "from": "2026-12-21",
  "to": "2026-12-22",
  "daily": [
    { "date": "2026-12-21", "totalViews": 42, "uniqueVisitors": 15 },
    { "date": "2026-12-22", "totalViews": 38, "uniqueVisitors": 12 }
  ],
  "countries": [
    { "name": "IN", "totalViews": 61 },
    { "name": "unknown", "totalViews": 19 }
  ],
  "devices": [
    { "name": "desktop", "totalViews": 55 },
    { "name": "mobile", "totalViews": 25 }
  ],
  "referrers": [
    { "name": "direct", "totalViews": 50 },
    { "name": "linkedin.com", "totalViews": 30 }
  ]
}
```

Countries are two-letter codes. Devices are `desktop`, `mobile` or `tablet`. `direct` means that the visitor followed no link or came from the site itself. Anything that a visit does not say clearly is `unknown`.

Names with fewer than 5 views in the range are grouped as `other`, so a small count does not point to one person. This protects one answer: comparing two ranges can still reveal a small group. At most 20 referrers are returned, and one day stores at most 100 different ones; the rest are `other`. Display names as plain text, never as links or HTML.

### Errors and limits

| Status | Cause |
| --- | --- |
| `400` | Invalid date, date range or body, an unknown URL parameter, or an encoded character in the path |
| `401` | Private analytics requested without a valid key for that site |
| `403` | Visit or summary requested from an unregistered origin |
| `404` | Unknown or unverified site ID |
| `413` | Request body over 2 KB |
| `429` | Rate limit exceeded |
| `500` | The service failed; the visit may not have been counted |
| `503` | Service paused by the operator, or `/health` cannot reach the database |

Each network address can make 30 visit requests and 60 read requests a minute. A minute starts with the first request. Reads answered by the edge cache do not count. Analytics have their own limit of 5 requests a minute, and requests with a wrong or missing key use it up too.

The totals are cached for 15 seconds, separately for each origin, so they can be slightly behind. The same holds for public analytics. Private analytics are never cached.

## Access and site ownership

The service has no sign-in, sign-up or user accounts. What someone can do depends on their role.

The operator stops and restarts counting with `pause-site` and `resume-site`. A paused site still shows its last totals. `check-traffic` fails if a site had more than 200 views yesterday and more than 5 times its average of the week before; add `-details` to see which one.

| Role | How they get access | What they can do |
| --- | --- | --- |
| Visitor | Nothing needed | Be counted and see the totals |
| Public | Nothing needed | Read analytics that an owner has made public |
| Site owner | A read key, sent with each request | Read their own site's private analytics |
| Operator | The admin command, which needs `ADMIN_DATABASE_URL` | Add, verify, pause and remove sites; change settings; issue and cancel keys |

### Adding a site

A site ID is visible in the page source, so it does not prove ownership. The operator, who runs the deployment, adds each site:

1. The admin command creates the site as pending, and prints a random code that is valid for 7 days:

   ```bash
   go run ./cmd/admin add-site -id example -origin https://example.com
   ```

2. The owner publishes the code in one of two places:

   | Place | Where | Text |
   | --- | --- | --- |
   | File | `https://example.com/visitor-counter-verification.txt` | The code |
   | DNS | A TXT record at `_visitor-counter.example.com` | `visitor-counter-verification=` and the code |

3. The admin command checks the code and activates the site. Nothing is counted before this. Use `-method dns` for the DNS record:

   ```bash
   go run ./cmd/admin verify-site -id example -method file
   ```

4. The operator makes a read key and sends it to the owner through a private channel. This checks the code once more and uses it up, so the owner removes it only afterwards:

   ```bash
   go run ./cmd/admin issue-key -id example -method file
   ```

The check needs `https://` and the usual port, follows no redirects, and connects only to public addresses. `new-code` replaces a code that is lost or too old. The operator's own sites, added with `add-own-site`, skip the code.

To delete a site with all its counts and keys for good, repeat its ID: `go run ./cmd/admin remove-site -id example -confirm example`.

### Backups

`export` saves the settings and counts of all sites in a file, without any key, code or visitor data. `import` restores such a file, but only into a database without sites, and refuses one that is incomplete or whose counts do not add up:

```bash
go run ./cmd/admin export -out counts.json
go run ./cmd/admin import -in counts.json
```

After a restore, owners need new read keys, and pending sites need new codes.

### Read keys

A read key works for one site and can only read. It is shown once, and the database keeps only its hash. `cancel-key` stops it immediately. To replace it, run `new-code`, let the owner publish the new code, and run `issue-key -replace`: ownership is checked again, and the old key stops at the same moment.

## Configuration

### Environment variables

| Variable | Purpose |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection for the API, using an account that cannot change the schema |
| `ADMIN_DATABASE_URL` | PostgreSQL connection for migrations and admin commands. Never set it on the API host |
| `VISITOR_HASH_KEY` | Secret key used to hash visitor and network identifiers |
| `SERVICE_PAUSED` | Set to `true` to pause the whole service after a redeploy. Every request then gets `503`, without using the database |
| `PORT` | Port the server listens on; set by the host in production |

### Site settings

Settings are stored with each site and chosen when it is added through `cmd/admin`. To change some of them later, run for example `go run ./cmd/admin set-site -id portfolio -refresh 60 -window 120`. The API does not accept them from the browser, because a visitor could otherwise shorten the window and inflate the count.

| Setting | Allowed values | Default |
| --- | --- | --- |
| Refresh interval | Off, or 15 seconds to 5 minutes | 30 seconds |
| Counting window | 15 minutes to 24 hours | 1 hour |
| Analytics visibility | Private or public | Private |

A change takes effect within about a minute, without a redeploy. A new counting window applies the next time a visitor is counted, and past totals stay as they are. After analytics become private, cached answers can be read for about 20 seconds more.

## Architecture

```mermaid
flowchart LR
    S["Registered website"] -->|"record visits, read totals"| E["Vercel firewall and edge cache"]
    O["Other projects"] -->|"read analytics with a key"| E
    E -->|"visits, private and uncached reads"| A["Go API"]
    A -->|SQL| D[("PostgreSQL on Neon")]
```

For each visit, the API does the following.

1. Checks the URL, input size, site and origin without using the database.
2. Hashes the visitor's details and discards the IP address.
3. Checks the rate limit.
4. Returns the current totals without counting if the visitor is a known bot or the site is paused.
5. Checks the traffic caps, then updates the counting window, totals and daily analytics in one transaction.

PostgreSQL decides whether a visitor is new with a single `INSERT ... ON CONFLICT` statement. It locks the visitor's row, so simultaneous requests from one person cannot both count as unique.

| Part | Choice | Why |
| --- | --- | --- |
| API | Go with `net/http` | Starts quickly, and three endpoints need no framework |
| Database | PostgreSQL | One transaction keeps all the counts consistent |
| Database access | `pgx` with plain SQL | Queries stay visible and easy to review |
| Migrations | `goose` | Schema changes are versioned SQL files |
| Caching | HTTP caching at the edge | Reduces database load without running another service |

### Project structure

```text
cmd/server/          Starts the HTTP server
cmd/admin/           Manages sites and their keys, and saves and restores the counts
internal/api/        Routes, validation and responses
internal/access/     Ownership check, codes and read keys
internal/visits/     Counting rules, traffic limits, site settings and hashing
internal/config/     Environment variables
internal/store/      SQL queries
migrations/          Database schema versions
loadtest/            Load tests with k6
.github/             Checks, release and scheduled jobs
openapi.yaml         API reference
docker-compose.yml   Local PostgreSQL
vercel.json          Region, build and deployment settings
```

## Privacy and security

| Data | Stored |
| --- | --- |
| Totals and daily counts | Permanently |
| Visitor identifier | As a keyed hash (HMAC-SHA256). It expires with the counting window and is deleted when a later visit is recorded |
| IP address | Never stored in readable form or logged. The traffic limits use a keyed hash that expires within 24 hours and is deleted when a later visit is recorded |
| Read key and verification code | Hash only |
| Country, device and referrer | Only as numbers for each day. Of the referrer only the domain, never the full URL |

- `DATABASE_URL`, `ADMIN_DATABASE_URL` and `VISITOR_HASH_KEY` are secrets. Keep them out of the repository and logs.
- Private analytics are sent with `Cache-Control: private, no-store` and cannot be requested from another website's frontend.
- The IP address and the country come only from headers set by Vercel, never from the request body. When hosting elsewhere, make sure your proxy sets these headers and that clients cannot override them.
- The origin check stops other websites from recording visits or showing a site's totals, but scripts can fake an origin. The traffic caps and a firewall rule reduce this abuse; they cannot remove it entirely.

## Development

Run the tests:

```bash
go test ./...
```

Integration tests run against a real PostgreSQL database and cover simultaneous visits. They are skipped unless `TEST_DATABASE_URL` points to a migrated database. Never use the live one:

```bash
export TEST_DATABASE_URL="$DATABASE_URL"
go test -race -count=1 ./...
```

The [load tests](loadtest/README.md) use [k6](https://k6.io/) and run only on your own computer, never against the live service. The traffic caps stay on, and the load comes from many made-up addresses.

## Deployment

The API is designed to run on [Vercel](https://vercel.com/docs/functions/runtimes/go) with a [Neon](https://neon.com/) PostgreSQL database, both in Singapore to keep queries fast.

GitHub Actions checks formatting, `go vet`, migrations and tests on every pull request, and scans for leaked secrets and vulnerable packages. A merge to `main` starts a release:

1. Run the same checks again.
2. Apply the migrations.
3. Build the new version without making it live, and read the totals from it.
4. Make it live, and read the totals once more.

If a step fails, the later ones do not run. Vercel does not deploy by itself, because the migrations must come first.

Two more jobs run on a schedule. One fails when a site had [unusual traffic](#access-and-site-ownership) the day before. GitHub can send an email about a failed run, if your notification settings allow it. The other saves an encrypted export every week and keeps it for 90 days. [Set them up](#automatic-releases) after the first deployment.

To deploy your own copy:

1. Run the migrations with `ADMIN_DATABASE_URL`, as in [Getting started](#getting-started). They create the account `counter_api`, which can record visits but cannot change the schema.
2. That account cannot log in yet. As the owner of the database, allow it and choose a long random password:

   ```sql
   ALTER ROLE counter_api LOGIN PASSWORD 'your-long-random-password';
   ```

3. In your Vercel project, set `VISITOR_HASH_KEY`, and set `DATABASE_URL` with the user `counter_api` and that password. Never use the owner's account here, because the API would then be able to change or delete everything.
4. In the Vercel project, open **Firewall**, choose **Configure** and **+ New Rule**, and create one rule:

   | Field | Value |
   | --- | --- |
   | If | Request Path, Starts with, `/` |
   | Then | Rate Limit, Fixed Window |
   | Time window and request limit | 60 seconds, 120 requests |
   | Key | IP |
   | Action | Too Many Requests (429) |

   Save it, then choose **Review Changes** and **Publish**. It stops floods before they reach the API. Vercel counts [separately in each region](https://vercel.com/docs/vercel-firewall/vercel-waf/rate-limiting), so the API's own limits are still needed.
5. Register your site with `add-own-site`.
6. Deploy from a new clone, so that no local file with secrets is uploaded: `npx vercel deploy --prod`.

To stop counting for one site, use `pause-site`. To stop the whole service, set `SERVICE_PAUSED` to `true` and redeploy.

The API is a standard Go server, so it can also run on other hosts.

### Automatic releases

1. In `.github/scripts/release.sh`, set the address of your deployment and the ID of the site that the release reads.
2. Make a key pair for the weekly export, with OpenSSL 3. Add `backup-cert.pem` to the repository. Keep `backup-key.pem` and its passphrase offline: without them, nobody can open an export. The job fails until the certificate is there.

   ```bash
   openssl req -x509 -newkey rsa:4096 -keyout backup-key.pem -out backup-cert.pem \
     -days 3650 -subj "/CN=visitor-counter-backup"
   ```

3. In the GitHub repository, create an environment named `production`. Allow only the branch `main`, and require no reviewer, because the scheduled jobs would wait for one. Add these to the environment, not to the repository:

   | Name | Kind | Value |
   | --- | --- | --- |
   | `ADMIN_DATABASE_URL` | Secret | The database owner's account, with Neon's direct address |
   | `DATABASE_URL` | Secret | The account `counter_api`, for the two scheduled jobs |
   | `VERCEL_TOKEN` | Secret | A token for this one Vercel project |
   | `VERCEL_ORG_ID`, `VERCEL_PROJECT_ID` | Secret | The IDs of your Vercel account and project |
   | `CHECK_ORIGIN` | Variable | The registered origin of the site that the release reads |

To open an export, unpack the downloaded zip file and decrypt it. Import it only if this worked, because OpenSSL can leave a damaged file behind:

```bash
(
  openssl cms -decrypt -binary -inform DER -in counts.cms -inkey backup-key.pem -out counts.json \
    && go run ./cmd/admin import -in counts.json
  rm -f counts.json
)
```

## Limitations

- **Counts are estimates.** Two people on one network with identical browsers count as one visitor, and one person on two devices counts as two.
- **Counts cover the whole site.** There are no per-page counts.
- **There is no dashboard, sign-in or sign-up.** Site owners ask the operator to add their site or change its settings.
- **A determined attacker can inflate the count** by using many IP addresses.
- **Shared networks can be undercounted.** Many people behind one mobile or office address will share its traffic caps.

## Contributing

Bug reports, questions and suggestions are welcome in [GitHub Issues](https://github.com/kritagya20/Visitor-Counter-Service/issues). For larger changes, please open an issue before sending a pull request. Include tests with any change to the counting rules.
