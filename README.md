# Visitor Counter Service

A small Go API that counts total views and unique visitors for websites that have no backend.

Static sites have nowhere to store a visitor count. This service gives them one: the site sends a request when a page loads, and the API returns the updated totals to display. It sets no cookies and never stores IP addresses.

It powers the counter at the bottom of [my portfolio](https://kritagya20.github.io/portfolio-website-react), and its public read endpoints can be used by any other project.

## Contents

- [Features](#features)
- [How counting works](#how-counting-works)
- [Getting started](#getting-started)
- [Usage](#usage)
- [API](#api)
- [Configuration](#configuration)
- [Architecture](#architecture)
- [Privacy and security](#privacy-and-security)
- [Development](#development)
- [Deployment](#deployment)
- [Limitations](#limitations)
- [Contributing](#contributing)

## Features

- **Total views and unique visitors**, counted for the site as a whole
- **Analytics** by day, country, device type and referrer
- **Public read endpoints** that need no API key and work from any website
- **Accurate under load**: simultaneous visits are neither lost nor counted twice
- **Several sites on one deployment**, each with its own counts and settings
- **Abuse protection** through bot filtering, rate limits and origin checks

## How counting works

| Term | Meaning |
| --- | --- |
| Total views | Every accepted page load, including refreshes |
| Unique visitors | Visitors counted once per counting window |
| Counting window | Starts when a visitor is counted; refreshing does not extend it. 1 hour by default |
| Same visitor | Same site, IP address and browser signature (user agent) |

For example, with a 1-hour window, one person who loads the site at 10:00, 10:20 and 11:05 adds 3 total views and 2 unique visitors.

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
   export VISITOR_HASH_KEY="$(openssl rand -hex 32)"
   export PORT=8080
   ```

3. Create the tables and start the server:

   ```bash
   goose -dir migrations postgres "$DATABASE_URL" up
   go run ./cmd/server
   ```

4. In another terminal with the same variables set, use the admin command to register a site and its allowed origin:

   ```bash
   go run ./cmd/admin -h
   ```

The API is now available at `http://localhost:8080`.

## Usage

Record a visit when the page loads. The browser sends the `Origin` header itself, and it must match the origin registered for the site.

```js
const API = "https://your-deployment.vercel.app";

const response = await fetch(`${API}/v1/sites/portfolio/visits`, {
  method: "POST",
  signal: AbortSignal.timeout(5000),
});

if (response.ok) {
  const { totalViews, uniqueVisitors } = await response.json();
  // Display the totals.
}
```

Run this after the page has rendered, and hide the counter if the request fails, so that an outage never affects the page.

To keep an open page up to date, fetch `/summary` every `refreshSeconds`. This never adds a view. Pause while the tab is hidden and stop after 10 minutes to avoid needless requests.

To read the totals from anywhere else:

```bash
curl https://your-deployment.vercel.app/v1/sites/portfolio/summary
```

## API

[`openapi.yaml`](openapi.yaml) is the full reference.

| Endpoint | Purpose | Access |
| --- | --- | --- |
| `POST /v1/sites/{siteId}/visits` | Record a page load and return the new totals | The site's registered origin |
| `GET /v1/sites/{siteId}/summary` | Return the totals | Public |
| `GET /v1/sites/{siteId}/stats?from=&to=` | Return analytics for a date range | Public |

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

`from` and `to` are dates in `YYYY-MM-DD` format. A request can cover up to 365 days; without dates, it returns the last 30. Days follow India time (UTC+05:30).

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

### Errors and limits

| Status | Cause |
| --- | --- |
| `400` | Invalid date or date range |
| `403` | Visit sent from an unregistered origin |
| `404` | Unknown site ID |
| `429` | Rate limit exceeded |

Each IP address can make 30 visit requests and 60 read requests a minute. Read responses are cached for 15 seconds, so totals can be slightly behind.

## Configuration

### Environment variables

| Variable | Purpose |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection string |
| `VISITOR_HASH_KEY` | Secret key used to hash visitor identifiers |
| `PORT` | Port the server listens on; set by the host in production |

### Site settings

Settings are stored with each site and changed through `cmd/admin`. The API does not accept them from the browser, because a visitor could otherwise shorten the window and inflate the count.

| Setting | Allowed values | Default |
| --- | --- | --- |
| Refresh interval | Off, or 15 seconds to 5 minutes | 30 seconds |
| Counting window | 15 minutes to 24 hours | 1 hour |

Neither change needs a redeploy. A new counting window applies the next time a visitor is counted, and past totals stay as they are.

## Architecture

```mermaid
flowchart LR
    S["Registered website"] -->|"record visits, read totals"| E["Vercel edge cache"]
    O["Other projects"] -->|"read totals and stats"| E
    E -->|"visits and uncached reads"| A["Go API"]
    A -->|SQL| D[("PostgreSQL on Neon")]
```

For each visit, the API:

1. Checks the site, origin, input size and rate limit.
2. Returns the current totals without counting if the visitor is a known bot.
3. Hashes the visitor's details and discards the IP address.
4. Updates the counting window, totals and daily analytics in one transaction.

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
cmd/admin/           Adds sites and changes their settings
internal/api/        Routes, validation and responses
internal/visits/     Counting rules
internal/store/      SQL queries
migrations/          Database schema versions
loadtest/            k6 scripts
openapi.yaml         API reference
docker-compose.yml   Local PostgreSQL
vercel.json          Region and build settings
```

The React counter component lives in the portfolio's own repository.

## Privacy and security

| Data | Stored |
| --- | --- |
| Totals and daily counts | Permanently |
| Visitor identifier | As a keyed hash (HMAC-SHA256). It expires with the counting window and is deleted when a later visit is recorded |
| IP address | Never stored in readable form or logged. Rate limiting uses a hash |
| Referrer | Domain only, never the full URL |

- `DATABASE_URL` and `VISITOR_HASH_KEY` are secrets. Keep them on the server and out of the repository.
- The IP address and country come only from headers set by Vercel, never from the request body. When hosting elsewhere, make sure your proxy sets these headers and that clients cannot override them.
- The origin check stops other websites from recording visits, but scripts can fake an origin. Rate limits reduce this abuse; they cannot remove it entirely.

## Development

Run the tests:

```bash
go test ./...
```

Integration tests run against a real PostgreSQL database and cover simultaneous visits. Start it with `docker compose up -d` first.

The [k6](https://k6.io/) scripts in `loadtest/` measure performance. Run them locally or against a separate test database, because they add to the counts of whichever database they reach.

## Deployment

The API runs on [Vercel](https://vercel.com/docs/functions/runtimes/go) with a [Neon](https://neon.com/) PostgreSQL database, both in Singapore to keep queries fast.

GitHub Actions checks formatting, linting and tests on every pull request. A merge to `main` runs the tests again, applies the migrations, deploys the API and then checks the live summary endpoint.

To deploy your own copy, set `DATABASE_URL` and `VISITOR_HASH_KEY` in your Vercel project, run the migrations against your database and register your site. The API is a standard Go server, so it can also run on other hosts.

## Limitations

- **Counts are estimates.** Two people on one network with identical browsers count as one visitor, and one person on two devices counts as two.
- **Counts cover the whole site.** There are no per-page counts.
- **There is no dashboard or signup.** The owner of the deployment registers and manages its sites.
- **A determined attacker can inflate the count** by using many IP addresses.

## Contributing

Bug reports, questions and suggestions are welcome in [GitHub Issues](https://github.com/kritagya20/Visitor-Counter-Service/issues). For larger changes, please open an issue before sending a pull request. Include tests with any change to the counting rules.
