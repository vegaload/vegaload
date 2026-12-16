# VegaLoad

VegaLoad is a thin, open-source load testing tool: a single static binary
with a scriptable core engine, protocol drivers (HTTP/1.1, HTTP/2, gRPC,
WebSocket, MQTT, Kafka, PostgreSQL, and raw TCP and UDP), and a self-contained HTML report — no server, no account,
no telemetry. (The one thing that leaves a run is the live view, which sends it to a
service you choose, a local one by default, and which you can turn off:
see [Watch a run live](#watch-a-run-live-or-stream-it).)

It's also agent-native: `vegaload init` registers VegaLoad as an MCP server
for Claude Code, Cursor, or any other MCP-capable agent host, so an agent
can run tests, read results, and explain failures through the same CLI
commands a human would type. It is never agent-*mandatory* — every feature
works from a plain terminal with nothing else installed. See `AGENTS.md` for
the design principle behind that split.

## Status

Phase 0 (core engine, CLI, protocols, scripting) and Phase 1 (the HTML/JSON
report) are done. Phase 2 (the MCP server, skill bundles, and a versioned
eval suite for the MCP tools) is also done — this README's walkthrough
covers all three. Since then, v0.3.0 and v0.4.0 added thresholds, checks,
`vegaload validate`, a baseline gate (`run -baseline`), JUnit output and a CI
job summary, and data files and env vars (`-data`, `-env`, `-secret-env`).
The main branch, which becomes v0.5.0, adds MCP over HTTP and SSE
(`mcp serve -http`), a second eval suite (`mcp eval -suite v2`), Windows
support, a Helm chart that runs a test as a Kubernetes Job with no CRD, and a
container image published to `ghcr.io/vegaload/vegaload`.
In a script, a response's `Set-Cookie` header is every cookie that response
set, separated by newlines. A script that used to read only the first cookie
now sees the rest as well.
A Harness RT bridge (`--move-to-harness`) is intentionally out of scope for now.

## Install

With Homebrew (macOS and Linux):

```
brew install vegaload/tap/vegaload
vegaload version
```

`brew tap vegaload/tap` followed by `brew install vegaload` does the same
thing. Upgrade with `brew upgrade vegaload`.

Or build from source (Go 1.22+):

```
git clone https://github.com/vegaload/vegaload
cd vegaload
go build -o vegaload ./cmd/vegaload
./vegaload version
```

`go install github.com/vegaload/vegaload/cmd/vegaload@latest` also works.
Release archives for Linux, macOS and
Windows are attached to each [GitHub release](https://github.com/vegaload/vegaload/releases).

On Windows 10 or later, download the zip for your CPU from the release page,
unpack it, and run `vegaload.exe`. Put its folder on your `PATH` to run
`vegaload` from anywhere. `run`, `validate`, `doctor`, `init` and `mcp serve`
all work. Python scenarios need Python 3 from python.org (VegaLoad finds
`python3`, `python` or the `py` launcher). Scoop and winget packages are set
up in [RELEASING.md](./RELEASING.md) and come after the first Windows release.

On macOS, pick the archive for your CPU. Run `uname -m`. If it prints
`arm64`, use the `darwin_arm64` archive. If it prints `x86_64`, use
`darwin_amd64`. The wrong one fails with `bad CPU type in executable`.

The macOS binaries are not signed yet. A file downloaded in a browser is
blocked: you see "Apple could not verify vegaload is free of malware", or
`zsh: killed`. Remove the download mark once, then run it:

```
xattr -d com.apple.quarantine ./vegaload
./vegaload version
```

Files fetched with `gh release download`, `curl` or Homebrew have no such
mark.

A scratch-based Docker image is published to `ghcr.io/vegaload/vegaload` with
each release from v0.5.0 on (`linux/amd64` and `linux/arm64`):

```
docker run --rm ghcr.io/vegaload/vegaload:0.9.0 version
```

You can also build it yourself from the included `Dockerfile`
(`docker build .`). The image carries nothing but the binary
and CA certificates, so Python-scripted scenarios (which shell out to a
local `python3`) need a different base image — see the `Dockerfile`'s
comment.

## Getting started

For short recipes by task (ramp, CI gate, baseline, steps, data, and more),
see the [cookbook](./examples/cookbook).

Everything below uses [`examples/sample-app`](./examples/sample-app), a
small widgets service with injected latency and a ~3% failure rate on
creates, served over HTTP/1.1, HTTP/2, WebSocket, and gRPC, built
specifically so this walkthrough has something real to point `vegaload` at.
Start it in its own terminal first:

```
cd examples/sample-app
go run .
```

Leave it running, and do the rest from a second terminal at the repository
root.

### 1. Run a load test, no scenario file needed

Protocol-direct mode drives a target straight from CLI flags — useful for a
quick check, or for an agent that just got a URL and doesn't need to write a
script first:

```
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 -vus 10 -duration 30s
```

This runs 10 virtual users against the sample app for 30 seconds, prints a
summary, and writes (and opens) a self-contained HTML report — one file,
with the full latency distribution and a requests/errors-over-time chart,
nothing else to host.

If the machine running VegaLoad cannot keep up, the summary and the report
say `WARNING:  generator overloaded:` and why: its CPU stayed at 90% or more,
its goroutines waited 20 ms or more to run, or more than 1% of the planned
iterations were dropped. The numbers then show that machine's limits, not the
target's. Run fewer VUs on one machine, or spread the load over more machines.

### Connections

VegaLoad keeps connections open between requests, as a browser or an API client does. Each user keeps its own connection, so 50 users hold about 50 connections for the whole run. This is true for `-protocol http1` and for the `http` calls of a scenario, with or without `insecure`. HTTP/2 sends every user's requests over one connection per host.

To test connection setup on purpose, add `-no-connection-reuse`. Every request then opens a new connection and closes it. Pace such a run with `-executor constant-arrival-rate`, or the machine can run out of local ports:

```bash
vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 -no-connection-reuse \
  -executor constant-arrival-rate -rate 50 -max-vus 10 -duration 5s
```

### Find the breaking point

`-executor breakpoint` adds users step by step until the application breaks, and reports how much it survived. Each step holds its users for `-step-duration`, then adds `-step-vus` more, up to `-max-vus`. A step is judged only on the requests that started inside it. It is broken when no request finished, when its error rate is above `-break-error-rate` (default 5%), or when its p95 is above `-break-p95` (default 5s). The run stops at the first broken step.

```bash
# 40 more users every 40 seconds, until the host breaks or 2000 users run.
vegaload run -target https://my.host/api -protocol http1 -executor breakpoint \
  -step-vus 40 -step-duration 40s -max-vus 2000
```

The result has a `breakpoint` block: a row for every step, the last healthy step (users, RPS, requests survived up to it) and the step that broke, with the reason. The text summary, the HTML report and the markdown summary show it. A request here is one iteration: one call with `-target`, one pass of the scenario otherwise. The safety cap `-cap-vus` still applies. A breakpoint run cannot be split with `-segment`, because each step is judged on one machine's numbers. Run enough generator capacity: if the machine is overloaded the warning says so, and the numbers show its limits, not the target's.

### Test a raw TCP or UDP service

For a service that speaks its own protocol, use the `tcp` or `udp` driver.
Each iteration opens a connection, sends the body, optionally checks the
reply, and closes. Driver settings go in repeatable `-opt key=value` flags.

```
# Does the service answer PING with PONG? Read until the reply contains PONG.
./vegaload run -target tcp://127.0.0.1:6379 -protocol tcp \
  -body 'PING\r\n' -opt expect=PONG -vus 10 -duration 20s

# Read exactly 8 bytes back, or read until a delimiter, or only connect.
./vegaload run -target tcp://127.0.0.1:7000 -protocol tcp -body 'hello\n' -opt read=8
./vegaload run -target tcp://127.0.0.1:25 -protocol tcp -opt until='\r\n' -opt expect=220
./vegaload run -target tcp://127.0.0.1:7000 -protocol tcp

# Send one UDP datagram. Add -opt reply=true or -opt expect=... to wait for an answer.
./vegaload run -target udp://127.0.0.1:514 -protocol udp -body '<13>test message\n'
```

The `tcp` options are `read`, `until`, `expect`, `max`, `tls` and `escape`.
The `udp` options are `reply`, `expect` and `escape`. In `-body`, `expect`
and `until`, the text may use `\n`, `\r`, `\t`, `\0`, `\\` and `\xNN`. Pass
`-opt escape=false` to send backslashes as they are. Use `-opt tls=true` for
a TLS service, with `-insecure` if its certificate is not trusted. `tls=true` takes the four options under "TLS with your own CA". UDP has no TLS, so those options are an error. A
misspelled option is an error, not ignored. The same host allowlist and
caps apply as for HTTP targets. Each iteration opens a new connection, so a
very high rate on one machine can run out of local ports. Keep the rate
moderate, or spread the load over more machines.

### Test an MQTT broker

The `mqtt` driver does one job per iteration: connect, do the job, close. The
job is set with `-opt mode=...`. The body is the message payload.

```
# Publish a message and wait for the broker's ack (the default mode).
./vegaload run -target mqtt://127.0.0.1:1883 -protocol mqtt -body 'hello' \
  -opt topic=load/test -opt qos=1 -vus 20 -duration 30s

# Publish, and wait until the same message comes back. This measures
# delivery through the broker. {id} is a unique client id for each iteration.
./vegaload run -target mqtt://127.0.0.1:1883 -protocol mqtt -body 'ping {id}' \
  -opt mode=roundtrip -opt topic='load/{id}' -opt qos=1

# Subscribe and wait for 5 messages that contain "ok".
./vegaload run -target mqtt://127.0.0.1:1883 -protocol mqtt \
  -opt mode=subscribe -opt topic='sensors/#' -opt count=5 -opt expect=ok
```

The options are `mode` (`publish`, `subscribe`, `roundtrip`), `topic`,
`qos`, `retain`, `username`, `password_env`, `client_id`, `count`, `expect`
and `keepalive`. Put the password in an environment variable and pass its
name with `-opt password_env=NAME` (it needs `username`), so it is not on
the command line. In `roundtrip` mode the body must contain `{id}`, so each
user can tell its own message from the messages of other users. Use `mqtts://` for TLS, with `-insecure` if the certificate is not
trusted. `mqtts://` takes the four options under "TLS with your own CA". Every iteration uses a new client id, because a broker closes an
older connection that has the same id. The same host allowlist and caps
apply as for HTTP targets.

### Test a Kafka cluster

The `kafka` driver uses a pure Go client, so there is nothing to install.
The target is `kafka://host:9092`, or `kafkas://host:9093` for TLS. `kafkas://` takes the four options under "TLS with your own CA". The job
of each iteration is set with `-opt mode=...`:

```
# Produce: send records and wait for the broker's ack (the default mode).
./vegaload run -target kafka://127.0.0.1:9092 -protocol kafka -body '{"order":1}' \
  -opt topic=orders -opt key='user-{id}' -opt acks=all -vus 20 -duration 30s

# Roundtrip: produce, then read exactly those records back.
./vegaload run -target kafka://127.0.0.1:9092 -protocol kafka -body 'ping {id}' \
  -opt mode=roundtrip -opt topic=orders -vus 10 -duration 30s

# Consume: read 5 records from the start of the topic and check their text.
./vegaload run -target kafka://127.0.0.1:9092 -protocol kafka \
  -opt mode=consume -opt topic=orders -opt count=5 -opt expect=order

# Admin: create and delete a topic, over and over. {id} makes each name new.
./vegaload run -target kafka://127.0.0.1:9092 -protocol kafka \
  -opt mode=admin -opt action=topic_lifecycle -opt topic='load-{id}' -opt partitions=3
```

The options are `mode` (`produce`, `consume`, `roundtrip`, `admin`), `topic`,
`key`, `acks` (`all`, `leader`, `none`), `compression` (`none`, `gzip`,
`snappy`, `lz4`, `zstd`), `count`, `expect`, `from` (`start`, `end`), `action`
(`list_topics`, `create_topic`, `delete_topic`, `topic_lifecycle`,
`list_groups`, `describe_cluster`), `partitions`, `replication`, `sasl`
(`plain`, `scram-sha-256`, `scram-sha-512`), `username`, `password_env` and
`client_id`. Put the SASL password in an environment variable and pass its
name with `-opt password_env=NAME`, so it is not on the command line. An
option that the chosen mode does not use is an error.

Some points to know:

- Produce, roundtrip and admin share one client between all users, like a
  real producer. Consume, and the reading half of roundtrip, open a new
  connection for each iteration, so that time is part of the result.
- Roundtrip reads back the exact partition and offset it wrote. It does not
  use consumer groups, so it does not measure group rebalancing. Consumer
  groups are not part of this driver yet.
- The first broker is the target you give. The client then connects to the
  broker addresses that the cluster announces. The host allowlist checks only
  the first address, so make sure the announced brokers are ones you may test.
- The topic must exist, unless the broker creates topics on its own. Use the
  admin `create_topic` action first.

### Test a PostgreSQL database

The `postgres` driver runs one SQL text for each iteration, read from `-body`,
and reads every row it returns. It uses a pure Go client, so there is nothing
to install. It is **read-only by default**: every transaction is read-only,
so a load test cannot change data by mistake. Add `-opt allow_writes=true`
to let the SQL write. The target is `postgres://host[:port][/database]` (or
`postgresql://`), with port 5432 by default. The URL may end with
`?sslmode=...` and `?application_name=...`, as in `psql`. Any other setting
after the `?` is refused, and a password there is refused too. It also works with servers that
speak the PostgreSQL protocol, such as CockroachDB, YugabyteDB and Aurora.

```
# One query, 20 users, for 30 seconds. The password is in $DB_PASSWORD.
./vegaload run -target postgres://127.0.0.1:5432/app -protocol postgres \
  -body 'select id, total from orders where customer_id = 42' \
  -opt username=app -opt password_env=DB_PASSWORD -opt pool=20 -opt min_rows=1 \
  -vus 20 -duration 30s

# A parameterised, prepared statement: $1 and $2 come from -opt args.
./vegaload run -target postgres://127.0.0.1:5432/app -protocol postgres \
  -body 'select * from orders where customer_id = $1 and status = $2' \
  -opt 'args=[42, "paid"]' -opt query_mode=extended -opt username=app

# A transaction that writes. Several statements in one text work in the
# default mode, and writes need allow_writes.
./vegaload run -target postgres://127.0.0.1:5432/app -protocol postgres \
  -body 'begin; update accounts set n = n + 1 where id = 1; select n from accounts where id = 1; commit' \
  -opt username=app -opt allow_writes=true -opt expect=1
```

The options are `username`, `password_env`, `database`, `sslmode`
(`disable`, `prefer`, `require`, `verify-full`), `application_name`, `pool`,
`allow_writes`, `query_mode`, `args`, `min_rows`, `expect` and `max_rows`.
`ca_file`, `cert_file`, `key_file` and `tls_server_name` are in
[TLS with your own CA](#tls-with-your-own-ca). `ca_file` needs
`sslmode=verify-full`.

- The connections are kept in a pool that all users share, like an
  application's pool. `pool` is the most connections to open (default 10).
  Waiting for a free connection counts as part of the measured time, so set
  `pool` to at least the number of users if you want to measure the server and
  not the queue.
- Put the password in an environment variable and pass its name with
  `-opt password_env=NAME` (it needs a user), so it is not on the command line.
  A password in the URL is refused. The standard `PGPASSWORD` variable and a
  `~/.pgpass` file work too, as they do for `psql`.
- `query_mode=simple` (the default) sends the SQL as one text, so it can hold
  several statements, such as a transaction. `query_mode=extended` prepares
  the statement once for each connection and reuses it, as most applications
  do. It runs one statement. With `args` in simple mode, VegaLoad puts the
  values into the text as quoted values (a value is never read as SQL), so
  several statements and `args` work together:
  `begin; update t set a = $2 where id = $1; select a from t where id = $1; commit`.
  The result is the last statement that returned rows. Each `$n` must have
  a value, and each value must be used.
- Read-only is the default. VegaLoad asks the server to make every transaction
  read-only, so an `insert`, `update`, `delete` or DDL statement fails with
  SQLSTATE 25006, and the error says how to allow it. `allow_writes=true`
  lets the SQL write. This is a safety net, not a lock: the SQL can still ask
  for a read-write transaction itself (`begin read write`), or turn the
  setting off and write in the same text (`set default_transaction_read_only
  = off; ...`). Each call puts the setting back before its SQL runs, so one
  call cannot leave writes on for the next. Use a read-only database role
  when you need a real lock.
- An iteration passes when the SQL ran without a server error and the result
  has at least `min_rows` rows. With `expect`, some value in the result must also contain the
  text (only the first `max_rows` rows are checked). A server error fails the
  iteration, and its message and SQLSTATE code are in the report.
- If a transaction fails halfway, the connection is closed and replaced, never
  reused. A timeout does the same.
- The host allowlist and caps apply as for HTTP targets. Load tests change
  data and use real server resources, so run them against a test database.

### Test a MySQL or MariaDB database

The `mysql` driver runs one SQL text for each iteration, read from `-body`,
and reads every row it returns. It uses a pure Go client, so there is nothing
to install. It is **read-only by default**: every new connection runs
`SET SESSION TRANSACTION READ ONLY`, so a load test cannot change data by
mistake. Add `-opt allow_writes=true` to let the SQL write. The target is
`mysql://host[:port][/database]` (or `mariadb://`), with port 3306 by
default. `-protocol` stays `mysql`. The URL may end with `?tls=...`. Any
other setting after the `?` is refused, and a password there is refused too.
It also works with servers that speak this protocol, such as MariaDB, TiDB,
Aurora MySQL and Percona Server.

```
# One query, 20 users, for 30 seconds. The password is in $DB_PASSWORD.
./vegaload run -target mysql://127.0.0.1:3306/app -protocol mysql \
  -body 'select id, total from orders where customer_id = 42' \
  -opt username=app -opt password_env=DB_PASSWORD -opt pool=20 -opt min_rows=1 \
  -vus 20 -duration 30s

# A parameterised statement: ? comes from -opt args.
./vegaload run -target mysql://127.0.0.1:3306/app -protocol mysql \
  -body 'select * from orders where customer_id = ? and status = ?' \
  -opt 'args=[42, "paid"]' -opt username=app

# A transaction that writes. Several statements in one text work in the
# default mode, and writes need allow_writes.
./vegaload run -target mysql://127.0.0.1:3306/app -protocol mysql \
  -body 'begin; update accounts set n = n + 1 where id = 1; select n from accounts where id = 1; commit' \
  -opt username=app -opt allow_writes=true -opt expect=1
```

The options are `username`, `password_env`, `database`, `tls`
(`preferred`, `false`, `true`, `skip-verify`), `pool`, `allow_writes`,
`query_mode`, `args`, `min_rows`, `expect` and `max_rows`.
`ca_file`, `cert_file`, `key_file` and `tls_server_name` are in
[TLS with your own CA](#tls-with-your-own-ca). With `tls=preferred` and
no `ca_file`, the certificate is not checked. With `ca_file`, it is
checked, and a server that does not offer TLS still uses plain text.

- The connections are kept in a pool that all users share, like an
  application's pool. `pool` is the most connections to open (default 10).
  Waiting for a free connection counts as part of the measured time, so set
  `pool` to at least the number of users if you want to measure the server and
  not the queue.
- Put the password in an environment variable and pass its name with
  `-opt password_env=NAME` (it needs a user), so it is not on the command line.
  A password in the URL is refused.
- `tls=preferred` (the default) uses TLS when the server offers it, and plain
  text when it does not. `true` checks the certificate and the host name.
  With `-insecure`, `true` does not check the certificate. `false` stays on
  plain text. `skip-verify` uses TLS and does not check the certificate.
  MySQL 8's default login works with `tls=false`: the client asks the server
  for its public key. The password itself is only sent inside TLS when
  `tls=true` or `tls=skip-verify`.
- `query_mode=simple` (the default) sends the SQL as one text, so it can hold
  several statements, such as a transaction. `query_mode=prepared` prepares
  the statement once and reuses it, as most applications do. It runs one
  statement, and it does not keep a connection for the call. `set`, `use`,
  `lock`, `xa`, `unlock`, `begin` and `start` are refused in that mode.
  With `args` in simple mode, VegaLoad puts the values into the text as
  quoted values (a value is never read as SQL), so several statements and
  `args` work together:
  `begin; update t set a = ? where id = ?; select a from t where id = ?; commit`.
  The result is the last statement that returned rows. Each `?` must have a
  value, and each value must be used. A text of several statements reports
  `rowsAffected` as 0: that count is not available then. A single insert or
  update does report `rowsAffected`, and a single insert reports `lastInsertId`.
- Read-only is the default. An `insert`, `update`, `delete` or DDL statement
  fails, and the error says how to allow it. `allow_writes=true` lets the SQL
  write. This is a safety net, not a lock: the SQL can still ask for a
  read-write transaction itself (`START TRANSACTION READ WRITE`).
  `set session transaction read write; insert ...` in one text works too.
  The next call is blocked, because SET discards the connection. Use a
  read-only database role when you need a real lock.
- An iteration passes when the SQL ran without a server error and the result
  has at least `min_rows` rows. With `expect`, some value in the result must
  also contain the text (only the first `max_rows` rows are checked). A
  server error fails the iteration, and its message, error number and
  SQLSTATE are in the report.
- If a statement fails, the connection is closed and replaced, never reused.
  A timeout does the same. `LOAD DATA LOCAL INFILE` stays off.
- The host allowlist and caps apply as for HTTP targets. Load tests change
  data and use real server resources, so run them against a test database.

### Test a Redis or Valkey server

The `redis` driver runs one command for each iteration, read from `-body`,
or several commands, one per line. Two or more lines are a pipeline. They
are not atomic. `-opt transaction=true` runs them inside `MULTI`/`EXEC`,
even when there is only one. It uses a pure Go client, so there is nothing
to install. It is **read-only by default**. Redis has no session read-only
switch, so VegaLoad checks every command before it sends anything. If one
command in a pipeline is refused, nothing is sent. Add
`-opt allow_writes=true` to allow writes. Admin commands such as `FLUSHALL`
also need `-opt allow_admin=true`, and `allow_admin` without `allow_writes`
is an error. A read-only user on the server is still the real lock.

The target is `redis://host[:port][/database]` or `rediss://` for TLS, with
port 6379 by default. `-protocol` stays `redis`. The URL takes no query
string, and a password in the URL is refused. It is tested with Redis 6 and
7 and with Valkey 7 and 8. KeyDB, Dragonfly and Garnet often work too.

```
# One read, 20 users, for 30 seconds. The password is in $REDIS_PASSWORD.
./vegaload run -target redis://127.0.0.1:6379 -protocol redis \
  -body 'GET user:42' \
  -opt password_env=REDIS_PASSWORD -opt pool=20 \
  -vus 20 -duration 30s

# A placeholder is one whole argument, even when the value has spaces.
./vegaload run -target redis://127.0.0.1:6379 -protocol redis \
  -body 'GET ?' -opt 'args=["user:42"]'

# A pipeline that writes. Both lines need allow_writes.
./vegaload run -target redis://127.0.0.1:6379 -protocol redis \
  -body $'INCR hits:42\nEXPIRE hits:42 60' \
  -opt allow_writes=true
```

The options are `username`, `password_env`, `database`, `tls`
(`false`, `true`, `skip-verify`), `pool`, `protocol` (`2` or `3`),
`allow_writes`, `allow_admin`, `transaction`, `args`, `min_rows`, `expect`
and `max_rows`. `ca_file`, `cert_file`, `key_file` and `tls_server_name`
are in [TLS with your own CA](#tls-with-your-own-ca).

- The connections are kept in a pool that all users share. `pool` is the
  most connections to open (default 10). Waiting for a free connection
  counts as part of the measured time.
- Put the password in an environment variable and pass its name with
  `-opt password_env=NAME`. A password does not need a user: the default
  user is fine. An ACL user can be `username` or the user in the URL.
- `database` is a number from 0 to 255. It can also be the path of the URL,
  as `redis://host:6379/2`. Give it in one place.
- `tls=false` is the default for `redis://`. `rediss://` means TLS.
  `true` checks the certificate and the host name. With `-insecure`, `true`
  does not check the certificate. `skip-verify` uses TLS and does not check
  the certificate. `tls=false` with `rediss://` is an error. A connection
  reset on `redis://` may mean the port wants `rediss://`, and a failed TLS
  handshake on `rediss://` may mean the port is plain.
- `protocol=2` (the default) speaks RESP2. `protocol=3` speaks RESP3.
- A command is written the way redis-cli writes it. Spaces and tabs split
  arguments. `"double quotes"` and `'single quotes'` keep spaces. Inside
  double quotes, `\n`, `\r`, `\t`, `\b`, `\a`, `\\`, `\"` and `\xHH` are
  escapes. Inside single quotes, only `\'` is an escape. A line that is
  blank or starts with `#` is skipped. A quoted string cannot cross a line.
- An argument that is exactly `?`, and is not quoted, is replaced by the
  next value from `args`. The value is one argument. It is never pasted
  into the command text, so a value that contains spaces, quotes or
  newlines cannot change the command. `"?"` is a literal question mark.
  The command name cannot be a `?`, and neither can a subcommand such as
  the word after `CONFIG`. Every `?` needs a value, and every value must
  be used. A boolean or null is refused: pass a string or a number.
- One line is one round trip. Two or more lines are a pipeline. A pipeline
  is limited to 10000 commands. `transaction=true` wraps them in
  `MULTI`/`EXEC`.
- These commands are always allowed: `GET`, `MGET`, `STRLEN`, `GETRANGE`,
  `EXISTS`, `TYPE`, `TTL`, `PTTL`, `EXPIRETIME`, `PEXPIRETIME`, `RANDOMKEY`,
  `DBSIZE`, `SCAN`, `KEYS`, `DUMP`, `LCS`, `GETBIT`, `BITCOUNT`, `BITPOS`,
  `BITFIELD_RO`, `SORT_RO`, `HGET`, `HMGET`, `HGETALL`, `HEXISTS`, `HLEN`,
  `HKEYS`, `HVALS`, `HSTRLEN`, `HRANDFIELD`, `HSCAN`, `LINDEX`, `LLEN`,
  `LRANGE`, `LPOS`, `SISMEMBER`, `SMISMEMBER`, `SCARD`, `SMEMBERS`,
  `SRANDMEMBER`, `SSCAN`, `SINTER`, `SUNION`, `SDIFF`, `SINTERCARD`,
  `ZSCORE`, `ZMSCORE`, `ZCARD`, `ZCOUNT`, `ZLEXCOUNT`, `ZRANGE`,
  `ZRANGEBYSCORE`, `ZRANGEBYLEX`, `ZREVRANGE`, `ZREVRANGEBYSCORE`,
  `ZREVRANGEBYLEX`, `ZRANK`, `ZREVRANK`, `ZSCAN`, `ZRANDMEMBER`, `ZDIFF`,
  `ZINTER`, `ZUNION`, `ZINTERCARD`, `GEOPOS`, `GEODIST`, `GEOHASH`,
  `GEOSEARCH`, `GEORADIUS_RO`, `GEORADIUSBYMEMBER_RO`, `PFCOUNT`, `XLEN`,
  `XRANGE`, `XREVRANGE`, `XREAD`, `EVAL_RO`, `EVALSHA_RO`, `FCALL_RO`,
  `PING`, `ECHO`, `TIME`, `INFO`, `ROLE`, `LOLWUT`. These subcommands are
  reads too: `OBJECT ENCODING|FREQ|IDLETIME|REFCOUNT`, `MEMORY USAGE`,
  `COMMAND` with no subcommand, `COMMAND COUNT|INFO|DOCS|LIST|GETKEYS`, `SLOWLOG GET|LEN`,
  `PUBSUB CHANNELS|NUMSUB|NUMPAT|SHARDCHANNELS|SHARDNUMSUB`,
  `XINFO STREAM|GROUPS|CONSUMERS`, `ACL WHOAMI`.
- Anything else is a write and needs `allow_writes=true`. That includes
  `SET`, `DEL`, `EXPIRE`, `INCR`, `GETEX`, `GETDEL`, `TOUCH`, `PUBLISH`,
  `XADD`, `XREADGROUP`, `XACK`, `EVAL`, `EVALSHA`, `FCALL`, `WAIT` and
  blocking commands such as `BLPOP`. A command this list does not name is
  a write as well.
- These need `allow_writes` and `allow_admin`: `FLUSHALL`, `FLUSHDB`,
  `SWAPDB`, `SHUTDOWN`, `DEBUG`, `SAVE`, `BGSAVE`, `BGREWRITEAOF`,
  `REPLICAOF`, `SLAVEOF`, `FAILOVER`, `CLUSTER`, `MIGRATE`, `MODULE`,
  `ACL` (every subcommand except `WHOAMI`), `CONFIG GET|SET|REWRITE|RESETSTAT`,
  `SCRIPT FLUSH|KILL`, `FUNCTION FLUSH|DELETE|RESTORE|KILL`.
- These are refused even with both flags, because they change the
  connection or they are not available: `SELECT` (use `database`),
  `AUTH` (use `password_env`), `HELLO` (use `protocol`), `MULTI`, `EXEC`
  and `DISCARD` (use `transaction=true`), `WATCH`, `UNWATCH`, `SUBSCRIBE`
  and the other subscribe commands, `MONITOR`, `QUIT`, `CLIENT`, `RESET`,
  `READONLY`, `READWRITE`, `SYNC`, `PSYNC`, `REPLCONF`.
- The reply of a script has `value` (the last command), `values` (one entry
  per command, in order) and `rowCount` (how many elements the last reply
  has). A missing key is a successful `null`, and its `rowCount` is 0.
  `min_rows` counts every element. `expect` looks only at the elements a
  script keeps, which is `max_rows` of them (default 1000). A server error
  keeps its code word, such as `WRONGTYPE` or `NOPERM`. In a pipeline the
  error names the command by its first word only.
- One endpoint only. There is no Cluster and no Sentinel. A `MOVED` or
  `ASK` reply is a failed call. `SUBSCRIBE` is not available yet.
  `WATCH` is not available: use a Lua script with `allow_writes`, or a
  transaction. A whole reply is read into memory, so `KEYS *` or a huge
  `LRANGE` can use a lot of it. `SCAN` is the safe way to walk keys.
  Binary values are not exact in a script: a byte that is not valid text
  is replaced. A blocking command such as `BLPOP` needs `allow_writes`,
  and the call timeout has to be longer than the block time.
- The host allowlist and caps apply as for HTTP targets.

### Test a RabbitMQ server

The `rabbitmq` driver speaks AMQP 0-9-1. It publishes and consumes with
exchanges, queues, routing keys, acknowledgements and prefetch. A publish
with confirms reports how long the broker took to confirm. A roundtrip
reports how long the message took to come back, and that time includes
declaring the temporary queue. It uses a pure Go client, so there is
nothing to install. It is tested with RabbitMQ 3.13 and 4.x. LavinMQ and
similar brokers may work. Only RabbitMQ is tested.

The target is `amqp://host[:port][/vhost]` or `amqps://` for TLS. The
default ports are 5672 and 5671. `-protocol` stays `rabbitmq`. There is no
`rabbitmq://` scheme. The URL takes no query string, and a password in the
URL is refused. The path is the vhost: empty or `/` means `/`, `/orders`
means `orders`, and `/%2F` means a vhost whose name is `/`.

```
# Publish one message and wait for the broker to confirm it.
./vegaload run -target amqp://127.0.0.1:5672 -protocol rabbitmq \
  -opt mode=publish -opt exchange=amq.topic -opt routing_key=vegaload.test \
  -body 'hello' \
  -opt password_env=RABBITMQ_PASSWORD \
  -vus 10 -duration 30s

# Send a message and read that same message back. No queue to set up.
./vegaload run -target amqp://127.0.0.1:5672 -protocol rabbitmq \
  -opt mode=roundtrip -opt exchange=amq.topic -opt routing_key=vegaload.test \
  -body 'hello'
```

The job options are `mode` (`publish`, `consume`, `roundtrip`, `admin`),
`exchange`, `routing_key`, `queue`, `bind_key`, `count`, `confirm`,
`mandatory`, `persistent`, `content_type`, `priority`, `expiration`,
`headers`, `ack`, `prefetch`, `expect`, `action`, `durable`,
`auto_delete`, `queue_type` and `exchange_type`.

The connection options are `username`, `password_env`, `vhost`, `tls`
(`false`, `true`, `skip-verify`), `connection` (`shared` or `per_call`),
`channels`, `heartbeat`, `connection_name`, `allow_writes` and
`allow_admin`. `ca_file`, `cert_file`, `key_file` and `tls_server_name`
are in [TLS with your own CA](#tls-with-your-own-ca).

- Publishing is always allowed. `consume` with `ack=requeue` (the default)
  is always allowed, and it puts the messages back. That is a peek: the
  broker sets the redelivered flag, the order can change, and a quorum
  queue counts the delivery. `ack=ack` removes the messages and needs
  `allow_writes=true`. A roundtrip is always allowed, because it uses only
  a queue it created. `queue_info` is always allowed. `queue_declare`,
  `exchange_declare` and `queue_lifecycle` need `allow_writes=true`.
  `queue_delete`, `exchange_delete` and `queue_purge` need both
  `allow_writes=true` and `allow_admin=true`. A RabbitMQ user with limited
  permissions is the real lock.
- One connection is shared by every user (`connection=shared`, the
  default). `channels` is how many calls may use it at once (default 10,
  from 1 to 1000). Each call uses one channel and does not take a second
  while it holds that one. Publish keeps a healthy confirm-mode channel
  and uses it again. Consume, roundtrip and admin open a channel and
  close it. `connection=per_call` dials for that call and closes it after.
  A dead connection is dialled again by the next call. A call never
  retries itself.
- Put the password in an environment variable and pass its name with
  `-opt password_env=NAME`. The default user is `guest` with password
  `guest` when you set neither. Any other username needs `password_env`.
  The user can also be the user in the URL. Give it in one place.
  RabbitMQ waits about 3 seconds before it refuses a login, so a call
  timeout shorter than that reports `timed out` instead of `refused the login`.
- RabbitMQ 4.3 and newer refuse a queue that is not durable and not exclusive, unless the server sets `deprecated_features.permit.transient_nonexcl_queues = true`. This affects `queue_declare` and `queue_lifecycle` with `durable=false`. If you see a refusal when a call declares a queue, set that option on the server, or use a durable queue. Older versions are not affected.
- `vhost` defaults to `/`. It can also be the path of the URL. Give it in
  one place.
- `tls=false` is the default for `amqp://`. `amqps://` means TLS. `true`
  checks the certificate and the host name. With `-insecure`, `true` does
  not check the certificate. `skip-verify` uses TLS and does not check the
  certificate. `tls=false` with `amqps://` is an error. TLS is 1.2 or
  newer.
- `heartbeat` defaults to 10s. The range is 1s to 5m, or `0`. `0` asks the
  broker to turn heartbeats off. This client library still accepts the
  broker's own interval when the broker proposes one, which RabbitMQ does
  (about 60s), so heartbeats stay on against a real broker.
- `connection_name` defaults to `vegaload`. The broker shows it on the
  connection.
- `{id}` in the body, routing key, bind key or queue name is one value for
  the whole call. `{n}` is 1, 2, and so on, once per message. In a queue
  name or bind key, `{n}` is 1. Header values are not changed. Every
  message id is `<id>-<n>`.
- `count` defaults to 1, from 1 to 10000. A publish of more than one
  message sends them together, and the call time is the whole batch.
  `confirm=true` (the default) waits until the broker has confirmed every
  message. `confirm=false` returns when the last write is done.
  `mandatory` defaults to true when confirms are on, and false when they
  are off. A message that no queue receives fails the call. The error
  names the exchange and the routing key. `mandatory=true` needs
  `confirm=true`. A roundtrip always uses `mandatory=true`.
- `persistent=true` asks the broker to write the message to disk
  (`delivery mode` 2). The default is 1. `expiration` is how long the
  message may live, as a duration such as `5s`, sent as milliseconds.
  `priority` is 1 to 255. `headers` is a JSON object of string, number and
  boolean values.
- `consume` needs `queue`. It checks the queue with a passive declare on
  its own short-lived channel first, so a missing queue is `NOT_FOUND`
  and the connection stays usable. That check is one extra round trip.
  It then reads `count` messages. Fewer than `count` fails when the call
  times out. `expect` must match every body. `prefetch` defaults to
  `count`, and at most 1000. It must be at least `count`, or the broker
  will not deliver the rest before the final acknowledgement and the call
  waits until it times out. `0` is refused. `ack=requeue` puts every
  message back. `ack=ack` removes them, and only when every message was
  read and every `expect` passed. A timeout or a failed check puts nothing
  back by hand: closing the channel requeues them.
- `roundtrip` declares a temporary exclusive queue, binds it when the
  exchange is named, publishes, and waits until each of this call's
  messages comes back. It matches them by message id and ignores any
  other message. The default exchange needs no binding: the routing key
  is the temporary queue's name, and `routing_key` is refused. A named
  exchange must already exist (`amq.topic`, `amq.direct`, `amq.fanout`,
  or one you declared). `bind_key` defaults to `routing_key`. The
  temporary queue is deleted when the call ends, including when it fails.
- `admin` runs one action. `queue_info` reports
  `queue=NAME messages=N consumers=N`. `queue_declare` uses `durable`
  (default true), `auto_delete` (default false) and `queue_type`
  (`classic`, `quorum`, `stream`, or unset). Declaring `stream` is
  allowed. Consuming from a stream queue is not tested.
  `exchange_declare` uses `exchange_type` (`direct` by default, or
  `fanout` or `topic`). `headers` is refused. A name that starts with
  `amq.` is the broker's. `queue_lifecycle` needs `{id}` in the queue
  name, so it never deletes a queue that was already there. It declares
  the queue and deletes it.
- The body may be empty. The most it may be is 16777216 bytes.
- A call that takes too long says `timed out after <duration>`. If the
  broker has blocked the connection, the error says so and includes the
  broker's reason. A refused login names the user and never the password.
- One endpoint only. There is no AMQP 1.0 and no RabbitMQ Streams
  (port 5552). There is no management HTTP API, no shovel, no federation,
  no `basic.get`, and no dead-letter or delayed-message setup. An
  unroutable message fails the call unless you set `mandatory=false`.
- The host allowlist and caps apply as for HTTP targets.

### Test an FTP server

```
FTP_PASSWORD=secret ./vegaload run -vus 4 -duration 10s -protocol ftp \
  -target ftp://localhost -opt mode=roundtrip -opt path=/upload/vl-{id}.bin \
  -opt size=1MiB -opt allow_writes=true -opt username=vegaload \
  -opt password_env=FTP_PASSWORD
```

`-target` is `ftp://host` (port 21, or 990 with `-opt tls=implicit`) or `ftps://host` (implicit TLS, port 990). A port in the URL always wins. `vegaload doctor` takes no `-opt`, so it reads only the URL: it checks port 21 for `ftp://host`. To check port 990, give it `ftps://host` or `ftp://host:990`.
Put the password in an environment variable. Do not put it in the URL.
With no username and no `password_env`, the client logs in as `anonymous`
with the password `vegaload@`. A username other than `anonymous` needs
`password_env`. `tls=explicit` on `ftp://` is AUTH TLS. `tls=none` is not
allowed with `ftps://`. `-insecure` skips certificate checks for a test
server.

`-opt` keys:

| Key | Default | Meaning |
| --- | --- | --- |
| `mode` | `download` | `connect`, `download`, `upload`, `list`, `stat`, `delete`, `roundtrip` |
| `path` | | The file or directory. `{id}` is replaced in the path and in a body. |
| `size` | | Upload this many bytes (`1KiB`, `1MiB`, up to 4GiB) instead of a body. `size=0` is an empty file. |
| `fill` | `random` | `random`, `zero` or `text`, used with `size`. |
| `expect_size` | | Download must be exactly this many bytes. |
| `expect_sha256` | | Download must hash to this SHA-256 (64 hex characters). |
| `expect` | | Text the download must contain, searched in the first 1MiB, or a name the listing must contain. |
| `limit` | `1000` | How many listing entries the reply keeps (1 to 100000). |
| `hidden` | false | For `list` only: send `LIST -a`. MLSD already returns names that start with `.`. |
| `username` | `anonymous` | Login name. |
| `password_env` | | Environment variable that holds the password. |
| `tls` | from the URL | `none`, `explicit` or `implicit`. With `implicit` and no port in the URL, the port is 990. |
| `tls_verify` | true | Check the server certificate. `-insecure` turns this off. |
| `tls_max` | `1.2` | Highest TLS version, `1.2` or `1.3`. It is `1.2` because vsftpd 3.0.5 fails large uploads over TLS 1.3 (`426 Failure reading network stream`). Use `1.3` for a server that needs it. |
| `ca_file`, `cert_file`, `key_file`, `tls_server_name` | | See [TLS with your own CA](#tls-with-your-own-ca). |
| `sessions` | `10` | How many control connections this run may hold. Match it to `-vus`. Extra users wait. |
| `connection` | `shared` | `per_call` dials a new session and drops it. It still takes one of the `sessions` slots, so the number in flight stays bounded. |
| `data_host` | `control` | `control` dials the data connection to the host you named. `announced` uses the PASV address, which must be an IP. |
| `epsv` | `auto` | `off` uses PASV only. |
| `allow_writes` | false | Required for `upload`, `roundtrip` and `delete`. |
| `allow_admin` | false | Also required for `delete`, and for an `upload` whose path has no `{id}`. Needs `allow_writes` as well. |

- Transfers are passive and binary. There is no active mode, no ASCII mode,
  no resume and no recursion. One server per run.
- `connect` logs in and does nothing else. `download` reads one file.
  `upload` writes one file. `list` lists one directory. `stat` asks for
  the size. `delete` removes one file. `roundtrip` uploads, downloads,
  checks the bytes and deletes that file. It needs `{id}` in the path, so
  it never removes a file that was already there.
- `sessions` is how many control connections the run may hold at once.
  Set it to the same number as `-vus`, or extra users wait for a free
  session. A session that the server closes is not reused. The next call
  dials again. There is no hidden retry.
- `{id}` in a path or a body becomes a new value on every call. It is not
  written into the bytes that `size` generates.
- An upload without `size` and without a body is an error. A failed upload
  can leave a partial file. `roundtrip` still tries to delete its file. If
  that delete fails, the call can still pass and the text names the file
  that is left.
  A call that the end of the run cuts off can also leave its file, at most
  one per user. Use a scratch directory.
- The account is the real lock. `allow_writes` and `allow_admin` only stop
  VegaLoad from sending the command. Give the account a scratch directory.
- A listing skips lines the client cannot parse. `limit` trims what the
  reply returns. The client still reads the whole listing first, so a huge
  directory uses memory for every name. Many servers expand a wildcard in
  a list path. `hidden` changes `LIST` only.
- `data_host=control` ignores the address in the PASV reply and dials the
  host from `-target`. Use that when the server is behind NAT and
  announces an address the client cannot reach. `data_host=announced`
  dials the announced IP. A firewall must allow the passive port range.
- The timeout covers the whole call, including the transfer. A call that
  takes too long says `timed out after <duration>`. Throughput in the
  report is the bytes of the call divided by the time the call took.
- A script's `ftp` reply has `entries` (each `name`, `type`, `size` and
  `time`), `size`, `total`, `timing` (`connectMs`, `loginMs`,
  `transferMs`, `uploadMs`, `downloadMs`, `deleteMs`) and `text`. `time`
  is UTC, such as `2020-01-02T15:04:05Z`, or `""` when the server gave
  none. Give the password as `password: env.FTP_PASSWORD`.
- The host allowlist and caps apply as for HTTP targets.

### Test an SFTP server

```
SFTP_PASSWORD=secret ./vegaload run -vus 4 -duration 10s -protocol sftp \
  -target sftp://localhost -opt mode=roundtrip -opt path=upload/vl-{id}.bin \
  -opt size=1MiB -opt allow_writes=true -opt username=vegaload \
  -opt password_env=SFTP_PASSWORD -opt host_key=SHA256:your-fingerprint
```

`-target` is `sftp://host` (port 22). `ssh://` is refused. A port in the URL always wins. Do not put a password in the URL, and do not put a query string or a path there. Put the remote path in `-opt path`. The path may be relative. A username is required. Set it in the URL or with `-opt username`. When both are set they must be the same. There is no anonymous login.

Set `password_env` or `key_file`, or both. With both, the key is offered first and then the password. `key_file` is an OpenSSH or PEM private key (RSA, ECDSA or Ed25519). It is read once. Protect that file (mode 600). `key_passphrase_env` is the passphrase for an encrypted key, and it needs `key_file`. There is no agent and no keyboard-interactive login.

The host key is checked by SHA256 fingerprint. `host_key` is one fingerprint, or several separated by commas, each `SHA256:` and 43 base64 characters. Without it, the client refuses the key and the error shows the type and the fingerprint. `-insecure` skips that check for a test server. `host_key` together with `-insecure` is an error. A fingerprint that does not match does not suggest `-insecure`. A server can have more than one key type. The client offers Ed25519 first, then ECDSA, then RSA, and the server answers with the first one it has, as OpenSSH does. If the error shows a type you did not pin, list the fingerprint of every host key (`ssh-keyscan host` shows them).

`-opt` keys:

| Key | Default | Meaning |
| --- | --- | --- |
| `mode` | `download` | `connect`, `download`, `upload`, `list`, `stat`, `delete`, `roundtrip` |
| `path` | | The file or directory. `{id}` is replaced in the path and in a body. A list path may start with `-`. |
| `size` | | Upload this many bytes (`1KiB`, `1MiB`, up to 4GiB) instead of a body. `size=0` is an empty file. |
| `fill` | `random` | `random`, `zero` or `text`, used with `size`. |
| `expect_size` | | Download must be exactly this many bytes. |
| `expect_sha256` | | Download must hash to this SHA-256 (64 hex characters). |
| `expect` | | Text the download must contain, searched in the first 1MiB, or a name the listing must contain. |
| `limit` | `1000` | How many listing entries the reply keeps (1 to 100000). |
| `hidden` | false | Keep names that start with `.`. The server returns them, and the client drops them unless this is true. |
| `username` | | Login name. Required when the URL has no user. |
| `password_env` | | Environment variable that holds the password. |
| `key_file` | | Private key file. |
| `key_passphrase_env` | | Environment variable that holds the key passphrase. Needs `key_file`. |
| `host_key` | | SHA256 fingerprints of host keys that are trusted. |
| `connections` | `1` | How many SSH connections this run may hold (1 to 256). |
| `connection` | `shared` | `per_call` dials a new connection and drops it. |
| `allow_writes` | false | Required for `upload`, `roundtrip` and `delete`. |
| `allow_admin` | false | Also required for `delete`, and for an `upload` whose path has no `{id}`. Needs `allow_writes` as well. |
| `concurrent_writes` | false | Send several writes at once. On OpenSSH this is about 3 times faster. Turn it on after a test against the target server. Some servers handle out-of-order writes badly. |

`ca_file`, `cert_file`, `tls_server_name` and the other TLS options are unknown options here. SFTP is not FTP with TLS.

- `connect` logs in and asks for the working directory. `download` reads one file. A directory is an error. `upload` writes one file. `list` lists one directory. The default path is `.`. `stat` asks for the size, time and type. A directory can be stated. `delete` removes one file, and refuses a directory. `roundtrip` uploads, downloads, checks the bytes and deletes that file. It needs `{id}` in the path, so it never removes a file that was already there. It uses one connection for all three steps.
- `{id}` in a path or a body becomes a new value on every call. It is not written into the bytes that `size` generates.
- `connect`, `download`, `list` and `stat` are always allowed. `upload` with `{id}` needs `allow_writes`. `upload` without `{id}` needs `allow_writes` and `allow_admin`. `roundtrip` needs `allow_writes` and `{id}`. `delete` needs both flags. The check happens before any network call.
- The account is the real lock. `allow_writes` and `allow_admin` only stop VegaLoad from sending the command. Give the account a chroot, a read-only directory, or write access only to a scratch directory.
- One SSH connection carries many calls. A timeout closes that connection, so the other calls on it fail too. `connections` greater than 1 limits how many calls share one connection. The call timeout should be longer than the slowest transfer. An SSH connection uses one CPU core for encryption, so more connections can raise throughput.
- `loginMs` is the whole SSH handshake, the login and the SFTP start. It is not split. A reused connection reports `connectMs` and `loginMs` as 0.
- A listing does not report bytes received. Names that start with `.` are dropped unless `hidden=true`. The reply is sorted by name. `total` counts after that filter.
- A failed upload can leave a partial file. `concurrent_writes` does not change that. `roundtrip` still checks the bytes and tries to delete its file, for up to one second. If that delete fails, the call can still pass and the text names the file that is left. A call that the end of the run cuts off can also leave its file, at most one per user. Use a scratch directory.
- The timeout covers the whole call, including the dial and the transfer. A call that takes too long says `timed out after <duration>`. Throughput in the report is `bytesReceived` or `bytesSent` divided by the time the call took.
- Servers limit how many logins may start at once (MaxStartups) and how many connections one user may hold. A large `connections` value can be refused.
- There is no agent, no keyboard-interactive login, no certificates, no `known_hosts` file, no SCP, no port forwarding and no remote command. A very old key exchange such as `diffie-hellman-group1-sha1` will not connect. This build still accepts an `ssh-rsa` host key.
- A script's `sftp` reply has the same fields as `ftp`: `entries` (each `name`, `type`, `size` and `time`), `size`, `total`, `timing` (`connectMs`, `loginMs`, `transferMs`, `uploadMs`, `downloadMs`, `deleteMs`) and `text`. `time` is UTC. `type` is `file`, `dir`, `link` or `other`. Give the password as `password: env.SFTP_PASSWORD` and a key passphrase as `key_passphrase: env.SFTP_PP`. `insecure: true` skips the host key check.
- The host allowlist and caps apply as for HTTP targets.

### TLS with your own CA

These four options are the same for Redis, RabbitMQ, FTP, MySQL, PostgreSQL, HTTPS (`http1` and `http2`), WebSocket (`wss`), gRPC (`grpcs`), MQTT (`mqtts`), Kafka (`kafkas`) and TCP with `tls=true`. Pass them with `-opt`, or in a scenario options object. They are not separate flags. Plain `http`, `ws`, `grpc`, `mqtt`, `kafka` and UDP reject them, because TLS is off.

| Key | Meaning |
| --- | --- |
| `ca_file` | A PEM file with one or more CA certificates. These are the only CAs that are trusted. The system roots are not used. To trust the system roots as well, put them in this file too. |
| `cert_file` | A PEM client certificate. Put intermediates after it. |
| `key_file` | The PEM private key for `cert_file`. |
| `tls_server_name` | The name to send as SNI and to check on the certificate. Use it when you connect by IP, or by a name that is not on the certificate. |

`cert_file` and `key_file` go together. One without the other is an error. With both, the client certificate is sent when the server asks for it.

`ca_file` cannot be combined with `-insecure`, `tls=skip-verify`, or `tls_verify=false`. Those modes do not check the certificate. `cert_file` and `key_file` are allowed with them. PostgreSQL `sslmode=prefer` and `sslmode=require` also skip the check, so `ca_file` with either of them is an error: it needs `sslmode=verify-full`.

If TLS is off, any of the four is an error. The files are read when the client is built, not on every call.

An encrypted private key is refused. PKCS#12 and JKS are not read. CRLs and OCSP are not checked. A certificate is not pinned by fingerprint. FTP still defaults to TLS 1.2 (`tls_max`).

```
# A private CA, connecting by IP. The certificate is for redis.internal.example.
./vegaload run -target rediss://10.0.0.5:6379 -protocol redis \
  -body PING \
  -opt ca_file=./certs/ca.pem \
  -opt tls_server_name=redis.internal.example

# Mutual TLS. The server asks for the client certificate.
./vegaload run -target amqps://10.0.0.8:5671 -protocol rabbitmq \
  -opt mode=publish -opt mandatory=false \
  -body hello \
  -opt ca_file=./certs/ca.pem \
  -opt cert_file=./certs/client.pem \
  -opt key_file=./certs/client.key \
  -opt tls_server_name=rabbit.internal.example
```

A scenario passes the same keys, for example `ca_file: "certs/ca.pem"`.

### 2. Or write a scenario file

```
./vegaload new my-scenario
```

scaffolds `my-scenario.vl.js` (JavaScript by default; `-python` for a
`.py` scenario shelling out to a local `python3`). A scenario's `http` and
`ws` globals make real HTTP and WebSocket calls, carrying a value from one
into the next — a script can create something over HTTP, then open a
WebSocket and read frames until it's done, the way
[`examples/scenarios/http-ws-chain.vl.js`](./examples/scenarios/http-ws-chain.vl.js)
does against the sample app (its Python twin,
[`http_ws_chain.py`](./examples/scenarios/http_ws_chain.py), does the same
thing):

```
./vegaload run -vus 5 -duration 10s examples/scenarios/http-ws-chain.vl.js
```

(flags before the scenario file — `vegaload`'s flag parser stops at the
first non-flag argument; run `vegaload run -h` for the full flag list.) A
host outside localhost needs `-allow-target` or `-yes` — the same FR-CLI-06
allowlist protocol-direct mode's `-target` uses, just enforced per call
since a script's own targets aren't known until it runs. A scenario with no
network calls at all is still useful for pure per-iteration logic against
VegaLoad's VU pool and executor shapes (fixed-VU, ramp, step,
constant-arrival-rate, breakpoint) —
[`examples/scenarios/smoke.vl.js`](./examples/scenarios/smoke.vl.js) is a
minimal one:

```
./vegaload run -vus 5 -duration 5s examples/scenarios/smoke.vl.js
```

To load test an actual HTTP target without writing a script at all, use
protocol-direct mode (step 1) instead — or generate a runbook of
protocol-direct commands from an OpenAPI spec:

```
./vegaload new -from-openapi examples/sample-app/openapi.json sample-app
```

writes two files. `sample-app.vl.js` is a runnable scenario that calls every
operation of the spec once per iteration, each as a named step (add `-python`
for a Python scenario; flags go before the name). It sends the example bodies
and required query parameters from the spec, reads a credential from `env`
(give it with `-secret-env`), and uses the id that a create returns in the calls
under it. A spec describes each endpoint on its own, so the order (creates,
reads, updates, deletes) is a guess: the file says so, and marks the ids and
other values it could not fill. Check it with `vegaload validate` and edit it to
fit your real flow. `sample-app.vegaload-plan.md` is a runbook with one
ready-to-run `vegaload run` command per endpoint, for loading one endpoint at a
time.

### What a scenario run counts

Each call a scenario makes is one request: an HTTP request, a query, a
publish. `total`, `failed`, the error rate, the latency and the time series
are those calls. An iteration is one run of the default function (or of
`iteration()` in Python). Iterations are counted on their own, under
`iterations` in the summary and the JSON: how many ran, how many failed, and
how long a whole iteration took. A scenario that makes no calls, such as
`smoke.vl.js`, has iterations and no requests.

An HTTP call fails on a status of 400 or higher, the same rule as
`-protocol http1`. The script still gets the answer, and the iteration goes
on. To accept another status for one call, list the statuses it expects:

```js
const r = http.get(base + "/widgets/999", { expectedStatuses: [404] });
```

```python
r = http.get(base + "/widgets/999", expected_statuses=[404])
```

The list replaces the default rule for that call, so `[200]` makes a 302 a
failure too. `-timeout` is the time limit for each call. An HTTP call can
set its own with `timeout`, and also takes `redirects` and `params`. See
[Request options](#request-options).

Each failed request has a reason: `timeout`, `status 503` (the status it
got), `connection refused`, `connection reset`, `dns`, `tls` or `error`. The
summary prints them as `failures:`, and the JSON has them as `failure_reasons`.
The JSON also groups them by kind in `errors`, each with the message of the
first failure of that kind (masked and without `-secret-env` values).

### Request options

Each `http` call takes options. These three change how one request is sent:

| Option | What it does |
| --- | --- |
| `timeout` | The limit for this request. It replaces `-timeout` for this call. In JavaScript, a number is milliseconds. In Python, a number is seconds. Both take a duration string such as `"500ms"` or `"5s"`. A request that runs out of time fails with the reason `timeout`. |
| `redirects` | How many redirects to follow. `0` does not follow: the script gets the 3xx answer. The default follows up to 10. More than the limit fails the call. |
| `params` | Query parameters to add to the URL, encoded for you. A list repeats the name. A query already in the URL is kept. |

```js
const res = http.get("http://127.0.0.1:8080/widgets", {
  params: { limit: 10, tag: ["a", "b"] }, // ?limit=10&tag=a&tag=b
  timeout: "2s",
  redirects: 0,
});
```

```python
res = http.get("http://127.0.0.1:8080/widgets",
               params={"limit": 10, "tag": ["a", "b"]}, timeout=2, redirects=0)
```

A value of the wrong type throws an error the script can catch, and no request is sent.

### Endpoint rows

The report has one row per endpoint: the method and a name, such as `GET /users/{id}`. Each row has its own calls, failures, error rate and latency. The terminal summary, the HTML report and the GitHub step summary show them under `endpoints`.

The name of a call is, in this order:

1. its `name` option, or the name `http.url` gives it,
2. else the name of the innermost `group()` it runs in (see [Groups](#groups)),
3. else the path of its URL, without the query or the fragment.

In a path, a part that is all digits, a UUID, or 16 or more hex digits becomes `{id}`. So `/users/1` to `/users/1000` are one row, `GET /users/{id}`. A short part such as `/v2/abc` stays as it is. Add `-no-url-grouping` to keep every path as written.

Name a call yourself when other parts of its URL change:

```js
http.get(`${base}/users/${user}/posts`, { name: "/users/{user}/posts" });
```

```python
http.get(f"{base}/users/{user}/posts", name="/users/{user}/posts")
```

`http.url` names the row after the URL as you wrote it. In JavaScript it is a tagged template. Each value in the path shows as `${}`:

```js
http.get(http.url`http://127.0.0.1:8080/users/${id}`); // row: GET /users/${}
```

Python has no tagged templates. `http.url` takes a template with `{}` placeholders, then the values. The row is the same as in JavaScript:

```python
http.get(http.url("http://127.0.0.1:8080/users/{}", user_id))  # row: GET /users/${}
```

`String()` of the value (Python: `str()`) is the URL. A `name` option wins over the `http.url` name.

A `-protocol http1` or `http2` run has one row: `-method` and the path of `-target`, with the same `{id}` rule.

A run keeps at most 500 rows. The calls to any more names are counted in one row, `Other`, so the totals stay right.

Gate on one row with a threshold. In a scenario the protocol is `http`. In a `-protocol` run it is `http1` or `http2`:

```bash
./vegaload run -threshold 'p95{protocol="http",op="GET /users/{id}"} < 300ms' scenario.vl.js
```

### Groups

A group is a step that also names the HTTP calls inside it. `group(name, fn)` runs `fn` and returns its value:

```js
const order = group("checkout", () => {
  http.post(base + "/cart", { body: cart });    // row: POST checkout
  return http.post(base + "/orders").json();    // row: POST checkout
});
```

In Python, `with group("checkout"):` names a block, and `group("checkout", fn)` runs a function and returns its value:

```python
with group("checkout"):
    http.post(base + "/cart", body=cart)
    order = http.post(base + "/orders").json()
```

Each HTTP call inside is reported as `METHOD checkout`, unless the call has its own `name` or uses `http.url`. When groups nest, the innermost one names the calls. Calls over other protocols keep their own names.

A group is timed like a step: it is in the steps table, and `-threshold 'p95{step="checkout"} < 500ms'` gates it. A group that throws (or raises) fails like a step. See [Endpoint rows](#endpoint-rows) and [Steps](#steps).

### Think time

`sleep(seconds)` waits, the way a person pauses between pages. `sleep(min, max)` waits a random time between the two. Seconds may have a fraction. Both JavaScript and Python have it:

```js
http.get(base + "/products");
sleep(2.5);
http.get(base + "/products/42");
sleep(1, 3);
```

```python
http.get(base + "/products")
sleep(2.5)
```

A sleep is not a call, so it is in no call's latency. It is part of the iteration's time, and of the step or group around it. A sleeping VU wakes as soon as the run ends. A negative time, or a `min` above `max`, is an error the script can catch.

### Cookies

Each VU has a cookie jar. A cookie a server sets is sent back on that VU's later calls. The jar is emptied at the start of each iteration, so each iteration is one user's session. `-no-cookies` turns the jar off. `setup()`, each iteration and `teardown()` each start with an empty jar, so a cookie that `setup()` receives is not sent in the iterations or in `teardown()`. Return what they need from `setup()`, as the token in the example below. A script can send a `Cookie` header itself. On that call the jar adds nothing to it, so the server never gets one cookie name twice. The jar still keeps the cookies the server sets, and the next call without its own `Cookie` header sends them.

### Setup and teardown

`setup()` runs once, before the load. What it returns is given to every iteration and to `teardown()`, which runs once after the load:

```js
export function setup() {
  const r = http.post(base + "/login", { body: JSON.stringify({ user: "load" }) });
  return { token: r.json().token };
}

export default function (data) {
  http.get(base + "/orders", { headers: { Authorization: "Bearer " + data.token } });
}

export function teardown(data) {
  http.post(base + "/logout", { headers: { Authorization: "Bearer " + data.token } });
}
```

```python
def setup():
    r = http.post(base + "/login", body='{"user": "load"}')
    return {"token": r.json()["token"]}

def iteration(data):
    http.get(base + "/orders", headers={"Authorization": "Bearer " + data["token"]})

def teardown(data):
    http.post(base + "/logout", headers={"Authorization": "Bearer " + data["token"]})
```

In Python, `def iteration():` without a parameter still works. The value setup returns must be one JSON can hold. Each VU gets its own copy.

- setup runs on a VU of its own. Its calls and teardown's are not part of the run's numbers.
- A setup that fails stops the run with exit code 1. A teardown that fails is a warning in the result.
- The run's clock, and the live view, start after setup finishes.
- teardown runs after the load ends, also when `-abort-on-breach` or Ctrl-C stopped it. A second Ctrl-C quits at once.
- Ctrl-C or SIGTERM does not throw the run away. The numbers recorded so far are written to `-out` and the HTML report, with `interrupted` set and a warning that says how much of the planned time ran. No threshold or baseline is judged, `-junit` and the job summary are not written, and the exit code is still 130 or 143.
- setup and teardown each have a minute, or `-timeout` if that is longer.
- `vegaload validate` runs setup, one iteration with its data, then teardown.

### Options in the file

A scenario can carry its own load shape, so one file holds the whole test:

```js
export const options = {
  executor: "ramp",
  stages: [{ target: 20, duration: "1m" }, { target: 0, duration: "10s" }],
  thresholds: ["p95 < 300ms", "error_rate < 1%"],
};
```

```python
options = {"vus": 10, "duration": "30s", "thresholds": ["p95 < 300ms"]}
```

The keys are `executor`, `vus`, `duration`, `stages`, `rate`, `maxVUs` (`max_vus` in Python), `startVUs`, `stepVUs`, `stepDuration`, `breakErrorRate`, `breakP95`, `timeout` and `thresholds`. Each one does what the run flag of the same name does. Durations are text, like `"30s"`. `stages` is a list of `{target, duration}`, or the `-stages` text. `thresholds` is a list of threshold expressions. A flag on the command line wins over the option. An unknown key is an error that lists the keys. The options are read from the script's top-level code, which must not make calls.

### Call other protocols from a scenario

The full list, with options and examples, is in [Supported protocols](#supported-protocols).

A JavaScript scenario can also use the `tcp`, `udp`, `mqtt`, `kafka`, `grpc`, `postgres`, `mysql`, `redis`, `rabbitmq`, `ftp` and `sftp` globals. Each
function is one call that does one job and returns what it read:

```js
export default function () {
  const r = tcp.send("tcp://localhost:6379", { body: "PING\r\n", until: "\r\n" });
  check(r, { "got PONG": (x) => x.ok && x.body === "+PONG\r\n" });

  mqtt.publish("mqtt://localhost", { topic: "sensors/1", body: "21.5", qos: 1 });
  const m = mqtt.subscribe("mqtt://localhost", { topic: "sensors/#", count: 2, timeout: "5s" });
  console.log(m.messages.map((x) => x.topic + "=" + x.body).join(", "));
}
```

- `tcp.send(url, options)` and `udp.send(url, options)`: the options are the
  same as the `-opt` keys in the TCP and UDP sections above (`until`, `read`,
  `expect`, `tls`, `reply`, and so on), plus `body`. The reply is `r.body`.
  A script's text is sent as written: backslash escapes are off unless you
  pass `escape: true`.
- `mqtt.publish`, `mqtt.subscribe` and `mqtt.roundtrip` take `topic`, `body`
  and the other MQTT `-opt` keys (not `mode`: the function sets it). The
  messages that were read are in `r.messages`, each with `topic` and `body`.
  Give a password as `password: env.MQTT_PASSWORD` and run with
  `-secret-env MQTT_PASSWORD`, so it is removed from every output.
- `kafka.produce`, `kafka.consume`, `kafka.roundtrip` and `kafka.admin` take
  the Kafka `-opt` keys (`topic`, `key`, `count`, `expect`, `from`, `action`,
  `sasl`, `username`, `acks`, and so on; not `mode`) plus `value` (the record
  value, `body` means the same). The records are in `r.records`, each with
  `topic`, `partition`, `offset`, `key` and `value`. For `produce`, the
  partition and offset say where the broker stored the record. An admin
  answer is in `r.text`. A Kafka client is made on the first call and kept
  for the rest of that virtual user's run, so `produce` does not connect again
  for every call. `consume` and `roundtrip` read with their own connection,
  as in the load-test mode. A SASL password is `password: env.NAME`.
  The safety allowlist checks the first broker you name, not the other
  brokers the cluster announces. The kept client stops at the longest timeout
  it was built with (the first call's `timeout`, and at least one minute), so a
  single Kafka call cannot run longer than that.
- `grpc.call(url, options)` makes one unary gRPC call. The options are
  `method` (required, such as `"/package.Service/Method"`), `body` (an object,
  or JSON text; leave it out for an empty message) and `headers` (an object,
  sent as gRPC metadata). The reply has `status` (the gRPC code, 0 when it
  worked), `statusName` (such as `"NotFound"`), `body` (the reply as JSON
  text) and `json` (the same, already parsed). The script needs no `.proto`
  file: the first call to a method asks the server for its message types
  (server reflection), and the answer is kept. A JSON body needs the server to
  offer reflection. Sent to a server without it, the call throws. Call such a
  server with `encoding: "base64"`: `body` and the reply are then the encoded
  message in base64. A server's error status is a reply with `ok` false, not
  an exception. Only unary methods work for now. `url` is `host:port`,
  `grpc://host:port` or `grpcs://host:port` for TLS. `grpcs://` takes the four options under "TLS with your own CA". One connection is made on
  the first call and kept for the rest of that virtual user's run.
- `postgres.query(url, options)` runs one SQL text, given as `body`, and takes
  the other PostgreSQL `-opt` keys (`username`, `database`, `sslmode`, `args`,
  `min_rows`, `expect`, `max_rows`, `query_mode`, `allow_writes`, `pool`). `args`
  is a list: `args: [42, "paid"]`. The reply has `rows` (a list of objects, one
  per row, keyed by column name, up to `max_rows`), `columns` (the names, in
  order), `rowCount` (all the rows, also those past `max_rows`),
  `rowsAffected` and `commandTag` (such as `"SELECT 2"`). Numbers, text,
  booleans and NULL (`null`) keep their type, and JSON columns are parsed.
  Times are text in UTC (RFC 3339), and `numeric`, `uuid` and byte columns are
  text, so no precision is lost. If two columns have the same name, the last
  one wins: give them different names with `as`. Give the password as
  `password: env.DB_PASSWORD` and run with `-secret-env DB_PASSWORD`. A pool
  with one connection is made on the first call and kept for the rest of that
  virtual user's run, so each call does not connect again. A server error
  (a bad SQL, a failed constraint) is a reply with `ok` false and the
  SQLSTATE code in `error`, not an exception. Scripts are read-only like the
  command line: a script that writes passes `allow_writes: true`.
- `mysql.query(url, options)` runs one SQL text, given as `body`, and takes
  the other MySQL `-opt` keys (`username`, `database`, `tls`, `args`,
  `min_rows`, `expect`, `max_rows`, `query_mode`, `allow_writes`, `pool`).
  Placeholders are `?`, and `args` is a list: `args: [42, "paid"]`. The reply
  has `rows`, `columns`, `rowCount` and `rowsAffected`, the same as
  PostgreSQL, plus `lastInsertId` for a single insert. It has no
  `commandTag`. A text of several statements reports `rowsAffected` as 0.
  Give the password as `password: env.DB_PASSWORD` and run with
  `-secret-env DB_PASSWORD`. A pool with one connection is made on the first
  call and kept for the rest of that virtual user's run. A server error is a
  reply with `ok` false, and the error number and SQLSTATE are in `error`.
  Scripts are read-only like the command line: a script that writes passes
  `allow_writes: true`. `url` may be `mysql://` or `mariadb://`.
- `redis.command(url, options)` runs one Redis command, given as `body`, or
  several, one per line. It takes the other Redis `-opt` keys (`username`,
  `database`, `tls`, `pool`, `protocol`, `allow_writes`, `allow_admin`,
  `transaction`, `args`, `min_rows`, `expect`, `max_rows`). `args` is a
  list: `args: ["user:42", "ann"]`. A `?` is one whole argument. The reply
  has `value` (the last command), `values` (one entry per command) and
  `rowCount`. In Python, `r.values` is that list (and `r["values"]` is the
  same). It has no `rows`, `columns`, `rowsAffected`, `commandTag` or
  `lastInsertId`. Give the password as `password: env.REDIS_PASSWORD` and
  run with `-secret-env REDIS_PASSWORD`. A client with one connection is
  made on the first call and kept for the rest of that virtual user's run.
  A server error, and a command the read-only check refuses, is a reply
  with `ok` false, not an exception. A script that writes passes
  `allow_writes: true` in the connection options. Admin commands also pass
  `allow_admin: true`. `url` may be `redis://` or `rediss://`.
- `rabbitmq.publish`, `rabbitmq.consume`, `rabbitmq.roundtrip` and
  `rabbitmq.admin` take the RabbitMQ `-opt` keys (not `mode`: the function
  sets it) plus `body`. The messages that were read are in `r.messages`,
  each with `exchange`, `routingKey`, `body`, `messageId` and
  `redelivered`. An admin answer is in `r.text`. Give the password as
  `password: env.RABBITMQ_PASSWORD` and run with
  `-secret-env RABBITMQ_PASSWORD`. A connection is made on the first call
  and kept for the rest of that virtual user's run. A server error, and a
  call the safety check refuses, is a reply with `ok` false, not an
  exception. A script that removes messages passes `allow_writes: true`.
  Admin actions that delete or purge also pass `allow_admin: true`. `url`
  may be `amqp://` or `amqps://`.
- `ftp.connect`, `ftp.download`, `ftp.upload`, `ftp.list`, `ftp.stat`,
  `ftp.delete` and `ftp.roundtrip` take the FTP `-opt` keys (not `mode`:
  the function sets it) plus `body`. The names that were read are in
  `r.entries`, each with `name`, `type`, `size` and `time`. `r.size` is
  the file size, `r.total` is how many names the listing had, `r.timing`
  is the parts of the call in milliseconds, and `r.text` is the short
  answer. Give the password as `password: env.FTP_PASSWORD` and run with
  `-secret-env FTP_PASSWORD`. A session pool is made on the first call and
  kept for the rest of that virtual user's run. A server error, and a call
  the safety check refuses, is a reply with `ok` false, not an exception.
  A script that writes passes `allow_writes: true` in the connection
  options. A delete, or an upload to a fixed path, also passes
  `allow_admin: true`. `url` may be `ftp://` or `ftps://`.
- `sftp.connect`, `sftp.download`, `sftp.upload`, `sftp.list`, `sftp.stat`,
  `sftp.delete` and `sftp.roundtrip` take the SFTP `-opt` keys (not `mode`:
  the function sets it) plus `body`. The reply fields are the same as
  `ftp`. Give the password as `password: env.SFTP_PASSWORD` and a key
  passphrase as `key_passphrase: env.SFTP_PP`. `password_env` and
  `key_passphrase_env` are refused. `key_file` is a path. One set of SSH
  connections is made on the first call and kept for the rest of that
  virtual user's run. A server error, and a call the safety check
  refuses, is a reply with `ok` false, not an exception. A script that
  writes passes `allow_writes: true` in the connection options. A delete,
  or an upload to a fixed path, also passes `allow_admin: true`. `url`
  is `sftp://`. `insecure: true` skips the host key check. TLS options
  are refused.
- Every function also accepts `insecure` (skip TLS checks; for SFTP this skips the host key check) and `timeout`
  (milliseconds, or text such as `"2s"`).
- Every call returns `{ok, error, bytesSent, bytesReceived, body, messages}`. Kafka calls also return `records` and `text`, gRPC calls return `status`, `statusName` and `json`, PostgreSQL calls return `rows`, `columns`, `rowCount`, `rowsAffected` and `commandTag`, MySQL calls return `rows`, `columns`, `rowCount`, `rowsAffected` and `lastInsertId`, Redis calls return `value`, `values` and `rowCount`, and RabbitMQ calls return `messages` (each `{exchange, routingKey, body, messageId, redelivered}`) and `text`, and FTP and SFTP calls return `entries` (each `{name, type, size, time}`), `size`, `total`, `timing` and `text`.
  A network failure does not throw: `ok` is false and `error` says why. A
  call that is set up wrongly (an unknown option, a missing topic) does throw.
- The safety allowlist is checked for the host of every call, like `http`.
- Each call opens its own connection and closes it, like the load-test mode.
  For `mqtt.subscribe`, the message must arrive during the call, so run it
  when something else publishes.

Python scenarios have the same globals, with the same options and the
same reply. The options are keyword arguments, the reply works as
`r.ok` and as `r["ok"]`, and a word that Python reserves gets a trailing
underscore (`from_="end"`):

```python
def iteration():
    r = tcp.send("tcp://localhost:6379", body="PING\r\n", until="\r\n")
    check(r, {"got PONG": lambda x: x.ok and x.body == "+PONG\r\n"})
    k = kafka.produce("kafka://localhost", topic="orders", key="k1", value="v")
    print(k.records[0].partition, k.records[0].offset)
    g = grpc.call("localhost:50051", method="/pkg.Greeter/SayHello", body={"name": "x"})
    check(g, {"greeted": lambda x: x.ok and x.json.message == "Hello x"})
```

`grpc.call` sends and reads JSON, which needs server reflection on the
server. Without it, the call throws. For such a server use
`encoding="base64"`, and send the encoded message in base64.

A call set up wrongly raises `VegaloadError`.

[`examples/scenarios/mqtt-tcp.vl.js`](./examples/scenarios/mqtt-tcp.vl.js)
(and its Python twin, [`mqtt_tcp.py`](./examples/scenarios/mqtt_tcp.py))
is a small example, and
[`examples/scenarios/kafka-orders.vl.js`](./examples/scenarios/kafka-orders.vl.js)
shows Kafka, and
[`examples/scenarios/mixed-protocols.vl.js`](./examples/scenarios/mixed-protocols.vl.js)
(Python: [`mixed_protocols.py`](./examples/scenarios/mixed_protocols.py)) mixes
HTTP, gRPC and WebSocket in one flow, and
[`examples/scenarios/postgres-orders.vl.js`](./examples/scenarios/postgres-orders.vl.js)
(Python: [`postgres_orders.py`](./examples/scenarios/postgres_orders.py))
writes and reads rows in PostgreSQL, and
[`examples/scenarios/mysql-orders.vl.js`](./examples/scenarios/mysql-orders.vl.js)
(Python: [`mysql_orders.py`](./examples/scenarios/mysql_orders.py))
reads and writes a MySQL row.
[`examples/scenarios/redis-cache.vl.js`](./examples/scenarios/redis-cache.vl.js)
(Python: [`redis_cache.py`](./examples/scenarios/redis_cache.py))
reads a cache key, fills it on a miss, and updates a counter.

### Start from a browser recording

Record a real session in your browser (the network tab can save it as a
HAR file), then turn it into a scenario:

```
./vegaload import har recording.har -o checkout.vl.js
./vegaload validate -secret-env VL_COOKIE checkout.vl.js
```

The importer makes a first draft, and you edit it. It keeps the real calls,
in the order they were recorded, one `http` call each, with a check on the
status the browser got. A call the browser got a status of 400 or higher for
lists it in `expectedStatuses`, so that answer is not counted as a failed
request. It leaves out images, fonts, style sheets and
scripts, requests to other sites (analytics, ads, CDNs), CORS preflight
requests, and requests that failed. "Other sites" means sites other than the
one of the first page you opened in the recording. Use `-include-static`,
`-include-third-party` or `-host` to change that, and `-max N` to stop after
N requests.

Each page of the recording is a `group()`, so the steps table has one row
per page. Each call gets a `name` with its path, and `{id}` for a part that
looks like an id, so its endpoint row is the same on every run, such as
`GET /api/products/{id}`. The waits between requests become `sleep()`
calls. `-think-time` says how:

- `recorded` (the default): the time from the end of one kept request to
  the start of the next. A request that was left out does not shorten it.
- `capped:5s`: as recorded, but at most 5 seconds.
- `fixed:1s`: 1 second before each request but the first.
- `none`: no sleeps.

A wait under 10 ms is not written. Sleep time is not in any call's latency.

```
./vegaload import har -think-time capped:5s recording.har -o checkout.vl.js
```

A multipart form is rebuilt from the fields in the recording, with its own
boundary and a `multipart()` helper in the file.

The importer keeps the secrets it can recognise out of the file as
`env.VL_NAME`. You pass each one by name with `-secret-env`. That covers a
password, an API key, a session id, and any header, query parameter or body
field whose name looks secret. A `Cookie` or `Authorization` header is a
secret when an earlier response on the same host did not set that cookie or
return that bearer token. A CSRF token or a view state is not a secret: the
notes below say when the scenario reads it from a response. A value with an
ordinary name stays as it was recorded, including a token in a path such as
`/reset/<token>`, a query parameter named `code`, or a field named `key`.
Read the file before you share it, and do not commit the HAR file. The
importer also drops headers a client sets by itself (`User-Agent`,
`Content-Length`, `Referer`, `Origin`, `Sec-*` and similar).

Some things are left for you, and the file marks them with `TODO` lines:

- A value that looks like it changes on every run (a UUID, a long number, a
  token), when the nearest earlier response on the same host does not hold
  it in a named place. When it does, the scenario reads it from that
  response: a JSON field, then a response header, then a `Set-Cookie`, then
  an input found by `name` or `id`. Two places of the same kind, including
  two JSON fields, stay in the file with a `TODO`, and an older response is
  not used. A password or an API key stays in the environment even if a
  response echoes it. A CSRF token or a view state is carried when the page
  returned it, and stays in the file with a `TODO` when it did not.
- A file in a multipart form whose content is not in the recording. It
  gets a placeholder value.

The cookie jar sends back the cookies a server set. A cookie an earlier
response set is also copied into the `Cookie` header, so the scenario works
with `-no-cookies` too. Any other cookie is a secret. In a script,
`Set-Cookie` is every cookie the response set, separated by newlines, so a
date in `Expires` stays intact.

The hosts in the file are real. A host that is not localhost needs
`-allow-target` on the run, and the file's first lines say which.

### Check a scenario before a real run

```
./vegaload validate examples/scenarios/crud-flow.vl.js
```

`validate` runs the scenario once, with one user and one iteration, and says
whether it works. It catches a script that will not load (a syntax error, a
missing file, no `iteration()` in Python) and an iteration that fails (a
wrong URL, a thrown error, a host that is not allowed). It makes real
network calls, under the same host rules as `run`, so a host that is not
localhost needs `-allow-target` or `-yes`. Any `check()` results are listed,
and a failed check does not make the scenario invalid. A scenario with
`setup` and `teardown` runs setup, the one iteration with what setup
returned, then teardown. Options the run would refuse make the scenario not
valid. Add `-output json` for a machine-readable result.

| Exit code | Meaning                          |
|-----------|----------------------------------|
| 0         | The scenario loaded and its iteration ran |
| 1         | The scenario is not valid        |
| 2         | Bad usage                        |

From an agent, the `validate_scenario` tool does the same and returns
`valid`, and for an invalid scenario the `stage` (`load`, `setup`,
`iteration` or `teardown`) and `error`.

### Feed a scenario data and settings

A scenario can read rows from a file and settings from the environment, so
each virtual user can act on different data.

```
API_KEY=demo-key ./vegaload run -vus 5 -duration 30s \
  -data users.csv -env REGION -secret-env API_KEY scenario.vl.js
```

- `-data FILE` is a CSV file (the first line names the columns) or a JSON
  file (an array of objects). The script reads it as `data.NAME`, where
  NAME is the file name without its extension: `users.csv` is `data.users`.
  Give another name with `-data name=path`. The flag can be repeated.
  `data.users.next()` takes the next row in file order, shared by all
  users, and starts again after the last row. `data.users.random()` takes
  any row. `data.users.length` is the number of rows. CSV values are
  strings. JSON values keep their types. In Python, use `len(data.users)`.
- `-env NAME` lets the script read the environment variable NAME as
  `env.NAME`. A script can only read the variables you name. It cannot see
  the rest of your environment. A variable that is not set is a usage error
  (exit 2), before any load is sent.
- `-secret-env NAME` is the same, and the value is a secret. It is taken out
  of the summary, the JSON output, the HTML report, the audit log and
  `console.log` output. Use it for tokens and passwords.

```js
const row = data.users.next();
http.post(url, { body: JSON.stringify({ user: row.name }),
                 headers: { Authorization: "Bearer " + env.API_TOKEN } });
```

```python
row = data.users.next()
http.post(url, body=json.dumps({"user": row["name"]}),
          headers={"Authorization": "Bearer " + env.API_TOKEN})
```

Secrets are removed by matching the value in text VegaLoad writes: check
names, error messages, the audit log and console output. A script that
changes a secret first, for example by encoding it, can still show the
changed text. Python scenarios are ordinary Python programs, so they can
also read the whole process environment through `os.environ`; only the
`env` object is limited to the names you give. `validate` takes the same
flags as `run`. From an agent, `run_test` and `validate_scenario` take
`data_files`, `env` and `secret_env`. See `examples/scenarios/data-env.vl.js`.

### 3. Explain a run's results

Keep a run's JSON summary alongside its HTML report with `-out`:

```
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 \
  -vus 10 -duration 30s -out baseline.json
./vegaload diagnose baseline.json
```

`diagnose` reports the failure rate and the failures by reason, flags a
latency long tail (p99 more than 5x p50), says whether failures were
concentrated in one period or spread out, and notes dropped iterations and
failed iterations — plus suggested pass/fail thresholds (a p95 ceiling, an error
rate ceiling) derived from that same run, for writing into a CI gate. Add a
bring-your-own-LLM connector for a plain-English narrative on top of the
rule-based findings:

```
export VEGALOAD_LLM_PROVIDER=openai       # or anthropic, ollama
export VEGALOAD_LLM_API_KEY=sk-...
./vegaload diagnose baseline.json
```

Nothing about a run or its results leaves your machine unless you configure
this yourself (`-no-llm` skips narration even if it's configured).

### 4. Compare a later run against the baseline

After another run with `-out candidate.json`:

```
./vegaload compare baseline.json candidate.json
```

Prints deltas (error rate, latency percentiles, totals, overall RPS) and
exits non-zero if error rate or p95 latency got worse. If the scenario makes
`check()` calls, it also lists each check's pass rate in both runs, and a
check whose pass rate fell counts as a regression too. A check that only one
run made is shown as `new` or `removed`, and does not fail the comparison.
The `check_rate` row is the plain average of the shared checks. It is for
reading and never fails the comparison on its own.
Optional slack:

```
./vegaload compare -error-rate-delta 0.01 -p95-ratio 1.2 -check-rate-delta 0.02 \
  baseline.json candidate.json
```

Checked-in fixtures under `examples/scenarios/compare/` show an ok and a
regressed pair, with and without checks, without needing a live target.

Or do it in one command, with the baseline as a file you keep:

```
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 \
  -vus 10 -duration 30s -baseline baseline.json -max-regression 10
```

The run exits 3 if p95 latency, or the error rate, is worse than the
baseline by more than 10 percent. It uses the same comparison as
`vegaload compare`. The error rate may rise by that percent of the
baseline's error rate, so a baseline with no errors allows none. Use a
`-threshold "error_rate < 1%"` for an absolute limit. The `-baseline` gate does not look at checks; use
`-threshold "check_rate >= 99%"` for those. Without
`-max-regression`, any increase fails. VegaLoad keeps no baseline store.
The baseline is a file you supply, from `-out`. The summary, JSON, HTML
report and audit log show the verdict. From an agent, `run_test` takes
`baseline_path` and `max_regression`.

### 5. Merge results from several machines

One machine may not be able to send all the load you need. Run VegaLoad on
several machines at the same time, each with `-out`:

```
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 \
  -executor constant-arrival-rate -rate 500 -max-vus 100 -duration 10m \
  -out gen-1.json
```

Copy the JSON files to one place, then merge them:

```
./vegaload merge -out merged.json -report merged.html gen-1.json gen-2.json gen-3.json
```

The merged report is the same as one run of all the load would give.
Percentiles from several machines cannot be averaged. So each report carries
a latency histogram, and `merge` adds the histograms up and works every
percentile out again from the sum. It also adds the totals, failed requests,
failure reasons, errors by kind and dropped iterations; the iterations started
and completed, and the peak and most VUs, since each machine ran its own VUs;
the time to first byte, from its histograms like the latency; the iterations,
steps, checks, protocols, operations and measures, matched by name; and the
bytes sent and received. Bytes per second is worked out from the merged run's
length.

Min and max are the smallest and largest of any report. The mean is exact.
The merged run starts at the earliest start and ends at the latest end. The
time series are lined up by each run's start, to the nearest second, so keep
the machines' clocks in sync. The text summary is the same as `run` prints.
`-output json` prints the merged report instead. `merged_from` in the JSON
says how many runs it combines. A merged report can be merged again.

Each report's own thresholds, baseline and abort judged only its part of the
load, so they are not carried over. Judge the merged result instead:

```
./vegaload merge -threshold "p95 < 300ms" -threshold "error_rate < 1%" \
  gen-1.json gen-2.json gen-3.json
```

A breach exits 3, as with `run`. `-thresholds` reads them from a JSON file.
Exit code 1 means a report could not be read or merged. Exit code 2 means bad
usage.

Every report this version writes can be merged, including one from
`-exact-percentiles`. The merged percentiles then come from the histograms. A
report from an older version has no histograms (no `schema` field), so its
percentiles cannot be combined correctly. `merge` refuses it with exit 1. Run
it again with this version.

### 6. Split one test across workers

`merge` combines runs you started yourself. `vegaload coordinate` runs the
whole thing: each worker waits paused with its own share of the load, and the
coordinator starts them all at once, stops them all if one fails, and judges
thresholds on the merged numbers while the run goes on. Workers and the
coordinator may start in any order.

On each of three machines, with the same token:

```
export VEGALOAD_CONTROL_TOKEN=$(openssl rand -hex 16)
./vegaload run -segment 1/3 -paused -control :7091 \
  -target http://orders.internal:8080/widgets -protocol http1 -vus 300 -duration 10m
```

Then give the coordinator every worker's address (`-segment 2/3` and `3/3` on
the others):

```
./vegaload coordinate -worker http://m1:7091 -worker http://m2:7091 -worker http://m3:7091 \
  -threshold "p95 < 300ms" -out merged.json
```

Give every worker the whole test (300 VUs here). VUs, `-stages` targets and
`-max-vus` are divided so the shares add up to the whole, and `-rate` is
divided evenly. A split arrival-rate test needs an explicit `-max-vus` of at
least the worker count; otherwise each worker's default would change the
whole test's concurrency limit. Each worker takes every n-th row of a
`-data` file and wraps within its own rows, so the file needs at least one
row per worker. A worker started with a different scenario, data or load
shape is refused. A worker
does not take `-threshold` or `-abort-on-breach`: give them to `coordinate`,
which also takes `-abort-on-breach` to stop every worker early. The
coordinator exits 0, 1 (a worker failed, restarted, was not ready, or went
silent for `-worker-silence`), 2 or 3, like `run`. A coordinator that dies can
be run again: it reads each worker's state and picks up the run.

A worker's control API listens on `-control`. Without
`VEGALOAD_CONTROL_TOKEN`, any process that can reach it can start and stop the
worker, and it warns. Without a coordinator, split a test by hand with `run -segment i/n
-start-at TIME` on each machine, then `merge` the `-out` reports.

Percentiles in every report come from these histograms, so memory stays flat
on a long run. They are within 2.5% of the exact value for calls slower than
0.5 ms; min, max and mean are exact. `vegaload run -exact-percentiles` keeps
every sample for exact percentiles, and its memory grows with the number of
requests: use it for small local runs.

### Gate a run on pass/fail thresholds

Add `-threshold` to make a run pass or fail on its own numbers, for example
in CI:

```
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 \
  -vus 10 -duration 30s \
  -threshold "p95 < 300ms" \
  -threshold "api stays up: error_rate < 1%"
```

Each threshold is an optional `name:`, a metric, an operator (`<`, `<=`,
`>`, `>=`) and a value. The metrics are `p50`, `p90`, `p95`, `p99`, `mean`,
`min`, `max` (durations such as `300ms`), `error_rate` (a fraction like
`0.01` or a percentage like `1%`), `rps`, `failed`, `total` and `check_rate` (the share of `check()` calls
that passed; see below). A threshold can
target one named step (`p95{step="login"} < 300ms`), one protocol
(`p95{protocol="ftp"} < 500ms`), or one operation
(`error_rate{protocol="ftp",op="roundtrip"} < 1%`). `check_rate` cannot
target a step or a protocol. See Steps and Per-protocol results below. Every
threshold is judged once, on the finished run. A run that completed no
requests fails a whole-run threshold. A step or protocol that never ran fails
its own.

The text summary, the JSON output, the HTML report and the audit log all
show each threshold's verdict. The exit code tells a script what happened:

| Exit code | Meaning                                                  |
|-----------|----------------------------------------------------------|
| 0         | The run finished and every threshold passed (or none set) |
| 1         | The run itself failed                                    |
| 2         | Bad usage, such as a threshold that cannot be parsed     |
| 3         | The run finished but broke at least one threshold        |

#### Stop early on a breach

Add `-abort-on-breach` and the run stops as soon as a threshold is broken
beyond recovery. It exits 3, like any breach, and saves the time and load
of a run that has already failed. The summary, JSON, HTML report and GitHub
job summary say that the run was aborted, at what time, and by which
threshold.

```
vegaload run -vus 50 -duration 10m -abort-on-breach \
  -threshold "failed < 20" -threshold "p95 < 300ms" -threshold "error_rate < 1%" scenario.vl.js
```

Two kinds of threshold are judged while the run goes on:

- A threshold that cannot recover, such as `failed < 20`, `max < 2s` or
  `total < 5000`, stops the run at once.
- A statistic that moves up and down, such as `p95`, `error_rate`, `mean`
  or `check_rate` (also for one step), stops the run only if it stays
  broken for three seconds in a row. It is not judged during a warm-up (5
  seconds, or a quarter of the run if that is shorter; change it with
  `-abort-grace`; `-abort-grace 0` turns it off), and not until it has at least 20 samples.

A threshold that needs the whole run, such as `rps >= 100` or
`total >= 1000`, is judged at the end, on what ran before the stop. The run
tells you which ones before it starts. `-abort-on-breach` needs at least
one threshold. From an agent, `run_test` takes `abort_on_breach` and
`abort_grace`.

#### Checks

In a scenario script, `check(value, {name: test})` counts named assertions
without failing the iteration. Each test is a function or a boolean; a test
that throws counts as failed. `check` returns true only if all tests passed.

```js
check(res, { "status is 200": (r) => r.status === 200 });
```

In Python the tests are callables or bools, and a test that raises counts as
failed. The summary, JSON, and HTML report list each check's passes and
fails. Gate on them with `-threshold "check_rate >= 99%"`. A run with no
checks fails that threshold. Use fixed check names. A run keeps at most 100 distinct
names; any more are counted together as `(other checks)`. See
`examples/scenarios/checks.vl.js`.

#### Steps

Name the stages of a flow with `step(name, fn)` and the summary, the JSON
output, the HTML report and the GitHub step summary show the latency and
error rate of each one, so you can see which stage is slow.

```js
const token = step("login", () => http.post(base + "/login", { body }).json().token);
step("checkout", () => { /* ... */ });
```

In Python, `with step("login"):` times a block, and `step("login", fn)` runs
a function and returns its value. A step that throws (or raises) is a failed
step, and the error carries on, so the iteration fails too. Steps can nest;
each is counted on its own. Gate on one step with a selector:
`-threshold 'p95{step="login"} < 300ms'`. A step that never ran fails its
threshold. Step names with a quote mark in them cannot be targeted. A run
keeps at most 100 distinct step names; any more are counted together as
`(other steps)`. See `examples/scenarios/crud-flow.vl.js`. A `group(name, fn)`
is a step that also names the HTTP calls inside it (see [Groups](#groups)).

#### Per-protocol results

A scenario can mix HTTP, gRPC, WebSocket, SQL, MQTT, FTP and more. The report
also shows one row per protocol, and under it one row per operation. In a
scenario run, the whole-run numbers are every call, so they add up to the
protocol rows.

| Protocol | Calls | Failed | Error rate | p50 | p95 | Max | Sent | Received |
|----------|------:|-------:|-----------:|----:|----:|----:|-----:|---------:|
| http | 4,200 | 3 | 0.07% | 12ms | 40ms | 210ms | 1.2 MiB | 9.8 MiB |
| postgres | 4,200 | 0 | 0% | 3ms | 9ms | 31ms | 0.4 MiB | 12 MiB |
| ftp | 600 | 12 | 2% | 85ms | 190ms | 1.1s | 1.2 GiB | 1.2 GiB |

Under ftp, the operations are `roundtrip`, `upload`, and so on.

The JSON report includes `protocols` when at least one call was recorded. The
text summary, the HTML report and the GitHub step summary show the table when
the run used more than one protocol, or one protocol that is not `http`,
`http1` or `http2`. The operations of `http`, `http1` and `http2` are not in
that table. They are the `endpoints` table, shown for every run that made
HTTP calls.

The names are the protocol and the operation. A script's HTTP calls are
`http`, and the operation is the endpoint row, such as `GET /users/{id}` (see
[Endpoint rows](#endpoint-rows)). A `-protocol` run uses the
driver's name, such as `http1`, `http2`, `grpc` or `websocket`. For `http1`
and `http2` the operation is the endpoint row of `-target`. For the others it
is the mode, such as `roundtrip`. More measures will come later.

FTP and SFTP also record phase times: `connect_time`, `login_time`,
`upload_time`, `download_time` and `delete_time`. A connect or login under
1 ms is not counted. The times are whole milliseconds, and 0 means a reused
connection.

A script HTTP call fails on a transport error (the connection failed, it timed
out, or the body could not be read) and on a status of 400 or higher, the same
rule as `-protocol http1`. A 2xx or 3xx answer is a success. To accept another
status for one call, list the statuses it expects:
`http.get(url, { expectedStatuses: [200, 404] })`, or in Python
`http.get(url, expected_statuses=[200, 404])`.

Gate on a protocol, or on one of its operations. The names are matched
exactly (`ftp`, not `FTP`). `check_rate` cannot target a protocol. A protocol
or operation that recorded no calls fails its threshold.

```
./vegaload run -threshold 'p95{protocol="ftp"} < 500ms' \
  -threshold 'error_rate{protocol="ftp",op="roundtrip"} < 1%' \
  -target ftp://127.0.0.1:2121/ -protocol ftp -opt mode=roundtrip ...
```

Put an operation in quotes. It may hold spaces, slashes and braces, so one
HTTP endpoint is a selector too:

```
./vegaload run -threshold 'p95{protocol="http",op="GET /users/{id}"} < 300ms' scenario.vl.js
```

A thresholds file names them next to `step`:

```json
[
  {"name": "ftp-fast", "metric": "p95", "protocol": "ftp", "operator": "<", "value": "500ms"},
  {"metric": "error_rate", "protocol": "ftp", "op": "roundtrip", "operator": "<", "value": "1%"}
]
```

`vegaload compare` prints each protocol's p95 and error rate, and lists a
protocol that is only in one of the two reports. Those lines do not change
the exit code. The gate stays the whole run's p95 and error rate.

JUnit XML adds properties `protocol.<name>.calls`, `.failed`, `.p95_ms`,
`.bytes_sent` and `.bytes_received`. It does not add a test case per protocol.

#### JUnit XML for CI

`-junit results.xml` also writes the verdicts as JUnit XML, so a CI system
can show them as test results. Each threshold, each check and the baseline
gate is one test case. A failed threshold, a check that failed even once,
or a baseline the run is worse than is a failed test case. A failed check
does not change the exit code of `vegaload run`, but it does show as a
failed test case, because the report says what happened and the exit code
is the gate. A run with none of these writes an empty suite.

Thresholds can also come from a file, with `-thresholds gate.json`. The file
is a JSON list of `{"name", "metric", "operator", "value"}`, with optional
`step`, `protocol` and `op`, or the output of
`vegaload diagnose -output json`, so a baseline run can set the bar for the
next ones:

```
./vegaload diagnose -no-llm -output json baseline.json > gate.json
./vegaload run -target http://127.0.0.1:8080/widgets -protocol http1 \
  -vus 10 -duration 30s -thresholds gate.json
```

`diagnose` also prints the same suggestion as ready-to-paste `-threshold`
flags. From an agent, `run_test` takes a `thresholds` list; a breach comes
back as a normal result with `thresholds_passed: false`.

### 5. Hand all of this to an agent

```
./vegaload init
```

writes six files into the current project, each skippable if already
present: two Claude Code skills (`.claude/skills/vegaload` for real load tests
and `.claude/skills/vegaload-smoke` for a quick ten-second check), two Cursor
rules files (`.cursor/rules/vegaload.mdc` and `.cursor/rules/vegaload-smoke.mdc`),
and an MCP server entry merged
into both `.mcp.json` and `.cursor/mcp.json`, pointing at this same compiled
binary running `vegaload mcp serve`. Open the project in Claude Code or
Cursor afterward and the agent has nine tools — `create_scenario`,
`run_test`, `get_results`, `suggest_thresholds`, `diagnose_failure`,
`compare_reports`, `generate_from_spec`, `validate_scenario`, `list_protocols` — each one calling the exact CLI
command shown above and parsing its `-output json` result; there is no
agent-only path that skips the CLI.

To set up only one editor, use `-editor`:

```
./vegaload init -editor cursor
./vegaload init -editor claude-code,cursor
```

To see what is set up, without changing anything, use `-status`:

```
./vegaload init -status
```

It lists each file as `ok`, `missing`, `outdated` (the rules file differs from
the one this binary ships), `other binary` (the MCP entry points to another
copy of `vegaload`), `wrong args` (the MCP entry does not run `mcp serve`) or
`invalid` (the file cannot be read). It exits 1 if anything is not `ok`, so a script can check
it. Run `vegaload init -force` to fix what it reports.

To keep the MCP server's live view project in a folder you choose, for example
one shared with litmus-lite's MCP server, use `-live-dir`:

```
./vegaload init -live-dir ~/.rt-demo
```

This adds `"env": {"VEGALOAD_CONFIG_DIR": "<absolute folder>"}` to the `vegaload`
entry in `.mcp.json` and `.cursor/mcp.json` (a relative folder is made absolute).
Without the flag the entry has no `env`. With the flag, an entry that already
exists is updated even without `-force`: its command and args are refreshed, the
variable is set, and other servers and other `env` keys are left alone. Runs you
start from a terminal still use the default folder unless you export
`VEGALOAD_CONFIG_DIR` yourself. See [Live view](#live-view).

By default the MCP server talks over stdio. To use it over the network (for
example from a container), run it over HTTP:

```
vegaload mcp serve -http 127.0.0.1:8765
```

`POST /mcp` takes one JSON-RPC message and returns the answer. `GET /sse` opens
a Server-Sent Events stream (MCP protocol 2024-11-05) and `POST /message` sends
requests to it. On a loopback address no token is needed. On any other address
a token is required: put it in an environment variable and pass its name, for
example `-token-env VEGALOAD_MCP_TOKEN`. Clients then send
`Authorization: Bearer <token>`. Browser requests are refused unless their
Origin is a loopback host or the one given with `-allow-origin`. HTTP is off by
default, and stays off in the Docker image unless you pass `-http`.

`vegaload mcp eval` runs a versioned, non-LLM suite of {tool call, expected
outcome} cases against those same tools directly — the thing to run in
CI after upgrading, to check the tool layer itself still behaves, independent
of any model's tool-picking behavior:

```
./vegaload mcp eval
```

There are two suites. `v1` is the default and never changes. `v2` keeps every
v1 case and adds cases for `validate_scenario`, the baseline gate, JUnit
output and checks. Run it with `./vegaload mcp eval -suite v2`.

### 5. Check that everything is wired up

```
./vegaload doctor
```

checks that VegaLoad works from here and says how to fix anything that does
not. It looks at the CLI itself (version, `PATH`, writable folders), at each
agent host it finds (Cursor, Claude Code, and Claude Desktop on macOS), and
optionally at a target. For a host that is installed but has no VegaLoad
MCP entry, that is a warning, not a failure — using the CLI alone is
healthy. When VegaLoad *is* registered, doctor starts the configured
server, performs a real MCP handshake, and expects every tool. An
installed editor with no VegaLoad setup does not fail the command.

```
./vegaload doctor -target http://localhost:8080   # also check a target
./vegaload doctor -fix                            # repair what can be repaired safely
./vegaload doctor -fix -dry-run                   # show what -fix would change
./vegaload doctor -output json                    # for CI; exits 1 if any check fails
```

`-fix` only adds missing MCP entries and rules files in the project, and
rewrites a stale server command. It never overwrites a rules file you edited,
and it changes files in your home directory only when you name the host, as in
`-host cursor`. `-smoke` adds a one-user, one-second test against `-target`
(it sends real traffic, so it is off by default). `-harness` is a placeholder
until `--move-to-harness` ships: it makes no network call and cannot verify
credentials.

See [`examples/scenarios/README.md`](./examples/scenarios/README.md) for
this same walkthrough as a standalone, copy-pasteable script.

## Watch a run live, or stream it

A `vegaload run` is also shown live in your browser. It sends the run, as it
happens, to a live view service, prints the page's address on stderr, and opens
it:

```
live view: http://127.0.0.1:7080/p/p-w3g5...
```

The first run makes a project for this machine and keeps its identity in
`live.json` (mode 0600) in your config folder, under `vegaload/`
(`VEGALOAD_CONFIG_DIR` replaces that whole folder). The project id is in the page
address, so keep the address to yourself. The push token never leaves that
file except as a Bearer token to the service. VegaLoad checks the service with
`GET /v1/health` first (at most 1.5 seconds). If it is not there, the run goes
on and says why. A problem with the live view never fails or changes a run.

The live view is on unless:

- you pass `-no-live`, or set `VEGALOAD_LIVE=off`;
- `CI` is set (not empty, `0` or `false`);
- you choose a destination for the run's events with `-stream-file` or
  `-stream-push`. `-live` adds the live view to those, and beats `CI`.

This is the one exception to "nothing leaves your machine": the run's numbers,
its thresholds, step and protocol names, labels and the target without
credentials go to the live view service. Headers, request bodies, options,
environment values, secrets and data cells are never sent.

The browser opens on every run, except with `-no-open`, `VEGALOAD_OPEN=off`, in
CI, or on Linux with no display. `-no-open` now stops every browser tab
VegaLoad would open, the HTML report included. When the live view page opens,
the HTML report is still written but is not opened as well.

```
vegaload live            # print this machine's page address
vegaload live -open      # and open it
vegaload live reset      # start a new project (old runs stay at the old address)
```

To share one project between VegaLoad and litmus-lite (a load run and a chaos
run on one page, for a demo), register both MCP servers with the same folder:
`vegaload init -live-dir DIR` writes `VEGALOAD_CONFIG_DIR=DIR` into VegaLoad's MCP
entry, and litmus-lite's init does the same with `LITMUS_LITE_CONFIG_DIR`. The
two tools use the same `live.json` format. Only the MCP servers are affected:
a `vegaload run` in a terminal keeps using the default folder unless you export
`VEGALOAD_CONFIG_DIR` there too.

To keep the events for your own tools:

```
vegaload run -stream-file auto -run-id nightly-42 -label service=checkout -threshold "p95 < 300ms" ./checkout.vl.js
```

writes `.vegaload/runs/nightly-42.ndjson`: one JSON event per line
(`run.started`, one `point` per second, then `run.finished` with the same JSON
`-out` writes, plus `passed` and `exitCode`). `-stream-push URL` POSTs the same
events to an HTTP endpoint, with retry; the Bearer token comes from
`VEGALOAD_STREAM_TOKEN`, and `http://` to a host that is not loopback is refused
unless you pass `-stream-insecure`. The format is in
[`docs/streaming.md`](./docs/streaming.md).

| Flag | Variable | What it does |
|------|----------|--------------|
| `-stream-file PATH` | `VEGALOAD_STREAM_FILE` | Write the events as NDJSON. `auto` is `.vegaload/runs/<run id>.ndjson` |
| `-stream-push URL[,URL]` | `VEGALOAD_STREAM_PUSH` | POST the events to an ingest URL (repeatable) |
| | `VEGALOAD_STREAM_TOKEN` | Bearer token for `-stream-push` |
| `-stream-insecure` | | Allow `-stream-push` over `http://` to a host that is not loopback |
| `-run-id ID` | `VEGALOAD_RUN_ID` | The run id on every event (default: 12 random hex digits) |
| `-label key=value` | | A label on every event (repeatable) |
| `-live`, `-no-live` | `VEGALOAD_LIVE=off` | Force the live view on, or turn it off |
| `-live-url URL` | `VEGALOAD_LIVE_URL` | Address of the live view service (default `http://127.0.0.1:7080`) |
| `-no-open` | `VEGALOAD_OPEN=off` | Open no browser tab |
| | `VEGALOAD_CONFIG_DIR` | Where `live.json` is kept |

A flag wins over its variable. From an agent, `run_test` takes `live`,
`no-live`, `no-open`, `stream_file`, `stream_push`, `run_id` and `labels`
(there is no argument for the token or `-stream-insecure`). The first text item
of its answer stays the result JSON; `live view: URL` comes as a second item.

## Serve the live numbers at /stats

`-stats-addr` starts a small HTTP server for the length of the run. Anything
that can read JSON over HTTP can watch the run from it: a dashboard, a script,
or a Harness load test runner.

```
vegaload run -vus 5 -duration 10m -stats-addr 127.0.0.1:9093 checkout.vl.js
```

The run prints the address on stderr:

```
stats: http://127.0.0.1:9093/stats
```

Read it as often as you like:

```
curl -s http://127.0.0.1:9093/stats
```

```json
{
  "totalRequests": 1100,
  "totalFailures": 563,
  "avgResponseMs": 20.157,
  "p50Ms": 19.896,
  "p95Ms": 55.429,
  "p99Ms": 60.769,
  "errorRate": 51.182,
  "avgRps": 109.987,
  "iterations": 545,
  "latencyHist": {"0": 546, "76": 3, "77": 12},
  "latencyHistParams": {"baseMs": 0.5, "growth": 1.05},
  "requestStats": {
    "POST:/widgets": {
      "name": "/widgets",
      "method": "POST",
      "numRequests": 550,
      "numFailures": 13,
      "avgResponseMs": 40.155,
      "minResponseMs": 20.288,
      "maxResponseMs": 60.769,
      "p50Ms": 41.362,
      "p95Ms": 58.2,
      "p99Ms": 60.769,
      "requestsPerSec": 54.994,
      "avgSizeBytes": 23.909,
      "latencyHist": {"76": 3, "77": 11}
    }
  },
  "checkStats": {
    "status is 201": {"name": "status is 201", "passes": 537, "fails": 13}
  },
  "currentUsers": 0,
  "peakUsers": 5,
  "runDurationSec": 10.001,
  "dataSentBytes": 7700,
  "dataReceivedBytes": 23600,
  "avgLatencyMs": 20.135,
  "p50LatencyMs": 19.896,
  "p95LatencyMs": 55.429,
  "p99LatencyMs": 60.754,
  "state": "finished",
  "maxUsers": 5,
  "iterationsStarted": 550,
  "iterationsCompleted": 545,
  "droppedIterations": 0,
  "errors": {
    "status 404": {"kind": "status 404", "count": 550, "sample": "status 404"},
    "check failed": {"kind": "check failed", "count": 13, "sample": "status is 201"}
  },
  "steps": {
    "create": {"name": "create", "numRequests": 550, "numFailures": 0, "avgResponseMs": 40.23, "p50Ms": 41.362, "p95Ms": 58.2, "p99Ms": 60.871}
  }
}
```

The example is cut short. A real answer has every row, bucket and kind.

Every number counts from the start of the run, so two reads never go down.
Times are in milliseconds. `errorRate` is a percentage, so `51.182` is 51.182%.
The JSON report's `error_rate` is a fraction instead.

| Field | Meaning |
|-------|---------|
| `totalRequests`, `totalFailures` | Requests so far, and how many failed. In a scenario run a request is one call the scenario made. |
| `avgResponseMs`, `p50Ms`, `p95Ms`, `p99Ms` | Latency of the requests. |
| `avgRps` | Requests per second since the start. |
| `iterations` | Iterations that completed. |
| `latencyHist`, `latencyHistParams` | The latency histogram, keyed by bucket number. The buckets are the ones in the JSON report. |
| `requestStats` | One row per kind of call. An HTTP row is keyed `METHOD:endpoint`, such as `GET:/users/{id}`. A row for another protocol is keyed by the protocol and the operation, such as `ftp roundtrip`. `avgSizeBytes` is the bytes received per call. |
| `checkStats` | Passes and fails of each `check()`. |
| `currentUsers`, `peakUsers`, `maxUsers` | VUs running now, the most that ran at once, and the most the load shape allows. |
| `runDurationSec` | How long the run has gone on. |
| `dataSentBytes`, `dataReceivedBytes` | Bytes moved by every protocol. |
| `avgLatencyMs`, `p50LatencyMs`, `p95LatencyMs`, `p99LatencyMs` | Time to first byte of the HTTP calls. |
| `state` | `starting` until the load begins, then `running`, then `finished`. `failed` means the run stopped with an error. |
| `iterationsStarted`, `iterationsCompleted`, `droppedIterations` | Iterations that started, ended, and could not start because every VU was busy. |
| `errors` | The failures by kind, each with one sample message. A password in a URL is masked and every `-secret-env` value is removed. |
| `steps` | One entry per `step()`. |

The fields up to `checkStats` are the ones the Harness k6 stats sidecar serves.
The `currentUsers` to `p99LatencyMs` fields are the ones its JMeter sidecar
adds. A reader that does not know a field ignores it.

`/healthz` answers `{"ok":true}`. Any other path is a 404. A method other than
`GET` or `HEAD` is a 405.

`/stats` does not count anything of its own. It shows the same numbers as the
report file and the stream's `point` events. At the end of a run they agree: the
final `/stats` totals equal the report's, and the `requests` of the stream's
points add up to them. While the run goes on, each read builds the totals so far
from the run's own counters and histograms. Reads within half a second of each
other share one answer, so several readers cost no more than one. After the
run, `/stats` serves the exact final numbers.

Use `/stats` for totals that a reader polls: every answer holds everything so
far, so a read that is missed loses nothing. A dashboard or a Harness load test
runner works this way. Use the stream when a reader wants every second pushed to
it. A point is one second, so a reader that wants totals has to add the points
up, and a point it misses is lost to it.

The server stops when the run ends. A reader that polls every few seconds can
miss the last numbers. `-stats-linger` keeps them up a little longer:

```
vegaload run -vus 5 -duration 10m -stats-addr 127.0.0.1:9093 -stats-linger 30s checkout.vl.js
```

```
stats: serving the final numbers at http://127.0.0.1:9093/stats for 30s (Ctrl-C to stop)
```

`state` is then `finished`, and `currentUsers` is 0. Ctrl-C stops the wait
early. The exit code is the run's own.

`127.0.0.1:9093` listens on this machine only, and so does a bare port such as
`9093`. `:9093` listens on every interface, so other machines on the network can read the numbers. Use it in a
container or a pod, where the reader is next to the run. The endpoint has no
password, so do not open it to a network you do not trust.

The server only answers. VegaLoad sends nothing anywhere because of it. The
answer holds the run's numbers, step, check and endpoint names, and error
samples. It never holds headers, bodies, options or environment values.

If the address is taken, the run does not start. It exits 2:

```
vegaload run: -stats-addr: listen tcp 127.0.0.1:9093: bind: address already in use
```

`-stats-addr` works with the live view and with `-stream-file` and
`-stream-push`. They are separate: turning one off does not turn off the
others.

## Supported protocols

`vegaload protocols` prints this list. `vegaload protocols NAME` prints one
protocol, including its options. `vegaload protocols -output json` prints the
same data as JSON. Example paths are relative to a checkout of this repository.
A released binary does not include the examples folder.

<!-- vegaload:protocols -->
| Protocol | Since | URL schemes | Example |
| --- | --- | --- | --- |
| http1 | 0.1.0 | http, https | [crud-flow.vl.js](examples/scenarios/crud-flow.vl.js) |
| http2 | 0.1.0 | https | [crud-flow.vl.js](examples/scenarios/crud-flow.vl.js) |
| grpc | 0.1.0 | grpc, grpcs | (none yet) |
| websocket | 0.1.0 | ws, wss | [http-ws-chain.vl.js](examples/scenarios/http-ws-chain.vl.js) |
| mqtt | 0.6.0 | mqtt, mqtts | [mqtt-tcp.vl.js](examples/scenarios/mqtt-tcp.vl.js) |
| kafka | 0.6.0 | kafka, kafkas | [kafka-orders.vl.js](examples/scenarios/kafka-orders.vl.js) |
| postgres | 0.7.0 | postgres, postgresql | [postgres-orders.vl.js](examples/scenarios/postgres-orders.vl.js) |
| mysql | 0.7.0 | mariadb, mysql | [mysql-orders.vl.js](examples/scenarios/mysql-orders.vl.js) |
| redis | 0.7.0 | redis, rediss | [redis-cache.vl.js](examples/scenarios/redis-cache.vl.js) |
| rabbitmq | 0.7.0 | amqp, amqps | [rabbitmq-orders.vl.js](examples/scenarios/rabbitmq-orders.vl.js) |
| ftp | 0.7.0 | ftp, ftps | [ftp-transfer.vl.js](examples/scenarios/ftp-transfer.vl.js) |
| sftp | 0.9.0 | sftp | [sftp-transfer.vl.js](examples/scenarios/sftp-transfer.vl.js) |
| tcp | 0.6.0 | tcp | (none yet) |
| udp | 0.6.0 | udp | (none yet) |
<!-- /vegaload:protocols -->

## Data files with -protocol

A scenario reads a data file as `data.NAME.next()`. With `-target` and
`-protocol`, the same file fills `{data.NAME.COLUMN}` in `-body` and in the
`-opt` values that describe one call.

Each call takes one row from each file it names. Every placeholder for that
file in that call uses the same row. `-data-pick next` (the default) walks
the file in order, shared by every user, and starts again at the top.
`-data-pick random` picks any row of the file.

NAME is the file name without its extension, or the name you give as
`name=path`. COLUMN is a CSV column or a JSON key. Both are letters, digits
and `_`, and do not start with a digit. Text that is not exactly
`{data.NAME.COLUMN}` is left as it was written. `{id}` is still a fresh
value on each call.

A CSV cell is text. A JSON number stays a number. In `-opt args`, a
placeholder with no suffix is written as JSON (`"42"` from a CSV cell, `42`
from a JSON number). Add `:int` or `:float` to turn a text cell into a
number. Anywhere else the cell is inserted as text. No other suffix is a
placeholder.

PostgreSQL and MySQL do not take a placeholder in the SQL. Put the value in
`-opt args`, so it is sent as a parameter.

```
./vegaload run -target postgres://127.0.0.1:5432/app -protocol postgres \
  -data examples/data/users.csv \
  -opt username=app -opt password_env=PGPASS \
  -body 'SELECT name, plan FROM users WHERE id = $1' \
  -opt 'args=[{data.users.id:int}]' \
  -vus 20 -duration 30s
```

This works with postgres, mysql, redis, ftp, sftp, kafka and rabbitmq. A
placeholder is not allowed in a connection option, a mode, a password, or a
TLS option. `-env` and `-secret-env` stay for scenario files.

http1, http2, grpc, websocket, mqtt, tcp and udp do not take `-data` yet.
Use a scenario file, where `data.NAME` works for every protocol.

[`examples/data/README.md`](./examples/data/README.md) has the same idea for
MySQL, Redis and SFTP.

## Command reference

| Command                 | What it does                                                          |
|--------------------------|------------------------------------------------------------------------|
| `vegaload run`           | Run a load test: a scenario file, or a protocol-direct target         |
| `vegaload validate`      | Run a scenario once, with one user, to check that it works            |
| `vegaload new`           | Scaffold a starter scenario file, or a runbook from an OpenAPI spec    |
| `vegaload import har`    | Make a scenario file from a browser recording (a HAR file)             |
| `vegaload diagnose`      | Print environment info, or explain a report's results                |
| `vegaload mcp serve`     | Run an MCP server over stdio (or `-http addr`) for agent-native use   |
| `vegaload mcp eval`      | Run the versioned MCP tool-calling eval suite against this binary     |
| `vegaload init`          | Register the MCP server and skill bundles (`-editor`, `-status`, `-live-dir`) |
| `vegaload doctor`        | Check the CLI, agent hosts, and a target; `-fix` repairs what it can   |
| `vegaload protocols`     | List the supported protocols, with options and examples               |
| `vegaload live`          | Print or open this machine's live view page; `live reset` starts a new project |

Every command supports `-output text` (default), `json`, or (`run` only)
`jsonl`. Run `vegaload <command> -h` for its full flag list, or `vegaload
help` for the top-level summary.

## Use in Kubernetes

A Helm chart in [`charts/vegaload`](./charts/vegaload) runs a load test as a
Kubernetes Job, close to the service you are testing. It needs no CRD and no
cluster-wide permissions, only access to one namespace. It uses the published
image `ghcr.io/vegaload/vegaload` (from v0.5.0):

```
helm install smoke ./charts/vegaload --namespace perf \
  --set run.target=http://orders.shop.svc:8080/health --set run.protocol=http1 \
  --set run.vus=5 --set run.duration=30s --set 'run.thresholds={p95 < 300ms}' \
  --wait --wait-for-jobs
kubectl logs -n perf job/smoke-vegaload-1
```

From v0.7.0, you can install the chart without a
clone: `helm install smoke oci://ghcr.io/vegaload/charts/vegaload --version <version> ...`.

A scenario file works too: `--set-file scenario=./checkout.vl.js`. A broken
threshold fails the Job. Add `--set distributed.workers=6` to split the test
across 6 worker pods with a coordinator Job; its log has the
merged summary and its exit code is the verdict. See the chart's README. For plain `kubectl`, use
[`examples/k8s/job.yaml`](./examples/k8s/job.yaml).

## Use in GitHub Actions

This repository is also a GitHub Action. It installs a released VegaLoad
(Linux and macOS runners) and runs it, and the step fails when `vegaload`
exits with a non-zero code. With `-threshold`, that means a broken
threshold fails the build:

```yaml
- uses: vegaload/vegaload@v0.3.0
  with:
    args: >-
      run -target https://staging.example.com/health -protocol http1
      -vus 20 -duration 1m -allow-target staging.example.com
      -threshold "p95 < 300ms" -threshold "error_rate < 1%"
```

Inside GitHub Actions, `vegaload run` also appends a summary to the job's
page: the key numbers, and the verdict of each threshold, check and
baseline gate. It does this on its own, because GitHub sets
`GITHUB_STEP_SUMMARY`. Pass `-no-step-summary` to turn it off. Add `-junit`
to write JUnit XML as well, which many CI systems show as test results:

```yaml
- uses: vegaload/vegaload@v0.3.0
  with:
    args: >-
      run -target https://staging.example.com/health -protocol http1
      -vus 20 -duration 1m -allow-target staging.example.com
      -threshold "p95 < 300ms" -junit vegaload-junit.xml
- uses: actions/upload-artifact@v4
  if: always()
  with:
    name: vegaload-junit
    path: vegaload-junit.xml
```

- `args` is what you would type after `vegaload`, with the same quoting.
  Leave it out to only install, then call `vegaload` in later steps.
- The action installs the version you pin after the `@`. Set `version:` to
  install a different one. A branch name such as `@main` installs the
  latest release.
- The archive is checked against the release's `checksums.txt` before it
  is used. Nothing is sent anywhere except the downloads from the GitHub
  release.
- The step's `version` output is the installed version.

## License

Apache-2.0. See `LICENSE`.