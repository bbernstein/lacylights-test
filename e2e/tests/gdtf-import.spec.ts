import { test, expect, type Locator, type Page } from "@playwright/test";
import * as fs from "fs";
import * as path from "path";
import {
  GDTF_E2E_MANUFACTURER_PREFIX,
  buildBrokenGdtf,
  buildGdtfFixture,
  makeRunSuffix,
  type GdtfTestFixture,
  type GdtfUpload,
} from "../helpers/gdtf-files";
import { graphql, GRAPHQL_URL } from "../helpers/graphql";
import { setupCiProxy } from "../helpers/ci-proxy";
import { FixturesPage } from "../pages/fixtures.page";

/**
 * GDTF fixture import E2E tests
 *
 * Uploads a generated .gdtf file on the Import / Export screen (real go
 * backend, real fe static build) and checks:
 * - the results table (Created row with a GDTF source badge, Failed row for a
 *   .gdtf archive that has no description.xml),
 * - the results CSV download,
 * - the new definition over GraphQL (same ID as in the CSV),
 * - the add-fixture picker (manufacturer, model with a GDTF badge, both
 *   modes); the dialog is cancelled, so no fixture uses the definition and
 *   cleanup can delete it,
 * - a broken file on its own (read error listed, no Import button).
 *
 * Fixture definitions are global (shared by every project), so the spec
 * deletes every GDTF definition whose manufacturer starts with
 * "E2E GDTF Co " before and after it runs. That also clears leftovers from
 * crashed or retried runs. Because of that sweep, only one run of this spec
 * may use a backend at a time: the config runs one worker, and CI starts a
 * fresh backend for each job. Two local runs against one shared backend would
 * delete each other's definitions.
 *
 * The server's import rules are tested in lacylights-go
 * (internal/graphql/resolvers/gdtf_resolvers_test.go). This spec checks the
 * browser upload path end to end.
 *
 * Test titles are fixed strings: Playwright loads this file more than once,
 * and each load makes a new suffix.
 */

interface GdtfDefinition {
  id: string;
  manufacturer: string;
  model: string;
  source: string;
  sourceId: string | null;
  modes: { name: string; channelCount: number }[];
}

const NOT_GDTF_MESSAGE = "No description.xml found; this is not a GDTF file.";

const template = fs.readFileSync(path.join(__dirname, "../fixtures/gdtf/rgbw_par.xml"), "utf-8");
const suffix = makeRunSuffix();
const fixture: GdtfTestFixture = buildGdtfFixture(template, suffix);
const broken: GdtfUpload = buildBrokenGdtf(suffix);

// Set by test 1 (from the CSV), read by test 2. The describe is serial, and a
// retry reruns the whole group in a new worker.
let csvDefinitionId: string | undefined;

const FIND_DEFINITIONS = `
  query E2eGdtfDefinitions($m: String!) {
    fixtureDefinitions(filter: { manufacturer: $m, source: GDTF }) {
      id
      manufacturer
      model
      source
      sourceId
      modes { name channelCount }
    }
  }
`;

const DELETE_DEFINITION = `
  mutation E2eDeleteGdtfDefinition($id: ID!) {
    deleteFixtureDefinition(id: $id)
  }
`;

function graphqlError(errors: unknown): Error {
  return new Error(`GraphQL error at ${GRAPHQL_URL}: ${JSON.stringify(errors)}`);
}

/**
 * GDTF definitions made by this spec. The server matches manufacturer as a
 * case-insensitive substring, so filter again here by prefix and source.
 */
async function findE2eGdtfDefinitions(manufacturer: string): Promise<GdtfDefinition[]> {
  const result = await graphql<{ fixtureDefinitions: GdtfDefinition[] }>(FIND_DEFINITIONS, {
    m: manufacturer,
  });
  if (result.errors) {
    throw graphqlError(result.errors);
  }
  return (result.data?.fixtureDefinitions ?? []).filter(
    (def) => def.manufacturer.startsWith(GDTF_E2E_MANUFACTURER_PREFIX) && def.source === "GDTF",
  );
}

/** Deletes every GDTF definition this spec could have made. A leak must be loud. */
async function deleteE2eGdtfDefinitions(): Promise<number> {
  const defs = await findE2eGdtfDefinitions(GDTF_E2E_MANUFACTURER_PREFIX);
  for (const def of defs) {
    const result = await graphql<{ deleteFixtureDefinition: boolean }>(DELETE_DEFINITION, {
      id: def.id,
    });
    if (result.errors) {
      throw graphqlError(result.errors);
    }
    if (result.data?.deleteFixtureDefinition !== true) {
      throw new Error(
        `deleteFixtureDefinition(${def.id}) at ${GRAPHQL_URL} returned ${JSON.stringify(result.data)}`,
      );
    }
  }
  return defs.length;
}

