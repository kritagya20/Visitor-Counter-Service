# Visitor Counter Service

A lightweight, standalone backend service written in Go that tracks unique
website visitors by IP address. It is built to be consumed by frontend-only
websites that have no backend of their own, but is designed so that it can
later serve full-stack applications and multiple independent websites as
well.

This document captures the problem statement, the research behind the
design decisions, the architecture, and the plan for implementation. It
will evolve as the project grows.

## Problem Statement

A lot of small websites, portfolios, landing pages, and static sites have
no backend at all. If the owner of such a site wants to know how many
people have visited, there is no natural place to store or compute that
number, since there is no server or database attached to the site.

The goal of this project is to provide that missing piece as a separate,
reusable service. Any website can "register" with this service and get
back a unique site identifier. Once registered, the site can send a small
request to this service whenever a page loads, and the service will take
care of counting how many unique visitors have shown up, without the
website owner having to build or maintain any backend infrastructure of
their own.

For the first version, "unique visitor" is defined purely by IP address.
This is a simple starting point, and it is explicitly a known
approximation rather than a perfect solution, for reasons explained
below. Later versions can layer on more accurate or more configurable
ways of identifying a unique visitor.

## Why This Needs Its Own Project

It would be tempting to bolt visitor counting directly onto a single
website, but keeping it as a separate service has real advantages:

- It can be reused across many websites, not just one.
- The tracking logic, storage, and API can evolve independently of any
  single website's codebase.
- It becomes a small product in its own right, something other
  developers could register their sites against, similar in spirit to
  services like GoatCounter or Plausible, but intentionally simpler and
  self-hostable.
- It forces a clean API boundary from day one, which makes it much
  easier to add features later without breaking existing integrations.

## Research and Design Decisions

Before writing any code, the following questions were worked through,
since they directly shape the schema and the API.

### How do we identify a "unique" visitor for now

The simplest signal available on every single HTTP request, with no
cooperation needed from the visitor's browser, is their IP address. So
version one of this service will:

1. Read the visitor's IP address from the incoming request.
2. Hash it before storing it, rather than storing the raw IP.
3. Check whether that hash has already been recorded for the given site.
4. If not, count it as a new unique visitor and store it.
5. If it has, simply update a "last seen" timestamp, without increasing
   the unique count.

Hashing the IP instead of storing it directly matters for two reasons.
First, it keeps the raw personal data out of the database, which is
better practice around privacy regulations such as GDPR, even though
hashing alone does not make the service fully compliant on its own.
Second, it still allows exact deduplication, since the same IP will
always hash to the same value.

### Known limitations of IP based uniqueness

This approach is a reasonable starting point, but it is not perfectly
accurate, and it is worth writing this down explicitly so it does not
get treated as a bug later:

- Multiple people behind the same router or office network share one
  public IP address, so several real visitors can be undercounted as
  one.
- Mobile networks and many ISPs assign IP addresses dynamically, so the
  same person can appear as multiple visitors over time.
- IPv6 addresses are often assigned per device or even per session, so
  raw IPv6 addresses may need to be grouped by subnet rather than
  compared exactly, or the count will be inflated. This is an open
  design question to revisit once real traffic is being handled.
- VPNs and proxies can make one person look like many different
  visitors, or make many people look like one.

None of this blocks a version one release. It simply means "unique
visitors" should be understood as "unique IP addresses observed," and
that framing should be kept honest in any documentation or UI that
displays this number. A more accurate identification method, such as a
first-party cookie or a client generated fingerprint, is a natural
future addition and the schema is being kept flexible enough to support
it.

### How a website talks to this service

Since the primary consumer is a frontend-only website with no backend,
the interaction has to work purely from the browser. The plan is:

1. A website owner registers their site with this service once, and
   receives a site identifier and an API key.
2. They add a small script tag to their website, pointing at a script
   served by this service.
3. That script fires a request to this service's API when a page loads.
4. The service reads the visitor's IP directly from that incoming
   request. The IP is never sent by the client itself, since a client
   could lie about it. It is always read server side from the
   connection or from trusted proxy headers.

Because the client's IP is being read from proxy headers in many real
deployments, correctly identifying the real visitor IP behind
Cloudflare, a load balancer, or any reverse proxy is an important detail
that needs explicit handling, rather than trusting the first header that
looks right.

Even though the first consumer is frontend-only, the API is not being
designed exclusively around that. A full-stack project should be able to
call the same API directly from its own backend, using its own API key,
so that the service works equally well as a drop-in script for static
sites and as a small internal API call for backend projects.

### Multi-tenancy from day one

