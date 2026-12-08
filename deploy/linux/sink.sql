-- Views and queries over the sink's telemetry, for the DuckDB CLI.
--
-- On the sink, as a member of the allmyram-sink group, which may read the
-- data directory:
--
--   duckdb -init sink.sql
--
-- then, for example:
--
--   from runners;                 -- is each runner alive?
--   from jobs(24);                -- jobs that ended in the last 24 hours
--   from usage(24);               -- hoardable vs used memory and CPU
--   from run_ends order by finished desc limit 10;
--   select text from job_output where run_id = 'r-…' order by stream, "offset";
--
-- The data is read where it lies on every query; nothing is copied or cached.
-- Set sink_dir before .read to point elsewhere (a copy, or another sink):
--
--   set variable sink_dir = '/tmp/sink-data';
--   .read sink.sql
--
-- The files are OTLP JSON lines (see "The sink" in
-- docs/superpowers/specs/2026-11-24-metrics-and-sink-design.md): one batch per
-- line, logs and metrics in separate hourly files. The schemas below name
-- only the fields these views use; DuckDB ignores the rest.

set variable sink_dir = coalesce(getvariable('sink_dir'), '/var/lib/allmyram-sink/data');

-- The value of the attribute named k in an OTLP attribute list, as text.
create or replace macro attr(attrs, k) as (
    coalesce(
        list_filter(attrs, lambda a: a.key = k)[1].value.stringValue,
        list_filter(attrs, lambda a: a.key = k)[1].value.intValue,
        cast(list_filter(attrs, lambda a: a.key = k)[1].value.doubleValue as varchar)
    )
);

-- OTLP timestamps are nanoseconds since the epoch, sent as strings.
create or replace macro nanos(ns) as to_timestamp(cast(ns as bigint) / 1e9);

