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
 * project as LacyLights JSON and import it again as a new project.
 *
 * - The source project is seeded over GraphQL in beforeAll (an ETC Eos
 *   import of basic_cues.asc), so its counts are known and no other spec
 *   changes it.
 * - Every file this spec uploads is renamed so the project it creates is
 *   named "E2E Test IE ...". afterAll deletes those projects, and global
 *   setup's "E2E Test " cleanup is the backstop.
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
};

/** Id of the seeded source project (set in beforeAll). */
let sourceId: string;
/** Text of the JSON file downloaded in test 2 (used by test 3). */
let exportedJson: string;

/** Read one of the Eos sample files in e2e/fixtures/eos. */
function readFixture(name: "basic_cues.asc" | "unknown_directive.asc"): Buffer {
  return fs.readFileSync(path.join(__dirname, "../fixtures/eos", name));
}

interface ProjectSummary {
  id: string;
  fixtureCount: number;
  lookCount: number;
  cueListCount: number;
  cueLists: Array<{ cues: Array<{ id: string }> }>;
}

/** All projects whose name is exactly `name`. Throws on GraphQL errors. */
async function findProjectsByName(name: string): Promise<ProjectSummary[]> {
  const res = await graphql<{ projects: Array<ProjectSummary & { name: string }> }>(`
    query {
      projects {
        id
        name
        fixtureCount
        lookCount
        cueListCount
        cueLists { cues { id } }
      }
    }
  `);
  if (res.errors?.length || !res.data) {
    throw new Error(`projects query failed: ${JSON.stringify(res.errors)}`);
  }
  return res.data.projects.filter((p) => p.name === name);
}

/**
 * Expect exactly one project with this name and these counts (cues are
 * summed over its cue lists). Returns the project's id.
 */
async function expectProjectCounts(
  name: string,
  want: { fixtures: number; looks: number; cueLists: number; cues: number }
): Promise<string> {
  const matches = await findProjectsByName(name);
  expect(matches, `projects named "${name}"`).toHaveLength(1);
  const p = matches[0];
  const cues = p.cueLists.reduce((n, cl) => n + cl.cues.length, 0);
  expect({
    fixtures: p.fixtureCount,
    looks: p.lookCount,
    cueLists: p.cueListCount,
    cues,
  }).toEqual(want);
  return p.id;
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
    for (const name of Object.values(NAMES)) {
      let matches: ProjectSummary[] = [];
      try {
        matches = await findProjectsByName(name);
      } catch (err) {
        console.warn(`Cleanup: could not list projects named "${name}": ${err}`);
        continue;
      }
      for (const p of matches) {
        try {
          const res = await graphql(`mutation ($id: ID!) { deleteProject(id: $id) }`, { id: p.id });
          if (res.errors?.length) {
            console.warn(`Cleanup: deleting "${name}" (${p.id}) failed: ${JSON.stringify(res.errors)}`);
          }
        } catch (err) {
          console.warn(`Cleanup: deleting "${name}" (${p.id}) failed: ${err}`);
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
});
