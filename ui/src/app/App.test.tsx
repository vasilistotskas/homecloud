import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import {
  AgentService,
  AppleAccountState,
  HealthState,
  DriveSyncOutcome,
  IPhoneBackupState,
  ListRunsResponseSchema,
  OffsiteOutcome,
  OffsiteSchema,
  OverviewSchema,
  Phase,
  PhotosActivity,
  RunResult,
  SettingsSchema,
} from "../gen/homecloud/agent/v3/agent_pb";
import { App } from "./App";
import type { Platform } from "./platformContext";
import { testPlatform } from "../test/platform";

const browser: Platform = testPlatform();

function never(): Promise<never> {
  return new Promise<never>(() => undefined);
}

// failingStream is a server stream that fails before sending anything.
function failingStream<T>(err: Error): AsyncIterable<T> {
  return {
    [Symbol.asyncIterator]: () => ({ next: () => Promise.reject(err) }),
  };
}

const settings = create(SettingsSchema, {
  syncIntervalSeconds: 3600n,
  storageRoot: "D:\\Archive",
  scrubIntervalSeconds: 604_800n,
  scrubFraction: 0.05,
  iphoneBackupDirs: ["C:/Users/me/Apple/MobileSync/Backup"],
  iphoneBackupCheckIntervalSeconds: 86_400n,
});