const PROJECT_FIXTURES = `
  query E2eProjectFixtures {
    projects {
      fixtures { id name definitionId }
    }
  }
`;

/** Fixtures, in any project, that use the given definition. */
async function fixturesUsingDefinition(definitionId: string): Promise<string[]> {
  const result = await graphql<{
    projects: { fixtures: { id: string; name: string; definitionId: string }[] }[];
  }>(PROJECT_FIXTURES);
  if (result.errors) {
    throw graphqlError(result.errors);
  }
  return (result.data?.projects ?? [])
    .flatMap((project) => project.fixtures)
    .filter((f) => f.definitionId === definitionId)
    .map((f) => `${f.name} (${f.id})`);
}

// A local copy: BasePage.escapeRegex is protected, so a spec cannot call it.
function escapeRegex(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Opens the GDTF section of the Import / Export screen and returns it. */
async function openGdtfSection(page: Page): Promise<Locator> {
  await page.goto("/import-export?section=fixtures");
  await expect(page.getByRole("heading", { name: "Fixture definitions (GDTF)" })).toBeVisible({
    timeout: 10000,
  });
  return page.locator("#import-export-section-fixtures");
}

function fileInput(section: Locator): Locator {
  // The input is hidden behind the drop zone, so use a CSS locator.
  return section.locator('input[type="file"][aria-label="GDTF files"]');
}

test.describe("GDTF fixture import", () => {
  test.describe.configure({ mode: "serial" });

  test.beforeAll(async () => {
    await deleteE2eGdtfDefinitions();
  });

  test.afterAll(async () => {
    await deleteE2eGdtfDefinitions();
  });

  // In CI, set up a fallback proxy in case any code still references port 4000.
  test.beforeEach(async ({ page }) => {
    await setupCiProxy(page);
  });

  test("1. importing a .gdtf with a broken file shows Created and Failed rows and a results CSV", async ({
    page,
  }) => {
    const section = await openGdtfSection(page);
    await fileInput(section).setInputFiles([fixture.upload, broken]);

    await expect(section.getByTestId("gdtf-found")).toHaveText(
      "Found 1 fixture type to import. 1 file could not be read.",
    );
    await expect(section.getByTestId("gdtf-read-errors")).toContainText(
      `${broken.name}: ${NOT_GDTF_MESSAGE}`,
    );

    await section.getByRole("button", { name: "Import 1 fixture type", exact: true }).click();

    const results = section.getByTestId("gdtf-results");
    const summary = results.getByTestId("gdtf-summary");
    // Check every count exactly, so "Created: 10" or an extra "Updated: 1"
    // cannot pass.
    await expect(summary.locator("li")).toHaveText([
      "Created: 1",
      "Updated: 0",
      "Unchanged: 0",
      "Skipped: 0",
      "Failed: 1",
    ]);

    const goodRow = results.locator("tbody tr").filter({ hasText: fixture.upload.name });
    await expect(goodRow).toHaveCount(1);
    await expect(goodRow).toContainText("Created");
    await expect(goodRow).toContainText(fixture.manufacturer);
    await expect(goodRow).toContainText(fixture.model);
    // The file name and manufacturer already contain "GDTF", so check the
    // badge element itself, not the row text.
    const badge = goodRow.getByTestId("fixture-source-badge");
    await expect(badge).toHaveAttribute("data-source", "GDTF");
    await expect(badge).toHaveText("Source: GDTF");
    await expect(goodRow.locator("td").nth(3)).toHaveText("2");

    const brokenRow = results.locator("tbody tr").filter({ hasText: broken.name });
    await expect(brokenRow).toHaveCount(1);
    await expect(brokenRow).toContainText("Failed");
    await expect(brokenRow).toContainText(NOT_GDTF_MESSAGE);

    // Start waiting for the download before the click so it is not missed.
    const downloadPromise = page.waitForEvent("download");
    await results.getByRole("button", { name: "Download results (CSV)" }).click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(/^gdtf-import-results-\d{4}-\d{2}-\d{2}\.csv$/);

    const csvPath = await download.path();
    const lines = fs.readFileSync(csvPath, "utf-8").split("\r\n");
    expect(lines[0]).toBe("File,Status,Manufacturer,Model,Modes,Definition ID,Warnings,Error");
    // Server rows come first. The first six fields never hold commas or
    // quotes, so a plain split is safe for them. Warnings is not checked.
    // Comparing the fields as a list shows the real line if this fails.
    const goodFields = lines[1].split(",");
    expect(goodFields.slice(0, 5)).toEqual([
      fixture.upload.name,
      "Created",
      fixture.manufacturer,
      fixture.model,
      "2",
    ]);
    const definitionId = goodFields[5];
    expect(definitionId).not.toBe("");
    csvDefinitionId = definitionId;
    expect(lines[2]).toBe(`${broken.name},Failed,,,,,,${NOT_GDTF_MESSAGE}`);
    expect(lines[3]).toBe("");
    expect(lines).toHaveLength(4);
  });

  test("2. the imported definition exists over GraphQL", async () => {
    expect(csvDefinitionId, "set by test 1 from the results CSV").toBeDefined();
    const defs = await findE2eGdtfDefinitions(fixture.manufacturer);
    expect(defs).toHaveLength(1);
    const def = defs[0];
    expect(def.id).toBe(csvDefinitionId);
    expect(def.manufacturer).toBe(fixture.manufacturer);
    expect(def.model).toBe(fixture.model);
    expect(def.source).toBe("GDTF");
    expect(def.sourceId).toBe(fixture.fixtureTypeId);
    const modes = [...def.modes].sort((a, b) => a.name.localeCompare(b.name));
    expect(modes).toEqual([
      { name: "4ch", channelCount: 4 },
      { name: "6ch", channelCount: 6 },
    ]);
  });

  test("3. the imported definition appears in the add-fixture picker", async ({ page }) => {
    const fixturesPage = new FixturesPage(page);
    await fixturesPage.goto();
    await fixturesPage.openAddFixtureModal();
    const modal = page.getByTestId("add-fixture-modal");

    await modal.getByLabel("Manufacturer", { exact: true }).fill(fixture.manufacturer);
    const manufacturerOption = modal
      .locator("button")
      .filter({ hasText: new RegExp(`^${escapeRegex(fixture.manufacturer)}$`) });
    await expect(manufacturerOption).toBeVisible({ timeout: 5000 });
    await manufacturerOption.click();

    const modelInput = modal.getByLabel("Model", { exact: true });
    await modelInput.click();
    await modelInput.fill(fixture.model);
    const modelOption = modal
      .locator("button")
      .filter({ hasText: new RegExp(`^${escapeRegex(fixture.model)}`) });
    await expect(modelOption).toHaveCount(1);
    await expect(modelOption).toBeVisible({ timeout: 5000 });
    await expect(modelOption.getByTestId("fixture-source-badge")).toHaveAttribute(
      "data-source",
      "GDTF",
    );
    await modelOption.click();

    const mode = modal.locator("select#mode");
    await expect(mode).toBeVisible();
    // This order comes from the server, not the fe: go returns a
    // definition's modes sorted by name. A failure here after a go change
    // may mean go changed that order, not that the fe broke.
    await expect(mode.locator("option")).toHaveText([
      "Select mode...",
      "4ch (4 channels)",
      "6ch (6 channels)",
    ]);

    // Close without adding: a fixture using the definition would block cleanup.
    await modal.getByRole("button", { name: "Cancel", exact: true }).first().click();
    await expect(page.getByRole("dialog")).toBeHidden({ timeout: 15000 });

    // Cancel added no fixture: nothing in any project uses the definition.
    const defs = await findE2eGdtfDefinitions(fixture.manufacturer);
    expect(defs).toHaveLength(1);
    expect(await fixturesUsingDefinition(defs[0].id)).toEqual([]);
  });

  test("4. a file without description.xml alone shows the error and no Import button", async ({
    page,
  }) => {
    const section = await openGdtfSection(page);
    await fileInput(section).setInputFiles([broken]);

    await expect(section.getByTestId("gdtf-found")).toHaveText(
      "No GDTF fixture types were found in the selected files. 1 file could not be read.",
    );
    await expect(section.getByTestId("gdtf-read-errors")).toContainText(
      `${broken.name}: ${NOT_GDTF_MESSAGE}`,
    );
    await expect(section.getByRole("button", { name: /^Import \d/ })).toHaveCount(0);
    await expect(section.getByRole("button", { name: "Clear", exact: true })).toBeVisible();
  });
});
