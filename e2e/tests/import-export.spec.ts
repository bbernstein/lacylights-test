import { test, expect } from "@playwright/test";
import * as fs from "fs";
import * as path from "path";
import {
  ImportExportPage,
  SECTION_TITLES,
  ImportExportSectionId,
} from "../pages/import-export.page";
import { graphql, getTestProjectId } from "../helpers/graphql";
import { setupCiProxy } from "../helpers/ci-proxy";

/**
 * LacyLights E2E: Import / Export page
 *
 * Drives the real /import-export page against a real backend: export a
 * project as LacyLights JSON and import it again as a new project, import
 * ETC Eos files (counts and grouped warnings), export ETC Eos ASCII, open
 * the export section by deep link (?section=export&project=<id>), and show
 * the error for a broken file.
 *
 * - The source project is seeded over GraphQL in beforeAll (an ETC Eos
 *   import of basic_cues.asc), so its counts are known and no other spec
 *   changes it.
 * - Every project this spec creates is named "E2E Test IE ...": Eos uploads
 *   take the name from the (renamed) file, and JSON uploads get project.name
 *   set inside the file. afterAll deletes those projects, and global setup's
 *   "E2E Test " cleanup is the backstop.
 * - Tests run in order (serial mode). Test 3 re-imports the file test 2
 *   downloaded, and tests 6 and 7 use the project test 4 created. Test 7
 *   also needs test 5, whose project must be the newest one. Running one of
 *   those alone (for example with --grep) stops at its "test N must run
 *   first" check.
 * - Only the browser download path (a blob link) is covered. The Mac app's
 *   native download bridge is not.
 */

// Computed once per spec-file load, so every name in one run shares it.
const SUFFIX = `${Date.now().toString().slice(-6)}${Math.floor(Math.random() * 100)}`;

/** Exact names of every project this spec creates. */
const NAMES = {
  source: `E2E Test IE Source ${SUFFIX}`,
  reimport: `E2E Test IE Reimport ${SUFFIX}`,
  eos: `E2E Test IE Eos ${SUFFIX}`,
  notices: `E2E Test IE Notices ${SUFFIX}`,
  bad: `E2E Test IE Bad ${SUFFIX}`,
};

/** Id of the seeded source project (set in beforeAll). */
let sourceId: string;
/** Text of the JSON file downloaded in test 2 (used by test 3). */
let exportedJson: string;
/** Id of the project created by the Eos import in test 4 (used by tests 6 and 7). */
let eosProjectId: string;

/** Read one of the Eos sample files in e2e/fixtures/eos. */
function readFixture(name: "basic_cues.asc" | "unknown_directive.asc"): Buffer {
  return fs.readFileSync(path.join(__dirname, "../fixtures/eos", name));
}

interface ProjectCounts {
  fixtureCount: number;
  lookCount: number;
  cueListCount: number;
  cueLists: Array<{ cues: Array<{ id: string }> }>;
}

/**
 * Id and name of every project. Throws on GraphQL errors. It asks only for
 * ids and names, so it stays cheap on a database that holds large shows.
 */
async function listProjects(): Promise<Array<{ id: string; name: string }>> {
  const res = await graphql<{ projects: Array<{ id: string; name: string }> }>(`
    query {
      projects {
        id
        name
      }
    }
  `);
  if (res.errors?.length || !res.data) {
    throw new Error(`projects query failed: ${JSON.stringify(res.errors)}`);
  }
  return res.data.projects;
}

/** Ids of all projects whose name is exactly `name`. Throws on GraphQL errors. */
async function findProjectIdsByName(name: string): Promise<string[]> {
  return (await listProjects()).filter((p) => p.name === name).map((p) => p.id);
}

/**
 * Matches the whole class name "ring-2" only, not "focus:ring-2",
 * "focus-visible:ring-2" or "ring-20".
 */
const RING_2 = /(^|\s)ring-2(\s|$)/;

/**
 * Expect exactly one project with this name and these counts (cues are
 * summed over its cue lists). Returns the project's id.
 */
