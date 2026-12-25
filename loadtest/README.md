# Load tests

These tests find how many visits and reads a second one busy site can take on one computer, and prove that no visit is lost. They never contact the live service: the scripts stop for any address other than this computer.

They need Go, OpenSSL, PostgreSQL 17 with its programs in `PATH`, and [k6](https://grafana.com/docs/k6/latest/set-up/install-k6/). `run.sh` starts its own database and API, fills in a year of made-up data, and removes everything afterwards. Keep the computer free while it runs.

```bash
loadtest/run.sh visits 10s 20                          # a short try
loadtest/run.sh visits 30s 25 50 100 200 400           # rising rates, until one fails
DELAY_MS=5 loadtest/run.sh visits 30s 25 50 100 200    # a database 5 ms away
COPIES=3 loadtest/run.sh visits 30s 25 50 100 200      # three copies of the API
loadtest/run.sh summary 30s 100 200 400                # reads, without the edge cache
loadtest/run.sh stats 30s 25 50 100                    # the statistics of a whole year
```

One visit in three comes from a new visitor, and the others from someone who returns. A new visitor needs more trips to the database, so another mix gives other numbers.

A rate passes when 95% of the requests finish within 300 ms, none fails, and none is left out. After every rate, the stored totals must have risen by exactly the number of visits that were answered.

All limits stay on. Every request carries a made-up address, so no address reaches a limit. This works only locally, because the live host sets the address itself.

A computer at home is much faster than the free database plan. So the results compare designs and show where one site stops. They do not show the speed of the live service.

## Results

Measured on 2026-12-25 with an Apple M4 (10 cores, 16 GB), macOS 15.3, Go 1.26.12, PostgreSQL 17.11 and k6 2.3.0. All visits go to one site that already has a year of data.

Rates held for a full minute:

| Test | Highest rate that passed | 95% under | Slowest | First rate that failed |
| --- | --- | --- | --- | --- |
| Visits | 400 a second, twice | 2.0 ms | 13.0 ms | 800 a second: 95% under 1,479 ms, 3,415 left out |
| Visits, with the database 5 ms away | 50 a second, twice | 60.4 ms | 97.5 ms | 70 a second: 95% under 1,075 ms, 185 left out |

Rates held for 20 seconds. These are the highest rates tried, so the real limit was not found:

| Test | Rate that passed | 95% under | Slowest |
| --- | --- | --- | --- |
| Visits, three copies of the API | 800 a second | 0.9 ms | 18.2 ms |
| Summary, without the edge cache | 1,600 a second | 0.4 ms | 17.9 ms |
| Statistics of a whole year | 160 a second | 6.2 ms | 10.5 ms |

- **Every answered visit was counted exactly once**, also at the rates that failed. No request got an error.
- **Short runs look better than they are.** One API took 1,600 visits a second for 20 seconds, but failed at 800 when it had to last a minute.
- **The distance to the database matters most.** Visits to one site wait for each other while its totals are updated, so every trip to the database lowers the limit.
