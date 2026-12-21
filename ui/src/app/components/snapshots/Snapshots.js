
import axios
  from 'axios';

import { useCallback
       , useState
       }
  from 'react';

import { useConfig }
  from 'app/context/config';

import { formatBytes
       , formatTime
       , groupByMonth
       , snapshotUrl
       }
  from 'app/components/snapshots/format';

const CONTENT_LABELS = {
  accepted: "Accepted routes",
  filtered: "Filtered routes",
  neighbors: "Neighbors",
  all: "All routes",
};

const FORMAT_LABELS = {
  "mrt-table-dump-v2": "MRT",
  "json": "JSON",
  "parquet": "Parquet",
};

const fileLabel = (file) =>
  `${CONTENT_LABELS[file.content] || file.content}, ` +
  (FORMAT_LABELS[file.format] || file.format);


/**
 * Table with all files of a snapshot
 */
const SnapshotFiles = ({snapshot}) => {
  const { snapshots } = useConfig();
  return (
    <table className="table table-striped table-snapshot-files">
      <thead>
        <tr>
          <th>File</th>
          <th>Content</th>
          <th className="num">Paths</th>
          <th className="num">Prefixes</th>
          <th className="num">Size</th>
          <th>SHA-256</th>
        </tr>
      </thead>
      <tbody>
        {snapshot.files.map((file) =>
          <tr key={file.path}>
            <td>
              <a href={snapshotUrl(snapshots.url_base, file.path)} download>
                {file.path.split("/").pop()}
              </a>
            </td>
            <td>{fileLabel(file)}</td>
            <td className="num">{file.paths?.toLocaleString()}</td>
            <td className="num">{file.prefixes?.toLocaleString()}</td>
            <td className="num">{formatBytes(file.bytes)}</td>
            <td><code className="checksum">{file.sha256}</code></td>
          </tr>)}
      </tbody>
    </table>
  );
}


/**
 * All snapshots of a month with links to the files
 */
const SnapshotsMonth = ({month, snapshots}) => {
  const config = useConfig();
  return (
    <div className="snapshots-month">
      <h4>{month}</h4>
      <ul>
        {snapshots.map((snapshot) =>
          <li key={snapshot.time}>
            <span className="snapshot-time">{formatTime(snapshot.time)}</span>
            {snapshot.files.map((file) =>
              <a key={file.path}
                 href={snapshotUrl(config.snapshots.url_base, file.path)}
                 download>
                {fileLabel(file)}
              </a>)}
          </li>)}
      </ul>
    </div>
  );
}


/**
 * The history is loaded on demand
 */
const SnapshotsHistory = ({source}) => {
  const { snapshots } = useConfig();
  const [history, setHistory] = useState(null);
  const [error, setError] = useState(null);

  const indexUrl = snapshotUrl(snapshots.url_base, source.index);

  const load = useCallback(() => {
    setError(null);
    axios.get(indexUrl).then(
      ({data}) => setHistory(data.snapshots),
      (error)  => setError(error));
  }, [indexUrl]);

  if (history) {
    return groupByMonth(history).map(({month, snapshots}) =>
      <SnapshotsMonth key={month} month={month} snapshots={snapshots} />);
  }

  return (
    <>
      {error && <p className="text-danger">
        The list of snapshots could not be loaded.
      </p>}
      <button className="btn btn-default btn-sm" onClick={load}>
        Show all snapshots
      </button>
    </>
  );
}


/**
 * The latest snapshot of a source
 */
export const SnapshotsSource = ({source}) => {
  const { latest } = source;
  if (!latest) {
    return (
      <div className="card snapshots-source">
        <h2 className="card-header">{source.name}</h2>
        <p>There is no snapshot yet.</p>
      </div>
    );
  }
  return (
    <div className="card snapshots-source">
      <h2 className="card-header">{source.name}</h2>
      <p>
        Latest snapshot: <b>{formatTime(latest.time)}</b> with {
          latest.counts.accepted.toLocaleString()} accepted and {
          latest.counts.filtered.toLocaleString()} filtered paths from {
          latest.counts.peers.toLocaleString()} neighbors.
      </p>
      <SnapshotFiles snapshot={latest} />
      {latest.omits.length > 0 &&
        <p className="snapshot-omits">
          Not captured from this source: {latest.omits.join(", ")}
        </p>}
      <SnapshotsHistory source={source} />
    </div>
  );
}


/**
 * Show how to use the files, with the latest snapshot
 */
export const SnapshotsUsage = ({sources}) => {
  const { snapshots } = useConfig();

  const files = sources.find((s) => s.latest)?.latest.files || [];
  const mrt = files.find((f) =>
    f.format === "mrt-table-dump-v2" && f.content === "accepted");
  if (!mrt) {
    return null;
  }
  const parquet = files.find((f) => f.format === "parquet");
  const url = snapshotUrl(snapshots.url_base, mrt.path);
  const name = mrt.path.split("/").pop();

  return (
    <div className="card snapshots-usage">
      <h2 className="card-header">How to use</h2>
      <p>
        The MRT files can be read with the same tools as
        those from RouteViews and RIPE RIS.
      </p>
      <h4>bgpkit-parser</h4>
      <pre>{`bgpkit-parser ${url}`}</pre>
      <h4>bgpdump</h4>
      <pre>{`curl -O ${url}\nbgpdump -m ${name}`}</pre>
      <h4>pybgpstream</h4>
      <pre>{
`import pybgpstream

stream = pybgpstream.BGPStream(data_interface="singlefile")
stream.set_data_interface_option("singlefile", "rib-file", "${name}")
for elem in stream:
    print(elem.peer_asn, elem.fields["prefix"], elem.fields["as-path"])`
      }</pre>
      {parquet && <>
        <h4>DuckDB</h4>
        <pre>{
`SELECT peer_asn, count(*) AS paths
FROM '${snapshotUrl(snapshots.url_base, parquet.path)}'
WHERE state = 'accepted'
GROUP BY peer_asn ORDER BY paths DESC;`
        }</pre>
      </>}
      <p>
        All files are listed in the <a
          href={snapshotUrl(snapshots.url_base, "manifest.json")}>manifest</a>.
        Please use this instead of crawling the API.
      </p>
    </div>
  );
}
