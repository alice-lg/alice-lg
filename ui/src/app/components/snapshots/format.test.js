
import { formatBytes
       , formatTime
       , groupByMonth
       , snapshotUrl
       }
  from 'app/components/snapshots/format';

test("format bytes", () => {
  expect(formatBytes(0)).toBe("0 B");
  expect(formatBytes(999)).toBe("999 B");
  expect(formatBytes(3812345)).toBe("3.8 MB");
});

test("format time as UTC", () => {
  expect(formatTime("2026-12-18T00:05:07Z")).toBe("2026-12-18 00:05 UTC");
});

test("group snapshots by month", () => {
  const groups = groupByMonth([
    {time: "2026-12-02T00:00:00Z"},
    {time: "2026-12-01T00:00:00Z"},
    {time: "2026-11-30T23:59:00Z"},
  ]);
  expect(groups.map((g) => [g.month, g.snapshots.length])).toEqual([
    ["2026-12", 2],
    ["2026-11", 1],
  ]);
});

test("snapshot url with a path or external base", () => {
  expect(snapshotUrl("/data/", "rs1/index.json"))
    .toBe("http://localhost/data/rs1/index.json");
  expect(snapshotUrl("https://cdn.example.com/", "rs1/index.json"))
    .toBe("https://cdn.example.com/rs1/index.json");
});
