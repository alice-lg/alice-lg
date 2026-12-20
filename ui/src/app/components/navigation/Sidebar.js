
import { Link }
  from 'react-router-dom';

import { FontAwesomeIcon }
  from '@fortawesome/react-fontawesome';
import { faCloud }
  from '@fortawesome/free-solid-svg-icons';

import { useConfig }
  from 'app/context/config';

import Content
  from 'app/components/content/Content';
import RouteServers
  from 'app/components/navigation/RouteServers';


/**
 * Link to the snapshots, if these are published
 */
const SnapshotsLink = () => {
  const { snapshots } = useConfig();
  if (!snapshots?.enabled) {
    return null;
  }
  return (
    <div className="snapshots-link">
      <Link to="/data"><Content id="snapshots.title">Data</Content></Link>
    </div>
  );
}


const Sidebar = () => {
  return (
    <aside className="page-sidebar">
      <div className="sidebar-header">
        <div className="logo">
          <Link to='/'>
            <span>
              <Content id="header.logo">
                <i>
                  <FontAwesomeIcon
                    className="logo-icon"
                    icon={faCloud}
                    size="lg"
                    transform="grow-11" />
                </i>
              </Content>
            </span>
          </Link>
        </div>
        <div className="title">
          <h1><Content id="header.title">Alice</Content></h1>
          <p>
            <Content id="header.tagline">
              Your friendly BGP looking glass.
            </Content>
          </p>
        </div>
      </div>
      <RouteServers />
      <SnapshotsLink />
    </aside>
  );  
}

export default Sidebar;
