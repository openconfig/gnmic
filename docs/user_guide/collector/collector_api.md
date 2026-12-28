---
tags:
  - Collector
  - REST API
---

# Collector REST API

The collector exposes a REST API for dynamic configuration management and status queries. This API is specific to the collector mode and differs from the API available in subscribe mode.

## Base URL

All API endpoints are prefixed with `/api/v1`. For example, if the API server is running on `localhost:7890`:

```
http://localhost:7890/api/v1/targets
```

## Authentication

If TLS is configured with client authentication, requests must include valid client certificates.

## Target credential redaction

By default, target **`password`** and OAuth **`token`** fields are **not** returned as plain text in JSON responses. They appear as **`****`** anywhere the API returns target configuration (for example `GET /api/v1/targets`, `GET /api/v1/config`, `GET /api/v1/config/tunnel-target-matches`, and the `/api/v1/sse/{kind}` streams).

Credentials of outputs, inputs, loaders and clustering are not covered. `GET /api/v1/config` and the endpoints of those sections return them as configured.

To return real credentials (for example when debugging), set in your collector configuration:

```yaml
api-server:
  expose-target-secrets: true
```

Leave `expose-target-secrets` unset or `false` in production unless every caller that can reach the API server is trusted.

## Common Response Formats

### Success Response

Most successful responses return JSON with HTTP status 200.

### Error Response

Error responses include an `errors` array:

```json
{
  "errors": ["error message 1", "error message 2"]
}
```

---

## Health & Admin Endpoints

### Health Check

```
GET /api/v1/healthz
```

Returns the health status of the collector.

**Response:** `200 OK` if healthy

### Shutdown

```
POST /api/v1/admin/shutdown
```

Not implemented in Collector mode

---

## Configuration Endpoints

### Get Full Configuration

```
GET /api/v1/config
```

Returns the current configuration of the collector.

### Apply Configuration

```
POST /api/v1/config/apply
```

Applies a complete configuration to the collector. Resources not included in the request are deleted.

Tunnel-managed targets (those with `tunnel-target-type` set in the store) are **preserved** when omitted from the `targets` map in the apply body. Only statically configured targets are removed if not listed.

**Request Body:**

```json
{
  "targets": {
    "router1": {
      "address": "10.0.0.1:57400",
      "username": "admin",
      "password": "admin",
      "skip-verify": true,
      "subscriptions": ["interfaces"]
    }
  },
  "subscriptions": {
    "interfaces": {
      "paths": ["/interfaces/interface/state/counters"],
      "mode": "stream",
      "stream-mode": "sample",
      "sample-interval": "10s"
    }
  },
  "outputs": {
    "prometheus": {
      "type": "prometheus",
      "listen": ":9804"
    }
  },
  "inputs": {},
  "processors": {},
  "tunnel-target-matches": {}
}
```

**Validation rules**

- Send exactly one JSON object. Use `{}` to reset the static configuration. An empty body, `null`, unknown or repeated top-level sections, and trailing data return HTTP 400.
- Each section maps nonempty resource names to configuration objects. Omit a section or use an empty object to remove its static resources. A resource's explicit name must match its map key.
- Targets and tunnel rules require at least one subscription. Static targets require an address. Inputs require at least one output.
- Include referenced subscriptions, outputs and event processors in the same request. The collector checks these references, subscription settings, tunnel patterns and registered input and output validators before writing to the store.

Invalid requests leave the stored configuration unchanged. During replacement, other configuration writes through the same API server wait. If a store operation fails, the server attempts to undo completed changes and reports any rollback errors with HTTP 500. The store publishes changes one key at a time, so watchers can observe intermediate updates.

**Headers:**

- `Content-Encoding: gzip` - Request body is gzip compressed

---

## Targets

### List Targets (Runtime State)

```
GET /api/v1/targets
```