describe("App", () => {
  it("shows the live overview", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 3661n },
              archive: { files: 5687n, bytes: 285_942_383_675n },
              storage: {
                root: "D:\\Archive",
                totalBytes: 999_286_689_792n,
                freeBytes: 518_929_182_720n,
                minFreePercent: 15,
              },
              appleAccount: { state: AppleAccountState.SIGNED_IN },
              activity: { phase: Phase.IDLE },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Your archive is complete and verified")).toBeInTheDocument();
    expect(screen.getByText("3,661")).toBeInTheDocument();
    expect(screen.getByText("266 GiB")).toBeInTheDocument();
    expect(screen.getByText("Agent connected")).toBeInTheDocument();
  });

  it("shows the overview for an address that names no page, without a history entry", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    window.location.hash = "#/no-such-page";
    const before = window.history.length;
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Your archive is complete and verified")).toBeInTheDocument();
    expect(window.location.hash).toBe("#/");
    expect(window.history.length).toBe(before);
    // A real link: keyboard, middle-click and "open in new tab" work.
    expect(screen.getByRole("link", { name: "View all activity" })).toHaveAttribute("href", "#/activity");
  });

  it("starts every page at its top", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
        listDevices: () => ({}),
      });
    });
    const scrollTo = vi.spyOn(window, "scrollTo");
    render(<App transport={transport} platform={browser} />);
    await screen.findByText("Your archive is complete and verified");
    scrollTo.mockClear();
    await userEvent.setup().click(screen.getByRole("button", { name: "Settings" }));
    await expect.poll(() => window.location.hash).toBe("#/settings");
    await expect.poll(() => scrollTo.mock.calls).toContainEqual([0, 0]);
    scrollTo.mockRestore();
  });

  it("puts failing archive drives first", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 1n, quarantined: 1n },
              appleAccount: { state: AppleAccountState.SIGN_IN_REQUIRED },
              storageHealth: {
                state: HealthState.FAILING,
                reasons: ["nvme0n1: drive reports: spare"],
                drives: [
                  { name: "nvme0n1", state: HealthState.FAILING, reasons: ["drive reports: spare"], protocol: "NVMe" },
                ],
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Your archive's drives need attention now")).toBeInTheDocument();
    expect(screen.getByText("Failing")).toBeInTheDocument();
  });

  it("shows every drive and RAID array under the archive", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 1n },
              storageHealth: {
                state: HealthState.FAILING,
                reasons: ["sdb: no device node here", "md1: lost redundancy: 1 of 2 drives missing or failed"],
                drives: [
                  {
                    name: "sda",
                    state: HealthState.OK,
                    model: "ST4000VN006-3CW104",
                    serial: "ZW6123AB",
                    protocol: "ATA",
                    temperatureCelsius: 34,
                    mediaErrors: 0n,
                  },
                  { name: "sdb", state: HealthState.UNAVAILABLE, reasons: ["no device node here"] },
                ],
                arrays: [
                  {
                    name: "md1",
                    state: HealthState.FAILING,
                    reasons: ["lost redundancy: 1 of 2 drives missing or failed"],
                    level: "raid1",
                    arrayState: "active",
                    raidDisks: 2,
                    degraded: 1,
                    syncAction: "recover",
                    syncDone: 1024n,
                    syncTotal: 4096n,
                    members: [
                      { name: "sda3", drive: "sda", states: ["in_sync"] },
                      { name: "sdb3", drive: "sdb", states: ["spare"] },
                    ],
                  },
                ],
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("ST4000VN006-3CW104 · ATA")).toBeInTheDocument();
    expect(screen.getByText("ZW6123AB")).toBeInTheDocument();
    expect(screen.getByText("Health can't be read for this drive: no device node here")).toBeInTheDocument();
    expect(screen.getByText("RAID 1 · active")).toBeInTheDocument();
    expect(screen.getByText("1 of 2 in sync (sda, sdb)")).toBeInTheDocument();
    expect(screen.getByText("Rebuilding · 25% done")).toBeInTheDocument();
  });

  it("reports archived files that changed on disk", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n, quarantined: 2n },
              lastScrub: {
                result: RunResult.FAILED,
                finishedAt: { seconds: 1_790_000_000n },
                scrub: { eligible: 40n, checked: 2n, passed: 0n, mismatched: 2n },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("2 changed")).toBeInTheDocument();
    expect(await screen.findByText("re-read every 20 weeks")).toBeInTheDocument();
  });

  it("warns about archived files that couldn't be read", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              lastScrub: {
                result: RunResult.FAILED,
                finishedAt: { seconds: 1_790_000_000n },
                scrub: {
                  eligible: 40n,
                  checked: 3n,
                  passed: 0n,
                  errored: 2n,
                  drive: { eligible: 1n, checked: 1n, errored: 1n },
                },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("3 archived files couldn't be read")).toBeInTheDocument();
  });

  it("warns about an unencrypted iPhone backup", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              lastIphoneBackup: {
                result: RunResult.FAILED,
                finishedAt: { seconds: 1_790_000_000n },
                iphoneBackup: {
                  devices: [
                    {
                      udid: "U",
                      name: "Test iPhone",
                      productVersion: "26.1",
                      encrypted: false,
                      completedAt: { seconds: 1_789_990_000n },
                      files: 12n,
                      sizeBytes: 2048n,
                      state: IPhoneBackupState.UNENCRYPTED,
                      reasons: ["the backup is not encrypted"],
                    },
                  ],
                },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("An iPhone backup needs attention")).toBeInTheDocument();
    expect(screen.getAllByText("Not encrypted").length).toBeGreaterThan(0);
    expect(screen.getByText(/Test iPhone · iOS 26.1/)).toBeInTheDocument();
  });

  it("shows the archive's copies of a pushed iPhone backup", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              lastIphoneBackup: {
                result: RunResult.OK,
                finishedAt: { seconds: 1_790_000_000n },
                iphoneBackup: {
                  devices: [
                    {
                      udid: "U",
                      name: "Test iPhone",
                      productVersion: "26.1",
                      encrypted: true,
                      completedAt: { seconds: 1_789_990_000n },
                      files: 12n,
                      sizeBytes: 2048n,
                      state: IPhoneBackupState.OK,
                      fromCopy: true,
                      copies: [
                        { completedAt: { seconds: 1_789_990_000n }, files: 12n, sizeBytes: 2048n, copiedBytes: 512n },
                        { completedAt: { seconds: 1_789_900_000n }, files: 12n, sizeBytes: 2048n, copiedBytes: 2048n },
                      ],
                    },
                  ],
                },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Pushed from another computer")).toBeInTheDocument();
    expect(screen.getByText(/^2 in the archive · newest .* · 2.5 KiB on disk$/)).toBeInTheDocument();
    expect(screen.getByText("Every file checked")).toBeInTheDocument();
  });

  it("warns about a damaged iPhone backup copy", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              lastIphoneBackup: {
                result: RunResult.OK,
                finishedAt: { seconds: 1_790_000_000n },
                iphoneBackup: {
                  devices: [
                    {
                      udid: "U",
                      name: "Test iPhone",
                      productVersion: "26.1",
                      encrypted: true,
                      completedAt: { seconds: 1_789_990_000n },
                      files: 12n,
                      sizeBytes: 2048n,
                      state: IPhoneBackupState.OK,
                      fromCopy: true,
                      copies: [
                        {
                          completedAt: { seconds: 1_789_990_000n },
                          files: 12n,
                          sizeBytes: 2048n,
                          copiedBytes: 2048n,
                          damagedFiles: 2n,
                        },
                      ],
                    },
                  ],
                },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("An iPhone backup copy in the archive is damaged")).toBeInTheDocument();
    expect(screen.getByText("Damaged copies")).toBeInTheDocument();
  });

  it("asks for a first iPhone backup when none exists", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              lastIphoneBackup: { result: RunResult.FAILED, finishedAt: { seconds: 1_790_000_000n }, iphoneBackup: {} },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("No iPhone backup on this computer yet")).toBeInTheDocument();
    expect(screen.getByText("No backup yet")).toBeInTheDocument();
  });

  it("says iPhone backups are off, and asks for none, when no folder is watched", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, { assets: { verified: 10n } }) };
          await never();
        },
        getSettings: () => ({ settings: create(SettingsSchema, { ...settings, iphoneBackupDirs: [] }) }),
        listRuns: () => create(ListRunsResponseSchema),
        listDevices: () => ({}),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText(/^homecloud doesn't check iPhone backups/)).toBeInTheDocument();
    expect(screen.getByText("Off")).toBeInTheDocument();
    expect(screen.getAllByText("Next check")).toHaveLength(1); // the integrity check's alone
    await userEvent.setup().click(screen.getByRole("button", { name: "Settings" }));
    expect(await screen.findByText(/^Not set up: add \[iphone_backup\]/)).toBeInTheDocument();
    expect(screen.queryByText("Copies kept")).not.toBeInTheDocument();
  });

  it("asks to sign homecloud in to iCloud Drive again with a command that runs", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n },
              icloudDrive: {
                files: 23n,
                bytes: 46_068_308n,
                deletedInIcloud: 1n,
                signedInAt: { seconds: 1_790_000_000n },
              },
              lastDriveSync: {
                result: RunResult.FAILED,
                finishedAt: { seconds: 1_790_000_100n },
                driveSync: { outcome: DriveSyncOutcome.SIGN_IN_REQUIRED, error: "iCloud sign-in required" },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({
          settings: create(SettingsSchema, {
            ...settings,
            cli: String.raw`C:\Program Files\homecloud\homecloud.exe`,
            configPath: String.raw`C:\cfg\config.toml`,
            driveSyncIntervalSeconds: 21_600n,
          }),
        }),
        getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "windows" }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("iCloud Drive sign-in needed")).toBeInTheDocument();
    expect(screen.getByText("23 files · 43.9 MiB")).toBeInTheDocument();
    expect(screen.getByText("1 (copies kept)")).toBeInTheDocument();
    // The banner and the iCloud Drive card both offer it.
    const [signIn] = screen.getAllByRole("button", { name: "Sign in to iCloud Drive" });
    if (signIn === undefined) {
      throw new Error("no sign-in button");
    }
    await userEvent.setup().click(signIn);
    const command = await screen.findByText(/'icloud' 'login' '--config'/);
    expect(command).toHaveTextContent(
      String.raw`& 'C:\Program Files\homecloud\homecloud.exe' 'icloud' 'login' '--config' 'C:\cfg\config.toml'`,
    );
  });

  describe("off-site copy", () => {
    const finishedAt = { seconds: 1_790_000_100n };
    const offsiteSettings = create(SettingsSchema, {
      ...settings,
      cli: String.raw`C:\Program Files\homecloud\homecloud.exe`,
      configPath: String.raw`C:\cfg\config.toml`,
    });

    /** Renders the overview page for an agent that reports `overview`. */
    function renderOverview(overview: { offsite?: MessageInitShape<typeof OffsiteSchema> }, phase = Phase.IDLE) {
      const transport = createRouterTransport(({ service }) => {
        service(AgentService, {
          async *watchOverview() {
            yield {
              overview: create(OverviewSchema, {
                assets: { verified: 10n },
                offsite: overview.offsite,
                activity: { phase },
              }),
            };
            await never();
          },
          getSettings: () => ({ settings: offsiteSettings }),
          getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "windows" }),
          listRuns: () => create(ListRunsResponseSchema),
        });
      });
      render(<App transport={transport} platform={browser} />);
    }

    /** The off-site card, which the overview shows other cards beside. */
    function offsiteCard(): HTMLElement {
      const card = screen.getByRole("heading", { name: "Off-site copy" }).closest<HTMLElement>(".fui-Card");
      if (card === null) {
        throw new Error("no off-site card");
      }
      return card;
    }

    it("has no card without an off-site copy", async () => {
      renderOverview({});
      expect(await screen.findByText("Your archive is complete and verified")).toBeInTheDocument();
      expect(screen.queryByRole("heading", { name: "Off-site copy" })).not.toBeInTheDocument();
    });

    it("shows what the copy holds and how it was last checked", async () => {
      renderOverview({
        offsite: {
          repository: "rclone:gdrive:homecloud",
          currentAt: finishedAt,
          files: 1200n,
          bytes: 5_368_709_120n,
          lastRun: {
            result: RunResult.OK,
            finishedAt,
            offsite: {
              outcome: OffsiteOutcome.OK,
              checkSubset: "3/30",
              sample: { checked: 2n, matched: 2n },
            },
          },
        },
      });
      expect(await screen.findByRole("heading", { name: "Off-site copy" })).toBeInTheDocument();
      expect(screen.getByText("Up to date")).toBeInTheDocument();
      expect(screen.getByText("1,200 files · 5 GiB")).toBeInTheDocument();
      expect(screen.getByText("2 of 2 matched after restoring · part 3 of 30 read back")).toBeInTheDocument();
      expect(within(offsiteCard()).getByRole("link", { name: "History" })).toHaveAttribute(
        "href",
        "#/activity?tab=offsite",
      );
      expect(screen.getByText("Your archive is complete and verified")).toBeInTheDocument();
    });

    it("says a copy that never completed hasn't happened yet", async () => {
      renderOverview({ offsite: { repository: "rclone:gdrive:homecloud" } });
      expect(await screen.findByText("Not copied yet")).toBeInTheDocument();
      expect(within(offsiteCard()).getByText("Nothing yet")).toBeInTheDocument();
      expect(within(offsiteCard()).getByText("Not yet")).toBeInTheDocument();
    });

    it("shows the danger banner for a damaged copy with its first failure", async () => {
      renderOverview({
        offsite: {
          repository: "rclone:gdrive:homecloud",
          currentAt: finishedAt,
          lastRun: {
            result: RunResult.FAILED,
            finishedAt,
            offsite: {
              outcome: OffsiteOutcome.DAMAGED,
              sample: { checked: 2n, matched: 1n, mismatched: 1n, failures: ["Photos/2026/a.heic: checksum differs"] },
            },
          },
        },
      });
      expect(await screen.findByText("The off-site copy is damaged")).toBeInTheDocument();
      expect(
        screen.getByText(/Photos\/2026\/a\.heic: checksum differs\. Keep everything in iCloud/),
      ).toBeInTheDocument();
      expect(screen.getByText("Damaged")).toBeInTheDocument();
    });

    it("keeps quiet while the first upload goes on over several runs", async () => {
      renderOverview({
        offsite: {
          repository: "rclone:gdrive:homecloud",
          lastRun: {
            result: RunResult.FAILED,
            finishedAt,
            offsite: {
              outcome: OffsiteOutcome.INCOMPLETE,
              error: "the upload took longer than offsite.max_duration",
              percentDone: 0.345,
              bytesDone: 100n * 1024n ** 3n,
              totalBytes: 291n * 1024n ** 3n,
            },
          },
        },
      });
      expect(await screen.findByText("Uploading")).toBeInTheDocument();
      expect(screen.getByText(/stopped at its time limit; the next run continues/)).toBeInTheDocument();
      expect(screen.getByText("34% · 100 GiB of 291 GiB")).toBeInTheDocument();
      expect(screen.getByText("Your archive is complete and verified")).toBeInTheDocument();
    });

    it("warns when no complete, checked copy exists for too long", async () => {
      renderOverview({
        offsite: {
          repository: "rclone:gdrive:homecloud",
          stale: true,
          staleAfterSeconds: 259_200n,
          lastRun: {
            result: RunResult.FAILED,
            finishedAt,
            offsite: { outcome: OffsiteOutcome.ERROR, error: "rclone: token expired" },
          },
        },
      });
      expect(await screen.findByText("The off-site copy is out of date")).toBeInTheDocument();
      expect(
        screen.getByText(
          "rclone: token expired. No complete, checked copy for more than 3 days. It is retried at the next run.",
        ),
      ).toBeInTheDocument();
      expect(screen.getByText("Out of date")).toBeInTheDocument();
    });

    it("asks to set the copy up with a command that runs", async () => {
      renderOverview({
        offsite: {
          repository: "rclone:gdrive:homecloud",
          lastRun: { result: RunResult.FAILED, finishedAt, offsite: { outcome: OffsiteOutcome.NO_REPOSITORY } },
        },
      });
      expect(await screen.findByText("The off-site copy isn't set up")).toBeInTheDocument();
      await userEvent.setup().click(screen.getByRole("button", { name: "Set up the off-site copy" }));
      expect(await screen.findByText(/'offsite' 'init' '--config'/)).toHaveTextContent(
        String.raw`& 'C:\Program Files\homecloud\homecloud.exe' 'offsite' 'init' '--config' 'C:\cfg\config.toml'`,
      );
    });

    it("says when the copy is being updated", async () => {
      renderOverview({ offsite: { repository: "rclone:gdrive:homecloud" } }, Phase.COPYING_OFFSITE);
      expect(await screen.findByText(/Updating and checking the off-site copy…/)).toBeInTheDocument();
    });

    it("lists the copy's settings", async () => {
      const transport = createRouterTransport(({ service }) => {
        service(AgentService, {
          async *watchOverview() {
            yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
            await never();
          },
          getSettings: () => ({
            settings: create(SettingsSchema, {
              storageRoot: "D:/Archive",
              offsite: {
                repository: "rclone:gdrive:homecloud",
                restic: { binary: "C:/tools/restic.exe", version: "0.18.1" },
                rclone: { binary: "C:/tools/rclone.exe", version: "1.70.0" },
                intervalSeconds: 21_600n,
                maxDurationSeconds: 7_200n,
                readParts: 30,
                sampleFiles: 2,
                staleAfterSeconds: 259_200n,
              },
            }),
          }),
          getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "windows" }),
          listDevices: () => ({}),
        });
      });
      window.location.hash = "#/settings";
      render(<App transport={transport} platform={browser} />);
      expect(await screen.findByText("rclone:gdrive:homecloud")).toBeInTheDocument();
      expect(screen.getByText("restic 0.18.1 · C:/tools/restic.exe")).toBeInTheDocument();
      expect(screen.getByText("rclone 1.70.0 · C:/tools/rclone.exe")).toBeInTheDocument();
      expect(screen.getByText("every 6 hours")).toBeInTheDocument();
      expect(screen.getByText("2 hours")).toBeInTheDocument();
      expect(screen.getByText("every 30 runs")).toBeInTheDocument();
      expect(screen.getByText("2 Photos · 2 iCloud Drive · 1 iPhone backup")).toBeInTheDocument();
      expect(screen.getByText("3 days")).toBeInTheDocument();
      window.location.hash = "";
    });

    it("has no settings group without an off-site copy", async () => {
      const transport = createRouterTransport(({ service }) => {
        service(AgentService, {
          async *watchOverview() {
            yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
            await never();
          },
          getSettings: () => ({ settings }),
          getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "windows" }),
          listDevices: () => ({}),
        });
      });
      window.location.hash = "#/settings";
      render(<App transport={transport} platform={browser} />);
      expect(await screen.findByRole("heading", { name: "iPhone backups" })).toBeInTheDocument();
      expect(screen.queryByRole("heading", { name: "Off-site copy" })).not.toBeInTheDocument();
      window.location.hash = "";
    });
  });

  it.each([
    { activity: PhotosActivity.QUIET, shown: true },
    { activity: PhotosActivity.ACTIVE, shown: false },
  ])(
    "warns when iCloud Photos has received nothing new for too long ($activity: $shown)",
    async ({ activity, shown }) => {
      const newest = new Date(2026, 3, 17, 9, 50);
      const transport = createRouterTransport(({ service }) => {
        service(AgentService, {
          async *watchOverview() {
            yield {
              overview: create(OverviewSchema, {
                assets: { verified: 10n },
                icloudPhotos: { newestAddedAt: timestampFromDate(newest), activity },
              }),
            };
            await never();
          },
          getSettings: () => ({ settings }),
          listRuns: () => create(ListRunsResponseSchema),
        });
      });
      render(<App transport={transport} platform={browser} />);
      expect(await screen.findByText("Newest in iCloud Photos")).toBeInTheDocument();
      if (shown) {
        expect(screen.getByText(/^Nothing new in iCloud Photos since/)).toBeInTheDocument();
        expect(screen.getByText(/iCloud storage isn't full/)).toBeInTheDocument();
      } else {
        expect(screen.queryByText(/^Nothing new in iCloud Photos since/)).not.toBeInTheDocument();
        expect(screen.getByText("Your archive is complete and verified")).toBeInTheDocument();
      }
    },
  );

  it.each([
    { blockedCycles: 2n, shown: false },
    { blockedCycles: 3n, shown: true },
  ])(
    "warns once the downloader kept its place for the alert count of syncs ($blockedCycles of 3: $shown)",
    async ({ blockedCycles, shown }) => {
      const transport = createRouterTransport(({ service }) => {
        service(AgentService, {
          async *watchOverview() {
            yield {
              overview: create(OverviewSchema, {
                assets: { verified: 10n },
                downloaderCheckpoint: {
                  blocked: true,
                  blockedCycles,
                  reason: "inventory_delta_bridge_failed",
                  source: "kei",
                  explanation: "the prior provider checkpoint could not be replayed incrementally",
                },
              }),
            };
            await never();
          },
          getSettings: () => ({
            settings: create(SettingsSchema, { ...settings, downloaderCheckpointAlertCycles: 3 }),
          }),
          listRuns: () => create(ListRunsResponseSchema),
        });
      });
      render(<App transport={transport} platform={browser} />);
      // Settings have loaded: the banner can compare with the alert count.
      expect(await screen.findByText(/re-read every/)).toBeInTheDocument();
      if (shown) {
        expect(screen.getByText("Photo syncs keep re-listing your library")).toBeInTheDocument();
        expect(screen.getByText(/for 3 syncs in a row/)).toBeInTheDocument();
      } else {
        expect(screen.getByText("Your archive is complete and verified")).toBeInTheDocument();
      }
    },
  );

  it("shows the most severe problem when several are present", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield {
            overview: create(OverviewSchema, {
              assets: { verified: 10n, quarantined: 2n },
              appleAccount: { state: AppleAccountState.SIGN_IN_REQUIRED },
              lastDriveSync: {
                result: RunResult.FAILED,
                driveSync: { outcome: DriveSyncOutcome.SIGN_IN_REQUIRED },
              },
            }),
          };
          await never();
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("2 items failed verification")).toBeInTheDocument();
    expect(screen.queryByText("Apple sign-in needed")).not.toBeInTheDocument();
  });

  it("shows a toast without covering the app", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
          await never();
        },
        getSettings: () => ({
          settings: create(SettingsSchema, { ...settings, notifyTopic: "homecloud_topic_for_tests_123" }),
        }),
        getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "windows" }),
      });
    });
    const user = userEvent.setup();
    window.location.hash = "#/settings";
    const { container } = render(<App transport={transport} platform={browser} />);
    await user.click(await screen.findByRole("button", { name: "Copy" }));
    const toast = await screen.findByText("Topic copied");

    // The toast's portal carries the theme but not the page's own styles
    // (full height, page background), which would hide the whole app.
    const page = container.querySelector(".fui-FluentProvider");
    const portal = [...document.body.children].find((e) => e.contains(toast));
    if (page === null || portal === undefined) {
      throw new Error("no page or portal element");
    }
    const pageOnly = [...page.classList].filter((c) => !c.startsWith("fui-FluentProvider"));
    expect(pageOnly.length).toBeGreaterThan(0);
    expect([...portal.classList].filter((c) => pageOnly.includes(c))).toEqual([]);
    window.location.hash = "";
  });

  it("lists paired devices and revokes one", async () => {
    const revoked: string[] = [];
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        async *watchOverview() {
          yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
          await never();
        },
        getSettings: () => ({ settings }),
        getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "linux" }),
        listDevices: () => ({
          devices: revoked.includes("d1")
            ? []
            : [
                {
                  id: "d1",
                  name: "Laptop",
                  pairedAt: { seconds: 1_790_000_000n },
                  lastSeenAt: { seconds: 1_790_000_600n },
                },
              ],
        }),
        revokeDevice: (req) => {
          revoked.push(req.deviceId);
          return {};
        },
      });
    });
    const user = userEvent.setup();
    window.location.hash = "#/settings";
    render(<App transport={transport} platform={browser} />);
    await user.click(await screen.findByRole("button", { name: "Revoke Laptop" }));
    await user.click(await screen.findByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("None")).toBeInTheDocument();
    expect(revoked).toEqual(["d1"]);
    window.location.hash = "";
  });

  it("counts browser sessions and signs this browser out", async () => {
    let session = true;
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        watchOverview: () =>
          session
            ? (async function* () {
                yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
                await never();
              })()
            : failingStream(new ConnectError("missing or invalid credentials", Code.Unauthenticated)),
        getSettings: () => ({ settings }),
        getInfo: () => ({ agentVersion: "test", apiVersion: "v1", os: "linux" }),
        listDevices: () => ({ devices: [], browserSessions: 2 }),
        signOut: () => {
          session = false;
          return {};
        },
      });
    });
    const user = userEvent.setup();
    window.location.hash = "#/settings";
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText(/^2 signed in/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sign out this browser" }));
    expect(await screen.findByText("Connect this browser")).toBeInTheDocument();
    window.location.hash = "";
  });

  it("says the archive drive is missing when the agent reports it", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        watchOverview: () =>
          failingStream(new ConnectError("archive drive not available: volume not mounted", Code.FailedPrecondition)),
        getSettings: () => ({ settings }),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("The archive drive isn't available")).toBeInTheDocument();
    expect(screen.getByText(/volume not mounted/)).toBeInTheDocument();
    expect(screen.getByText("Archive drive unavailable")).toBeInTheDocument();
  });

  it("explains when the agent cannot be reached", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        watchOverview: () => failingStream(new ConnectError("connection refused", Code.Unavailable)),
        getSettings: () => ({ settings }),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Can't reach the homecloud agent")).toBeInTheDocument();
    expect(screen.getByText("Agent not reachable")).toBeInTheDocument();
  });

  it("asks a browser without a session to connect", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        watchOverview: () => failingStream(new ConnectError("missing or invalid credentials", Code.Unauthenticated)),
      });
    });
    render(<App transport={transport} platform={browser} />);
    expect(await screen.findByText("Connect this browser")).toBeInTheDocument();
  });

  it("fills in the code from the link, sends it only when asked, and shows the overview", async () => {
    let session = false;
    const exchanged: string[] = [];
    const transport = createRouterTransport(({ service }) => {
      service(AgentService, {
        watchOverview: () =>
          session
            ? (async function* () {
                yield { overview: create(OverviewSchema, { assets: { verified: 1n } }) };
                await never();
              })()
            : failingStream(new ConnectError("missing or invalid credentials", Code.Unauthenticated)),
        exchangeLoginCode: (req) => {
          exchanged.push(req.code);
          session = true;
          return {};
        },
        getSettings: () => ({ settings }),
        listRuns: () => create(ListRunsResponseSchema),
      });
    });
    window.location.hash = "#/connect?code=ABCD-EFGH";
    render(<App transport={transport} platform={browser} />);
    // Any web page can link here: a code in the link waits for the owner.
    const connect = await screen.findByRole("button", { name: "Connect" });
    expect(screen.getByDisplayValue("ABCD-EFGH")).toBeInTheDocument();
    expect(exchanged).toEqual([]);
    await userEvent.setup().click(connect);
    expect(await screen.findByText("Your archive is complete and verified")).toBeInTheDocument();
    expect(exchanged).toEqual(["ABCD-EFGH"]);
  });
});
