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
