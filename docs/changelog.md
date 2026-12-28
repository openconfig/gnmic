---
tags:
  - Release notes
---

## Changelog

### Unreleased

- Collector mode:

    - Target passwords and tokens are now redacted in every REST API response unless `expose-target-secrets` is set. `GET /api/v1/config`, `/api/v1/config/tunnel-target-matches` and the `/api/v1/sse/{kind}` streams returned them in clear text.

    - Creating an input no longer prints the request body to stdout, and the logs no longer contain the configs of targets, inputs and outputs that change, which include credentials.

    - Fixed a `send on closed channel` panic when an instance lost cluster leadership while a membership update was being delivered.

    - Store watch buffer size defaults to 1024 and can be changed with `GNMIC_STORE_WATCH_BUFFER_SIZE`. The previous zestor default of 128 dropped or overflowed watches when a loader or apply wrote more than 128 objects at once.

    - A component or `/api/v1/sse/{kind}` client that falls behind by more than the watch buffer now receives the latest change of each object. Previously the component had to re-read the store, and the SSE stream was closed.

- Outputs:

    - Kafka: the default `kafka-version` is now `2.5.0`, matching the Kafka input. Previously the output inherited the Sarama client default. See [Kafka output](user_guide/outputs/kafka_output.md).

- Subscriptions:

    - Support for the [gNMI Config Subscription extension](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-config-subscriptions.md). Use `gnmic subscribe --config-only`, or `config-only: true` in a subscription config, to request configuration (writable) leaves only. With the `json` format, the target's `ConfigSubscriptionSyncDone` commit boundaries are shown in the response `extensions`.

- gNMI server:

    - Fixed a deadlock between a subscription reading a leaf from the cache and an update to the same leaf. Both the subscription and later updates to that leaf blocked forever.

    - Fixed cache writes blocking forever when a client disconnected while the server was sending it a `ONCE` or `POLL` response, or the initial state of a `STREAM` subscription. The cache query kept waiting for the disconnected client while holding a lock on the leaf it was sending.

- Formats:

    - The `event` and `flat` formats now include the gNMI extensions received in a subscribe response. Events have a new top level field `extensions`. Registered extensions are decoded when using `--proto-dir`, `--proto-file` and `--registered-extensions`.
    - `gnmic subscribe` no longer fails when `--proto-file` only defines registered extensions.

### v0.50.0 - 20 November 2026