create or replace view metric_points as
with raw as (
    select unnest(resourceMetrics) as rm
    from read_json(getvariable('sink_dir') || '/metrics-*.jsonl',
        format = 'newline_delimited',
        columns = {resourceMetrics: 'STRUCT(
            resource STRUCT(attributes STRUCT(key VARCHAR, value STRUCT(stringValue VARCHAR, intValue VARCHAR, doubleValue DOUBLE))[]),
            scopeMetrics STRUCT(metrics STRUCT(
                name VARCHAR, unit VARCHAR,
                gauge STRUCT(dataPoints STRUCT(timeUnixNano VARCHAR, asDouble DOUBLE, asInt VARCHAR,
                    attributes STRUCT(key VARCHAR, value STRUCT(stringValue VARCHAR, intValue VARCHAR, doubleValue DOUBLE))[])[]),
                sum STRUCT(dataPoints STRUCT(startTimeUnixNano VARCHAR, timeUnixNano VARCHAR, asDouble DOUBLE, asInt VARCHAR,
                    attributes STRUCT(key VARCHAR, value STRUCT(stringValue VARCHAR, intValue VARCHAR, doubleValue DOUBLE))[])[])
            )[])[]
        )[]'})
),
metrics as (
    select attr(rm.resource.attributes, 'allmyram.runner') as runner,
           unnest(flatten(list_transform(rm.scopeMetrics, lambda s: s.metrics))) as m
    from raw
),
points as (
    select runner, m.name, m.unit, unnest(coalesce(m.gauge.dataPoints, m.sum.dataPoints)) as p
    from metrics
)
select runner, name, unit,
       nanos(p.timeUnixNano) as time,
       case when p.startTimeUnixNano is not null then nanos(p.startTimeUnixNano) end as start_time,
       coalesce(p.asDouble, cast(p.asInt as double)) as value,
       attr(p.attributes, 'run_id') as run_id,
       attr(p.attributes, 'window') as "window"
from points;

create or replace view log_records as
with raw as (
    select unnest(resourceLogs) as rl
    from read_json(getvariable('sink_dir') || '/logs-*.jsonl',
        format = 'newline_delimited',
        columns = {resourceLogs: 'STRUCT(
            resource STRUCT(attributes STRUCT(key VARCHAR, value STRUCT(stringValue VARCHAR, intValue VARCHAR, doubleValue DOUBLE))[]),
            scopeLogs STRUCT(logRecords STRUCT(
                timeUnixNano VARCHAR, severityText VARCHAR, eventName VARCHAR,
                body STRUCT(stringValue VARCHAR, bytesValue VARCHAR),
                attributes STRUCT(key VARCHAR, value STRUCT(stringValue VARCHAR, intValue VARCHAR, doubleValue DOUBLE))[]
            )[])[]
        )[]'})
)
select attr(rl.resource.attributes, 'allmyram.runner') as runner,
       unnest(flatten(list_transform(rl.scopeLogs, lambda s: s.logRecords))) as r
from raw;

-- One row per finished run.
create or replace view run_ends as
select runner,
       attr(r.attributes, 'run_id') as run_id,
       attr(r.attributes, 'reason') as reason,
       cast(attr(r.attributes, 'exit_code') as integer) as exit_code,
       cast(attr(r.attributes, 'created') as timestamptz) as created,
       cast(attr(r.attributes, 'finished') as timestamptz) as finished,
       cast(attr(r.attributes, 'memory_peak') as bigint) as memory_peak,
       cast(attr(r.attributes, 'memory_limit') as bigint) as memory_limit,
       -- 0 for a run that ended before the runner's first one-second poll,
       -- or that a restarted runner finished: unknown, not "used nothing".
       cast(attr(r.attributes, 'used_gib_minutes') as double) as used_gib_minutes,
       cast(attr(r.attributes, 'reserved_gib_minutes') as double) as reserved_gib_minutes,
       cast(attr(r.attributes, 'core_minutes') as double) as core_minutes,
       -- The most the job held in /tmp (memory) and wrote to the rest of its
       -- root filesystem (disk), both lost when it ends; null when no probe
       -- measured them (an older runner, or a build without the probe).
       cast(attr(r.attributes, 'tmp_peak') as bigint) as tmp_peak,
       cast(attr(r.attributes, 'overlay_peak') as bigint) as overlay_peak
from log_records
where attr(r.attributes, 'event.name') = 'allmyram.run.end';

-- What jobs printed. text is the output as sent; a frame that was not valid
-- UTF-8 arrives as bytes and is shown here as an escaped blob.
create or replace view job_output as
select runner,
       attr(r.attributes, 'run_id') as run_id,
       attr(r.attributes, 'stream') as stream,
       cast(attr(r.attributes, 'offset') as bigint) as "offset",
       nanos(r.timeUnixNano) as time,
       coalesce(r.body.stringValue, cast(from_base64(r.body.bytesValue) as varchar)) as text
from log_records
where attr(r.attributes, 'stream') is not null;

-- The runners' own log lines.
create or replace view runner_logs as
select runner, nanos(r.timeUnixNano) as time, r.severityText as level, r.body.stringValue as message
from log_records
where attr(r.attributes, 'stream') is null
  and coalesce(attr(r.attributes, 'event.name'), '') <> 'allmyram.run.end';

-- The last heartbeat from each runner, and how long ago it came. Heartbeats
-- come every 30 seconds while the runner is up and the sink can reach it.
create or replace view runners as
select runner,
       max(time) as last_heartbeat,
       date_trunc('second', now() - max(time)) as ago,
       arg_max(value, time) filter (where name = 'allmyram.runner.uptime') as uptime_s,
       arg_max(value, time) filter (where name = 'allmyram.host.memory.hoardable') / 2^30 as hoardable_gib,
       arg_max(value, time) filter (where name = 'allmyram.runner.memory') / 2^20 as runner_mib,
       arg_max(value, time) filter (where name = 'allmyram.shipper.spill') / 2^20 as spill_mib,
       sum(value) filter (where name = 'allmyram.shipper.dropped') as dropped_records
from metric_points
where name like 'allmyram.%'
group by runner;

-- Jobs that ended in the last `hours` hours, by runner and how they ended.
create or replace macro jobs(hours) as table
select runner, reason, count(*) as jobs
from run_ends
where finished > now() - to_hours(cast(hours as bigint))
group by all
order by runner, jobs desc;

-- The headline: of the memory and CPU that sat idle in the last `hours`
-- hours, how much jobs used. hoardable and idle come from heartbeats; used
-- and reserved from the runs that ended in the window, so a long run counts
-- in the window it ends in.
create or replace macro usage(hours) as table
with idle as (
    select runner,
           sum(value) filter (where name = 'allmyram.host.memory.hoardable_gib_minutes') / 60 as hoardable_gib_h,
           sum(value) filter (where name = 'allmyram.host.cpu.idle_core_minutes') / 60 as idle_core_h
    from metric_points
    where time > now() - to_hours(cast(hours as bigint))
    group by runner
),
used as (
    select runner,
           count(*) as jobs,
           sum(used_gib_minutes) / 60 as used_gib_h,
           sum(reserved_gib_minutes) / 60 as reserved_gib_h,
           sum(core_minutes) / 60 as used_core_h
    from run_ends
    where finished > now() - to_hours(cast(hours as bigint))
    group by runner
)
select runner,
       coalesce(jobs, 0) as jobs,
       round(hoardable_gib_h, 3) as hoardable_gib_h,
       round(coalesce(used_gib_h, 0), 3) as used_gib_h,
       round(coalesce(reserved_gib_h, 0), 3) as reserved_gib_h,
       round(coalesce(used_gib_h, 0) / nullif(hoardable_gib_h, 0), 4) as used_of_hoardable,
       round(idle_core_h, 3) as idle_core_h,
       round(coalesce(used_core_h, 0), 3) as used_core_h,
       round(coalesce(used_core_h, 0) / nullif(idle_core_h, 0), 4) as used_of_idle_cpu
from idle full join used using (runner)
order by runner;
