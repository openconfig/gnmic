---
tags:
  - Command
  - YANG
---



### Description 

The path sub command is an alias for the [`gnmic path`](../../cmd/path.md) command.

### JSON output

With the `--json` flag of `gnmic generate`, each path is a JSON object. Empty fields are omitted.

| Field | Content |
| ----- | ------- |
| `path`, `path-with-prefix` | The path, without and with module names. |
| `type` | The type name, or `[container]` / `[list]` for a non-leaf (with `--with-non-leaves`). |
| `enum-values` | The values of an enumeration, also when the type is a typedef of an enumeration. |
| `description`, `default`, `namespace` | The node's description, default value and module namespace. |
| `is-state` | `true` for state data. |
| `if-features` | The `if-feature` expressions that apply to the node. |
| `choices` | Each `choice` above the node, from the root down, with the `case` that holds the node and `mandatory: true` for a mandatory choice. Choices and cases are not in the path, but a node in one case excludes the nodes of the other cases. |
| `mandatory` | `true` for a mandatory leaf. |
| `presence` | `true` for a presence container. |
| `status` | `deprecated` or `obsolete` when the node or a node above it, choices and cases included, has that status. A current node has none. |

```bash
gnmic generate path --file demo.yang --json --with-non-leaves
```

```json
{
  "path": "/action/drop",
  "path-with-prefix": "/demo:action/drop",
  "type": "[container]",
  "namespace": "urn:example:demo",
  "choices": [{"choice": "kind", "case": "drop", "mandatory": true}],
  "presence": true
}
```
