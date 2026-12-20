
import moment
  from 'moment';

/**
 * Format the time of the snapshot, which is always UTC
 */
export const formatTime = (time) =>
  moment.utc(time).format("YYYY-MM-DD HH:mm [UTC]");

/**
 * Format a size in bytes
 */
export const formatBytes = (bytes) => {
  const units = ["B", "kB", "MB", "GB", "TB"];
  let i = 0;
  while (bytes >= 1000 && i < units.length - 1) {
    bytes /= 1000;
    i++;
  }
  return `${bytes.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

/**
 * Group snapshots by month, in order of appearance.
 */
export const groupByMonth = (snapshots) => {
  const groups = [];
  for (const snapshot of snapshots) {
    const month = moment.utc(snapshot.time).format("YYYY-MM");
    let group = groups[groups.length - 1];
    if (group?.month !== month) {
      group = {month, snapshots: []};
      groups.push(group);
    }
    group.snapshots.push(snapshot);
  }
  return groups;
}

/**
 * Get the absolute URL for a path in the manifest. The base is
 * either a path or an URL.
 */
export const snapshotUrl = (base, path) =>
  new URL(base + path, window.location.origin).href;