Returns all targets with their runtime state (connection status, active subscriptions). The embedded **`config`** object redacts **`password`** and **`token`** by default ([details](#target-credential-redaction)).

**Response:**

```json
[
  {
    "name": "router1",
    "state": "running",
    "config": {
      "address": "10.0.0.1:57400",
      "username": "admin",
      "password": "****",
      "skip-verify": true
    },
    "subscriptions": {
      "interfaces": {
        "state": "running"
      }
    }
  }
]
```

### Get Target (Runtime State)

```
GET /api/v1/targets/{name}
```

Returns a specific target with its runtime state.

### List Target Configurations

```
GET /api/v1/config/targets
```

Returns target configurations (without runtime state). **`password`** and **`token`** are redacted unless `api-server/expose-target-secrets` is `true` (see [Target credential redaction](#target-credential-redaction)).

### Get Target Configuration

```
GET /api/v1/config/targets/{name}
```

Same credential redaction rules as the list endpoint.

### Create/Update Target

```
POST /api/v1/config/targets
```

**Request Body:**

```json
{
  "name": "router1",
  "address": "10.0.0.1:57400",
  "username": "admin",
  "password": "admin",
  "skip-verify": true,
  "subscriptions": ["interfaces"],
  "outputs": ["prometheus"]
}
```

### Delete Target

```
DELETE /api/v1/config/targets/{name}
```

### Update Target Subscriptions

```
PATCH /api/v1/config/targets/{name}/subscriptions
```

**Request Body:**

```json
{
  "subscriptions": ["interfaces", "bgp"]
}
```

### Update Target Outputs

```
PATCH /api/v1/config/targets/{name}/outputs
```

**Request Body:**

```json
{
  "outputs": ["prometheus", "influxdb"]
}
```

### Update Target State

```
POST /api/v1/config/targets/{name}/state
POST /api/v1/targets/{name}/state/{state}
```

Enable or disable a target. State can be `enabled` or `disabled`.

**Config route** (`POST /api/v1/config/targets/{name}/state`) — JSON body:

```json
{
  "state": "enabled"
}
```

```bash
curl -X POST http://localhost:7890/api/v1/config/targets/router1/state \
  -H "Content-Type: application/json" \
  -d '{"state": "disabled"}'
```

**Runtime route** (`POST /api/v1/targets/{name}/state/{state}`) — state in the URL path (`enabled` or `disabled`); no request body.

---

## Subscriptions

### List Subscriptions (Runtime State)

```
GET /api/v1/subscriptions
```

Returns subscriptions with their runtime state (which targets are using them).

**Response:**

```json
[
  {
    "name": "interfaces",
    "config": {
      "paths": ["/interfaces/interface/state/counters"],
      "mode": "stream",
      "stream-mode": "sample",
      "sample-interval": "10s"
    },
    "targets": {
      "router1": {
        "state": "running"
      }
    }
  }
]
```

### Get Subscription (Runtime State)

```
GET /api/v1/subscriptions/{name}
```

### List Subscription Configurations

```
GET /api/v1/config/subscriptions
```

### Get Subscription Configuration

```
GET /api/v1/config/subscriptions/{name}
```

### Create/Update Subscription

```
POST /api/v1/config/subscriptions
```

**Request Body:**

```json
{
  "name": "interfaces",
  "paths": ["/interfaces/interface/state/counters"],
  "mode": "stream",
  "stream-mode": "sample",
  "sample-interval": "10s",
  "encoding": "json",
  "outputs": ["prometheus"]
}
```

### Delete Subscription

```
DELETE /api/v1/config/subscriptions/{name}
```

---

## Outputs

### List Output Configurations

```
GET /api/v1/config/outputs
```

**Response:**

```json
{
  "prometheus": {
    "type": "prometheus",
    "listen": ":9804",
    "path": "/metrics"
  }
}
```

### Get Output Configuration

```
GET /api/v1/config/outputs/{name}
```

### Create/Update Output

```
POST /api/v1/config/outputs
```

**Request Body:**

```json
{
  "name": "prometheus",
  "type": "prometheus",
  "listen": ":9804",
  "path": "/metrics",
  "event-processors": ["trim-prefixes"]
}
```

### Delete Output

```
DELETE /api/v1/config/outputs/{name}
```

### Update Output Processors

```
PATCH /api/v1/config/outputs/{name}/processors
```

**Request Body:**

```json
{
  "event-processors": ["processor1", "processor2"]
}
```

**Note:** Currently returns `501 Not Implemented`.

---

## Inputs

### List Input Configurations

```
GET /api/v1/config/inputs
```

**Response:**

```json
{
  "nats-input": {
    "type": "nats",
    "address": "nats://localhost:4222",
    "subject": "telemetry.>"
  }
}
```

### Get Input Configuration

```
GET /api/v1/config/inputs/{name}
```

### Create/Update Input

```
POST /api/v1/config/inputs
```

**Request Body:**

```json
{
  "name": "nats-input",
  "type": "nats",
  "address": "nats://localhost:4222",
  "subject": "telemetry.>",
  "outputs": ["prometheus"],
  "event-processors": ["add-tags"]
}
```

### Delete Input

```
DELETE /api/v1/config/inputs/{name}
```

### Update Input Processors

```
PATCH /api/v1/config/inputs/{name}/processors
```

**Note:** Currently returns `501 Not Implemented`.

### Update Input Outputs

```
PATCH /api/v1/config/inputs/{name}/outputs
```

**Note:** Currently returns `501 Not Implemented`.

---

## Processors

### List Processor Configurations

```
GET /api/v1/config/processors
```

**Response:**

```json
[
  {
    "name": "trim-prefixes",
    "type": "event-strings",
    "config": {
      "value-names": [".*"],
      "transforms": [...]
    }
  }
]
```

### Get Processor Configuration

```
GET /api/v1/config/processors/{name}
```

### Create/Update Processor

```
POST /api/v1/config/processors
```

### Delete Processor

```
DELETE /api/v1/config/processors/{name}
```

---

## Tunnel Target Matches

### List Tunnel Target Matches

```
GET /api/v1/config/tunnel-target-matches
```

### Get Tunnel Target Match

```
GET /api/v1/config/tunnel-target-matches/{name}
```

### Create/Update Tunnel Target Match

```
POST /api/v1/config/tunnel-target-matches
```

**Request Body:**

```json
{
  "id": "^router1$",
  "type": "GNMI_GNOI",
  "config": {
    "subscriptions": ["interfaces"],
    "outputs": ["prometheus"],
    "timeout": "10s",
    "username": "admin"
  }
}
```

- `id` — regex matched against the tunnel target ID from the Register RPC. Also used as the config store key for this rule (unless `id` is empty, in which case `type` is used).
- `type` — regex matched against the tunnel target type.
- `config` — optional target settings (`subscriptions`, `outputs`, credentials, timeouts, ...). Duration fields accept Go duration strings (e.g. `"10s"`).

When using `POST /api/v1/config/apply`, rules are keyed by name in the `tunnel-target-matches` map; that map key becomes the store key:

```json
{
  "tunnel-target-matches": {
    "srl-devices": {
      "id": ".*",
      "type": "GNMI_GNOI",
      "config": {
        "subscriptions": ["interfaces"],
        "outputs": ["prometheus"]
      }
    }
  }
}
```

At startup from a YAML file, define rules under `tunnel-server.targets` instead; see [Collector Configuration](./collector_configuration.md#tunnel-target-matches).

### Delete Tunnel Target Match

```
DELETE /api/v1/config/tunnel-target-matches/{name}
```

---

## Cluster Endpoints

These routes are only active when clustering is configured with a locker. If clustering is not enabled, requests under `/api/v1/cluster` receive HTTP `503` with a JSON body explaining that clustering is not enabled.

### Get Cluster Status

```
GET /api/v1/cluster
```

Returns the current cluster status including membership and target distribution.

### Get Leader

```
GET /api/v1/cluster/leader
```

Returns information about the current cluster leader.

### Release Leadership

```
DELETE /api/v1/cluster/leader
```

Forces the current leader to release leadership (triggers new election).

### Get Members

```
GET /api/v1/cluster/members
```

Returns list of cluster members with their status.

### Drain Instance

```
POST /api/v1/cluster/members/{id}/drain
```

Drains all targets from a specific instance (moves them to other instances).

### Rebalance

```
POST /api/v1/cluster/rebalance
```

Triggers a rebalance of targets across cluster members.

### Move Target

```
POST /api/v1/cluster/move
```

Moves a specific target to a different instance.

**Request Body:**

```json
{
  "target": "router1",
  "instance": "collector-2"
}
```

---

## Assignments

### List Assignments

```
GET /api/v1/assignments
```

Returns current target-to-instance assignments.

### Get Assignment

```
GET /api/v1/assignments/{target}
```

### Create Assignment

```
POST /api/v1/assignments
```

Manually assign a target to an instance.

### Delete Assignment

```
DELETE /api/v1/assignments/{target}
```

---

## Metrics

```
GET /metrics
```

Returns Prometheus metrics for the collector (if `enable-metrics: true` in api-server config).

---

## Examples

### Using curl

```bash
# List all targets
curl http://localhost:7890/api/v1/targets

# Create a target
curl -X POST http://localhost:7890/api/v1/config/targets \
  -H "Content-Type: application/json" \
  -d '{
    "name": "router1",
    "address": "10.0.0.1:57400",
    "username": "admin",
    "password": "admin",
    "skip-verify": true,
    "subscriptions": ["interfaces"]
  }'

# Delete a target
curl -X DELETE http://localhost:7890/api/v1/config/targets/router1

# Apply full configuration
curl -X POST http://localhost:7890/api/v1/config/apply \
  -H "Content-Type: application/json" \
  -d @config.json

# Apply gzipped configuration
curl -X POST http://localhost:7890/api/v1/config/apply \
  -H "Content-Type: application/json" \
  -H "Content-Encoding: gzip" \
  --data-binary @config.json.gz
```

### Using gnmic CLI

The collector subcommands use the same API endpoints:

```bash
# Uses GET /api/v1/targets
gnmic --config collector.yaml collect targets list

# Uses GET /api/v1/targets/{name}
gnmic --config collector.yaml collect targets get --name router1

# Uses POST /api/v1/config/targets
gnmic --config collector.yaml collect targets set --input target.yaml

# Uses DELETE /api/v1/config/targets/{name}
gnmic --config collector.yaml collect targets delete --name router1
```
