# Snapshots

Alice can publish periodic snapshots of all routes as static files. This is for
everyone who needs more than a lookup: They can download a single file
instead of crawling the API.

The snapshots are made while refreshing the routes store, from the routes
which are fetched anyhow. There are no additional requests to the route servers,
and it works the same for all supported backends.

## Configuration

```ini
[server]
enable_prefix_lookup = true              ; required for the routes store

[snapshots]
enabled = true
directory = /var/lib/alice/snapshots
schedule = 00:00                         ; UTC, comma separated
formats = mrt, parquet                   ; default: all
license = CC-BY-4.0

[source.rs1]
snapshot = true                          ; default: false
```

All options are described in `etc/alice-lg/alice.example.conf`.

The first refresh of a source after a scheduled time makes the snapshot. If there
is none yet, or if it was missed, this will be the next refresh.

## Files

The directory is available at `url_base`, which is `/data/` by default.

```
manifest.json                                     all sources with the latest snapshot
<source>/index.json                               all snapshots, latest first
<source>/<YYYY>.<MM>/rib.<YYYYMMDD>.<HHMM>.mrt.gz
<source>/<YYYY>.<MM>/filtered.<YYYYMMDD>.<HHMM>.mrt.gz
<source>/<YYYY>.<MM>/routes.<YYYYMMDD>.<HHMM>.parquet
<source>/<YYYY>.<MM>/neighbors.<YYYYMMDD>.<HHMM>.json
```

Paths in the manifest and index are relative to the manifest. The manifest is also
available at `/api/v1/snapshots`.

`rib` has all accepted routes and `filtered` the routes rejected by the
route server. Both are MRT TABLE_DUMP_V2 files (RFC 6396). There is one entry per
neighbor and prefix, and not only the best path.

`routes` has the accepted and filtered routes in a single Parquet file with one row per
path. In addition to the MRT files there are annotations from Alice: the state, the
description of the neighbor, the RPKI state, the reasons for rejecting the
route, and if available the JSON from the backend as `details`. Columns might be
added, but are not renamed or removed. It can be queried without
downloading everything, for example with DuckDB:

```sql
SELECT unnest(reject_reasons) AS reason, count(*)
FROM 'https://lg.example.com/data/rs1/2026.12/routes.20261218.0000.parquet'
GROUP BY reason;
```

### Counts

In `counts`, `peers` is the number of neighbors with at least one accepted path, and
`skipped` the number of paths which could not be encoded.

### Omissions

The files are made from what Alice knows about a route. The list `omits` of a snapshot
has everything which might have been present on the route server, but is not included:

| Value | |
|---|---|
| `as_set` | AS_SETs in the AS path are missing or flattened |
| `atomic_aggregate` | ATOMIC_AGGREGATE |
| `local_pref_zero` | A LOCAL_PREF of 0 can not be told from no LOCAL_PREF, and is left out |
| `med_zero` | A MED of 0 can not be told from no MED, and is left out |
| `other_ext_communities` | Extended communities, except AS specific route targets and origins |
| `otc` | Only to Customer (RFC 9234) |
| `path_id` | ADD-PATH path identifiers |
| `unknown_attributes` | Attributes not known by Alice |

LOCAL_PREF is the value on the route server and was not sent by the neighbor. The
originated time is calculated from the age of the route.

How close a snapshot is to a single point in time depends on the backend. All
routes were fetched between `fetch_started` and `fetch_finished`.

## What is published

Only neighbors that are visible in Alice are included. Routes from any other
neighbor, e.g. if matched by `hidden_neighbors`, are left out of all files and counts.
Changing `hidden_neighbors` or `snapshot` does not affect files which
are already published: these need to be removed manually.

No snapshot is made when

 - fetching the routes of a neighbor failed
 - there are no accepted routes
 - there are less than half of the paths or peers of the previous
   snapshot. This is configured with `min_size_ratio`. In case this is expected, set it to
   0 until the next snapshot was made.

The previous snapshot then remains the latest, and it is tried again with the next
refresh. The reason is shown in `/api/v1/status` and the details are logged.

## Serving the files

Alice serves the files, which is sufficient for small installations. Otherwise let
the webserver in front of Alice do this:

```nginx
location = /data/ { return 302 /data; }  # The page in Alice
location /data/ {
    alias /var/lib/alice/snapshots/;
    limit_conn downloads 4;
}
```

## The data page

The page `/data` shows the latest snapshot of all sources with the files and how to use
them. The title and introduction can be changed in a theme:

```javascript
Alice.updateContent({
    snapshots: {
        title: "Data",
        intro: "Daily snapshots of our route servers."
    }
});
```
