import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";

import { App } from "../app/App";
import type { Platform } from "../app/platformContext";
import {
  AgentService,
  DriveFileChange,
  DriveSyncOutcome,
  EventKind,
  ListEventsResponseSchema,
  IPhoneBackupState,
  ListRunsResponseSchema,
  OffsiteOutcome,
  OverviewSchema,
  PhotosActivity,
  QuarantineRepairStep,
  RunKind,
  RunResult,
  SettingsSchema,
} from "../gen/homecloud/agent/v3/agent_pb";
import { testPlatform } from "../test/platform";

const browser: Platform = testPlatform();

function never(): Promise<never> {
  return new Promise<never>(() => undefined);
}

afterEach(() => {
  window.location.hash = "";
});

describe("Activity", () => {
  it("shows why syncs could not be listed instead of claiming there are none", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: () => {
          throw new ConnectError("unknown run kind RUN_KIND_UNSPECIFIED", Code.InvalidArgument);
        },
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Couldn't load syncs")).toBeInTheDocument();
    expect(screen.getByText(/unknown run kind/)).toBeInTheDocument();
    expect(screen.queryByText("No syncs yet.")).not.toBeInTheDocument();
  });

  it("lists integrity checks", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: (req) =>
          create(ListRunsResponseSchema, {
            runs:
              req.kind === RunKind.SCRUB
                ? [
                    {
                      id: 7n,
                      kind: "scrub",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_000_000n },
                      finishedAt: { seconds: 1_790_000_060n },
                      scrub: { eligible: 6040n, checked: 302n, passed: 301n, mismatched: 1n },
                    },
                  ]
                : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "Integrity checks" }));
    expect(await screen.findByText("302 of 6,040")).toBeInTheDocument();
    expect(screen.getByText("1 quarantined")).toBeInTheDocument();
  });

  it("lists iPhone backup checks", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: (req) =>
          create(ListRunsResponseSchema, {
            runs:
              req.kind === RunKind.IPHONE_BACKUP
                ? [
                    {
                      id: 9n,
                      kind: "iphone_backup",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_000_000n },
                      finishedAt: { seconds: 1_790_000_030n },
                      iphoneBackup: {
                        devices: [
                          {
                            udid: "U",
                            name: "Test iPhone",
                            state: IPhoneBackupState.STALE,
                            reasons: ["the last backup finished 10 days ago, more than 7 days"],
                          },
                        ],
                      },
                    },
                  ]
                : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "iPhone backups" }));
    expect(await screen.findByText("Out of date")).toBeInTheDocument();
    expect(screen.getByText("Needs attention")).toBeInTheDocument();
  });

  it("lists iCloud Drive syncs and their failures", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: (req) =>
          create(ListRunsResponseSchema, {
            runs:
              req.kind === RunKind.DRIVE_SYNC
                ? [
                    {
                      id: 11n,
                      kind: "drive_sync",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_000_000n },
                      finishedAt: { seconds: 1_790_000_040n },
                      driveSync: {
                        outcome: DriveSyncOutcome.PARTIAL,
                        listed: 23n,
                        archived: 22n,
                        failed: 1n,
                        failures: ["iCloud Drive/x.pdf: downloaded bytes do not match the signature"],
                      },
                    },
                  ]
                : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "iCloud Drive" }));
    expect(await screen.findByText(/x.pdf: downloaded bytes do not match/)).toBeInTheDocument();
    expect(screen.getByText("Some items failed")).toBeInTheDocument();
  });

  it("lists off-site copy runs with what they uploaded, read back and restored", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: (req) =>
          create(ListRunsResponseSchema, {
            runs:
              req.kind === RunKind.OFFSITE
                ? [
                    {
                      id: 21n,
                      kind: "offsite",
                      result: RunResult.OK,
                      startedAt: { seconds: 1_790_000_000n },
                      finishedAt: { seconds: 1_790_000_900n },
                      offsite: {
                        outcome: OffsiteOutcome.OK,
                        bytesUploaded: 5_368_709_120n,
                        filesNew: 40n,
                        filesChanged: 2n,
                        checkSubset: "3/30",
                        sample: { checked: 2n, matched: 2n },
                      },
                    },
                    {
                      id: 22n,
                      kind: "offsite",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_100_000n },
                      finishedAt: { seconds: 1_790_100_900n },
                      offsite: {
                        outcome: OffsiteOutcome.DAMAGED,
                        checkSubset: "4/30",
                        sample: {
                          checked: 3n,
                          matched: 2n,
                          mismatched: 1n,
                          failures: ["Photos/a.heic: checksum differs"],
                        },
                      },
                    },
                    {
                      id: 23n,
                      kind: "offsite",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_200_000n },
                      finishedAt: { seconds: 1_790_207_200n },
                      offsite: {
                        outcome: OffsiteOutcome.INCOMPLETE,
                        error: "the upload took longer than the limit",
                        percentDone: 0.5,
                        bytesDone: 2n * 1024n ** 3n,
                        totalBytes: 4n * 1024n ** 3n,
                      },
                    },
                  ]
                : req.kind === RunKind.OFFSITE_FILES
                  ? [
                      {
                        id: 24n,
                        kind: "offsite_files",
                        result: RunResult.FAILED,
                        startedAt: { seconds: 1_790_300_000n },
                        finishedAt: { seconds: 1_790_300_100n },
                        offsiteFiles: {
                          outcome: OffsiteOutcome.ERROR,
                          error: "1 of 2 folders not copied in full",
                          folders: [
                            {
                              name: "Uploads",
                              bytesUploaded: 3n * 1024n ** 2n,
                              filesNew: 6n,
                              filesChanged: 1n,
                              totalFiles: 77n,
                            },
                            { name: "Videos", error: "the folder cannot be opened" },
                          ],
                        },
                      },
                    ]
                  : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "Off-site copy" }));
    expect(window.location.hash).toBe("#/activity?tab=offsite");
    expect(await screen.findByText("Up to date")).toBeInTheDocument();
    expect(screen.getByText("5 GiB")).toBeInTheDocument();
    expect(screen.getByText("42")).toBeInTheDocument();
    expect(screen.getByText("part 3 of 30")).toBeInTheDocument();
    expect(screen.getByText("2 of 2 matched")).toBeInTheDocument();
    expect(screen.getByText("Damaged")).toBeInTheDocument();
    expect(screen.getByText("2 of 3 matched")).toBeInTheDocument();
    expect(screen.getByText("1 didn't match")).toBeInTheDocument();
    expect(screen.getByText(/Photos\/a\.heic: checksum differs/)).toBeInTheDocument();
    // A run cut short by its time limit is a step of the first upload, shown as such with its reason.
    expect(screen.getByText("Uploading")).toBeInTheDocument();
    expect(screen.getByText(/the upload took longer than the limit/)).toBeInTheDocument();
    expect(screen.getByText("50% · 2 GiB of 4 GiB")).toBeInTheDocument();
    // The Files folders have a table of their own, which names the folder that failed.
    expect(screen.getByRole("heading", { name: "Files folders" })).toBeInTheDocument();
    expect(await screen.findByText("3 MiB")).toBeInTheDocument();
    expect(screen.getByText("7")).toBeInTheDocument();
    expect(screen.getByText("77")).toBeInTheDocument();
    expect(screen.getByText("Videos: the folder cannot be opened")).toBeInTheDocument();
  });

  it("describes off-site copy mismatches", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: () => create(ListRunsResponseSchema),
        listEvents: (req) =>
          create(ListEventsResponseSchema, {
            events: req.kinds.includes(EventKind.OFFSITE_MISMATCH)
              ? [
                  {
                    id: 8n,
                    at: { seconds: 1_790_000_000n },
                    asset: { library: "PrimarySync", assetId: "A1", filename: "IMG_0001.HEIC" },
                    detail: {
                      case: "offsiteMismatch",
                      value: { snapshotId: "ab12", file: "Photos/2026/IMG_0001.HEIC", reason: "checksum differs" },
                    },
                  },
                  {
                    id: 9n,
                    at: { seconds: 1_790_000_100n },
                    asset: { library: "icloud_drive", assetId: "FILE::z::A", filename: "a.pdf" },
                    detail: {
                      case: "offsiteMismatch",
                      value: {
                        snapshotId: "ab12",
                        file: "iCloud Drive/Docs/a.pdf",
                        reason: "missing from the snapshot",
                        path: "iCloud Drive/Docs/a.pdf",
                      },
                    },
                  },
                ]
              : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "Events" }));
    expect(await screen.findByText("Photos/2026/IMG_0001.HEIC: checksum differs")).toBeInTheDocument();
    expect(screen.getAllByText("Off-site copy didn't match")).toHaveLength(2);
    expect(
      screen.getByText("iCloud Drive/Docs/a.pdf: missing from the snapshot (iCloud Drive/Docs/a.pdf)"),
    ).toBeInTheDocument();
  });

  it("describes iCloud Drive events", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, { driveDir: "D:/Archive/Drive" }) }),
        listRuns: () => create(ListRunsResponseSchema),
        listEvents: (req) =>
          create(ListEventsResponseSchema, {
            events: req.kinds.includes(EventKind.DRIVE_FILE_MOVED)
              ? [
                  {
                    id: 5n,
                    at: { seconds: 1_790_000_000n },
                    asset: { library: "icloud_drive", assetId: "FILE::z::A", filename: "b.pdf" },
                    detail: {
                      case: "driveFile",
                      value: {
                        change: DriveFileChange.MOVED,
                        path: "iCloud Drive/Docs/b.pdf",
                        fromPath: "iCloud Drive/a.pdf",
                      },
                    },
                  },
                  {
                    id: 6n,
                    at: { seconds: 1_790_000_100n },
                    asset: { library: "icloud_drive", assetId: "FILE::z::C", filename: "c.pdf" },
                    detail: {
                      case: "driveFile",
                      value: {
                        change: DriveFileChange.REPAIRED,
                        path: "iCloud Drive/c.pdf",
                        keptAs: ".versions/20261006T120000Z/iCloud Drive/c.pdf",
                      },
                    },
                  },
                ]
              : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "Events" }));
    expect(await screen.findByText("iCloud Drive/a.pdf → iCloud Drive/Docs/b.pdf")).toBeInTheDocument();
    expect(screen.getByText("Repaired")).toBeInTheDocument();
    expect(
      screen.getByText(
        "iCloud Drive/c.pdf; the previous copy is kept at D:/Archive/Drive/.versions/20261006T120000Z/iCloud Drive/c.pdf",
      ),
    ).toBeInTheDocument();
  });

  it("describes iCloud Photos activity events", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: () => create(ListRunsResponseSchema),
        listEvents: (req) =>
          create(ListEventsResponseSchema, {
            events: req.kinds.includes(EventKind.PHOTOS_ACTIVITY_CHANGED)
              ? [
                  {
                    id: 8n,
                    at: { seconds: 1_790_000_000n },
                    detail: {
                      case: "photosActivityChanged",
                      value: {
                        from: PhotosActivity.ACTIVE,
                        to: PhotosActivity.QUIET,
                        newestAddedAt: { seconds: 1_776_419_413n },
                        quietAfterSeconds: 14n * 24n * 3600n,
                      },
                    },
                  },
                ]
              : [],
          }),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "Events" }));
    expect(await screen.findByText("iCloud Photos quiet")).toBeInTheDocument();
    expect(screen.getByText(/^Nothing was added to iCloud Photos since .*, longer than 2 weeks\./)).toBeInTheDocument();
  });

  it("keeps the selected tab in the address", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: () => create(ListRunsResponseSchema, {}),
      });
    });
    window.location.hash = "#/activity";
    render(<App transport={transport} platform={browser} />);
    await userEvent.setup().click(await screen.findByRole("tab", { name: "iCloud Drive" }));
    expect(window.location.hash).toBe("#/activity?tab=drive");
  });

  it("deep-links directly to integrity tab from hash query param", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, {}) }),
        listRuns: (req) =>
          create(ListRunsResponseSchema, {
            runs:
              req.kind === RunKind.SCRUB
                ? [
                    {
                      id: 7n,
                      kind: "scrub",
                      result: RunResult.FAILED,
                      startedAt: { seconds: 1_790_000_000n },
                      finishedAt: { seconds: 1_790_000_060n },
                      scrub: { eligible: 6040n, checked: 302n, passed: 301n, mismatched: 1n },
                    },
                  ]
                : [],
          }),
      });
    });
    window.location.hash = "#/activity?tab=integrity";
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("302 of 6,040")).toBeInTheDocument();
  });

  it("searches events on the agent and describes repairs", async () => {
    const queries: string[] = [];
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, {}) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, { storageRoot: "E:/HomeCloud" }) }),
        listRuns: () => create(ListRunsResponseSchema),
        listEvents: (req) => {
          queries.push(req.query);
          return create(ListEventsResponseSchema, {
            events:
              req.query === "img_0001" && req.kinds.includes(EventKind.RENDITION_SET_ASIDE)
                ? [
                    {
                      id: 9n,
                      at: { seconds: 1_790_000_000n },
                      asset: { library: "PrimarySync", assetId: "A1", filename: "IMG_0001.HEIC" },
                      detail: {
                        case: "quarantineRepair",
                        value: {
                          step: QuarantineRepairStep.SET_ASIDE,
                          versions: ["original"],
                          keptAs: "Damaged/20261009T100000Z/2022/06/IMG_0001.HEIC",
                        },
                      },
                    },
                  ]
                : [],
          });
        },
      });
    });
    window.location.hash = "#/activity?tab=events";
    render(<App transport={transport} platform={browser} />);
    const user = userEvent.setup();
    await user.type(await screen.findByRole("searchbox"), "  img_0001 ");
    expect(
      await screen.findByText(
        "The original version was moved to E:/HomeCloud/Damaged/20261009T100000Z/2022/06/IMG_0001.HEIC, and kei downloads it again.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("Set aside")).toBeInTheDocument();
    // Typing is debounced: no request for a half-typed query.
    expect(queries).not.toContain("img_000");
    await user.type(screen.getByRole("searchbox"), "9");
    expect(await screen.findByText("No event matches your search.")).toBeInTheDocument();
  });
});
