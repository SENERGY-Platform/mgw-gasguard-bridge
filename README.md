# mgw-gasguard-bridge

Sets the meter reading of iQ energyGuard gasGuard gas meter readers from the SENERGY platform.

A gasGuard takes no MQTT commands, it only has an HTTP interface in the local network. The bridge runs as a
multi-gateway module next to [mgw-mqtt-dc](https://github.com/SENERGY-Platform/mgw-mqtt-dc). It subscribes the
command topic mgw-mqtt-dc publishes to, sets the reading over HTTP, reads it back and answers on MQTT.

## Configuration

`config.json` holds the defaults. Every key can be overridden by an environment variable named like the key in
upper case, e.g. `HTTP_TIMEOUT`.

| key | default | meaning |
|---|---|---|
| `mqtt_broker` | `tcp://localhost:1883` | broker that mgw-mqtt-dc publishes commands to |
| `mqtt_client_id` | `mgw-gasguard-bridge` | |
| `mqtt_user`, `mqtt_pw` | empty | optional |
| `devices` | `[]` | JSON array, or a string holding one: `[{"topic":"gasguard/01","address":"192.168.4.1"}]`. `topic` is the device's MQTT prefix, `address` host or host:port of its web interface |
| `gasguard_password` | empty | optional web password of the gasGuards, the same for all |
| `http_timeout` | `90s` | per HTTP request, the device pages often take about 20 s |
| `settle_time` | `3s` | wait after setting before reading back |
| `max_command_age` | `60s` | a command older than this when its set is due is dropped without setting |
| `apply_tolerance` | `5` | m³ the read-back may exceed the requested value, because gas keeps flowing |
| `max_reading` | `99999999` | highest accepted value, at most 1e12 |
| `publish_live` | `true` | after a successful set, publish the new reading on `<topic>/live` |
| `debug` | `false` | debug logging |

The service refuses to start on an empty or invalid device list, a duplicate topic or address, or a bad duration.

## Topics

For a device with prefix `P`:

| direction | topic | payload |
|---|---|---|
| in | `P/cmnd/GasStand` | the new reading in m³ as JSON number (`100349.8`) or JSON string (`"100349.8"`) |
| out, response | `P/stat/GasStand` | `{"GasStand":{"Alt":<old>,"Neu":<new>}}` |
| out, event | `P/KORREKTUR` | `{"Art":"Stand","StandAlt":<old>,"StandNeu":<new>,"TeilerAlt":<n>,"TeilerNeu":<n>}`, n = round(1/cms), omitted if the device reports no positive `cms` |
| out, event | `P/live` | `{"counter":<new>}`, only with `publish_live` |

`<new>` is the reading read back from the device after the set. Commands are subscribed with QoS 2, answers are
published with QoS 2 and not retained. Retained commands are ignored.

## Handling a command

1. The value must be a finite number with `0 <= value <= max_reading`. It is rounded half up to three decimals.
2. Commands for one device run one at a time, in arrival order.
3. `GET /load_einstellungen` reads the old reading (`zs`). This GET is retried up to three times.
4. With a password configured, `POST /check_pw` must answer `OK`.
5. If more than `max_command_age` has passed since the command arrived, it is dropped. The platform has given
   up on it by then, and the user may already have sent the value again.
6. `POST /zaehlerstand_setzen` with `zaehlerstand=<value>` is sent exactly once and must answer `OK`.
7. After `settle_time`, a second `GET /load_einstellungen` reads the new reading.
8. The set counts as applied if `value - d <= new <= value + apply_tolerance`, and, when the value is below
   the old reading, `new < old`. `d` is the device's pulse volume `cms` from the read-back if it is between
   0.0005 and 1 m³, because the device may store the reading at that resolution, otherwise 0.0005.
9. Only then the response and events are published.

Any failure ends the command with a warning in the log and without an answer. mgw-mqtt-dc then runs into its
timeout and the platform reports an unknown outcome.

## Device type

The device type in the platform needs:

- a request service `GasStand` with the attributes
  - `senergy/local-mqtt/cmd-topic-tmpl` = `{{.Prefix}}/cmnd/{{.Service}}`
  - `senergy/local-mqtt/resp-topic-tmpl` = `{{.Prefix}}/stat/{{.Service}}`
  - `senergy/meter-reading` = `true`
- an event service `KORREKTUR` on `{{.Prefix}}/{{.Service}}`.

## Limits

- Whether the gasGuard needs `/check_pw` before the set is not verified. With a password configured the bridge
  always calls it first, cookies it sets are sent along.
- The set is never retried. It is absolute, and a late duplicate would erase the gas counted in between.
- A change smaller than the gas flowing during the command cannot be told apart from an ignored set.
- A command that is younger than `max_command_age` when its set is due may still finish after mgw-mqtt-dc
  has given up on it. The reading is then set, but the platform reports an unknown outcome.
- A change smaller than one pulse volume cannot be told apart from an ignored set either.

## Build

```
go build
go vet ./...
go test ./...
```
