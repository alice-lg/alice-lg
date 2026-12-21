
import axios
  from 'axios';

import { useEffect
       , useState
       }
  from 'react';

import { useErrorHandler }
  from 'app/context/errors';
import { useConfig }
  from 'app/context/config';

import PageHeader
  from 'app/components/page/Header';
import Content
  from 'app/components/content/Content';
import LoadingIndicator
  from 'app/components/spinners/LoadingIndicator';
import { SnapshotsSource
       , SnapshotsUsage
       }
  from 'app/components/snapshots/Snapshots';


const License = ({license}) => {
  if (!license) {
    return null;
  }
  return (
    <p>
      License: {license.url ?
        <a href={license.url} rel="license noreferrer">{license.id}</a> :
        license.id}
    </p>
  );
}


/**
 * Show all sources with downloads of the snapshots
 */
const SnapshotsPage = () => {
  const { snapshots } = useConfig();
  const [manifest, setManifest] = useState(null);
  const handleError = useErrorHandler();

  // The config is loaded first, and has the location of the files
  const enabled = snapshots?.enabled;
  useEffect(() => {
    if (!enabled) {
      return;
    }
    axios.get("/api/v1/snapshots").then(
      ({data}) => setManifest(data),
      (error)  => handleError(error));
  }, [enabled, handleError]);

  return (
    <div className="snapshots-page">
      <PageHeader>
        <span className="status-name">
          <Content id="snapshots.title">Data</Content>
        </span>
      </PageHeader>

      <div className="card">
        <p>
          <Content id="snapshots.intro">
            Periodic snapshots of all routes on the route servers,
            for research and everything else that needs more
            than a lookup.
          </Content>
        </p>
        <License license={manifest?.license} />
        {manifest?.contact && <p>Contact: {manifest.contact}</p>}
      </div>

      {!manifest && <LoadingIndicator show={enabled} />}
      {manifest?.sources.map((source) =>
        <SnapshotsSource key={source.id} source={source} />)}
      {manifest && <SnapshotsUsage sources={manifest.sources} />}
    </div>
  );
}

export default SnapshotsPage;