Since the long-term goal is for other people to be able to use this for
their own websites, the data model is being designed around multiple
independent sites from the very first version, rather than assuming a
single hardcoded website. Every website that registers gets its own
identifier and its own API key, and all visitor data is scoped to that
site. This avoids a painful migration later when the project moves from
"my personal tool" to "something other people can register for."

## High Level Architecture

```
                    +-------------------------+
                    |   Any Website            |
                    |   (script tag) OR         |
                    |   (backend API call)      |
                    +-------------------------+
                                |
                                v
                    +-------------------------+
                    |   Visitor Counter API     |
                    |   (Go service)            |
                    |                            |
                    |   - reads visitor IP       |
                    |   - hashes IP               |
                    |   - checks/records unique  |
                    |   - returns current count  |
                    +-------------------------+
                                |
                                v
                    +-------------------------+
                    |   Database                 |
                    |   (sites, visits)          |
                    +-------------------------+
```

## Tech Stack

| Concern | Choice | Reasoning |
|---|---|---|
| Language | Go | Single static binary, fast, low memory, easy to self-host |
| HTTP routing | `chi` | Lightweight, idiomatic, good middleware support |
| Database | PostgreSQL | Durable storage, easy uniqueness constraints via `ON CONFLICT` |
| DB driver | `pgx` | Well maintained, good performance, native to Postgres |
| Migrations | `golang-migrate` | Keeps schema changes tracked and reversible |
| Deployment | Docker, single binary | Go makes this close to zero-effort |

This may evolve. Redis is a likely future addition if the read load on
the count endpoint grows, since counting unique items is something Redis
handles very efficiently with structures built for exactly this purpose.

## Data Model, Version One

```
sites
  id            uuid, primary key
  name          text
  api_key       text, unique
  created_at    timestamp

visits
  id            bigserial, primary key
  site_id       uuid, references sites(id)
  ip_hash       text
  first_seen    timestamp
  last_seen     timestamp

  unique constraint on (site_id, ip_hash)
```

The unique constraint on `(site_id, ip_hash)` is what actually enforces
"one entry per unique IP per site" at the database level, rather than
relying on application code to check first and insert second, which
would be prone to race conditions under real traffic.

## API, Version One

```
POST /api/v1/hit
Headers: X-API-Key: <site api key>
Body: none required, IP is read from the request itself
Response:
  {
    "unique_count": 4213,
    "is_new_visitor": true
  }

GET /api/v1/count?site_id=<site id>
Response:
  {
    "unique_count": 4213
  }

GET /api/v1/badge?site_id=<site id>
Response: an SVG image showing the current count as a visual badge
```

The badge endpoint is a small addition on top of the core requirement,
included because it is a common and genuinely useful way for people to
display a visitor count on their site without writing any code beyond
an `img` tag.

## Registering a Website

A registration endpoint will allow a new site to be added, returning a
site id and an API key. In version one this may be a simple manually
protected endpoint or CLI command, since the number of registered sites
will be small. A proper self-serve registration flow, possibly with a
small dashboard, is planned as a later feature rather than a version one
requirement.

## Frontend Integration Example

For a purely frontend website with no backend, integration is meant to
be a single line:

```html
<script src="https://your-service-domain.com/counter.js" data-site="SITE_ID" async></script>
```

This script sends a request to the `hit` endpoint when the page loads.
No other setup is required on the website's side.

## Full-Stack Integration Example

A backend project can call the same API directly from its own server
code, using its API key, whenever it handles a page request. This is
more robust than the script tag approach, since it does not depend on
the visitor's browser executing JavaScript, and it is not affected by
ad blockers that may block third-party tracking scripts.

## Planned Future Enhancements

These are intentionally not part of version one, but the project is
being structured so that none of them require breaking changes to the
existing schema or API:

- Per-page visit counts, not just a single count per site
- Time-series data, so counts can be viewed by day, week, or month
- Referrer tracking, to see where visitors are coming from
- Configurable uniqueness rules per site, for example IP only, IP plus
  user agent, or a first-party cookie based approach
- A small dashboard for site owners to view their own statistics
- Rate limiting and abuse protection per API key
- Basic bot filtering based on user agent patterns

## Use Cases

- A personal portfolio site with no backend that wants a visible visitor
  count.
- A blog built as a static site that wants to know its real traffic
  without pulling in a heavy third-party analytics script.
- A full-stack side project that wants a simple internal way to track
  unique visitors without setting up its own analytics table and logic.
- Eventually, other developers registering their own websites against a
  hosted instance of this service, the same way people use lightweight
  hosted counters today, but with the option to self-host instead.

## Project Status

This project is in the planning and initial development stage. This
README reflects the research and design decisions made before writing
code, and will be updated as the implementation progresses and as real
usage surfaces gaps in the current design.
