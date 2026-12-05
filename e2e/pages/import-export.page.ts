import { Page, Locator, expect } from "@playwright/test";
import * as fs from "fs";
import { BasePage } from "./base.page";

/** The four sections of the Import / Export page, as used in the URL (?section=). */
export type ImportExportSectionId = "import" | "fixtures" | "export" | "data";

/** The heading (h2) of each section. */
export const SECTION_TITLES: Record<ImportExportSectionId, string> = {
  import: "Import project",
  fixtures: "Fixture definitions (GDTF)",
  export: "Export project",
  data: "Export data (CSV / Excel)",
};

/** Display names of the project file formats, as the page shows them. */
export type ProjectFormatName = "LacyLights (.json)" | "ETC Eos ASCII (.asc)";

/** A file to upload, built in memory. */
export interface UploadFile {
  name: string;
  mimeType: string;
  buffer: Buffer;
}

/** A downloaded text file: the name the browser suggested and its contents. */
export interface DownloadedFile {
  filename: string;
  content: string;
}

/**
 * Page object for the Import / Export page (/import-export).
 */
export class ImportExportPage extends BasePage {
  constructor(page: Page) {
    super(page);
  }

  /**
   * Open the page, with an optional query string (without the leading "?"),
   * e.g. "section=export&project=<id>".
   *
   * BasePage.goto's "No project selected" wait returns at once on this page,
   * so this also waits for the page heading. The page body renders only on
   * the client, so a visible heading means React is running.
   */
  async open(query?: string): Promise<void> {
    await this.goto("/import-export" + (query ? `?${query}` : ""));
    await expect(
      this.page.getByRole("heading", { level: 1, name: "Import / Export", exact: true })
    ).toBeVisible({ timeout: 10000 });
  }

  /** The section element for a section id. */
  section(id: ImportExportSectionId): Locator {
    return this.page.locator(`#import-export-section-${id}`);
  }

  /** The import "Format" select (Auto-detect or a fixed format). */
  importFormatSelect(): Locator {
    return this.section("import").getByLabel("Format", { exact: true });
  }

  /** The export "Project" select. Option values are project ids. */
  exportProjectSelect(): Locator {
    return this.section("export").getByLabel("Project", { exact: true });
  }

  /** The import result box shown after a successful import. */
  importResult(): Locator {
    return this.page.getByTestId("import-result");
  }

  /**
   * Upload a project file and import it.
   *
   * Leaves the format select on Auto-detect and checks the exact preview
   * line before clicking Import, so a file that would be read in the wrong
   * format fails here. Returns the import result box once it is visible.
   */
  async importFile(file: UploadFile, expectedFormat: ProjectFormatName): Promise<Locator> {
    const importSection = this.section("import");
    await importSection.getByLabel("Project file").setInputFiles({
      name: file.name,
      mimeType: file.mimeType,
      buffer: file.buffer,
    });
    await expect(this.page.getByTestId("import-detected-format")).toHaveText(
      `Will import ${file.name} as ${expectedFormat} (auto-detected).`
    );
    await importSection.getByRole("button", { name: "Import", exact: true }).click();
    const result = this.importResult();
    await expect(result).toBeVisible({ timeout: 20000 });
    return result;
  }

  /**
   * Click a control that starts a browser download and return the suggested
   * file name and the path of the saved file. It does not read the file, so
   * it also works for binary downloads (for example .xlsx).
   */
  async captureDownload(trigger: Locator): Promise<{ filename: string; filePath: string }> {
    const [download] = await Promise.all([
      this.page.waitForEvent("download"),
      trigger.click(),
    ]);
    return { filename: download.suggestedFilename(), filePath: await download.path() };
  }

  /**
   * Pick a project in the export section, check the select really holds it,
   * export it in the given format and return the downloaded text file.
   *
   * Load the page with ?project=<some project> first: on a plain load the
   * export panel can remount after the project list arrives, which throws
   * away a selection made too early.
   */
  async exportProject(projectId: string, format: ProjectFormatName): Promise<DownloadedFile> {
    const select = this.exportProjectSelect();
    await select.selectOption(projectId);
    await expect(select).toHaveValue(projectId);
    const { filename, filePath } = await this.captureDownload(
      this.section("export").getByRole("button", { name: `Export as ${format}` })
    );
    return { filename, content: fs.readFileSync(filePath, "utf-8") };
  }
}