async function expectProjectCounts(
  name: string,
  want: { fixtures: number; looks: number; cueLists: number; cues: number }
): Promise<string> {
  const ids = await findProjectIdsByName(name);
  expect(ids, `projects named "${name}"`).toHaveLength(1);
  const res = await graphql<{ project: ProjectCounts | null }>(
    `
      query ($id: ID!) {
        project(id: $id) {
          fixtureCount
          lookCount
          cueListCount
          cueLists { cues { id } }
        }
      }
    `,
    { id: ids[0] }
  );
  if (res.errors?.length || !res.data?.project) {
    throw new Error(`project query for "${name}" failed: ${JSON.stringify(res.errors)}`);
  }
  const p = res.data.project;
  const cues = p.cueLists.reduce((n, cl) => n + cl.cues.length, 0);
  expect({
    fixtures: p.fixtureCount,
    looks: p.lookCount,
    cueLists: p.cueListCount,
    cues,
  }).toEqual(want);
  return ids[0];
}

test.describe("Import / Export", () => {
  test.describe.configure({ mode: "serial", timeout: 60_000 });

  // In CI, set up a fallback proxy in case any code still references port 4000.
  test.beforeEach(async ({ page }) => {
    await setupCiProxy(page);
  });

  test.beforeAll(async () => {
    const res = await graphql<{ importProjectFromEos: { projectId: string } }>(
      `
        mutation ($c: String!, $o: EosImportOptionsInput) {
          importProjectFromEos(asciiContent: $c, options: $o) {
            projectId
          }
        }
      `,
      { c: readFixture("basic_cues.asc").toString("utf-8"), o: { newProjectName: NAMES.source } }
    );
    if (res.errors?.length) {
      throw new Error(`Seeding the source project failed: ${JSON.stringify(res.errors)}`);
    }
    const id = res.data?.importProjectFromEos?.projectId;
    if (!id) {
      throw new Error("Seeding the source project returned no projectId");
    }
    sourceId = id;
  });

  test.afterAll(async () => {
    let projects: Array<{ id: string; name: string }>;
    try {
      projects = await listProjects();
    } catch (err) {
      console.warn(`Cleanup: could not list projects: ${err}`);
      return;
    }
    for (const name of Object.values(NAMES)) {
      const ids = projects.filter((p) => p.name === name).map((p) => p.id);
      for (const id of ids) {
        try {
          const res = await graphql(`mutation ($id: ID!) { deleteProject(id: $id) }`, { id });
          if (res.errors?.length) {
            console.warn(`Cleanup: deleting "${name}" (${id}) failed: ${JSON.stringify(res.errors)}`);
          }
        } catch (err) {
          console.warn(`Cleanup: deleting "${name}" (${id}) failed: ${err}`);
        }
      }
    }
  });

  test("1. shows the four sections", async ({ page }) => {
    const ie = new ImportExportPage(page);
    await ie.open();
    for (const [id, title] of Object.entries(SECTION_TITLES)) {
      await expect(ie.section(id as ImportExportSectionId)).toBeVisible();
      await expect(
        ie.section(id as ImportExportSectionId).getByRole("heading", { name: title, exact: true })
      ).toBeVisible();
    }
    await expect(ie.importFormatSelect().locator("option", { hasText: "LacyLights (.json)" })).toHaveCount(1);
    await expect(ie.importFormatSelect().locator("option", { hasText: "ETC Eos ASCII (.asc)" })).toHaveCount(1);
    await expect(ie.section("export").getByRole("button", { name: "Export as LacyLights (.json)" })).toBeVisible();
    await expect(ie.section("export").getByRole("button", { name: "Export as ETC Eos ASCII (.asc)" })).toBeVisible();
  });

  test("2. exports a project as LacyLights JSON", async ({ page }) => {
    const ie = new ImportExportPage(page);
    // Load with another project preselected so the export panel does not
    // remount after we pick the source project (on a plain load it can).
    const otherId = getTestProjectId();
    await ie.open(`project=${otherId}`);
    await expect(ie.exportProjectSelect()).toHaveValue(otherId);
    const file = await ie.exportProject(sourceId, "LacyLights (.json)");
    expect(file.filename).toBe(`${NAMES.source}.json`);
    await expect(page.getByTestId("export-result")).toContainText(`Saved ${NAMES.source}.json`);
    const json = JSON.parse(file.content);
    expect(json.project.name).toBe(NAMES.source);
    expect(json.fixtureInstances).toHaveLength(2);
    expect(json.looks).toHaveLength(5);
    expect(json.cueLists).toHaveLength(2);
    expect(json.cueLists.reduce((n: number, cl: { cues: unknown[] }) => n + cl.cues.length, 0)).toBe(5);
    exportedJson = file.content;
  });

  test("3. imports the exported JSON as a new project", async ({ page }) => {
    expect(exportedJson, "test 2 must run first").toBeTruthy();
    const data = JSON.parse(exportedJson);
    // A JSON import keeps the name stored in the file, so rename it: the new
    // project must not clash with the source and must start with "E2E Test ".
    data.project.name = NAMES.reimport;
    const ie = new ImportExportPage(page);
    await ie.open();
    const result = await ie.importFile(
      {
        name: `${NAMES.reimport}.json`,
        mimeType: "application/json",
        buffer: Buffer.from(JSON.stringify(data)),
      },
      "LacyLights (.json)"
    );
    // (importFile already checked the exact preview
    //  "Will import <file> as LacyLights (.json) (auto-detected).")
    await expect(result).toContainText("Imported project from LacyLights (.json)");
    for (const stat of ["Fixtures: 2", "Looks: 5", "Cue lists: 2", "Cues: 5"]) {
      await expect(result.getByText(stat, { exact: true })).toBeVisible();
    }
    await expectProjectCounts(NAMES.reimport, { fixtures: 2, looks: 5, cueLists: 2, cues: 5 });
  });

  test("4. imports an ETC Eos file and shows the counts", async ({ page }) => {
    const ie = new ImportExportPage(page);
    await ie.open();
    const result = await ie.importFile(
      { name: `${NAMES.eos}.asc`, mimeType: "text/plain", buffer: readFixture("basic_cues.asc") },
      "ETC Eos ASCII (.asc)"
    );
    // (importFile already checked the exact preview
    //  "Will import <file> as ETC Eos ASCII (.asc) (auto-detected).")
    await expect(result).toContainText(`Imported "${NAMES.eos}" from ETC Eos ASCII (.asc)`);
    for (const stat of ["Fixtures: 2", "Looks: 5", "Cue lists: 2", "Cues: 5", "Groups: 0"]) {
      await expect(result.getByText(stat, { exact: true })).toBeVisible();
    }
    // "Fixture definitions" is not checked: it depends on what the database
    // already holds.
    eosProjectId = await expectProjectCounts(NAMES.eos, { fixtures: 2, looks: 5, cueLists: 2, cues: 5 });
  });

  test("5. lists Eos warnings grouped by type", async ({ page }) => {
    const ie = new ImportExportPage(page);
    await ie.open();
    // unknown_directive.asc gives these six "skipped" warnings on every
    // import. (basic_cues.asc only warns the first time a database sees its
    // fixture type, so it would pass on a fresh database and fail on a rerun.)
    const result = await ie.importFile(
      { name: `${NAMES.notices}.asc`, mimeType: "text/plain", buffer: readFixture("unknown_directive.asc") },
      "ETC Eos ASCII (.asc)"
    );
    const notices = result.getByRole("region", { name: "Eos notices" });
    await expect(notices).toBeVisible();
    for (const group of [
      "Effects skipped (1)",
      "Submasters skipped (1)",
      "Partitions skipped (1)",
      "Magic sheets skipped (1)",
      "Action triggers skipped (1)",
      "Curves skipped (1)",
    ]) {
      await expect(notices.locator("summary", { hasText: group })).toHaveCount(1);
    }
    // A "Synthesized fixtures" group may also appear on a fresh database, so
    // the total number of groups is not checked.
    await notices.locator("summary", { hasText: "Effects skipped (1)" }).click();
    await expect(notices.getByText("EOS effect not modeled", { exact: true })).toBeVisible();
    await expectProjectCounts(NAMES.notices, { fixtures: 1, looks: 0, cueLists: 0, cues: 0 });
  });

  test("6. exports a project as ETC Eos ASCII", async ({ page }) => {
    expect(eosProjectId, "test 4 must run first").toBeTruthy();
    const ie = new ImportExportPage(page);
    // Same remount guard as test 2, starting from a different project.
    await ie.open(`project=${eosProjectId}`);
    await expect(ie.exportProjectSelect()).toHaveValue(eosProjectId);
    const file = await ie.exportProject(sourceId, "ETC Eos ASCII (.asc)");
    expect(file.filename).toBe(`${NAMES.source}.asc`);
    await expect(page.getByTestId("export-result")).toContainText(`Saved ${NAMES.source}.asc`);
    const lines = file.content.split("\n");
    expect(lines.slice(0, 3)).toEqual(["Ident 3:0", "Manufacturer ETC", "Console Eos"]);
    expect(lines[3]).toMatch(/^\$\$Format \d+\.\d+$/);
    expect(lines[4]).toBe(`$$Title ${NAMES.source}`);
    // The header alone is always written, so also check the body: the
    // source's 2 patched channels, its 2 cue lists and its 5 cues. The
    // exporter sorts cue lists by name and renumbers them, so "Backups" (list
    // 2 in the source file) is written as list 1 and holds cue 1.5.
    expect(lines.filter((l) => /^\$Patch \d+ \d+ \d+$/.test(l))).toHaveLength(2);
    expect(lines.filter((l) => l.startsWith("$CueList "))).toEqual(["$CueList 1", "$CueList 2"]);
    expect(lines.filter((l) => l.startsWith("Cue "))).toEqual([
      "Cue 1.5 1",
      "Cue 1 2",
      "Cue 2 2",
      "Cue 3 2",
      "Cue 5 2",
    ]);
  });

  test("7. ?section=export&project=<id> preselects that project", async ({ page }) => {
    expect(eosProjectId, "test 4 must run first").toBeTruthy();
    const ie = new ImportExportPage(page);
    // A plain load selects fe's first project (the backend lists newest
    // first; each test has a fresh context, so no saved project). Check that
    // neither linked project is the newest (test 5's Notices project), so a
    // match cannot come from the default selection. Each pass is a fresh load.
    const newest = (await listProjects())[0]?.id;
    expect([sourceId, eosProjectId], "test 5 must run first (newest project)").not.toContain(newest);
    for (const id of [sourceId, eosProjectId]) {
      await ie.open(`section=export&project=${id}`);
      // fe marks the linked section only with this class (ImportExportPage.tsx:
      // `params.section === section.id ? 'ring-2 ring-blue-500' : ''`); there is
      // no data or aria attribute for it. If fe restyles, update this check.
      await expect(ie.section("export")).toHaveClass(RING_2);
      // Only the linked section is highlighted.
      for (const other of ["import", "fixtures", "data"] as const) {
        await expect(ie.section(other)).not.toHaveClass(RING_2);
      }
      await expect(ie.exportProjectSelect()).toHaveValue(id);
    }
  });

  test("8. a broken JSON file shows the import error and creates no project", async ({ page }) => {
    const ie = new ImportExportPage(page);
    await ie.open();
    // The backend fails before it reads the name, so a project made by
    // mistake could have any name. Look for any project id that is new.
    const idsBefore = new Set((await listProjects()).map((p) => p.id));
    // Cut off mid-object, so the backend cannot parse it. Any project made by
    // mistake is deleted below, since afterAll only knows the NAMES values.
    const broken = `{"version":"1.0","project":{"name":${JSON.stringify(NAMES.bad)}},"fixtureInstances":[`;
    // importFile fails at once with the panel's error text (role="alert").
    await expect(
      ie.importFile(
        { name: `${NAMES.bad}.json`, mimeType: "application/json", buffer: Buffer.from(broken) },
        "LacyLights (.json)"
      )
    ).rejects.toThrow(/Failed to import project/);
    await expect(ie.section("import").getByRole("alert")).toContainText("Failed to import project");
    await expect(ie.importResult()).toHaveCount(0);
    const newIds = (await listProjects()).map((p) => p.id).filter((id) => !idsBefore.has(id));
    // Best effort: delete every new project id first (owner decision), so a
    // failure here does not leave it behind on a long-lived local backend.
    for (const id of newIds) {
      try {
        const res = await graphql(`mutation ($id: ID!) { deleteProject(id: $id) }`, { id });
        if (res.errors?.length) {
          console.warn(`Test 8: deleting stray project ${id} failed: ${JSON.stringify(res.errors)}`);
        }
      } catch (err) {
        console.warn(`Test 8: deleting stray project ${id} failed: ${err}`);
      }
    }
    expect(newIds, "new project ids after the failed import").toEqual([]);
  });
});
