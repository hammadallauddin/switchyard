# Load and chaos test

`make test-load` runs `TestLoad_ChaosWindowWithoutClientErrors` (`cmd/service/load_test.go`, build tags `e2e,load`). It answers two questions: what does the gateway add to each call, and does a client notice when a provider fails or a replica restarts?

## Method

- **The system:** two replicas of `cmd/service` built from the shipped test profile, sharing one PostgreSQL, Kafka and Valkey (testcontainers), like the Compose stack. A small balancer in the test sends each call to a ready replica in turn (it polls `/ready`) and retries once on a refused connection, as the nginx edge does with `proxy_next_upstream`.
- **The providers:** two fake providers (`internal/mock/llm`), the chain's primary and secondary, each taking 50 ms to answer. No real provider is called, so the test is free to run and its numbers don't depend on Gemini's latency or quota.
- **The load:** one team (`support-assist`) sends `LOAD_RATE` calls a second (200 by default) for `LOAD_DURATION` (5 minutes), one in five of them streamed, on a fixed schedule: a slow answer doesn't slow the senders down.
- **The chaos:** from 20% to 40% of the run the primary provider answers every call with 503; at 60% the second replica is stopped gracefully (as SIGTERM does) and started again.
- **Measured:** every call's status, and for streams whether they ended with `[DONE]` and no error event; the client's latency; and the gateway's own overhead (`switchyard_gateway_overhead_seconds`, the call's time minus the provider's), summed over both replicas' `/metrics`. At the end, every answered call must be in the ledger.
- **Pass:** every call answered (200, streams clean), the chaos window included; overhead p95 under 10 ms; the ledger holds one row per call.

## Results

Measured on 2026-12-23 on a developer laptop (Windows 11, Docker Desktop), the test and both replicas sharing its CPU:

| Measure | Result |
|---|---|
| Load | 200 calls/s for 5m0s (59,722 calls, 11,945 streamed) |
| Achieved rate | 199.0 calls/s |
| Answered (200, streams ended with [DONE]) | **59,722 of 59,722** |
| Primary provider failing (1m0s to 2m0s) | **11,943 of 11,943 answered** |
| Replica restarted | stopped at 3m0s, ready again at 3m1s; 0 calls needed a retry on the other replica |
| Client latency p50 / p95 / p99 (the provider takes 50 ms) | 55 ms / 61 ms / 82 ms |
| Gateway overhead p50 / p95 / p99 | 4.22 / **8.62** / 24.68 ms |
| Calls served under 10 ms of overhead (production SLO: 99%) | 96.59% |
| Ledger | one row per call, all 59,722 |

## Reading the results

- **Failover is invisible to clients.** Through the minute the primary answered every call with 503, each call fell back to the secondary within the same request; no client saw an error, streams included.
- **A restart drops nothing.** The stopping replica fails `/ready` first, so the balancer stops sending it calls before it closes its listener, and it finishes the calls it has: no call needed the retry on a refused connection.
- **Overhead meets its p95 target (8.62 ms < 10 ms), but not the 99% SLO on this machine.** Overhead is the request's time outside the provider: the key check, encoding, and round trips to Valkey for the rate limit, the budget reservation and its settlement (the usage event goes to Kafka asynchronously and is not in it). Here those round trips cross Docker Desktop's VM network, on a laptop that also runs the load generator and both replicas, so the tail (p99 24.68 ms) most likely reflects CPU contention rather than the gateway's code. Re-measure on a dedicated host with Valkey on the same network, and profile (pprof on the debug port) if the SLO is missed there.

Run it yourself with `make test-load`; `LOAD_RATE=50 LOAD_DURATION=30s make test-load` is a quick smoke run.
