# Results

A template to fill in with screenshots, the dashboard GIF, and the numbers
measured in both modes. Run each mode through the full phased protocol
(`make run-<mode>` then `make attack`) before recording.

## Demo GIF

<!-- Replace with the recorded dashboard GIF (see README "Recording a GIF"). -->
![Dashboard during a run](docs/demo.gif)

## Headline comparison

Measure during the **cooldown** phase, after the offered load is safe again and
the capacity dip is over.

| Metric | Naive (control) | Homeostatic |
|--------|-----------------|-------------|
| Goodput during cooldown (req/s) | _fill in_ | _fill in_ |
| Goodput recovered to safe baseline? | _no (stays collapsed)_ | _yes_ |
| p99 end-to-end latency, cooldown (ms) | _fill in_ | _fill in_ |
| Retry rate during cooldown (req/s) | _fill in_ | _fill in_ |
| Low-priority requests shed | _fill in_ | _fill in_ |
| High-priority success rate | _fill in_ | _fill in_ |
| Circuit breaker opened | _n/a (always closed)_ | _fill in (count)_ |

## Naive mode

**Expected:** goodput collapses during the spike and **remains on the floor**
through cooldown even though the offered load has returned to safe — the
signature of metastability.

<!-- screenshots -->
![Naive: offered vs goodput](docs/naive-goodput.png)
![Naive: p99 latency](docs/naive-latency.png)

Notes:

- _observations here_

## Homeostatic mode

**Expected:** goodput dips during the spike and then **recovers**; low priority
is shed while high priority is protected; the admission limit drops fast and
climbs back slowly; the circuit breaker opens and re-closes visibly.

<!-- screenshots -->
![Homeostatic: offered vs goodput](docs/homeo-goodput.png)
![Homeostatic: admission limit](docs/homeo-limit.png)
![Homeostatic: shed by priority](docs/homeo-shedding.png)
![Homeostatic: breaker state](docs/homeo-breaker.png)

Notes:

- _observations here_

## Reproduction

```bash
make run-naive       && make attack   # control group
make run-homeostatic && make attack   # treatment
```

Raw per-second data for each run is written to the loadgen CSV
(`-csv` flag / `LOADGEN_CSV`), inside the loadgen container at `/tmp/run.csv`.

Environment used for the recorded numbers:

- Host: _CPU / RAM / OS_
- Date: _YYYY-MM-DD_
- Commit: _git short SHA_
