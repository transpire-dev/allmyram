-- Views and queries over the sink's telemetry, for the DuckDB CLI.
--
-- On the sink, as a member of the allmyram-sink group, which may read the
-- data directory:
--
--   duckdb -init sink.sql
--
-- (The data directory needs at least one metrics file and one logs file,
-- or the views fail with "No files found" and DuckDB stops.) Then, for
-- example:
--
--   from runners;                 -- is each runner alive?
--   from jobs(24);                -- jobs that ended in the last 24 hours
--   from usage(24);               -- hoardable vs used memory and CPU
--   from active;                  -- runs in each runner's latest heartbeat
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
-- only the fields these views use; DuckDB ignores the rest. A line that is
-- not JSON (the last line of a file being written) is skipped.
--
-- The views read every file in sink_dir unless the lists metrics_files and
-- logs_files are set first.
--
-- The api_* macros are what `allmyram sink` serves to the laptop's named queries.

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
-- Integer division keeps the microseconds exact.
create or replace macro nanos(ns) as make_timestamptz(cast(ns as bigint) // 1000);

create or replace view metric_points as
with raw as (
    select unnest(resourceMetrics) as rm
    from read_json(coalesce(getvariable('metrics_files'), [getvariable('sink_dir') || '/metrics-*.jsonl']),
        format = 'newline_delimited',
        ignore_errors = true,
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
    from read_json(coalesce(getvariable('logs_files'), [getvariable('sink_dir') || '/logs-*.jsonl']),
        format = 'newline_delimited',
        ignore_errors = true,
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
-- UTF-8 arrives as bytes and is shown here as an escaped blob, with binary
-- true. bytes is the frame's length as the job wrote it, so a stream's next
-- frame starts at "offset" + bytes.
create or replace view job_output as
select runner,
       attr(r.attributes, 'run_id') as run_id,
       attr(r.attributes, 'stream') as stream,
       cast(attr(r.attributes, 'offset') as bigint) as "offset",
       nanos(r.timeUnixNano) as time,
       coalesce(r.body.stringValue, cast(from_base64(r.body.bytesValue) as varchar)) as text,
       coalesce(strlen(r.body.stringValue), octet_length(from_base64(r.body.bytesValue))) as bytes,
       r.body.bytesValue is not null as "binary"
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

-- The runs listed in each runner's latest heartbeat that have not ended:
-- what is running now, as far as the sink has heard.
create or replace view active as
with latest as (
    select runner, max(time) as seen
    from metric_points
    group by runner
),
listed as (
    select p.runner, p.run_id, l.seen,
           max(p.value) filter (where p.name = 'allmyram.run.memory') as memory_bytes,
           max(p.value) filter (where p.name = 'allmyram.run.cpu_time') as cpu_seconds
    from metric_points p
    join latest l on p.runner = l.runner and p.time = l.seen
    where p.name in ('allmyram.run.memory', 'allmyram.run.cpu_time')
    group by p.runner, p.run_id, l.seen
)
select runner, run_id, seen, memory_bytes, cpu_seconds
from listed
where memory_bytes is not null
  and not exists (select 1 from run_ends e where e.run_id = listed.run_id)
order by runner, run_id;

-- The headline: of the memory and CPU that sat idle in the last `hours`
-- hours, how much jobs used. hoardable and idle come from heartbeats; used
-- and reserved from the runs that ended in the window, so a long run counts
-- in the window it ends in. api_usage, for `allmyram sink`, has the figures
-- unrounded; usage, below it, rounds them to read. A runner restarting with
-- a backlog can send batches the sink already stored, so each heartbeat
-- interval (runner, metric, start and end) and each run end counts once.
create or replace macro api_usage(hours) as table
with intervals as (
    select distinct on (runner, name, start_time, time) runner, name, value
    from metric_points
    where time > now() - to_hours(cast(hours as bigint))
),
idle as (
    select runner,
           sum(value) filter (where name = 'allmyram.host.memory.hoardable_gib_minutes') / 60 as hoardable_gib_h,
           sum(value) filter (where name = 'allmyram.host.cpu.idle_core_minutes') / 60 as idle_core_h
    from intervals
    group by runner
),
ends as (
    select distinct on (run_id) runner, used_gib_minutes, reserved_gib_minutes, core_minutes
    from run_ends
    where finished > now() - to_hours(cast(hours as bigint))
),
used as (
    select runner,
           count(*) as jobs,
           sum(used_gib_minutes) / 60 as used_gib_h,
           sum(reserved_gib_minutes) / 60 as reserved_gib_h,
           sum(core_minutes) / 60 as used_core_h
    from ends
    group by runner
)
select cast(runner as varchar) as runner,
       cast(coalesce(jobs, 0) as bigint) as jobs,
       cast(hoardable_gib_h as double) as hoardable_gib_hours,
       cast(coalesce(used_gib_h, 0) as double) as used_gib_hours,
       cast(coalesce(reserved_gib_h, 0) as double) as reserved_gib_hours,
       cast(coalesce(used_gib_h, 0) / nullif(hoardable_gib_h, 0) as double) as used_of_hoardable,
       cast(idle_core_h as double) as idle_core_hours,
       cast(coalesce(used_core_h, 0) as double) as used_core_hours,
       cast(coalesce(used_core_h, 0) / nullif(idle_core_h, 0) as double) as used_of_idle_cpu
from idle full join used using (runner)
order by runner;

create or replace macro usage(hours) as table
select runner,
       jobs,
       round(hoardable_gib_hours, 3) as hoardable_gib_h,
       round(used_gib_hours, 3) as used_gib_h,
       round(reserved_gib_hours, 3) as reserved_gib_h,
       round(used_of_hoardable, 4) as used_of_hoardable,
       round(idle_core_hours, 3) as idle_core_h,
       round(used_core_hours, 3) as used_core_h,
       round(used_of_idle_cpu, 4) as used_of_idle_cpu
from api_usage(hours)
order by runner;

-- The api_* macros answer `allmyram sink`'s named queries, one row type of
-- internal/sinkquery each: every column a concrete type, every time UTC
-- text, as the laptop decodes them.

create or replace macro api_time(t) as strftime(timezone('UTC', t), '%Y-%m-%dT%H:%M:%S.%fZ');

-- sinkquery.Runner
create or replace macro api_runners() as table
select cast(runner as varchar) as runner,
       api_time(max(time)) as last_heartbeat,
       cast(epoch(now() - max(time)) as double) as age_seconds,
       cast(arg_max(value, time) filter (where name = 'allmyram.runner.uptime') as double) as uptime_seconds,
       cast(arg_max(value, time) filter (where name = 'allmyram.host.memory.hoardable') as bigint) as hoardable_bytes,
       cast(arg_max(value, time) filter (where name = 'allmyram.host.cpu.idle_cores') as double) as idle_cores,
       cast(arg_max(value, time) filter (where name = 'allmyram.host.memory.pressure' and "window" = 'some') as double)
           as memory_pressure_some,
       cast(arg_max(value, time) filter (where name = 'allmyram.host.cpu.pressure' and "window" = 'some') as double)
           as cpu_pressure_some
from metric_points
where name like 'allmyram.%'
group by runner
order by runner;

-- sinkquery.ActiveRun
create or replace macro api_active() as table
select cast(runner as varchar) as runner,
       cast(run_id as varchar) as run_id,
       api_time(seen) as seen,
       cast(epoch(now() - seen) as double) as age_seconds,
       cast(memory_bytes as bigint) as memory_bytes,
       cast(coalesce(cpu_seconds, 0) as double) as cpu_seconds
from active
order by runner, run_id;

-- sinkquery.RunEnd, for the runs in the list ids. A record stored twice
-- (a batch the runner sent again) is one row.
create or replace macro api_runs(ids) as table
select distinct on (run_id)
       cast(runner as varchar) as runner,
       cast(run_id as varchar) as run_id,
       cast(reason as varchar) as reason,
       cast(exit_code as integer) as exit_code,
       api_time(created) as created,
       api_time(finished) as finished,
       cast(memory_peak as bigint) as memory_peak_bytes,
       cast(memory_limit as bigint) as memory_limit_bytes,
       cast(used_gib_minutes as double) as used_gib_minutes,
       cast(reserved_gib_minutes as double) as reserved_gib_minutes,
       cast(core_minutes as double) as core_minutes,
       cast(tmp_peak as bigint) as tmp_peak_bytes,
       cast(overlay_peak as bigint) as overlay_peak_bytes
from run_ends
where list_contains(ids, run_id)
order by run_id, finished;

-- sinkquery.OutputFrame: run's frames at or past each stream's offset, in
-- time order, as many as fit in max_bytes of output but always at least
-- one. more says whether frames remain past the last row.
--
-- The laptop resumes each stream at its last frame's offset + bytes, which
-- is right only if every page holds each stream in offset order. A runner
-- whose clock steps back stamps a later frame with an earlier time, so the
-- order is by each stream's latest time so far in offset order: a key that
-- never goes backward within a stream, and the frame's own time when the
-- clock behaves.
create or replace macro api_output(run, stdout_offset, stderr_offset, max_bytes) as table
with deduped as (
    select distinct on (stream, "offset") stream, "offset", bytes, time, text, "binary"
    from job_output
    where run_id = run
      and "offset" >= case stream when 'stdout' then stdout_offset else stderr_offset end
    order by stream, "offset", time
),
frames as (
    select *,
           max(time) over (partition by stream order by "offset" rows between unbounded preceding and current row)
               as stream_time
    from deduped
),
paged as (
    select *,
           row_number() over upto_here as n,
           sum(bytes) over upto_here as bytes_so_far,
           count(*) over () as frames
    from frames
    window upto_here as (order by stream_time, stream, "offset" rows between unbounded preceding and current row)
),
kept as (
    select * from paged where n = 1 or bytes_so_far <= max_bytes
)
select cast(stream as varchar) as stream,
       cast("offset" as bigint) as "offset",
       cast(bytes as bigint) as bytes,
       api_time(time) as time,
       cast(text as varchar) as text,
       cast("binary" as boolean) as "binary",
       cast(max(n) over () < frames as boolean) as more
from kept
order by n;
