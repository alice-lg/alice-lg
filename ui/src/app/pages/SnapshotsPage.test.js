
import axios from 'axios';

import { render, screen, fireEvent } from '@testing-library/react';

import { ConfigContext } from 'app/context/config';
import { ErrorsProvider } from 'app/context/errors';
import SnapshotsPage from 'app/pages/SnapshotsPage';

const snapshot = (time, stamp) => ({
  time,
  omits: ["as_set"],
  counts: {accepted: 165372, filtered: 5351, peers: 214, skipped: 0},
  files: [{
    path: `rs1/2026.12/rib.${stamp}.mrt.gz`,
    format: "mrt-table-dump-v2",
    content: "accepted",
    bytes: 3812345,
    sha256: "abc",
    paths: 165372,
    prefixes: 98112,
  }],
});

const latest = snapshot("2026-12-18T00:05:00Z", "20261218.0005");

const responses = {
  "/api/v1/snapshots": {
    license: {id: "CC-BY-4.0", url: "https://example.com/license"},
    sources: [
      {id: "rs1", name: "Route Server 1", index: "rs1/index.json", latest},
      {id: "rs2", name: "Route Server 2", index: "rs2/index.json", latest: null},
    ],
  },
  "http://localhost/data/rs1/index.json": {
    snapshots: [latest, snapshot("2026-12-17T00:01:00Z", "20261217.0001")],
  },
};

test("render snapshots and load the history", async () => {
  jest.spyOn(axios, "get").mockImplementation((url) =>
    Promise.resolve({data: responses[url]}));

  render(
    <ErrorsProvider>
      <ConfigContext.Provider value={{
        snapshots: {enabled: true, url_base: "/data/"},
      }}>
        <SnapshotsPage />
      </ConfigContext.Provider>
    </ErrorsProvider>
  );

  const link = await screen.findByText("rib.20261218.0005.mrt.gz");
  expect(link.href).toBe(
    "http://localhost/data/rs1/2026.12/rib.20261218.0005.mrt.gz");
  expect(screen.getByText("CC-BY-4.0").href).toBe("https://example.com/license");
  expect(screen.getByText("There is no snapshot yet.")).not.toBe(null);

  fireEvent.click(screen.getByText("Show all snapshots"));
  expect(await screen.findByText("2026-12-17 00:01 UTC")).not.toBe(null);
});