- Collector mode:

    - **Targets whose start failed are retried.** A target added while its device is unreachable, or re-enabled while it is still down, no longer stays `failed` until the collector restarts. A per-target retry loop probes the device every `retry-timer` (10s if unset, plus up to 20% jitter) without holding the target lock, so removing, disabling or reconfiguring the target is never blocked by a slow device. While the device is down the target stays `failed`, `enabled`, with its failure reason. The loop stops once the target starts, is removed or disabled, or is reassigned to another cluster member. Attempts are counted in the new `gnmic_target_start_retries_total{name}` metric. Contributed by @git-cricardez ([#1042](https://github.com/openconfig/gnmic/pull/1042)).

    - A target that was unreachable at its first start now starts all of its subscriptions together once it comes up. Previously, a subscription re-applied while the target was down could start on its own and mark the target `running`, which ended the retry and left the target's other subscriptions stopped until it was recreated. Subscriptions applied to a target that is not `running` are now started with the target. A target that rejects `Capabilities` therefore gets no subscriptions, as on its first start. Target state refreshes from the connection watcher no longer overwrite a concurrent `failed` state with a stale `starting`. Contributed by @abachir ([#1061](https://github.com/openconfig/gnmic/pull/1061)).

    - Fixed a goroutine leak and a metric-series leak when a target is deleted or reassigned to another member. The Consul locker no longer leaves one goroutine blocked per deleted target, and every per-target series is removed from the registry. **Metrics change:** a deleted target's series disappear instead of remaining with `gnmic_target_up` set to `0`. Contributed by @vuthinh0301 ([#1009](https://github.com/openconfig/gnmic/issues/1009), [#1010](https://github.com/openconfig/gnmic/pull/1010)).

    - Kubernetes locker: new optional `qps` and `burst` settings for the Kubernetes API client used for lease renewal and peer discovery. The client defaults (5 requests/s, burst 10) can delay requests in larger or busier deployments and cause `k8s_locker watch ended with error` messages. Unset or zero values keep the defaults. Contributed by @valleedelisle ([#1043](https://github.com/openconfig/gnmic/pull/1043)).

- REST API:

    - **Target names containing `/` can be addressed.** Escape the name as a single path segment, for example `GET /api/v1/targets/rack%2Frouter` or `PATCH /api/v1/config/targets/rack%2Frouter/subscriptions`. Path parameters are decoded exactly once, so `rack%252Frouter` addresses a target literally named `rack%2Frouter`. An unescaped `/api/v1/targets/rack/router` still returns `404`. This applies to every route with a name parameter, on both the `subscribe` and `collector` API servers. The clustering requests between instances and the `gnmic collector` CLI commands escape names automatically ([#1066](https://github.com/openconfig/gnmic/pull/1066)).

    - Trailing-slash and path-cleaning redirects (`//`, `/./`) keep escaped names intact, and always redirect to a path on the same host. A redirect is only sent when its target is a valid route; other requests return `404` ([#1066](https://github.com/openconfig/gnmic/pull/1066)).

- Clustering (`subscribe` command):

    - Fixed a deadlock where the leader held the configuration lock while dispatching a loaded target to itself, which wedged single-instance clusters on their first target. Contributed by @nlgotz ([#1018](https://github.com/openconfig/gnmic/issues/1018), [#1019](https://github.com/openconfig/gnmic/pull/1019)).

    - Rebalancing no longer loses a target whose lock outlived its configuration, and one such lock no longer aborts the whole rebalance. Contributed by @nlgotz ([#1020](https://github.com/openconfig/gnmic/issues/1020), [#1021](https://github.com/openconfig/gnmic/pull/1021)).

- Proxy:

    - A target deleted by the loader is forgotten. Get requests naming it return `target "<name>" is not known` instead of being sent to its old address, and it is no longer listed by `GET /api/v1/config/targets`. Contributed by @olitez ([#1058](https://github.com/openconfig/gnmic/pull/1058)).

- Subscriptions:

    - Subscription restarts are tracked per attempt, so a cancelled earlier attempt can no longer clear or cancel the attempt that replaced it. A `Canceled` status sent by the target is now retried like other stream errors; only a stop requested by gNMIc, or a closed connection, ends the subscription ([#1065](https://github.com/openconfig/gnmic/pull/1065)).

- Event formatting and outputs:

    - **A malformed update no longer drops the whole notification.** Non-atomic notifications are decoded update by update: valid values and deletes are kept and the failing update is reported with its context. Atomic notifications are still accepted or rejected as a whole, and each notification in a Get response is handled on its own. Partial results are written by the outputs and printed by the `get` and `subscribe` commands. Contributed by @pood1e ([#1067](https://github.com/openconfig/gnmic/pull/1067)).

    - Prometheus remote write: each chunk of up to `max-time-series-per-write` series is written independently, so a rejected chunk no longer contaminates the following ones. The request body is rebuilt for every retry; previously a retry could send an empty body. HTTP 5xx, HTTP 429 and transport errors are retried with cancelable exponential backoff (100ms up to 6.4s), within the `max-retries` budget of total attempts. See [Prometheus remote write output](user_guide/outputs/prometheus_write_output.md). Contributed by @pood1e ([#1068](https://github.com/openconfig/gnmic/pull/1068)).

- Build and security:

    - Go toolchain bumped to **1.26.10**, which adds the `crypto/x509` distrust list for CVE-2026-111943. Binaries and container images built from this release include the fix. Contributed by @drewelliott ([#1047](https://github.com/openconfig/gnmic/issues/1047), [#1048](https://github.com/openconfig/gnmic/pull/1048)).

- Dependencies:

    - Bumped `google.golang.org/grpc` from 1.83.2 to 1.85.0.
    - Bumped `github.com/prometheus/client_golang` from 1.23.2 to 1.24.1 and `github.com/prometheus/client_model` from 0.6.2 to 0.6.3.
    - Bumped `github.com/prometheus/prometheus` from 0.311.3 to 0.315.0.
    - Bumped `github.com/hashicorp/consul/api` from 1.32.1 to 1.35.0.
    - Bumped `github.com/hashicorp/go-plugin` from 1.7.0 to 1.8.0.
    - Bumped `k8s.io/api` and `k8s.io/apimachinery` from 0.37.0 to 0.37.1.
    - Bumped `github.com/gosnmp/gosnmp` from 1.44.0 to 1.45.0.
    - Bumped `github.com/moby/moby/client` from 0.5.1 to 0.6.0.
    - Bumped `github.com/jlaffaye/ftp` from 0.2.0 to 0.2.4.
    - Bumped `github.com/zestor-dev/zestor` from 0.0.2 to 0.0.3.
    - Bumped `golang.org/x/text` from 0.41.0 to 0.43.0 and `golang.org/x/sync` from 0.22.0 to 0.25.0.

### v0.49.0 - 16 September 2026

- gNMI server:

    - **The `collector` command now runs the northbound gNMI server.** It is configured under `gnmi-server`, like the `subscribe` command's server, and behaves the same way:
         - `Subscribe` and `Get` are served from the collector cache, which is kept in sync with the configured subscriptions. 
         - `Set` is relayed to the target(s) selected with the request `Prefix.Target` field: `Get` requests with paths under origin `gnmic` return the collector's own `targets` and `subscriptions` configuration. 
         - TLS and Consul service registration are supported, and the `gnmi-server` settings are expanded with environment variables. 
         - A cache is created whenever a gNMI server is configured (an unset `cache` section yields the default in-memory `oc` cache. `redis`, `nats` and `jetstream` are also accepted), and a cache initialization failure now aborts startup instead of being silently ignored. 
         - The RPC handlers are shared with the `subscribe` command's server. See [collector configuration](user_guide/collector/collector_configuration.md#gnmi-server).

    - **Breaking: `Get` is served from the cache and no longer relayed to the targets.** The notifications cached for the target(s) selected by `Prefix.Target` (empty or `*` for all targets, comma separated names for several) under the requested path(s) are returned in a single `GetResponse`, as they were received from the targets, with their original timestamps and encoding. The request `Prefix` path elements are prepended to each requested path. A path that is not subscribed, or a target that has not sent any data yet, yields an empty `GetResponse` rather than an error. Entries older than the cache `expiration` are not returned. The request `type` and `encoding` fields are accepted and ignored. To relay Get RPCs to the targets, use the [`proxy`](cmd/proxy.md) command. See [gNMI server](user_guide/gnmi_server.md#get-rpc).

    - **Breaking: `Set` is disabled by default.** The new `gnmi-server` option `read-only` (default `true`) makes the server reject Set RPCs with an `Unimplemented` status code. Set `read-only: false` to relay Set RPCs to the targets as before. See [read-only](user_guide/gnmi_server.md#read-only).

    - On-change `Subscribe` requests are resolved dynamically. A STREAM subscription registers its query before any data exists, so an open RPC picks up subscriptions and targets that appear later, and targets that are removed and re-added, without re-subscribing. This includes a wildcard-target subscribe issued against an empty cache. The on-change heartbeat no longer resends the initial state on its first tick.

    - `Capabilities` now advertises the supported encodings (`JSON`, `BYTES`, `PROTO`, `ASCII`, `JSON_IETF`) together with the gNMI version. Previously the encodings list was empty.

- Targets:

    - **TLS certificate hot reload for target connections.** New global flag `--tls-reload` (config: `tls-reload`, default `false`) and per-target `tls-reload` option. When enabled, `tls-cert`, `tls-key` and `tls-ca` are re-read from disk when their modification time changes and applied on the next TLS handshake or reconnect, without restarting the process. A file that is unreadable or malformed while being rotated is ignored and the last known-good material is kept. Outputs, inputs, loaders and the API and tunnel servers keep their static TLS configuration. See [TLS certificate hot reload](user_guide/targets/targets_session_sec.md#tls-certificate-hot-reload). Contributed by @bradrevans ([#964](https://github.com/openconfig/gnmic/pull/964)).

- Collector mode:

    - Kubernetes locker: peer discovery uses `discovery.k8s.io/v1` EndpointSlices selected by Service name instead of the deprecated `core/v1` Endpoints API. The slice set is maintained by a client-go informer across watch reconnects and expired resource versions. Discovered peers are deduplicated (one API address per Pod, including dual-stack Pods), endpoints marked not ready, not serving or terminating are excluded, and an empty result removes previously discovered peers. **RBAC change:** the ServiceAccount needs `get`, `list` and `watch` on `endpointslices` in the cluster namespace; the `endpoints` permission is no longer used. Lease acquisition, renewal and leader election are unchanged. The new [Kubernetes locker](user_guide/ha_kubernetes.md) guide documents the Service contract and RBAC ([#962](https://github.com/openconfig/gnmic/issues/962)).

    - REST API: a panic in a handler is recovered into a `500 Internal Server Error` JSON response, logged with the request method, path and route, instead of a reset connection that could leave a lock held. Applies to both the `subscribe` and `collector` API servers. `POST /api/v1/config/outputs` with a missing `type` returns `400` instead of panicking, and unknown output types are named in the error.

- Outputs:

    - gNMI output: fixed a panic when a `sync_response` message was written to the output. Sync responses are now skipped, as the output's server generates its own for each subscriber. A `Subscribe` request with an unrecognized mode no longer leaks a subscription slot, which could exhaust `max-subscriptions` over time. The RPC now ends together with its streaming goroutine, and errors from concurrent subscriptions are joined rather than formatted into one string.

    - The `add-target` option of the outputs that support it is validated when the configuration is decoded: only `overwrite` and `if-not-present` are accepted, so a typo is rejected at load time instead of silently changing the output behavior.

- Build and maintenance:

    - Deprecated gRPC dial functions were replaced and `staticcheck` findings were cleaned up across the code base.

    - New `Go mod tidy` GitHub workflow tidies `go.mod`/`go.sum` on Dependabot pull requests and on demand.

- Dependencies:

    - Bumped `github.com/ClickHouse/clickhouse-go/v2` from 2.46.0 to 2.48.0 (`ch-go` 0.71.0 to 0.74.0).
    - Bumped `github.com/nats-io/nats.go` from 1.49.0 to 1.53.1.
    - Bumped `github.com/go-redsync/redsync/v4` from 4.13.0 to 4.17.0.
    - Bumped `github.com/guptarohit/asciigraph` from 0.7.3 to 0.10.0.
    - Bumped `github.com/nsf/termbox-go` from 1.1.1 to 1.1.2.
    - Bumped `github.com/moby/moby/client` from 0.4.1 to 0.5.1.

### v0.48.0 - 09 September 2026

- Event processors:

    - **New `event-keep` processor.** Removes tags or values that do not match the configured selectors, complementing `event-delete` when only a small allow-list of fields is needed. Selectors are `tag-names`/`tags` for tags and `value-names`/`values`/`value-name-paths` for values, with OR semantics; an unconfigured category is left unchanged. `value-name-paths` matches absolute slash-separated paths without regular expressions (`*` matches one segment), making large structured allow-lists cheap to evaluate. Events left without values, tags, or delete paths are discarded; delete-only events are preserved. See [event-keep](user_guide/event_processors/event_keep.md).

    - `event-jq`: delete events are preserved instead of being dropped when the jq filter produces no output for them.

    - Processor condition evaluation (`condition` on processors) no longer round-trips events through JSON, reducing allocations, and no longer mutates event values as a side effect of evaluating a condition.

- Outputs:

    - Kafka: new `add-headers` option adds Kafka record headers to produced messages. Header values are Go templates evaluated per message with metadata exposed under `.Meta`, using the same syntax and helpers as `msg-template`. See [Kafka output](user_guide/outputs/kafka_output.md).

    - InfluxDB: non-finite float values (`NaN`, `+/-Inf`), which cannot be represented in InfluxDB line protocol, are now dropped per field instead of poisoning the whole write; other fields on the same point are still written. When `enable-metrics` is set, drops are counted in `gnmic_influxdb_output_non_finite_values_dropped_total{name,measurement}`. Client errors are drained off the write goroutine so an error burst cannot stall writes.

    - InfluxDB: unsigned integer values are converted for **all** 1.x server versions, not only 1.8, fixing `unable to parse ... type unsigned` write errors against 1.11.x ([#958](https://github.com/openconfig/gnmic/issues/958)).

    - InfluxDB: fixed a use-after-close race when the client is rebuilt on config update.

    - Prometheus remote write: the input queue is now bounded, backpressure is cancellable (a blocked write no longer ignores shutdown), and the backpressure metric observes the elapsed time when the write returns.

    - TCP: writes honor a canceled context and no longer block indefinitely on a full output buffer.

    - NATS input and output: reworked event handling and connection management, fixing reconnect and shutdown edge cases.

    - Output write lifecycle: for targets without explicitly assigned outputs, the outputs list is snapshotted before writing, so a slow or blocked output no longer holds the app lock and can no longer wedge configuration changes. In collector mode, the outputs manager writes pipeline messages synchronously instead of spawning a goroutine per message, bounding goroutine growth under load.

- Collector mode:

    - Graceful shutdown: cluster locks are released before process exit, the process waits for shutdown to complete, and plugin cleanup is serialized before context cancellation, so a restarting instance no longer leaves stale target locks behind.

    - Clustering: concurrent target dispatch converges instead of ping-ponging targets between members, and dispatch honors context cancellation ([#965](https://github.com/openconfig/gnmic/issues/965)).

    - Clustering: service discovery logs additions only for new members instead of re-logging every known service on each poll ([#967](https://github.com/openconfig/gnmic/issues/967)).

    - Cluster metrics: a failed locker `List` query no longer updates gauges with bogus zero values; failures are counted in the new `gnmic_cluster_locker_list_failed_total{query}` metric ([#955](https://github.com/openconfig/gnmic/issues/955)).

    - API: fixed a fatal `concurrent map iteration and map write` crash when reading targets through the REST API while targets were being added or removed ([#969](https://github.com/openconfig/gnmic/issues/969)).

    - API: subscription create requests are validated (paths, modes, encodings) before being applied.

    - Targets manager: fixed data races around subscription stop/wait and event tag handling when targets are updated at runtime.

    - Tunnel server startup is synchronized with its observers, fixing a race where registrations could be missed right after start.

- Subscribe:

    - Fixed a fatal `concurrent map iteration and map write` crash when a loader updated targets while subscriptions were being established ([#929](https://github.com/openconfig/gnmic/issues/929)).

    - Fixed a race where the gRPC tunnel listener could be used before it was created.

    - The default subscription response backlog is now bounded, and the shared buffer default is preserved when unset.

    - Subscription error logs include the target and subscription names ([#961](https://github.com/openconfig/gnmic/issues/961)).

- Logging:

    - New `--log-format` flag (config: `log-format`, env: `GNMIC_LOG_FORMAT`): `text` (default) keeps structured key=value logs, `json` emits structured JSON logs.

- Configuration:

    - Environment variable overrides (`GNMIC_*`) are applied before the configuration is unmarshaled, so they are honored in collector mode and by clustering settings ([#833](https://github.com/openconfig/gnmic/issues/833)).

    - An explicitly passed `--config` file that does not exist is now reported as an error instead of being silently ignored ([#772](https://github.com/openconfig/gnmic/issues/772)).

- Build and security:

    - Go toolchain bumped to **1.26.5**; tool versions are centralized in `versions.env`.

    - Docker images are now built and pushed with GoReleaser `dockers_v2` as multi-platform manifests. `ghcr.io/openconfig/gnmic:<version>` and `latest` are multi-arch (linux/amd64 + linux/arm64). The per-architecture tags (`<version>-amd64`, `<version>-arm64`, `latest-amd64`, `latest-arm64`) are **no longer published**; pull the manifest tag instead. The `-scratch` tags are unchanged (linux/amd64).

    - GitHub Actions are pinned to commit SHAs and workflows use least-privilege permissions; tests run with the Go race detector in CI.

- Documentation:

    - New site styling with dark mode support, a redesigned home page, and tags metadata on documentation pages for improved search.

- Dependencies:

    - Bumped `google.golang.org/grpc` from 1.82.1 to 1.83.2 (root module and `pkg/api`).
    - Bumped `github.com/openconfig/grpctunnel` from 0.1.0 to 0.2.0.
    - Bumped `github.com/openconfig/ygot` from 0.34.0 to 0.35.0.
    - Bumped `github.com/gosnmp/gosnmp` from 1.42.1 to 1.44.0.
    - Bumped `github.com/redis/go-redis/v9` from 9.19.0 to 9.22.0.
    - Bumped `github.com/grafana/pyroscope-go` from 1.2.7 to 1.4.2.
    - Bumped `github.com/fullstorydev/grpcurl` from 1.9.3 to 1.9.4.
    - Bumped `github.com/stretchr/testify` from 1.11.1 to 1.12.1.
    - Bumped `k8s.io/client-go`, `k8s.io/api`, and `k8s.io/apimachinery` to 0.37.0.
    - Switched to `github.com/hairyhenderson/yaml` v2.1.0.
    - Added `github.com/google/uuid` v1.6.0.

### v0.47.0 - August 8th 2026

- Outputs:

    - **New ClickHouse output.** Writes gNMI events to a ClickHouse MergeTree table with typed value columns (`value_int`, `value_uint`, `value_float`, `value_bool`, `value_string`), a `tags` map, and `is_delete` for path deletions. Supports async inserts (`batch-size`, `flush-timer`, `max-in-flight`, `num-workers`), optional table creation via `create-table`, and configurable `table-engine`, `partition-by`, and `ttl`. The MergeTree key is fixed as `ORDER BY (target, path, timestamp)`. See [ClickHouse output](user_guide/outputs/clickhouse_output.md) and the [containerlab deployment example](deployments/single-instance/containerlab/clickhouse-output.md).

    - OTLP: added an **HTTP transport**. Set `protocol: http` to export over OTLP/HTTP to a `/v1/metrics` endpoint; `grpc` remains the default. The output lifecycle was hardened, and `batch-size`, `interval`, and `buffer-size` are now documented. Changing `buffer-size` on a live config reload swaps the channel and may drop events still buffered in the old one.

    - OTLP: fixed `counter-patterns` being ignored in subscribe mode. `Init` did not compile the patterns, leaving `counterRegexes` nil, so **every metric was exported as a Gauge instead of a Sum**. Counters are now identified in subscribe mode as they already were in collector mode.

    - TCP: fixed the first message after a connection failure being silently dropped. A pending message is now retried after reconnecting, bounded by the new `max-retries` option (default `3`), after which it is dropped so the worker can continue. Adds `gnmic_tcp_output_errors_total{name,reason}` (`reason` is `dial` or `write`) and `gnmic_tcp_output_dropped_messages_total{name,reason}` when `enable-metrics` is set.

- Collector mode:

    - Leader-to-member API calls now honor the `clustering.tls` configuration, so target assignment, unassignment, and deletion work against a TLS-secured member API (private CA or mTLS). Previously these calls always used a plain HTTP client and failed in TLS-enabled clusters.

    - Fixed a `concurrent map read and map write` crash. The targets manager wrote `Target.Subscriptions` without holding the target's lock, racing the subscription goroutines that read it under that lock. Applying a configuration change while existing subscriptions were retrying could crash the process. Subscription configs are now set and deleted through locked accessors.

    - Fixed a deadlock in `SetIntendedState`. It held the targets-manager write lock while calling into `start`/`stop`, which re-acquire the same non-reentrant `sync.RWMutex` for reading, so enabling or disabling a target hung indefinitely.

    - Fixed the tunnel server retrying a failing listener or `tunnel-target-matches` watch forever without honoring context cancellation. A permanent failure (bad address, permission denied, address already in use) left an unstoppable goroutine that hung shutdown and configuration reload.

    - Fixed `getTunnelTargetMatch` never reporting a match, which prevented `tunnel-target-matches` from ever selecting a tunnel target.

- Logging:

    - Errors are routed through `LogErrUnlessCanceled` across the app, clustering, and cache packages, so context cancellation during shutdown no longer surfaces as an error and the configured log level is respected.

- Build and security:

    - GitHub Actions workflows use least-privilege permissions.

- Dependencies:

    - Bumped `google.golang.org/grpc` from 1.79.3 to 1.82.1 (root module and `pkg/api`).
    - Bumped `golang.org/x/net` from 0.53.0 to 0.55.0 (root module) and from 0.48.0 to 0.55.0 (`pkg/api`).
    - Bumped `golang.org/x/crypto` from 0.50.0 to 0.52.0.
    - Bumped `github.com/redis/go-redis/v9` from 9.14.0 to 9.19.0.
    - Added `github.com/ClickHouse/clickhouse-go/v2` v2.46.0 for the ClickHouse output.

### v0.46.0 - May 14th 2026

- Templates:

    - Removed the `gomplate` dependency. All Go templates (Set request files, loaders, outputs, actions, and so on) now use `text/template` plus a fixed helper set: `fromJSON`, `toJSON`, `fromYAML`, `toYAML`, `split`, `join`, `replace`, `trimPrefix`, `trimSuffix`, `toTitle`, `toLower`, `toUpper`, and `pathBase`. Templates that depended on other gomplate functions need to be updated.

- Logging:

    - Internal logging was refactored to use the standard library [`log/slog`](https://pkg.go.dev/log/slog) package, including JSON redaction helpers so structured config logs omit common secret field values by default.

- Collector mode:

    - `api-server` and `clustering` string settings are expanded with environment variables (`os.ExpandEnv`) when the API server and cluster manager start.

    - REST routes under `/api/v1/cluster/...` return HTTP `503` when clustering is not enabled, instead of exposing partial or misleading cluster state.

    - New `api-server` flag `expose-target-secrets`: when `true`, target `password` and OAuth `token` values are returned unredacted in configuration and target API responses (default remains redacted); intended only for trusted debugging environments.

- Inputs:

    - JetStream: fixed creation of multiple durable consumers when the stream uses workqueue retention and `num-workers` is greater than `1`.

- Outputs:

    - Prometheus: added configurable internal channel buffer size (`buffer-size`, default `10000`) for gNMI events and proto messages before worker processing.

    - OTLP: optional `strip-leading-underscore` avoids an extra leading `_` in metric names when the gNMI path starts with `/`.

    - OTLP: boolean values are exported as integer data points `0` or `1`.

    - OTLP: `resource-tag-keys` values must be uniform within each source group; divergent keys fall back to data point attributes. Resource attribute fallbacks for the source identity prefer device and target tags before using `unknown`.

    - OTLP: `headers` on the output adds static gRPC metadata or HTTP headers on every export (for example `X-Scope-OrgID` for multi-tenant backends).

- Loaders:

    - Docker Engine loader now uses the `moby/moby` client module instead of `github.com/docker/docker`.

    - Docker Engine loader: ignore invalid IPv6 endpoint values from the Docker API so discovered targets do not receive the non-routable host string `invalid IP`.

- Build and security:

    - Official Docker image and GitHub Actions workflows use Go **1.25.10**.

    - Bumped `github.com/prometheus/prometheus` to **v0.311.3** to address [CVE-2026-42151](https://www.cve.org/CVERecord?id=CVE-2026-42151) / [GHSA-wg65-39gg-5wfj](https://github.com/advisories/GHSA-wg65-39gg-5wfj). gNMIc uses Prometheus as a library for the Prometheus output and does not expose the Prometheus HTTP config API affected by that issue; the upgrade keeps the dependency current and satisfies SBOM-style scanners.

- Testing:

    - Expanded automated tests for the collector pipeline and outputs.

- Dependencies:

    - Bumped `google.golang.org/grpc` from 1.78.0 to 1.79.3 (root module and `pkg/api`).
    - Bumped `github.com/prometheus/prometheus` to v0.311.3.
    - Bumped `go.opentelemetry.io/otel` from 1.40.0 to 1.41.0 and `go.opentelemetry.io/otel/sdk` from 1.42.0 to 1.43.0.
    - Bumped `github.com/go-git/go-git/v5` from 5.16.5 to 5.19.0.
    - Bumped `github.com/go-jose/go-jose/v4` from 4.1.3 to 4.1.4.
    - Bumped `github.com/nats-io/nats-server/v2` from 2.12.4 to 2.12.6.
    - Bumped `github.com/hashicorp/consul/api` from 1.32.0 to 1.32.1.
    - Bumped `github.com/go-resty/resty/v2` from 2.16.5 to 2.17.2.
    - Bumped `golang.org/x/crypto` from 0.48.0 to 0.50.0.
    - Bumped `k8s.io/api` and `k8s.io/apimachinery` from 0.32.3 to 0.35.3.

### v0.45.0 - March 2nd 2026

- Prometheus and Prometheus RemoteWrite outputs:

    - When converting values to labels, duplicate label names are now resolved by prepending parent path elements until uniqueness is achieved, preventing metrics from being dropped.

- Get/Set commands:

    - Custom gNMI extensions can be included in requests via `--registered-extensions` and a JSON payload; use `--proto-dir` and `--proto-file` to specify the extension Protobuf definitions.

- Formatters:

    - JSON output no longer escapes HTML characters (`<`, `>`, `&`), producing more readable output for values such as path prefixes containing `->`.

- Outputs:

    - OTLP: Implemented dynamic config via `Update()` and `UpdateProcessor()`, configurable Resource vs DataPoint level attributes, support for multiple metrics per gNMI message, and include gNMIc version in OTLP resource scope.

- Target:

    - Target last error is now reflected in a consistent way across collector state and API responses.

- gNMI API:

    - Improved error formatting and added tests for the `pkg/api` package.

- Performance:

    - Pool bytes buffers and strings builders where it makes sense to reduce allocations.

- Dependencies:

    - Bumped `github.com/cloudflare/circl` from 1.6.1 to 1.6.3.
    - Bumped `github.com/go-git/go-git/v5` from 5.13.0 to 5.16.5.
    - Bumped `go.opentelemetry.io/otel/sdk` from 1.38.0 to 1.40.0.

### v0.44.0 - February 17th 2026

- gNMI Extensions:

    - gNMI extensions in get, set, and subscribe responses are now parsed and displayed as JSON when using `--proto-dir`, `--proto-file`, and `--registered-extensions` with the corresponding Protobuf files.

- Collector mode:

    - Collector mode now stores Targets state (gNMI connection and subscription(s) state) in a separate store.

    - Collector mode supports an SSE endpoint streaming config and state for any object (Target, subscription, outputs, etc.)

- Target:

    - Multiple gRPC level config knobs can now be set per target: gRPC read/write buffer, gRPC window size, and other dial options. Configuration is documented in the target configuration reference.

### v0.43.0 - February 1st 2026

- Inputs:

    - Jetstream:
      - Added support for configuring `max-ack-pending` to limit the maximum number of unacknowledged messages on a NATS JetStream input.
      - DeliverPolicy and AckPolicy are now fully configurable for greater flexibility and control.
      - Added NATS JetStream workqueue retention pattern support for exactly-once message processing in task distribution scenarios.

- Outputs:

    - Jetstream:
      - Added `retention-policy` configuration option with support for `limits` (default) and `workqueue` retention policies.
      - Stream existence verification with detailed logging; omit `create-stream` to use existing streams.

    - Introduced support for OpenTelemetry Protocol (OTLP) as an output destination, enabling direct export of telemetry data to OTLP-compatible backends with full metric conversion (gauges, counters, histograms) and custom resource attributes.

- Commands:

    - Added the new `collector` command: Runs gNMIc in collector mode, enabling dynamic, live updates to all configuration objects including targets, subscriptions, outputs, inputs, and processors. Unlike the `subscribe` command, the `collector` command supports on-the-fly configuration changes via the REST API, without requiring a restart. gNMIc automatically reconciles changes to maintain the desired state.

    - The `collector` command also includes a suite of subcommands, allowing you to configure the gNMIc collector directly from the CLI.

- Formatters:

    - Flat format: Fixed leading slash handling when origin is not included in prefix or prefix is non-existent, ensuring consistent path formatting across all notification types.

- Processors:

    - `event_group_by` processor now correctly handles delete events.

- API:

    - Fixed the API path to patch subscriptions for a target ID.

- Target:

    - When a target is removed, it is now also removed from the configuration.

- Dependencies:

    - Fixed `gnmic/pkg/api` module version mismatch in go.mod for consumers building gNMIc as a dependency.
    - Bumped `golang.org/x/crypto` to v0.45.0.

### v0.42.0 - September 19th 2025

- Inputs:

    - Add support for NATS Jetstream input type.

    - Kafka: Fixed event parsing when `eventMsg` was not initialized, preventing nil pointer dereference.

- Loader:

    - Loaded targets subscribe requests are now subject to the `subscribe-backoff` timer when new targets are added via loaders (HTTP, file, etc.) or config change events.

    - Loaded target configuration now supports environment variable expansion when `expand-env` is set to true, enabling per-target credentials via env vars.

    - Consul loader: Fixed tag matching logic to allow services with extra metadata tags (subset matching); services with required tags plus additional tags are no longer incorrectly rejected.

    - Consul loader: Improved Go template parsing for target name and event-tags.

    - HTTP loader: Various fixes and added tests (fixes #712).

- Outputs:

    - Kafka: Fixed missing label in error metric that could cause panics when error reason was unavailable.

- gNMI server:

    - The unary RPCs timeout is now configurable via `gnmi-server.timeout` in the config (default remains 2 minutes).

- Get command:

    - Added optional organization and version for model selection: prepend `/` for organization, append `:` for version when specifying models.

- Subscribe:

    - Fixed `sync_response` output being suppressed for ONCE mode subscriptions; behavior now matches STREAM mode.

- Targets:

    - A new internal Prometheus metric `gnmic_target_connection_state` reflects the gRPC client connection state with values: 0 (UNKNOWN), 1 (IDLE), 2 (CONNECTING), 3 (READY), 4 (TRANSIENT_FAILURE), or 5 (SHUTDOWN). The `target_up` metric now correctly reflects connection failures (e.g., auth issues).

- Bug fixes:

    - Fixed memory leak when subscription fails: `cancel()` reference was kept alive indefinitely.

    - Fixed OS environment variable values being incorrectly lowercased (fixes #663).

- API:

    - Documentation updated for `POST /api/v1/config/targets` to reflect that the `name` field is required for proper target identification.

- Dependencies:

    - Bumped `golang.org/x/crypto` to v0.41.0.
    - Bumped `golang.org/x/oauth2` to v0.31.0.

### v0.41.0 - April 6th 2025

- Processors:

    - Added `event-time-epoch` processor, enabling converting string-based time values into epoch timestamps.

    - Fixed `ieeefloat32` processor for correct handling of binary IEEE float32 values.

- Target Discovery:

    - Consul loader: Adds the ability to use Go Templates on Consul targets to set target name as well as event-tags (e.g., `target-name`, `target-tags` with `{{.Meta.*}}`).

- Loader:

    - When a target configuration changes, loaders now generate delete and add actions so the subscription is restarted to apply the new parameters (fixes #563).

- Outputs:

    - Messages are now exported to outputs in sequence to avoid sync responses being sent before initial notifications (fixes #612).

    - Output internal metrics are now registered only once, preventing duplicate registration errors (fixes #586).

- Path generation:

    - Fixed xpath generation with prefix: module prefix is now replaced with module name when generating xpaths (fixes #633).

- Targets:

    - `target_up` metric now resets before creating metrics so deleted targets (e.g., via Consul) no longer show as still up (fixes #604).

- Dependencies:

    - Bumped `github.com/golang/glog` to v1.2.4.

### v0.40.0 - January 27th 2025

- Processors:

    - Introducing `event-value-tag-v2` processor, enabling the addition of values as tags to other messages
      without requiring caching to be enabled in the associated output.
  
- Logging related to calls to the `/api/v1/healthz` API endpoint is now optional.

- Clustering:
  
    - New REST API endpoints added:
      - Switch the cluster leader: `DELETE /api/v1/cluster/leader`
      - Drain an instance: `POST /api/v1/members/{id}/drain` where id is the instance name to be drained
      - Rebalance the load between instances: `POST /api/v1/cluster/rebalance`

### v0.39.0 - November 7th 2024

- Get Command

    - Added `--dry-run` flag.

- Set Command

    - Added `--no-trim` flag to disable trimming white spaces from values payload.

- REST API

    - Added `/api/v1/admin/shutdown` endpoint to shutdown gNMIc.

- Outputs:

    - File: file output now supports file rotation.

    - NATS and Jetstream: The publishers buffer size is now configurable.

- Build:

    - Added `ARM64` binary and container image.

- gNMIc Metrics:

    - Added a metric to keep track of failed subscribe requests.

    - Added a metric to keep track of targets connectivity state.

- Clustering:

    - The REST API client used for building gNMIc cluster can now be configured with client certificates to support mTLS.

- Processors:

    - Added a processor to handle converting binary IEEE float32 values to float32.


### v0.38.0 - July 8th 2024

- Kafka Output

    - Add configurable Kafka version

- gNMI extensions

    - Implement [Commit confirmed gNMI extension](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-commit-confirmed.md)
    - Implement [Depth gNMI extension](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-depth.md)

### v0.37.0 - May 13th 2024

- gNMI connection TCP Keepalive

    - It is now possible to configure the TCP keepalive probes time interval.

- gRPC Keepalive

    - The gRPC connection keepalive parameters are now configurable.
    It follows the gRPC spec: https://github.com/grpc/proposal/blob/master/A8-client-side-keepalive.md

- Proxy Command:

    - gNMIc now supports a `proxy` command.
    When issued, gNMIc runs as a gNMI proxy. See details [here](cmd/proxy.md)

- Processor Command:

    - gNMIc now supports a `processor` command.
    It can be used to run a set of processor offline against an input of event messages and print the result.
    See details [here](cmd/processor.md)

- Kafka Output:

    - The Kafka output now supports a configurable flush-interval parameters.

- InfluxDB Output:

    - The InfluxDB output now supports writing gNMI deletes to InfluxDB using a custom tag name.

- Prometheus Output:

    - The Prometheus output will now automatically convert boolean values (true: 1 and false: 0).


### v0.36.0 - February 13th 2024

- Event Message

    - gNMI updates with deleted paths are now converted into separate event messages where the keys are extracted from the path and set as event tags.

- gNMI TLS cipher suites

    - It is now possible to select the list of a cipher suites that gNMIc advertises to a gNMI server during a TLS handshake. The full list of supported ciphers can be found [here](user_guide/targets/targets.md#controlling-the-advertised-cipher-suites)

- Set Request

    - The Set command now features a new flag, `--proto-file`, which allows the specification of one or more files. These files should contain gNMI Set requests in `prototext` format, which will be sent to the specified targets.

### v0.35.0 - January 20th 2024

- Processors

    - Added a plugin process type that allows users to write their own custom processors: [examples](https://github.com/openconfig/gnmic/tree/main/examples/plugins)

- gRPC metadata

    - A new flag `--metadata | -H` is introduced. It allows users to add custom gRPC metadata headers to any request.


- Outputs:

    - Kafka output:
        - Added support for custom topics per target/subscription.

        - Added support for both Async and Sync Kafka producers.

- Commands:

    - Listen command:
        When using the `listen` command outputs internal metrics are properly initialized and exposed to prometheus for scraping.

### v0.34.0 - November 11th 2023

- Prometheus Write Output

    - The number of `prometheus_write` writers can now be configured.

- Subscription Encoding

    - A subscription encoding can now be set per target. Before, it was either a global attribute or set per subscription.
        With this change, it can be set globally, per target or per subscription.

- Processors:

    - New `event-combine` processor: A convenience processor that allows combining other processors into a single one.

    - New `event-rate-limit` processor: A processor that rate-limits each event with matching tags to the configured amount per-seconds.

- Outputs:

    - New `asciigraph` output: https://asciinema.org/a/617477

- Clustering:

    - New `redis` locker: For leader election, service discovery and target distribution gNMIc supports both `Consul` and `Kubernetes`. It is now possible to use `redis` for the same purpose.

### v0.33.0 - October 8th 2023

- Rest API

    - Added a kubernetes friendly `api/v1/healthz` endpoint.

- Set Command

    - Added support for gNMI set [`union_replace`](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-union_replace.md) operation.

- Outputs

    - Allow the number of workers used by the `prometheus` and `prometheus_write` outputs to be configurable to improve performance.

- Go version

    - Upgrade to Golang v1.21.1.

### v0.32.0 - August 31st 2023

- TLS

    - It is now possible to override the serverName used by gNMIc when verifying the server name present in the
      certificate sent by the gNMI server. [PR](https://github.com/openconfig/gnmic/pull/173)

- Subscription
 
    - Added support for mixing on-change and sample stream subscription in the same gRPC stream. [PR](https://github.com/openconfig/gnmic/pull/197)
    - Added support for attaching specific outputs to a subscription. [PR](https://github.com/openconfig/gnmic/pull/209)

- REST API

    - Added a health chek endpoint to be used by kubernetes. [PR](https://github.com/openconfig/gnmic/pull/202)

- Kafka Output

    - Added support for Kafka compression. [PR](https://github.com/openconfig/gnmic/pull/203)

- Generate Path
 
    - Added `enum-values` to the `JSON` output of `generate path` command. [PR](https://github.com/openconfig/gnmic/pull/215)

### v0.31.0 - May 17th 2023

- Prometheus output

    - When using the Consul auto discovery feature of the Proemtheus output,
      it is now possible to configure different service and listen addresses.
      This is useful when gNMIc is running as a container of behind a NAT device

- Set Request file

    - The CLI origin is now allowed in the `path` field of `updates`, `replaces` and `deletes` in a set request file.
      If the `path` field has the `cli:/` origin, the `value` field is expected to be a string and will be set in an `ascii` TypedValue.

### v0.30.0 - April 18th 2023

- Set Command

    - The [set command](cmd/set.md) now supports the flags `--replace-cli`, `--replace-cli-file`, `--update-cli` and `--update-cli-file`, these flags can be used to send gNMI set requests with the CLI origin.

- Logging:
  
    - Reduce log verbosity of File and HTTP target discovery mechanisms.

- Processors:

    - The [Drop](user_guide/event_processors/event_drop.md) event processor completely removes the message to be dropped instead of replacing it with an empty message.

- Inputs:

    - [Kafka input](user_guide/inputs/kafka_input.md) now supports TLS connections.

- Outputs:

    - [Kafka output](user_guide/outputs/kafka_output.md) now has a configuration attribute called `insert-key`, if true, the messages written will include a key built from the gNMI message source and subscription name.

    - [TCP output](user_guide/outputs/tcp_output.md) now has a configuration attribute called `delimiter`, it allows to set user defined string to be sent between each message. This allows the receiving end to properly split JSON objects. It it particularly useful with Logstash when writing gNMI events to an ELK stack.

- TLS:

    - When using `gNMIc`'s components that expose a TLS server (gNMI server, Tunnel server, Rest API and Prometheus output) it's possible to fine tune the how the server requests and validates a client certificate.

        This is done using the configuration attribute `client-auth` under each server's TLS section, it takes 4 different values:

        - request:
            The server requests a certificate from the client but does not require the client to send a certificate.
            If the client sends a certificate, it is not required to be valid.

        - require:
            The server requires the client to send a certificate and does not fail if the client certificate is not valid.

        - verify-if-given:
            The server requests a certificate, does not fail if no certificate is sent. If a certificate is sent it is required to be valid.

        - require-verify:
            The server requires the client to send a valid certificate.

- Diff Command:

    - The [diff command](cmd/diff/diff.md) has 2 new sub commands:

        - [`setrequest`](cmd/diff/diff_setrequest.md): compares the intent between two `SetRequest` messages encoded in textproto format.

        - [`set-to-notifs`](cmd/diff/diff_set_to_notifs.md): verifies whether a set of
            notifications from a `GetResponse` or a stream of `SubscribeResponse` messages
            comply with a `SetRequest` messages in textproto format. The envisioned use case
            is to check whether a stored snapshot of device state matches that of the
            intended state as specified by a `SetRequest`.

- Outputs:

    - When using the `event` format with certain outputs (`file`, `nats`, `jetstream`, `kafka`, `tcp` or `udp`) it's possible to send event message individually as opposed to sending them in an array.
        This is done using the attribute `split-events: true` under each of the outputs configuration sections.

    - [Prometheus output](user_guide/outputs/prometheus_output.md) now supports a custom service address field under `service-registration`, it specifies the address to be registered in Consul for discovery.
        It can be a hostname, an IP address or a IP/Host:Port socket address. It it does not contain a port number, the port number from the `listen` field is used.

- Set Request file

    - The Set request file can be used with Origin `cli`, gNMIc will properly format the commands as string, not as JSON value.

### v0.29.0 - February 20th 2023

- Generate Path

    - The `generate path` command with the flag `--json` shows the features the path depends on.
      The list of features is built recursively from the YANG attribute `if-feature`.

- Processors:

    - New processor [`event-starlark`](user_guide/event_processors/event_starlark.md) allows to run a [starlak](https://github.com/google/starlark-go/blob/master/doc/spec.md) script on the received messages.

- Loaders

    - The [HTTP loader](user_guide/targets/target_discovery/http_discovery.md) now supports different authentication schemas as well as setting a template from a local file.

### v0.28.0 - December 7th 2022

- Targets

    - Targets static tags are now properly propagated to outputs when a cache is used.

- Listen Command:

    - The `system-name` HTTP2 header is now used as a tag in exported metrics.

- Outputs:

    - The timestamp precision under `gNMIc`'s InfluxDB output is now configurable.

    - Added a new `snmp` output type, it allows to dynamically convert gNMI updates into SNMP traps.

### v0.27.0 - October 8th 2022

- Targets

    - Add supports for socks5 proxies per target.

- Logging

    - Support for log rotation via the flags `--log-max-size`, `log-max-backups` and `--log-compress`

### v0.26.0 - June 28th 2022

- Outputs

    - Add [Prometheus Remote Write output](user_guide/outputs/prometheus_write_output.md), this output type can be used to push metrics to various systems like [Mimir](https://grafana.com/oss/mimir/), [CortexMetrics](https://cortexmetrics.io/), [VictoriaMetrics](https://victoriametrics.com/), [Thanos](https://thanos.io/)...
    - Add [NATS Jetstream output](user_guide/outputs/jetstream_output.md), it allows to write metrics to NATS jetstream which supports persistency and filtering.

- [gNMI historical subscriptions](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-history.md#1-purpose)

    `gNMIc` now support historical subscription using the [gNMI history extension](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-history.md#2-definition)

### v0.25.1 - June 13th 2022

- Upgrade Go version to go1.18.1.

- Fix running `gnmic subscribe` with only Inputs and Outputs configured (no subscriptions or targets).

### v0.25.0 - June 11th 2022

- Processors

    - [Strings replace processor](user_guide/event_processors/event_strings.md) supports replaces using regular expressions.

    - Processors  are now supported when collecting telemetry using [listen command](cmd/listen.md) (Nokia SROS specific)

- New Processors

    - [Data convert](user_guide/event_processors/event_data_convert.md)

    - [Duration convert](user_guide/event_processors/event_duration_convert.md)
    
    - [Value tag](user_guide/event_processors/event_value_tag.md)

- [Clustering](user_guide/HA.md)

    - `gNMIc` supports kubernetes based clustering,
    i.e you can build `gNMIc` clusters on kubernetes without the need for Consul cluster.

- [Yang path generation](cmd/generate.md)

    - The command `gnmic generate path` supports generating paths for YANG containers.
    In earlier versions, the paths generation was done for YANG leaves only.

- Internal gNMIc Prometheus metrics

    `gNMIc` exposes additional internal metrics available to be scraped using Prometheus.

- Static tags from target configuration

    - It is now possible to set static tags on events by configuring them under each target.

- Influxdb cache

    The [InfluxDB output](user_guide/outputs/influxdb_output.md) now supports gNMI based caching, allowing to apply processors on multiple event messages at once and batching the written points to InfluxDB.

### v0.24.0 - March 13th 2022

- [gRPC Tunnel Support](user_guide/tunnel_server.md)

    Add support for gNMI RPC using a gRPC tunnel, gNMIc runs as a collector with an embedded tunnel server.

### v0.23.0 - February 24th 2022

- Docker image:

    - The published `gnmic` docker image is now based on `alpine` instead of an empty container.
    - A `from scratch` image is published and can be obtained using the command:
     ```bash
     docker pull ghcr.io/karimra/gnmic:latest-scratch
     docker pull ghcr.io/karimra/gnmic:v0.23.0-scratch
     ```

- [gNMIc Golang API](user_guide/golang_package/intro.md):

    - Add gNMI responses constructors
    - Add gRPC tunnel proto messages constructors

- [Target Discovery](user_guide/targets/target_discovery/discovery_intro.md):

    - Add the option to transform the loaded targets format using a Go text template for file and HTTP loaders
    - Poll based target loaders (file, HTTP and docker) now support a startup delay timer

### v0.22.1 - February 2nd 2022

- Fix a Prometheus output issue when using gNMI cache that causes events to be missing from the metrics.

### v0.22.0 - February 1st 2022

- [gNMIc Golang API](user_guide/golang_package/intro.md):

    Added the `github.com/karimra/gnmic/api` golang package.
    It can be imported by other Golang programs to ease the creation of gNMI targets and gNMI Requests.

### v0.21.0 - January 23rd 2022

- [Generate Cmd](cmd/generate/generate_path.md):

    Add YANG module namespace to generated paths.

- Outputs:

    Outputs [File](user_guide/outputs/file_output.md), [NATS](user_guide/outputs/nats_output.md) and [Kafka](user_guide/outputs/kafka_output.md) now support a `msg-template` field to customize the written messages using Go templates.

- API:

    Add [Cluster API](user_guide/api/cluster.md) endpoints.

- Actions:

    Add [Template](user_guide/actions/actions.md#template-action) action.

    Add Subscribe ONCE RPC to [gNMI](user_guide/actions/actions.md#gnmi-action) action.

    Allow [gNMI](user_guide/actions/actions.md#gnmi-action) action on multiple targets.

    Add [Script](user_guide/actions/actions.md#script-action) action.

- [Get Cmd](cmd/get.md):

    Implement Format `event` for GetResponse messages.

    Add the ability to execute processors with Get command flag [`--processor`](cmd/get.md#processor) on GetResponse messages.

- [Target Discovery](user_guide/targets/target_discovery/discovery_intro.md):

    Add the ability to run [actions](user_guide/actions/actions.md) on target discovery or deletion.

- [Set Cmd](cmd/set.md):

    Add [`--dry-run`](cmd/set.md#dry-run) flag which runs the set request templates and prints their output without sending the SetRequest to the targets.

- TLS:

    Add pre-master key logging for TLS connections using the flag [`--log-tls-secret`](global_flags.md#log-tls-secret). The key can be used to decrypt encrypted gNMI messages using wireshark.

- Target:

    Add `target.Stop()` method to gracefully close the target underlying gRPC connection.

### v0.20.0 - October 19th 2021

- Add [gomplate](https://docs.gomplate.ca) template functions to all templates rendered by `gnmic`.

- [Path generation](cmd/generate/generate_path.md):

    `gnmic generate path` supports generating paths with type and description in JSON format.

- [Set RPC template](cmd/set.md#templated-set-request-file):

    Set RPC supports multiple template files in a single command.

- [Clustering](user_guide/HA.md):

    `gnmic` clusters can be formed using secure (HTTPS) API endpoints.

- [Configuration payload generation](cmd/generate.md):

    Configuration keys can now be formatted as `camelCase` or `snake_case` strings

### v0.19.1 - October 7th 2021

- Path search
  
  Do not enter search mode if not paths are found.

- [Prometheus Output](user_guide/outputs/prometheus_output.md)

  Change the default service name when registering with a Consul server

### v0.19.0 - September 16th 2021

- Event Processors

    [Event Convert](user_guide/event_processors/event_convert.md) now converts binary float notation to float

- Target Loaders:

    - [HTTP Loader](user_guide/targets/target_discovery/http_discovery.md)

      gNMIc can now dynamically discover targets from a remote HTTP server.

      HTTP Loader is now properly instrumented using Prometheus metrics.

    - [File Loader](user_guide/targets/target_discovery/file_discovery.md)

      Supports remote files (ftp, sftp, http(s)) in addition to local file system files.

      File loader is now properly instrumented using Prometheus metrics.

    - [Consul Loader](user_guide/targets/target_discovery/consul_discovery.md)

      Consul Loader is now properly instrumented using Prometheus metrics.

    - [Docker Loader](user_guide/targets/target_discovery/docker_discovery.md)

      Docker Loader is now properly instrumented using Prometheus metrics.

- gRPC

     gNMIc now adds its version as part of the user-agent HTTP header.

### v0.18.0 - August 17th 2021

- [gNMI Server](user_guide/gnmi_server.md):

    Add support for a global gNMI server.
    It supports all types of subscriptions, ran against a local cache build out the configured subscriptions.
    It support Get and Set RPCs as well, those are run against the configured targets.

    The gNMI server supports Consul based service registration.

- Outputs:

    Add support for [gNMI server](user_guide/outputs/gnmi_output.md) output type

- [Target configuration](user_guide/targets/targets.md):

    Support multiple IP addresses per target, all addresses are tried simultaneously.
    The first successful gRPC connection is used.

- [Prometheus Output](user_guide/outputs/prometheus_output.md):

    Add the option of generating Prometheus metrics on-scrape, instead of on-reception.
    The gNMI notifications are stored in a local cache and used to generate metrics when a Prometheus server sends a scrape request.

- Event Processors:

    Add [`group-by`](user_guide/event_processors/event_group_by.md) processor, it groups events together based on a given criteria.
    The events can belong to different gNMI notifications or even to different subscriptions.

- Event Processor Convert:

    Add support for boolean conversion

- [Deployment Examples](deployments/deployments_intro.md):

    Add [containerlab](https://containerlab.dev) based deployment examples.
    These deployment come with a router fabric built using Nokia's [SRL](https://learn.srlinux.dev)

- [API server](user_guide/api/api_intro.md):

    Add Secure API server configuration options

- Target Loaders:

    [Consul loader](user_guide/targets/target_discovery/consul_discovery.md#services-watch) update: Add support for gNMI target discovery from Consul services.

- Get Request:

    Add printing of Target as part of Path Prefix

- Set Request:

    Add printing of Target as part of Path Prefix

### v0.17.0 - July 14th 2021

- Event Trigger:

    Enhance `event-trigger` to run multiple actions sequentially when an event occurs.

    The output of an action can be used in the following ones.

- Kafka output:

    Add `SASL_SSL` and `SSL` security protocols to kafka output.

- gRPC authentication:

    Add support for token based gRPC authentication.

### v0.16.2 - July 13th 2021

- Fix nil pointer dereference in case a subscription has `suppress-redundant` but no `heartbeat-interval`.

### v0.16.1 - July 12th 2021

- Bump github.com/openconfig/goyang version to v0.2.7
  
### v0.16.0 - June 14th 2021

- Target Discovery:

    Add Docker Engine target loader, `gnmic` can dynamically discover gNMI targets running as docker containers.

- Event Trigger: gNMI action

    Enhance `gNMI action` to take external variables as input, in addition to the received gNMI update.

### v0.15.0 - June 7th 2021

- Subscription:

   Add field `set-target` under subscription config, a boolean that enables setting the target name as a gNMI prefix target.

- Outputs:

   Add `add-target` and `target-template` fields under all outputs,
   Enables adding the target value as a tag/label based on the subscription and target metadata

### v0.14.3 - June 6th 2021

- Set command:

    Fix `ascii` values encoding if used with `--request-file` flag.

### v0.14.2 - June 3rd 2021

- Fix `event-convert` processor when the conversion is between integer types.
- Add an implicit conversion of uint to int if the influxdb output version is 1.8.x.
  This is a workaround for the limited support of influx APIv2 by influxDB1.8

### v0.14.1 - May 31st 2021

- Fix OverrideTS processor
- Add `override-timestamps` option under outputs, to override the message timestamps regardless of the message output format

### v0.14.0 - May 28th 2021

- New Output format `flat`
    - This format prints the Get and Subscribe RPCs as a list of `xpath: value`, where the `xpath` points to a leaf value.

- New `gnmic diff` command:
    - This command prints the difference in responses between a reference target `--ref` and one or more targets to be compared to the reference `--compare`.
    - The output is printed as `flat` format results.
  
### v0.13.0 - May 10th 2021

- New `gnmic generate` Command:
    - Given a set of yang models and an xpath, `gnmic generate` generates a JSON/YAML representation of the YANG object the given path points to.
    - Given a set of yang models and an set of xpaths (with `--update` or `--replace`), `gnmic generate set-request` generates a set request file that can be filled with the desired values and used with `gnmic set --request-file`
    - The sub-command `gnmic generate path` is an alias to `gnmic path`

- Path Command:
    - add flag `--desc` which, if present, prints the YANG leaf description together with the generated paths.
    - add flag `--config-only` which, if present, only generates paths pointing to YANG leaves representing config data.
    - add flag `--state-only` which, if present, only generates paths pointing to a YANG leaf representing state data.

### v0.12.2 - April 24th 2021

- Fix a bug that cause gNMIc to crash if certain processors are used.

### v0.12.1 - April 21st 2021

- Fix parsing of stringArray flags containing a space.

### v0.12.0 - April 20th 2021

- Outputs:
    - InfluxDB and Prometheus outputs: Convert gNMI Decimal64 values to Float64.
- Set Command:
    - Add the ability to run a Set command using a single file, including `replaces`, `updates` and `deletes`.
    - The request file `--request-file` is either a static file or a Golang Text Template rendered separately for each target.
    - The template input is read from a file referenced by the flag `--request-vars`.
  
### v0.11.0 - April 15th 2021

- Processors:
    - Add `event-allow` processor, basically an allow ACL based on `jq` condition or regular expressions.
    - Add `event-extract-tags` processor, it adds tags based on regex named groups from tag names, tag values, value names, or values.
    - Add `gnmi-action` to `event-trigger` processor, the action runs a gNMI Set or Get if the trigger condition is met.
- Set Command:
    - Improve usability by supporting reading values (--update-file and --replace-file) from standard input.

### v0.10.0 - April 8th 2021

- New command:
    - `getset` command: This command conditionally executes both a `Get` and a `Set` RPC, the `GetResponse` is used to evaluate a condition which if met triggers the execution of the `Set` RPC.
- Processors:
    - Some processors' apply condition can be expressed using `jq` instead of regular expressions. 

### v0.9.1 - March 23rd 2021

- Processors:
    - Add `event-trigger` processor: This processor is used to trigger a predefined action if a condition is met.
    - New processor `event-jq` which applies a transformation on the messages expressed as a jq expression.
    
- Shell autocompletion:
    - Shell (bash, zsh and fish) autocompletion scripts can be generated using `gnmic completion [bash|zsh|fish]`.
- gRPC gzip compression:
    - `gnmic` supports gzip compression on gRPC connections.
  
### v0.9.0 - March 11th 2021

- Clustered Prometheus output:
    - When deployed as a cluster, it is possible to register only one of the prometheus outputs in Consul. This is handy in the case of a cluster with data replication.
- Proto file loading at runtime (Nokia SROS):
    - `gnmic` supports loading SROS proto files at runtime to decode gNMI updates with `proto` encoding
- Kafka Output:
    - Kafka SASL support: PLAIN, SCRAM SHA256/SHA512 OAuth mechanisms are supported.
- Configuration:
    - `gnmic` supports configuration using environment variables.
- Processors:
    - add `event-merge` processor.
- Target Loaders:
    - `gnmic` supports target loaders at runtime, new targets can be added to the configuration from a file that `gnmic` watches or from `Consul`
  
### v0.8.0 - March 2nd 2021

- Inputs:
    - Processors can now be applied by the input plugins.
- Prometheus output:
    - The Prometheus output can now register as a service in Consul, a Prometheus client can discover the output using consul service discovery.
- Clustering:
    - `gnmic` can now run as a cluster, this requires a running Consul instance that will be used by the `gnmic` instance for leader election and target load sharing.
- Configuration file:
    - The default configuration file placement now follows [XDG](https://wiki.archlinux.org/index.php/XDG_Base_Directory) recommendations
- CLI exit status:
    - Failure of most commands is properly reflected in the cli exit status.
- Configuration:
    - Configuration fields that are OS paths are expanded by `gnmic`
- Deployment examples:
    - A set of deployment examples is added to the repo and the docs.
  
### v0.7.0 - January 28th 2021

- Prometheus output metrics customization:
    - `metric-prefix` and `append-subscription-name` can be used to change the default metric prefix and append the subscription name to the metric name.
    - `export-timestamps`: enables/disables the export of timestamps together with the metric.
    - `strings-as-labels`: enables/disables automatically adding paths with a value of type string as a metric label.

- NATS output:
    - allow multiple NATS workers under NATS output via field `num-workers`.
    - add NATS prometheus internal metrics.

- STAN output:
    - allow multiple STAN workers under STAN output via field `num-workers`.
    - add NATS prometheus internal metrics.

- File output:
    - add File prometheus metrics.
  
- Inputs:
    - support ingesting gNMI data from NATS, STAN or a Kafka message bus.


### v0.6.0 - December 14th 2020

- Processors:
    - Added processors to `gnmic`, a set of basic processors can be used to manipulate gNMI data flowing through `gnmic`. These processors are applied by the output plugins

- Upgrade command: `gnmic` can be upgraded using `gnmic version upgrade` command.

### v0.5.2 - December 1st 2020
- Outputs:
    - Improve outputs logging
    - Add Prometheus metrics to Kafka output

### v0.5.1 - November 28th 2020
- Prompt Mode:
    - Fix subscribe RPC behavior
- QoS:
    - Do not populate QoS field if not set via config file or flag.
Outputs:
    - add configurable number of workers to some outputs.

### v0.5.0 - November 25th 2020
- Prompt Mode:
    - Add prompt sub commands.
- XPATH parsing:
    - Add custom xpath parsingto gnmi.Path to allow for paths including column `:`.
- TLS:
    - Allow configurable TLS versions per target, the minimum, the maximum and the preferred TLS versions ca be configured.
  
### v0.4.3 - November 10th 2020
- Missing path:
    - Initialize the path field if not present in SubscribeResponse
  
### v0.4.2 - November 5th 2020
- YANG:
    - Prompt command flags `--file` and `--dir` support globs.
- Subscribe:
    - added flags `--output` that allows to choose a single output for `subscribe` updates
- Prompt:
    - Max suggestions is automatically adjusted based on the terminal height.
    - Add suggestions for address and subscriptions.

### v0.4.1 - October 22nd 2020
- Prompt:
    - Add suggestions of xpath with origin, `--suggest-with-origin`.
### v0.4.0 - October 21st 2020
- New Command:
    - Add new command `prompt`
- Prompt:
    - Add ctrl+z key bind to delete a single path element.
    - Add YANG info to xpath suggestions.
    - Add GoLeft, GoRight key binds.
    - Sort xpaths and prefixes suggestions.
    - xpaths suggestions are properly generated if a prefix is present.
    - flag `--suggest-all-flags` allows adding global flags suggestion in prompt mode.
  
- Prometheus output:
    - Add support for Prometheus output plugin.
    
### v0.3.0 - October 1st 2020
- InfluxDB output:
    - Add support for influxDB output plugin.

### v0.2.3 - September 18th 2020
- Retry
    - Add basic RPC retry mechanism.
- ONCE mode subscription:
    - Handle targets that send an EOF error instead of a SyncResponse to signify the end of ONCE subscriptions.
- Docker image:
    - Docker images added to ghcr.io as well as docker hub.
  
### v0.2.2 - September 3rd 2020
- CLI:
    - Properly handle paths that include quotes.
- Unix Socket:
    - Allow send/rcv of gNMI data to/from a unix socket.
- Outputs:
    - Add TCP output plugin.

### v0.2.1 - August 11th 2020
- Releases:
    - Add .deb. and .rpm packages to releases.
 - Outputs:
    - Add UDP output plugin. 

### v0.2.0 - August 7th 2020
- Releases:
    - Add ARM releases.
    - Push docker image to docker hub.
  
### v0.1.1 - July 23rd 2020
- Set Cmd:
    - Support `json_ietf` encoding when the value is specified from a file.
  
### v0.1.0 - July 16th 2020
- Outputs:
    - Allow NATS/STAN output subject customization.

### v0.0.7 - July 16th 2020
- gNMI Target:
    - Add support for gNMI Target field.
- gNMI Origin:
    - Add support for gNMI Origin field.  
- Prometheus internal metrics:
    - Add support for `gnmic` internal metrics via a Prometheus server.
- Outputs:
    - Add support for multiple output plugins (file, NATS, STAN, Kafka)
- Targets:
    - Support target specific configuration.
- Poll Subscription:
    - Allow selecting polled targets and subscription using a CLI select menu.
- gNMI Models:
    - Support multiple Models in Get and Subscribe RPCs.

### v0.0.6 - June 2nd 2020
- Nokia Dialout:
    - Add Support for Nokia Dialout telemetry.
- Printing:
    - Convert timestamps to Time.

### v0.0.5 - May 18th 2020
- Formatting:
    - Add `textproto` format.

### v0.0.4 - May 11th 2020
- Logging:
    - Support logging to file instead of Stderr.
- Set Command:
    - support Set values from YAML file.

### v0.0.3 - April 23rd 2020
- Proxy:
    - Allow usage of ENV proxy values for gRPC connections.
- Installation:
    - Add installation script.

### v0.0.2 - April 13th 2020
- Terminal printing clean up.
- Path Command: Add search option.

### v0.0.1 - March 24th 2020
- Capabilities RPC Command.
- Get RPC Command.
- Subscribe RPC Command.
- Set RPC Command.
- TLS support.
- Version Command.
- Path Commnd.

### initial Commit - February 20th 2020
