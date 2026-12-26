---
tags:
  - Output
---

`gnmic` supports exporting subscription updates to a TCP server

A TCP output can be defined using the below format in `gnmic` config file under `outputs` section:

```yaml
outputs:
  output1:
    # required
    type: tcp 
    # a UDP server address 
    address: IPAddress:Port 
    # maximum sending rate, e.g: 1ns, 10ms
    rate: 10ms 
    # number of messages to buffer in case of sending failure.
    # New messages are dropped when the buffer is full.
    buffer-size:
    # export format. json, protobuf, prototext, protojson, event
    format: json 
    # string, one of `overwrite`, `if-not-present`, ``
    # This field allows populating/changing the value of Prefix.Target in the received message.
    # if set to ``, nothing changes 
    # if set to `overwrite`, the target value is overwritten using the template configured under `target-template`
    # if set to `if-not-present`, the target value is populated only if it is empty, still using the `target-template`
    add-target: 
    # string, a GoTemplate that allow for the customization of the target field in Prefix.Target.
    # it applies only if the previous field `add-target` is not empty.
    # if left empty, it defaults to:
    # {{- if index . "subscription-target" -}}
    # {{ index . "subscription-target" }}
    # {{- else -}}
    # {{ index . "source" | host }}
    # {{- end -}}`
    # which will set the target to the value configured under `subscription.$subscription-name.target` if any,
    # otherwise it will set it to the target name stripped of the port number (if present)
    target-template:
    # boolean, valid only if format is `event`.
    # if true, arrays of events are split and marshaled as JSON objects instead of an array of dicts.
    split-events: false
    # boolean, if true the message timestamp is changed to current time
    override-timestamps: false
    # string, a delimiter to be sent after each message.
    # useful when writing to logstash TCP input.
    delimiter:
    # enable TCP keepalive and specify the timer, e.g: 1s, 30s
    keep-alive: 
    # time duration to wait before re-dial in case there is a failure
    retry-interval: 
    # maximum duration of a single TCP write. defaults to 10s
    write-timeout: 
    # maximum number of retries for a pending message after its initial failed delivery attempt.
    # defaults to 3. Once exhausted, the message is dropped so the worker can continue.
    max-retries: 3
    # boolean, enables the collection and export (via prometheus) of output-specific metrics
    enable-metrics: false 
    # list of processors to apply on the message before writing
    event-processors: 
```

When `enable-metrics` is set to `true`, the TCP output exposes:

- `gnmic_tcp_output_errors_total{name,reason}` for delivery errors. The `reason` label is `dial` or `write`.
- `gnmic_tcp_output_dropped_messages_total{name,reason}` for dropped messages. The `reason` label is `buffer_full` or `max_retries`.

`max-retries` applies only after a message has been dequeued for delivery. Dial failures while a message is pending count against its retry budget.

When the TCP output buffer is full, new messages are dropped instead of blocking subscription processing. Increase `buffer-size` or `num-workers` when `reason="buffer_full"` increases.

A TCP output can be used to export data to an ELK stack, using [Logstash TCP input](https://www.elastic.co/guide/en/logstash/current/plugins-inputs-tcp.html)
